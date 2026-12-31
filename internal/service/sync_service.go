package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/winmgr"
)

// SyncService mirrors one master instance's page interactions and window
// geometry to isolated follower instances over loopback CDP and Win32 APIs.
// Event payloads remain strictly in session memory and are never logged.
type SyncService struct {
	instances     *InstanceService
	Auditor       *logging.System
	onStateChange atomic.Pointer[func()]

	mu             sync.Mutex
	sess           *syncSession
	lastStopReason string

	savedMu         sync.Mutex
	savedPlacements map[uintptr]savedWindow
	winMu           sync.Mutex

	setWindowPlacement func(hwnd uintptr, p winmgr.Placement) error
	verifySavedWindow  func(hwnd uintptr, rec savedWindow) bool
	getWindowGeometry  func(hwnd uintptr) (winmgr.Placement, winmgr.Rect, error)
	setWindowRect      func(hwnd uintptr, r winmgr.Rect) error
	windowOwnerPID     func(hwnd uintptr) int
}

// savedWindow records a window's pre-arrange placement together with its
// process identity so RestoreSyncWindows can detect recycled HWNDs.
type savedWindow struct {
	InstanceID string
	PID        int
	CreatedAt  int64
	Placement  winmgr.Placement
}

// NewSyncService creates a SyncService backed by instances for verified
// process identity and loopback CDP ports.
func NewSyncService(instances *InstanceService) *SyncService {
	s := &SyncService{
		instances:          instances,
		savedPlacements:    map[uintptr]savedWindow{},
		setWindowPlacement: winmgr.SetPlacement,
	}
	s.verifySavedWindow = s.defaultVerifySavedWindow
	return s
}

// shutdown tears down any active sync session when DeBrowser exits.
// Managed browser processes are closed by StopAllInstancesForShutdown during confirmed exit.
func (s *SyncService) shutdown() error {
	if sess := s.current(); sess != nil {
		s.teardown(sess, "")
	}
	return nil
}

// Session lifecycle phases. Pausing is layered on top of syncRunning via
// independent manual and system/dialog reasons so clearing a system pause
// never clears a manual pause.
const (
	syncStopped  = "stopped"
	syncStarting = "starting"
	syncRunning  = "running"
	syncStopping = "stopping"
)

// StartSync validates master and followers, connects over loopback CDP, maps
// existing tabs, and begins mirroring. Per-follower failures do not abort the
// session; a master failure tears everything down.
func (s *SyncService) StartSync(operationID string, masterID string, followerIDs []string) (SyncStateView, error) {
	op := beginOp(s.Auditor, operationID, "多开同步", "start", "instance", masterID)
	view, err := s.start(masterID, followerIDs)
	finishOp(op, err)
	if err != nil {
		return SyncStateView{}, err
	}
	return view, nil
}

