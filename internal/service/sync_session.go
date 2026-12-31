package service

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/winmgr"
)

// followerWinRef binds a follower window handle to the connect-time process
// identity so mirrorOnce rejects recycled HWNDs from dead/restarted processes.
type followerWinRef struct {
	hwnd          uintptr
	pid           int
	createdAt     int64
	lastMasterPl  *winmgr.Placement
	lastMasterScr *winmgr.Rect
}

// syncSession is one running synchronization session.
type syncSession struct {
	id       string
	masterID string
	master   SyncRuntimeInfo

	ctx    context.Context
	cancel context.CancelFunc

	// dispatchMu linearizes hot-path dispatch (RLock across live() + enqueue)
	// against pause transitions (Lock across pause mutation + follower purge).
	// Lock order: dispatchMu -> sess.mu -> w.queue.mu.
	dispatchMu sync.RWMutex

	mu           sync.Mutex
	phase        string
	epoch        uint64
	manualPaused bool
	systemPauses map[string]bool
	// dialogs tracks open JS dialogs per scope/targetOrSessionID ("master/<id>"
	// or "<followerID>/<id>") so closing one dialog or dropping a tab/follower
	// clears only its own pause entry without unpausing other open dialogs.
	dialogs    map[string]struct{}
	tornDown   bool
	failReason string

	viewportRefreshing     atomic.Bool
	viewportRefreshPending atomic.Bool

	masterClient *cdp.Client
	masterTrack  *pageTracker
	activeTarget string
	visibleGen   uint64

	followersMu     sync.RWMutex
	followers       map[string]*followerWorker
	followerList    atomic.Pointer[[]*followerWorker]
	failedFollowers map[string]string

	navFetchMu sync.Mutex
	navMu      sync.Mutex
	navSeen    map[string]time.Time
	navHist    map[string]masterNavState

	targetMu       sync.Mutex
	targetURLs     map[string]string
	popupGrace     map[string]time.Time
	popupMu        sync.Mutex
	lastModClickAt time.Time
	masterPopups   []pendingMasterPopup
	followerPopups []pendingFollowerPopup

	onChange func()

	masterHWND    uintptr
	followerHWNDs map[string]followerWinRef
	lastMasterPl  *winmgr.Placement
	lastMasterScr *winmgr.Rect
	mirrorWarning string
}

func (sess *syncSession) setMirrorWarning(msg string) {
	sess.mu.Lock()
	changed := sess.mirrorWarning != msg
	sess.mirrorWarning = msg
	sess.mu.Unlock()
	if changed {
		sess.notifyChange()
	}
}

func (sess *syncSession) mirrorWarningText() string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.mirrorWarning
}

func (sess *syncSession) pausedLocked() bool {
	return sess.manualPaused || len(sess.systemPauses) > 0 || len(sess.dialogs) > 0
}

func (sess *syncSession) isTornDown() bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.tornDown
}

func (sess *syncSession) live() bool {
	live, _ := sess.liveEpoch()
	return live
}

func (sess *syncSession) liveEpoch() (bool, uint64) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.epoch == 0 {
		sess.epoch = 1
	}
	return sess.phase == syncRunning && !sess.pausedLocked() && !sess.tornDown, sess.epoch
}

func (sess *syncSession) bumpEpochLocked() uint64 {
	if sess.epoch == 0 {
		sess.epoch = 1
	}
	sess.epoch++
	return sess.epoch
}

func (sess *syncSession) phaseStatus() (code, label string) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	switch sess.phase {
	case syncStarting:
		return syncStarting, "启动中"
	case syncRunning:
		if sess.pausedLocked() {
			return "paused", "已暂停"
		}
		return syncRunning, "同步中"
	case syncStopping:
		return syncStopping, "停止中"
	}
	return syncStopped, "已停止"
}

// notifyChange invokes onChange only while the session has not been torn down.
func (sess *syncSession) notifyChange() {
	if sess.onChange != nil && !sess.isTornDown() {
		sess.onChange()
	}
}

// withPauseTransition mutates pause state under sess.mu and runs edge-triggered
// side effects only when the aggregate paused state actually flips: purge and
// release inputs on pause, or re-sync active target on unpause.
func (sess *syncSession) withPauseTransition(mutate func()) {
	sess.dispatchMu.Lock()
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		sess.dispatchMu.Unlock()
		return
	}
	was := sess.pausedLocked()
	mutate()
	now := sess.pausedLocked()
	var epoch uint64
	if was != now {
		epoch = sess.bumpEpochLocked()
	}
	sess.mu.Unlock()
	if !was && now {
		sess.forEachFollower(func(w *followerWorker) { w.advanceEpochAndPurge(epoch) })
	} else if was && !now {
		sess.forEachFollower(func(w *followerWorker) { w.advanceEpochAndClear(epoch) })
	}
	sess.dispatchMu.Unlock()
	if was == now {
		return
	}
	if !now {
		sess.refreshActive()
	}
	sess.notifyChange()
}

func (sess *syncSession) setSystemPause(reason string, on bool) {
	sess.withPauseTransition(func() {
		if on {
			if sess.systemPauses == nil {
				sess.systemPauses = map[string]bool{}
			}
			sess.systemPauses[reason] = true
		} else {
			delete(sess.systemPauses, reason)
		}
	})
}

func dialogKey(scope, targetID string) string {
	if targetID == "" {
		targetID = "*"
	}
	return scope + "/" + targetID
}

func (sess *syncSession) openDialog(scope, targetID string) {
	sess.withPauseTransition(func() {
		if sess.dialogs == nil {
			sess.dialogs = map[string]struct{}{}
		}
		sess.dialogs[dialogKey(scope, targetID)] = struct{}{}
	})
}

func (sess *syncSession) closeDialog(scope, targetID string) {
	sess.withPauseTransition(func() {
		delete(sess.dialogs, dialogKey(scope, targetID))
	})
}

func (sess *syncSession) dropDialogTarget(scope, targetID string) {
	if targetID != "" {
		sess.closeDialog(scope, targetID)
	}
}

func (sess *syncSession) dropDialogScope(scope string) {
	prefix := scope + "/"
	sess.withPauseTransition(func() {
		for k := range sess.dialogs {
			if strings.HasPrefix(k, prefix) {
				delete(sess.dialogs, k)
			}
		}
	})
}

func (sess *syncSession) followersSnapshot() map[string]*followerWorker {
	sess.followersMu.RLock()
	defer sess.followersMu.RUnlock()
	out := make(map[string]*followerWorker, len(sess.followers))
	for id, w := range sess.followers {
		out[id] = w
	}
	return out
}

func (sess *syncSession) addFollowerIfLive(id string, w *followerWorker) bool {
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		return false
	}
	sess.followersMu.Lock()
	if sess.followers == nil {
		sess.followers = map[string]*followerWorker{}
	}
	sess.followers[id] = w
	list := make([]*followerWorker, 0, len(sess.followers))
	for _, fw := range sess.followers {
		if fw != nil {
			list = append(list, fw)
		}
	}
	sess.followerList.Store(&list)
	sess.followersMu.Unlock()
	sess.mu.Unlock()
	return true
}

func (sess *syncSession) forEachFollower(fn func(*followerWorker)) {
	if lp := sess.followerList.Load(); lp != nil {
		for _, w := range *lp {
			fn(w)
		}
		return
	}
	// Fallback for unit tests that populate sess.followers directly without
	// calling addFollowerIfLive.
	sess.followersMu.RLock()
	if len(sess.followers) == 0 {
		sess.followersMu.RUnlock()
		return
	}
	list := make([]*followerWorker, 0, len(sess.followers))
	for _, w := range sess.followers {
		if w != nil {
			list = append(list, w)
		}
	}
	sess.followersMu.RUnlock()
	for _, w := range list {
		fn(w)
	}
}

func (sess *syncSession) followerByID(id string) *followerWorker {
	sess.followersMu.RLock()
	defer sess.followersMu.RUnlock()
	return sess.followers[id]
}

// dispatch fans one master page event out to every healthy follower.
// IME compositionend/input dedup is handled at the source in capture/script.go.
func (sess *syncSession) dispatch(ev PageEvent) {
	sess.dispatchMu.RLock()
	defer sess.dispatchMu.RUnlock()
	live, epoch := sess.liveEpoch()
	if !live {
		return
	}
	ev.Epoch = epoch

	if lp := sess.followerList.Load(); lp != nil {
		for _, w := range *lp {
			w.enqueue(ev)
		}
		return
	}
	sess.forEachFollower(func(w *followerWorker) { w.enqueue(ev) })
}