func (s *SyncService) start(masterID string, followerIDs []string) (SyncStateView, error) {
	if strings.TrimSpace(masterID) == "" {
		return SyncStateView{}, fmt.Errorf("请选择主实例")
	}
	seen := map[string]bool{}
	followers := make([]string, 0, len(followerIDs))
	for _, rawID := range followerIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			return SyncStateView{}, fmt.Errorf("跟随实例不能为空")
		}
		if id == masterID {
			return SyncStateView{}, fmt.Errorf("主实例不能同时作为跟随实例")
		}
		if !seen[id] {
			seen[id] = true
			followers = append(followers, id)
		}
	}
	if len(followers) == 0 {
		return SyncStateView{}, fmt.Errorf("请至少选择一个跟随实例")
	}

	s.mu.Lock()
	alreadyRunning := s.sess != nil
	s.mu.Unlock()
	if alreadyRunning {
		return SyncStateView{}, fmt.Errorf("同步会话已经在运行")
	}
	if s.instances == nil {
		return SyncStateView{}, fmt.Errorf("主实例未运行或运行状态无法确认")
	}
	masterInfo, ok := s.instances.syncRuntimeInfo(masterID)
	if !ok || !masterInfo.Running || !masterInfo.Verified {
		return SyncStateView{}, fmt.Errorf("主实例未运行或运行状态无法确认")
	}
	if masterInfo.CDPPort == 0 {
		return SyncStateView{}, fmt.Errorf("主实例没有可用的调试端口，请重新启动该实例后再同步")
	}

	s.mu.Lock()
	if s.sess != nil {
		s.mu.Unlock()
		return SyncStateView{}, fmt.Errorf("同步会话已经在运行")
	}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	sess := &syncSession{
		id:            fmt.Sprintf("sync-%d", time.Now().UnixNano()),
		masterID:      masterID,
		master:        masterInfo,
		ctx:           sessCtx,
		cancel:        sessCancel,
		phase:         syncStarting,
		systemPauses:  map[string]bool{},
		dialogs:       map[string]struct{}{},
		followers:     map[string]*followerWorker{},
		navSeen:       map[string]time.Time{},
		targetURLs:    map[string]string{},
		followerHWNDs: map[string]followerWinRef{},
		onChange:      s.notifyStateChange,
	}
	s.sess = sess
	s.lastStopReason = ""
	s.mu.Unlock()

	fail := func(err error) (SyncStateView, error) {
		s.teardown(sess, err.Error())
		return SyncStateView{}, err
	}

	ctx, cancel := context.WithTimeout(sess.ctx, 30*time.Second)
	defer cancel()
	masterClient, err := dialInstance(ctx, masterInfo)
	if err != nil {
		return fail(fmt.Errorf("连接主实例调试通道失败：%w", err))
	}
	masterTrack := newPageTracker(masterClient, true,
		func(targetID string, ev PageEvent) { s.onMasterEvent(sess, targetID, ev) },
		func(targetID string) {
			sess.seedNavHistory(targetID)
			sess.refreshActive()
		})
	if s.Auditor != nil {
		masterTrack.log = s.Auditor.Logger()
	}
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		masterClient.Close()
		return SyncStateView{}, fmt.Errorf("同步已在启动过程中停止")
	}
	sess.masterClient = masterClient
	sess.masterTrack = masterTrack
	sess.mu.Unlock()

	// Wire master handlers BEFORE Target.setDiscoverTargets so no targetCreated,
	// targetDestroyed, or javascriptDialogOpening event is lost during startup.
	s.wireMaster(sess)

	if _, err := masterClient.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}); err != nil {
		return fail(fmt.Errorf("发现主实例标签失败：%w", err))
	}
	masterTargets, err := listPageTargets(ctx, masterClient)
	if err != nil {
		return fail(fmt.Errorf("读取主实例标签失败：%w", err))
	}
	for _, ti := range masterTargets {
		sess.noteTargetURL(ti.ID, ti.URL)
		if err := masterTrack.Attach(ctx, ti.ID); err != nil {
			return fail(fmt.Errorf("接入主实例标签失败：%w", err))
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for masterTrack.VisibleTarget() == "" && time.Now().Before(deadline) {
		select {
		case <-sess.ctx.Done():
			return fail(fmt.Errorf("同步已在启动过程中停止"))
		case <-time.After(50 * time.Millisecond):
		}
	}
	if sess.isTornDown() {
		return fail(fmt.Errorf("同步已在启动过程中停止"))
	}
	active := masterTrack.VisibleTarget()
	if active == "" {
		return fail(fmt.Errorf("无法确认主实例当前显示的标签页。请先确保主实例窗口可见且只有一个活动标签页，再重试。"))
	}
	sess.mu.Lock()
	sess.activeTarget = active
	sess.mu.Unlock()

	type followerStartResult struct {
		id     string
		worker *followerWorker
		reason string
	}
	results := make([]followerStartResult, len(followers))
	var startWG sync.WaitGroup
	for i, fid := range followers {
		startWG.Add(1)
		idx, id := i, fid
		lifecycle.SafeGo(nil, "sync.startFollower", func() {
			defer startWG.Done()
			if sess.isTornDown() {
				return
			}
			w, reason := s.startFollower(sess, id, masterTargets, active)
			results[idx] = followerStartResult{id: id, worker: w, reason: reason}
		})
	}
	startWG.Wait()

	started := 0
	var abortedWorkers []*followerWorker
	for _, res := range results {
		if res.id == "" {
			continue
		}
		if sess.isTornDown() || !sess.addFollowerIfLive(res.id, res.worker) {
			if res.worker != nil {
				abortedWorkers = append(abortedWorkers, res.worker)
			}
			continue
		}
		if res.worker == nil {
			sess.noteFollowerFailed(res.id, res.reason)
			continue
		}
		started++
	}
	if len(abortedWorkers) > 0 {
		var closeWG sync.WaitGroup
		for _, w := range abortedWorkers {
			closeWG.Add(1)
			worker := w
			lifecycle.SafeGo(nil, "sync.closeAbortedFollower", func() {
				defer closeWG.Done()
				worker.close()
			})
		}
		closeWG.Wait()
	}
	if sess.isTornDown() {
		return fail(fmt.Errorf("同步已在启动过程中停止"))
	}
	if started == 0 {
		return fail(fmt.Errorf("没有跟随实例能够开始同步"))
	}
	s.reconcileMasterTargets(sess)
	if sess.isTornDown() {
		return fail(fmt.Errorf("同步已在启动过程中停止"))
	}
	sess.refreshViewports(active)

	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		return SyncStateView{}, fmt.Errorf("同步已在启动过程中停止")
	}
	sess.phase = syncRunning
	sess.mu.Unlock()

	lifecycle.SafeGo(nil, "sync.watchdog", func() { s.watchdog(sess) })
	s.startMirror(sess)
	s.notifyStateChange()
	return s.state(), nil
}