func (sess *syncSession) noteTargetURL(tid, url string) {
	sess.targetMu.Lock()
	if sess.targetURLs == nil {
		sess.targetURLs = map[string]string{}
	}
	if url != "" {
		sess.targetURLs[tid] = url
	} else if _, exists := sess.targetURLs[tid]; !exists {
		sess.targetURLs[tid] = ""
	}
	sess.targetMu.Unlock()
}

func (sess *syncSession) forgetTargetURL(tid string) {
	sess.targetMu.Lock()
	delete(sess.targetURLs, tid)
	sess.targetMu.Unlock()
}

func (sess *syncSession) targetURL(tid string) string {
	sess.targetMu.Lock()
	defer sess.targetMu.Unlock()
	return sess.targetURLs[tid]
}

func (sess *syncSession) hasTargetURL(tid string) bool {
	sess.targetMu.Lock()
	defer sess.targetMu.Unlock()
	_, ok := sess.targetURLs[tid]
	return ok
}

func (sess *syncSession) offerTarget(tid string) {
	if sess.inPopupGrace(tid) {
		return
	}
	targetURL := sess.targetURL(tid)
	if targetURL == "" {
		return
	}
	sess.dispatchMu.RLock()
	defer sess.dispatchMu.RUnlock()
	sess.mu.Lock()
	if sess.epoch == 0 {
		sess.epoch = 1
	}
	epoch := sess.epoch
	allowed := !sess.tornDown && (sess.phase == syncStarting || (sess.phase == syncRunning && !sess.pausedLocked()))
	sess.mu.Unlock()
	if !allowed {
		return
	}
	ev := PageEvent{Kind: "targetcreated", Source: tid, Text: targetURL, Epoch: epoch}
	sess.forEachFollower(func(w *followerWorker) {
		if _, mapped := w.mappedTarget(tid); mapped {
			return
		}
		w.enqueue(ev)
	})
}

// refreshActive pauses sync under reason "target" whenever 0 or >1 master tabs
// report visible (never guessing), and activates/refreshes viewports on change.
func (sess *syncSession) refreshActive() {
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		return
	}
	track := sess.masterTrack
	prevActive := sess.activeTarget
	sess.mu.Unlock()
	if track == nil {
		return
	}
	active, visibleCount, gen := track.resolveActiveTargetGen(prevActive)
	sess.dispatchMu.Lock()
	sess.mu.Lock()
	if sess.tornDown || gen < sess.visibleGen {
		sess.mu.Unlock()
		sess.dispatchMu.Unlock()
		return
	}
	sess.visibleGen = gen
	wasPaused := sess.pausedLocked()
	if visibleCount != 1 {
		if sess.systemPauses == nil {
			sess.systemPauses = map[string]bool{}
		}
		sess.systemPauses["target"] = true
		nowPaused := sess.pausedLocked()
		var epoch uint64
		if !wasPaused && nowPaused {
			epoch = sess.bumpEpochLocked()
		}
		sess.mu.Unlock()
		if !wasPaused && nowPaused {
			sess.forEachFollower(func(w *followerWorker) { w.advanceEpochAndPurge(epoch) })
		}
		sess.dispatchMu.Unlock()
		if wasPaused != nowPaused {
			sess.notifyChange()
		}
		return
	}
	delete(sess.systemPauses, "target")
	nowPaused := sess.pausedLocked()
	changed := active != sess.activeTarget
	if changed {
		sess.activeTarget = active
	}
	sess.mu.Unlock()
	sess.dispatchMu.Unlock()
	if sess.isTornDown() {
		return
	}
	if wasPaused != nowPaused {
		sess.notifyChange()
	}
	if !changed || sess.isTornDown() {
		return
	}
	sess.offerTarget(active)
	sess.forEachFollower(func(w *followerWorker) {
		if !sess.isTornDown() {
			w.enqueue(PageEvent{Kind: "targetactivated", Source: active})
		}
	})
	sess.scheduleViewportRefresh()
}