// PauseSync manually pauses the active session and purges/releases held
// follower inputs.
func (s *SyncService) PauseSync(operationID string) (SyncStateView, error) {
	op := beginOp(s.Auditor, operationID, "多开同步", "pause", "", "")
	sess := s.current()
	if sess == nil {
		err := fmt.Errorf("同步会话未在运行")
		finishOp(op, err)
		return SyncStateView{}, err
	}
	sess.dispatchMu.Lock()
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		sess.dispatchMu.Unlock()
		err := fmt.Errorf("同步会话未在运行")
		finishOp(op, err)
		return SyncStateView{}, err
	}
	sess.manualPaused = true
	epoch := sess.bumpEpochLocked()
	sess.mu.Unlock()
	sess.forEachFollower(func(w *followerWorker) { w.advanceEpochAndPurge(epoch) })
	sess.dispatchMu.Unlock()
	finishOp(op, nil)
	s.notifyStateChange()
	return s.state(), nil
}

// ResumeSync re-verifies master and follower identities, clears manual pause,
// and returns an error if a system or dialog pause still holds.
func (s *SyncService) ResumeSync(operationID string) (SyncStateView, error) {
	op := beginOp(s.Auditor, operationID, "多开同步", "resume", "", "")
	sess := s.current()
	if sess == nil || sess.isTornDown() {
		err := fmt.Errorf("同步会话未在运行")
		finishOp(op, err)
		return SyncStateView{}, err
	}
	if !s.instances.verifySyncIdentity(sess.master) {
		err := fmt.Errorf("主实例已退出或身份无法确认，同步会话结束")
		s.teardown(sess, err.Error())
		finishOp(op, err)
		return SyncStateView{}, err
	}
	sess.forEachFollower(func(w *followerWorker) {
		if !s.instances.verifySyncIdentity(w.identity) {
			w.markFailed("实例已退出或身份无法确认")
		}
	})
	sess.dispatchMu.Lock()
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		sess.dispatchMu.Unlock()
		err := fmt.Errorf("同步会话未在运行")
		finishOp(op, err)
		return SyncStateView{}, err
	}
	sess.manualPaused = false
	epoch := sess.bumpEpochLocked()
	sess.mu.Unlock()
	sess.forEachFollower(func(w *followerWorker) { w.advanceEpochAndClear(epoch) })
	sess.dispatchMu.Unlock()
	sess.refreshActive()
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		err := fmt.Errorf("同步会话未在运行")
		finishOp(op, err)
		return SyncStateView{}, err
	}
	reason := sess.pauseReasonTextLocked()
	sess.mu.Unlock()
	if reason != "" {
		err := fmt.Errorf("同步仍处于暂停状态：%s", reason)
		finishOp(op, err)
		s.notifyStateChange()
		return s.state(), err
	}
	if sess.isTornDown() {
		err := fmt.Errorf("同步会话未在运行")
		finishOp(op, err)
		return SyncStateView{}, err
	}
	finishOp(op, nil)
	s.notifyStateChange()
	return s.state(), nil
}

// StopSync tears down the active sync session, if any, and returns the stopped state.
func (s *SyncService) StopSync(operationID string) (SyncStateView, error) {
	op := beginOp(s.Auditor, operationID, "多开同步", "stop", "", "")
	if sess := s.current(); sess != nil {
		s.teardown(sess, "")
	}
	finishOp(op, nil)
	return s.state(), nil
}