// scheduleViewportRefresh runs refreshViewports single-flight via
// viewportRefreshing CAS, coalescing any concurrent trigger so rapid tab
// switches converge to the latest active target without overlapping goroutines.
func (sess *syncSession) scheduleViewportRefresh() {
	if sess.isTornDown() {
		return
	}
	sess.viewportRefreshPending.Store(true)
	if !sess.viewportRefreshing.CompareAndSwap(false, true) {
		return
	}
	lifecycle.SafeGo(nil, "sync.refreshViewports", func() {
		for {
			sess.viewportRefreshPending.Store(false)
			if target := sess.activeTargetID(); target != "" && !sess.isTornDown() {
				sess.refreshViewports(target)
			}
			if !sess.viewportRefreshPending.Load() || sess.isTornDown() {
				sess.viewportRefreshing.Store(false)
				if sess.viewportRefreshPending.Load() && !sess.isTornDown() &&
					sess.viewportRefreshing.CompareAndSwap(false, true) {
					continue
				}
				return
			}
		}
	})
}

func (sess *syncSession) hasMirrorHWND() bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.masterHWND != 0
}

func (sess *syncSession) refreshViewports(masterTarget string) {
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		return
	}
	client := sess.masterClient
	track := sess.masterTrack
	sess.mu.Unlock()
	if client == nil || track == nil {
		return
	}
	mw, mh, ok := viewportOf(sess.ctx, client, track, masterTarget)
	if !ok {
		return
	}
	var wg sync.WaitGroup
	sess.forEachFollower(func(w *followerWorker) {
		if w.isFailed() {
			return
		}
		ft, ok := w.mappedTarget(masterTarget)
		if !ok {
			return
		}
		wg.Add(1)
		worker := w
		followerTarget := ft
		lifecycle.SafeGo(nil, "sync.refreshFollowerViewport", func() {
			defer wg.Done()
			if fw, fh, ok := viewportOf(sess.ctx, worker.client, worker.track, followerTarget); ok {
				if cur := sess.activeTargetID(); cur == "" || cur == masterTarget {
					worker.setViewports(mw, mh, fw, fh)
				}
			}
		})
	})
	wg.Wait()
}

func viewportOf(parent context.Context, client *cdp.Client, track *pageTracker, targetID string) (float64, float64, bool) {
	sid, ok := track.Session(targetID)
	if !ok {
		return 0, 0, false
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	raw, err := client.Call(ctx, sid, "Page.getLayoutMetrics", nil)
	if err != nil {
		return 0, 0, false
	}
	var m struct {
		LayoutViewport struct {
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
		} `json:"layoutViewport"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.LayoutViewport.ClientWidth <= 0 {
		return 0, 0, false
	}
	return m.LayoutViewport.ClientWidth, m.LayoutViewport.ClientHeight, true
}

func (sess *syncSession) noteFollowerFailed(id, reason string) {
	sess.mu.Lock()
	if sess.failedFollowers == nil {
		sess.failedFollowers = map[string]string{}
	}
	_, existed := sess.failedFollowers[id]
	sess.failedFollowers[id] = reason
	sess.mu.Unlock()
	if !existed {
		sess.notifyChange()
	}
}

func (sess *syncSession) pauseReasonText() string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.pauseReasonTextLocked()
}

func (sess *syncSession) pauseReasonTextLocked() string {
	if sess.phase != syncRunning {
		return "同步会话尚未进入运行状态"
	}
	var parts []string
	if sess.manualPaused {
		parts = append(parts, "已手动暂停")
	}
	seen := make(map[string]bool, len(sess.systemPauses)+2)
	for k := range sess.systemPauses {
		seen[k] = true
	}
	for k := range sess.dialogs {
		if strings.HasPrefix(k, "master/") {
			seen["dialog-master"] = true
		} else {
			seen["dialog-follower"] = true
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch k {
		case "target":
			parts = append(parts, "无法确认主实例当前显示的标签页")
		case "dialog-master":
			parts = append(parts, "主实例有未处理的对话框")
		case "dialog-follower":
			parts = append(parts, "跟随实例有未处理的对话框")
		default:
			parts = append(parts, "系统原因")
		}
	}
	return strings.Join(parts, "；")
}

func (sess *syncSession) failedReason(id string) string {
	sess.mu.Lock()
	r := sess.failedFollowers[id]
	sess.mu.Unlock()
	if r != "" {
		return r
	}
	if w := sess.followerByID(id); w != nil {
		return w.failureReason()
	}
	return "同步失败"
}

type masterNavState struct {
	index   int
	curID   int
	entries map[int]int // entryID -> index
}

const popupPairingWindow = 3 * time.Second

type pendingMasterPopup struct {
	masterTID    string
	masterOpener string
	origin       string
	normURL      string
	at           time.Time
	paired       map[string]bool // followerID -> paired
}

type pendingFollowerPopup struct {
	followerID     string
	followerTID    string
	followerOpener string
	origin         string
	normURL        string
	at             time.Time
}

func normalizePopupURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "about:blank" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.Fragment = ""
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	return u.String()
}

func (sess *syncSession) noteModClick() {
	sess.popupMu.Lock()
	sess.lastModClickAt = time.Now()
	sess.popupMu.Unlock()
}

func (sess *syncSession) recentModClick() bool {
	sess.popupMu.Lock()
	recent := !sess.lastModClickAt.IsZero() && time.Since(sess.lastModClickAt) <= popupPairingWindow
	sess.popupMu.Unlock()
	return recent
}

// seedNavHistory initializes sess.navHist[tid] on master attach so the very first
// Back/Forward click on a tab opened before sync started computes a valid delta.
func (sess *syncSession) seedNavHistory(tid string) {
	if tid == "" || sess.isTornDown() {
		return
	}
	sess.mu.Lock()
	client := sess.masterClient
	track := sess.masterTrack
	sess.mu.Unlock()
	if client == nil || track == nil {
		return
	}
	sid, ok := track.Session(tid)
	if !ok || sid == "" {
		return
	}
	sess.navMu.Lock()
	_, exists := sess.navHist[tid]
	sess.navMu.Unlock()
	if exists {
		return
	}
	hctx, cancel := context.WithTimeout(sess.ctx, 1500*time.Millisecond)
	defer cancel()
	raw, err := client.Call(hctx, sid, "Page.getNavigationHistory", nil)
	if err != nil {
		return
	}
	var hist struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int `json:"id"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &hist); err != nil ||
		hist.CurrentIndex < 0 || hist.CurrentIndex >= len(hist.Entries) {
		return
	}
	entries := make(map[int]int, len(hist.Entries))
	for i, e := range hist.Entries {
		entries[e.ID] = i
	}
	curID := hist.Entries[hist.CurrentIndex].ID
	if !sess.hasTargetURL(tid) || sess.isTornDown() {
		return
	}
	sess.navMu.Lock()
	if sess.navHist == nil {
		sess.navHist = map[string]masterNavState{}
	}
	if _, exists := sess.navHist[tid]; !exists {
		sess.navHist[tid] = masterNavState{index: hist.CurrentIndex, curID: curID, entries: entries}
	}
	sess.navMu.Unlock()
}

func popupOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func originsCompatible(a, b string) bool {
	return a == "" || b == "" || a == b
}

func (sess *syncSession) setPopupGrace(tid string, until time.Time) {
	if tid == "" {
		return
	}
	sess.targetMu.Lock()
	if sess.popupGrace == nil {
		sess.popupGrace = map[string]time.Time{}
	}
	sess.popupGrace[tid] = until
	sess.targetMu.Unlock()
}

func (sess *syncSession) clearPopupGrace(tid string) {
	if tid == "" {
		return
	}
	sess.targetMu.Lock()
	delete(sess.popupGrace, tid)
	sess.targetMu.Unlock()
}

func (sess *syncSession) inPopupGrace(tid string) bool {
	if tid == "" {
		return false
	}
	sess.targetMu.Lock()
	until, ok := sess.popupGrace[tid]
	if ok && !time.Now().Before(until) {
		delete(sess.popupGrace, tid)
		ok = false
	}
	sess.targetMu.Unlock()
	return ok
}

func (sess *syncSession) prunePopupsLocked(now time.Time) {
	keptM := sess.masterPopups[:0]
	for _, mp := range sess.masterPopups {
		if now.Sub(mp.at) <= popupPairingWindow {
			keptM = append(keptM, mp)
		}
	}
	clear(sess.masterPopups[len(keptM):])
	sess.masterPopups = keptM
	keptF := sess.followerPopups[:0]
	for _, fp := range sess.followerPopups {
		if now.Sub(fp.at) <= popupPairingWindow {
			keptF = append(keptF, fp)
		}
	}
	clear(sess.followerPopups[len(keptF):])
	sess.followerPopups = keptF
}

func (sess *syncSession) forgetMasterPopup(masterTID string) {
	if masterTID == "" {
		return
	}
	sess.popupMu.Lock()
	kept := sess.masterPopups[:0]
	for _, mp := range sess.masterPopups {
		if mp.masterTID != masterTID {
			kept = append(kept, mp)
		}
	}
	clear(sess.masterPopups[len(kept):])
	sess.masterPopups = kept
	sess.popupMu.Unlock()
}

func (sess *syncSession) forgetFollowerPopup(followerID, followerTID string) {
	if followerID == "" || followerTID == "" {
		return
	}
	sess.popupMu.Lock()
	kept := sess.followerPopups[:0]
	for _, fp := range sess.followerPopups {
		if fp.followerID != followerID || fp.followerTID != followerTID {
			kept = append(kept, fp)
		}
	}
	clear(sess.followerPopups[len(kept):])
	sess.followerPopups = kept
	sess.popupMu.Unlock()
}

func popupsMatch(w *followerWorker, mp *pendingMasterPopup, fp pendingFollowerPopup) bool {
	if mp.masterOpener != "" && fp.followerOpener != "" {
		if !originsCompatible(mp.origin, fp.origin) {
			return false
		}
		mappedOpener, ok := w.mappedTarget(mp.masterOpener)
		return ok && mappedOpener == fp.followerOpener
	}
	if mp.masterOpener == "" && fp.followerOpener == "" {
		return mp.normURL != "" && fp.normURL != "" && mp.normURL == fp.normURL
	}
	return false
}

func (sess *syncSession) attachMatchedFollowerPopup(w *followerWorker, masterTID, ftid string) {
	if w == nil || w.isFailed() {
		return
	}
	if !w.pairWith(masterTID, ftid) {
		return
	}
	lifecycle.SafeGo(nil, "sync.attachMatchedFollowerPopup", func() {
		if w.isFailed() {
			w.dropMappingIf(masterTID, ftid)
			return
		}
		actx, acancel := context.WithTimeout(sess.ctx, 10*time.Second)
		defer acancel()
		if err := w.track.Attach(actx, ftid); err != nil {
			w.dropMappingIf(masterTID, ftid)
		}
	})
}

// registerMasterPopup records a master popup (either openerId-linked or
// modifier/middle-click no-opener) and immediately pairs it with any already-arrived
// matching follower popup within the 3s window.
func (sess *syncSession) registerMasterPopup(masterTID, masterOpener, rawURL string) {
	now := time.Now()
	orig := popupOrigin(rawURL)
	norm := normalizePopupURL(rawURL)
	type pairMatch struct {
		followerID  string
		followerTID string
	}
	var matches []pairMatch

	sess.popupMu.Lock()
	sess.prunePopupsLocked(now)
	mp := pendingMasterPopup{
		masterTID:    masterTID,
		masterOpener: masterOpener,
		origin:       orig,
		normURL:      norm,
		at:           now,
		paired:       map[string]bool{},
	}
	var remaining []pendingFollowerPopup
	for _, fp := range sess.followerPopups {
		if !mp.paired[fp.followerID] {
			w := sess.followerByID(fp.followerID)
			if w != nil && !w.isFailed() && popupsMatch(w, &mp, fp) {
				mp.paired[fp.followerID] = true
				matches = append(matches, pairMatch{followerID: fp.followerID, followerTID: fp.followerTID})
				continue
			}
		}
		remaining = append(remaining, fp)
	}
	sess.followerPopups = remaining
	sess.masterPopups = append(sess.masterPopups, mp)
	sess.popupMu.Unlock()

	for _, m := range matches {
		sess.attachMatchedFollowerPopup(sess.followerByID(m.followerID), masterTID, m.followerTID)
	}
}

// updateMasterPopupURL resolves URL-based pairing for a pending no-opener master
// tab whose URL arrived via Target.targetInfoChanged after targetCreated.
func (sess *syncSession) updateMasterPopupURL(masterTID, rawURL string) {
	norm := normalizePopupURL(rawURL)
	orig := popupOrigin(rawURL)
	if norm == "" && orig == "" {
		return
	}
	type pairMatch struct {
		followerID  string
		followerTID string
	}
	var matches []pairMatch

	sess.popupMu.Lock()
	sess.prunePopupsLocked(time.Now())
	for i := range sess.masterPopups {
		mp := &sess.masterPopups[i]
		if mp.masterTID != masterTID {
			continue
		}
		if mp.origin == "" {
			mp.origin = orig
		}
		if mp.normURL == "" {
			mp.normURL = norm
		}
		var remaining []pendingFollowerPopup
		for _, fp := range sess.followerPopups {
			if !mp.paired[fp.followerID] {
				w := sess.followerByID(fp.followerID)
				if w != nil && !w.isFailed() && popupsMatch(w, mp, fp) {
					mp.paired[fp.followerID] = true
					matches = append(matches, pairMatch{followerID: fp.followerID, followerTID: fp.followerTID})
					continue
				}
			}
			remaining = append(remaining, fp)
		}
		sess.followerPopups = remaining
		break
	}
	sess.popupMu.Unlock()

	for _, m := range matches {
		sess.attachMatchedFollowerPopup(sess.followerByID(m.followerID), masterTID, m.followerTID)
	}
}

// matchFollowerPopup tries to pair a follower-side popup (opened by a mirrored
// click) with a pending master popup within 3s.
// Returns the paired masterTargetID (or "" if buffered for a later master event).
func (sess *syncSession) matchFollowerPopup(w *followerWorker, followerTID, followerOpener, rawURL string) string {
	if w == nil || w.isFailed() {
		return ""
	}
	now := time.Now()
	orig := popupOrigin(rawURL)
	norm := normalizePopupURL(rawURL)
	fp := pendingFollowerPopup{
		followerID:     w.id,
		followerTID:    followerTID,
		followerOpener: followerOpener,
		origin:         orig,
		normURL:        norm,
		at:             now,
	}
	var matchedMaster string

	sess.popupMu.Lock()
	sess.prunePopupsLocked(now)
	for i := range sess.masterPopups {
		mp := &sess.masterPopups[i]
		if mp.paired[w.id] {
			continue
		}
		if popupsMatch(w, mp, fp) {
			mp.paired[w.id] = true
			matchedMaster = mp.masterTID
			break
		}
	}
	if matchedMaster == "" {
		sess.followerPopups = append(sess.followerPopups, fp)
	}
	sess.popupMu.Unlock()
	return matchedMaster
}

// updateFollowerPopupURL resolves URL-based pairing when a follower's no-opener
// background tab receives its real URL in Target.targetInfoChanged.
func (sess *syncSession) updateFollowerPopupURL(w *followerWorker, followerTID, rawURL string) string {
	if w == nil || w.isFailed() {
		return ""
	}
	norm := normalizePopupURL(rawURL)
	orig := popupOrigin(rawURL)
	if norm == "" && orig == "" {
		return ""
	}
	var matchedMaster string

	sess.popupMu.Lock()
	sess.prunePopupsLocked(time.Now())
	for idx := range sess.followerPopups {
		fp := &sess.followerPopups[idx]
		if fp.followerID != w.id || fp.followerTID != followerTID {
			continue
		}
		if fp.origin == "" {
			fp.origin = orig
		}
		if fp.normURL == "" {
			fp.normURL = norm
		}
		for i := range sess.masterPopups {
			mp := &sess.masterPopups[i]
			if mp.paired[w.id] {
				continue
			}
			if popupsMatch(w, mp, *fp) {
				mp.paired[w.id] = true
				matchedMaster = mp.masterTID
				sess.followerPopups = append(sess.followerPopups[:idx], sess.followerPopups[idx+1:]...)
				break
			}
		}
		break
	}
	sess.popupMu.Unlock()
	return matchedMaster
}