func (s *SyncService) current() *syncSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess
}

func (s *SyncService) teardown(sess *syncSession, reason string) {
	sess.mu.Lock()
	if sess.tornDown {
		sess.mu.Unlock()
		return
	}
	sess.tornDown = true
	sess.phase = syncStopping
	sess.failReason = reason
	cancel := sess.cancel
	sess.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	// Barrier: wait for any in-flight window-mirror tick holding winMu.
	s.winMu.Lock()
	s.winMu.Unlock()

	var closeWG sync.WaitGroup
	sess.forEachFollower(func(w *followerWorker) {
		closeWG.Add(1)
		worker := w
		lifecycle.SafeGo(nil, "sync.closeFollower", func() {
			defer closeWG.Done()
			worker.close()
		})
	})
	closeWG.Wait()
	sess.mu.Lock()
	masterClient := sess.masterClient
	sess.mu.Unlock()
	if masterClient != nil {
		masterClient.Close()
	}
	sess.mu.Lock()
	sess.phase = syncStopped
	sess.mu.Unlock()

	s.mu.Lock()
	if s.sess == sess {
		s.sess = nil
		s.lastStopReason = reason
	}
	s.mu.Unlock()
	s.notifyStateChange()
}

// SetSyncOnStateChange registers a race-free state change callback without
// exporting internal setter methods into Wails bindings.
func SetSyncOnStateChange(s *SyncService, fn func()) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onStateChange.Store(nil)
		return
	}
	s.onStateChange.Store(&fn)
}

func (s *SyncService) notifyStateChange() {
	if fn := s.onStateChange.Load(); fn != nil && *fn != nil {
		(*fn)()
	}
}

// teardownMasterGone handles master disconnect: if the master process itself
// exited, enqueue targetclosed for all mapped tabs so follower teardown drains
// and closes their counterpart tabs before disconnecting.
func (s *SyncService) teardownMasterGone(sess *syncSession, reason string) {
	gone := true
	if s.instances != nil {
		if info, ok := s.instances.syncRuntimeInfo(sess.masterID); ok && info.Running {
			gone = false
		}
	}
	if gone {
		sess.forEachFollower(func(w *followerWorker) {
			w.enqueueMasterGoneTargets()
		})
	}
	s.teardown(sess, reason)
}

// GetSyncState returns a snapshot of the current sync session state for the UI.
func (s *SyncService) GetSyncState() (SyncStateView, error) { return s.state(), nil }

func (s *SyncService) hasSavedPlacements() bool {
	s.savedMu.Lock()
	defer s.savedMu.Unlock()
	return len(s.savedPlacements) > 0
}

func (s *SyncService) state() SyncStateView {
	s.mu.Lock()
	sess := s.sess
	lastStopReason := s.lastStopReason
	s.mu.Unlock()
	hasSaved := s.hasSavedPlacements()
	if sess == nil {
		return SyncStateView{
			Phase:              "已停止",
			PhaseCode:          syncStopped,
			Participants:       []SyncParticipantView{},
			HasSavedPlacements: hasSaved,
			LastStopReason:     lastStopReason,
		}
	}
	names := map[string]string{}
	if list, err := s.instances.ListInstances(); err == nil {
		for _, inst := range list {
			names[inst.ID] = inst.Name
		}
	}
	code, label := sess.phaseStatus()
	pauseReason := ""
	if code == "paused" {
		pauseReason = sess.pauseReasonText()
	}
	view := SyncStateView{
		Phase:              label,
		PhaseCode:          code,
		MasterID:           sess.masterID,
		HasSavedPlacements: hasSaved,
		PauseReason:        pauseReason,
		MirrorWarning:      sess.mirrorWarningText(),
		Participants: []SyncParticipantView{{
			InstanceID: sess.masterID, Name: names[sess.masterID], Role: "master", Status: label,
		}},
	}
	snapshot := sess.followersSnapshot()
	ids := make([]string, 0, len(snapshot))
	for id := range snapshot {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := SyncParticipantView{InstanceID: id, Name: names[id], Role: "follower", Status: label}
		if w := snapshot[id]; w == nil || w.isFailed() {
			p.Status = "失败"
			p.Reason = sess.failedReason(id)
		}
		view.Participants = append(view.Participants, p)
	}
	return view
}
