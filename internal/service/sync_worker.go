package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
)

// syncQueue is one follower's bounded event queue with tail coalescing for
// pointermove/wheel events; critical-event overflow fails the follower.
type syncQueue struct {
	mu     sync.Mutex
	items  []PageEvent
	head   int
	count  int
	cap    int
	notify chan struct{}
}

func newSyncQueue(capacity int) *syncQueue {
	return &syncQueue{
		items:  make([]PageEvent, capacity),
		cap:    capacity,
		notify: make(chan struct{}, 1),
	}
}

func (q *syncQueue) signal() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *syncQueue) push(ev PageEvent) (overflow bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.count > 0 {
		lastIdx := (q.head + q.count - 1) % q.cap
		last := &q.items[lastIdx]
		if ev.Kind == "pointermove" && last.Kind == "pointermove" &&
			last.Source == ev.Source && last.Modifiers() == ev.Modifiers() && last.Buttons == ev.Buttons {
			*last = ev
			return false
		}
		if ev.Kind == "wheel" && last.Kind == "wheel" &&
			last.Source == ev.Source && last.Modifiers() == ev.Modifiers() {
			last.DeltaX += ev.DeltaX
			last.DeltaY += ev.DeltaY
			last.X, last.Y = ev.X, ev.Y
			return false
		}
	}
	if q.count >= q.cap {
		return ev.IsCritical()
	}
	tail := (q.head + q.count) % q.cap
	q.items[tail] = ev
	q.count++
	q.signal()
	return false
}

func (q *syncQueue) tryPop() (PageEvent, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.count == 0 {
		return PageEvent{}, false
	}
	ev := q.items[q.head]
	q.items[q.head] = PageEvent{}
	q.head = (q.head + 1) % q.cap
	q.count--
	if q.count == 0 {
		q.head = 0
	}
	return ev, true
}

func (q *syncQueue) notifyCh() <-chan struct{} { return q.notify }

func (q *syncQueue) clear() {
	q.mu.Lock()
	for i := 0; i < q.count; i++ {
		q.items[(q.head+i)%q.cap] = PageEvent{}
	}
	q.head = 0
	q.count = 0
	q.mu.Unlock()
}

func (q *syncQueue) clearNonClose() {
	q.mu.Lock()
	kept := 0
	for i := 0; i < q.count; i++ {
		idx := (q.head + i) % q.cap
		ev := q.items[idx]
		q.items[idx] = PageEvent{}
		if ev.Kind == "targetclosed" {
			dst := (q.head + kept) % q.cap
			q.items[dst] = ev
			kept++
		}
	}
	q.count = kept
	if q.count == 0 {
		q.head = 0
	}
	hasItems := q.count > 0
	q.mu.Unlock()
	if hasItems {
		q.signal()
	}
}

func (q *syncQueue) len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.count
}

type heldKey struct {
	key  string
	code string
	vk   int
}

type targetInputs struct {
	keys    map[string]heldKey
	buttons int
	lastX   float64
	lastY   float64
}

type targetCreation struct {
	done   chan struct{}
	target string
	err    error
}

// followerWorker owns one follower's CDP connection, immutable connect-time
// identity, page tracker, master->follower target mapping, bounded queue, and
// single serial dispatcher.
type followerWorker struct {
	id       string
	identity SyncRuntimeInfo
	client   *cdp.Client
	track    *pageTracker
	log      *slog.Logger

	queue    *syncQueue
	minEpoch atomic.Uint64
	control  chan struct{}
	stopCh   chan struct{}
	loopDone chan struct{}
	started  bool
	stopOnce sync.Once

	mu            sync.Mutex
	failed        bool
	failMsg       string
	mapping       map[string]string
	pendingCloses map[string]struct{}
	creating      map[string]*targetCreation
	inputs        map[string]*targetInputs

	masterVP   [2]float64
	followerVP [2]float64
	vpKnown    bool

	onFail func(id, reason string)
}

func newFollowerWorker(id string, client *cdp.Client, onFail func(id, reason string)) *followerWorker {
	w := &followerWorker{
		id:       id,
		client:   client,
		queue:    newSyncQueue(256),
		control:  make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		loopDone: make(chan struct{}),
		mapping:  map[string]string{},
		creating: map[string]*targetCreation{},
		inputs:   map[string]*targetInputs{},
		onFail:   onFail,
	}
	w.track = newPageTracker(client, false, nil, nil)
	return w
}

func (w *followerWorker) start(ctx context.Context) {
	w.started = true
	lifecycle.SafeGo(nil, "sync.followerDispatchLoop", func() { w.dispatchLoop(ctx) })
	lifecycle.SafeGo(nil, "sync.followerDisconnectWatch", func() {
		<-w.client.Done()
		w.markFailed("跟随实例的调试连接已断开")
	})
}

func (w *followerWorker) isFailed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

func (w *followerWorker) failureReason() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failMsg
}

func (w *followerWorker) markFailed(reason string) {
	w.mu.Lock()
	if w.failed {
		w.mu.Unlock()
		return
	}
	w.failed = true
	w.failMsg = reason
	w.mu.Unlock()
	w.requestRelease()
	if w.onFail != nil {
		w.onFail(w.id, reason)
	}
}

func (w *followerWorker) requestRelease() {
	select {
	case w.control <- struct{}{}:
	default:
	}
}

func (w *followerWorker) requestPurgeAndRelease() {
	w.queue.clearNonClose()
	w.requestRelease()
}

func (w *followerWorker) clearPendingNonClose() { w.queue.clearNonClose() }

func (w *followerWorker) advanceEpochAndPurge(epoch uint64) {
	if epoch > 0 {
		for {
			cur := w.minEpoch.Load()
			if epoch <= cur || w.minEpoch.CompareAndSwap(cur, epoch) {
				break
			}
		}
	}
	w.requestPurgeAndRelease()
}

func (w *followerWorker) advanceEpochAndClear(epoch uint64) {
	if epoch > 0 {
		for {
			cur := w.minEpoch.Load()
			if epoch <= cur || w.minEpoch.CompareAndSwap(cur, epoch) {
				break
			}
		}
	}
	w.clearPendingNonClose()
}

func (w *followerWorker) isStaleEvent(ev PageEvent) bool {
	if ev.Kind == "targetclosed" || ev.Kind == "release" || ev.Epoch == 0 {
		return false
	}
	return ev.Epoch < w.minEpoch.Load()
}

func (w *followerWorker) recordPendingClose(masterTarget string) {
	if masterTarget == "" {
		return
	}
	w.mu.Lock()
	if w.pendingCloses == nil {
		w.pendingCloses = make(map[string]struct{})
	}
	w.pendingCloses[masterTarget] = struct{}{}
	w.mu.Unlock()
	w.requestRelease()
}

func (w *followerWorker) takePendingCloses() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pendingCloses) == 0 {
		return nil
	}
	out := make([]string, 0, len(w.pendingCloses))
	for mt := range w.pendingCloses {
		out = append(out, mt)
	}
	w.pendingCloses = nil
	return out
}

func (w *followerWorker) enqueue(ev PageEvent) bool {
	if w.stopCh != nil {
		select {
		case <-w.stopCh:
			return false
		default:
		}
	}
	if w.isFailed() {
		return false
	}
	if w.queue.push(ev) {
		if ev.Kind == "targetclosed" {
			w.recordPendingClose(ev.Source)
		}
		w.markFailed("同步事件队列已满，无法保证操作顺序")
		return false
	}
	return true
}

// enqueueMasterGoneTargets queues targetclosed for every currently mapped tab
// when the master browser process exits. An already-failed follower remains
// isolated; if a healthy follower's queue overflows mid-loop, remaining mapped
// tabs are still recorded in pendingCloses so teardown drains them.
func (w *followerWorker) enqueueMasterGoneTargets() {
	if w.isFailed() {
		return
	}
	for _, mt := range w.mappedMasterTargets() {
		if !w.enqueue(PageEvent{Kind: "targetclosed", Source: mt}) {
			w.recordPendingClose(mt)
		}
	}
}

func (w *followerWorker) mappedTarget(masterTarget string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.mapping[masterTarget]
	return t, ok
}

func (w *followerWorker) mappedMasterTargets() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.mapping))
	for mt := range w.mapping {
		out = append(out, mt)
	}
	return out
}

func (w *followerWorker) pairWith(masterTarget, followerTarget string) bool {
	if masterTarget == "" || followerTarget == "" {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if existing, ok := w.mapping[masterTarget]; ok && existing != "" {
		return false
	}
	for _, mapped := range w.mapping {
		if mapped == followerTarget {
			return false
		}
	}
	w.mapping[masterTarget] = followerTarget
	return true
}

func (w *followerWorker) dropMapping(masterTarget string) {
	w.mu.Lock()
	delete(w.mapping, masterTarget)
	w.mu.Unlock()
}

func (w *followerWorker) dropMappingIf(masterTarget, followerTarget string) {
	w.mu.Lock()
	if w.mapping[masterTarget] == followerTarget {
		delete(w.mapping, masterTarget)
	}
	w.mu.Unlock()
}

// forgetFollowerTarget removes any reverse mapping pointing to follower target
// ft and clears its tracked input state when ft is destroyed or closed.
func (w *followerWorker) forgetFollowerTarget(ft string) {
	w.mu.Lock()
	for mt, mapped := range w.mapping {
		if mapped == ft {
			delete(w.mapping, mt)
		}
	}
	delete(w.inputs, ft)
	w.mu.Unlock()
}

// clearFollowerInputs clears tracked held keys and buttons for ft without
// dropping the master->follower tab mapping (used on in-place navigate/reload).
func (w *followerWorker) clearFollowerInputs(ft string) {
	w.mu.Lock()
	delete(w.inputs, ft)
	w.mu.Unlock()
}

// closeTargetBestEffort uses an independent short-lived context so cleanup of
// half-created targets still completes even when the caller's ctx is canceled.
func (w *followerWorker) closeTargetBestEffort(targetID string, forget bool) {
	cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_, _ = w.client.Call(cctx, "", "Target.closeTarget", targetIDParam{TargetID: targetID})
	cancel()
	if forget {
		w.track.Forget(targetID)
	}
}

// ensureTarget returns the follower target for masterTarget, creating it at
// most once (single-flight). Writing mapping, removing creating, and closing
// c.done happen atomically under w.mu so concurrent callers never observe a gap
// and spawn a duplicate follower tab.
func (w *followerWorker) ensureTarget(ctx context.Context, masterTarget, url string) (string, error) {
	w.mu.Lock()
	if t, ok := w.mapping[masterTarget]; ok {
		w.mu.Unlock()
		return t, nil
	}
	if c, ok := w.creating[masterTarget]; ok {
		w.mu.Unlock()
		select {
		case <-c.done:
			return c.target, c.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	c := &targetCreation{done: make(chan struct{})}
	w.creating[masterTarget] = c
	w.mu.Unlock()

	target, err := w.createTarget(ctx, url)

	var duplicateToClose string
	w.mu.Lock()
	if err == nil && target != "" {
		if existing, ok := w.mapping[masterTarget]; ok && existing != "" && existing != target {
			duplicateToClose = target
			target = existing
		} else {
			w.mapping[masterTarget] = target
		}
	}
	delete(w.creating, masterTarget)
	c.target, c.err = target, err
	close(c.done)
	w.mu.Unlock()
	if duplicateToClose != "" {
		w.closeTargetBestEffort(duplicateToClose, true)
	}
	return target, err
}

func (w *followerWorker) createTarget(ctx context.Context, url string) (string, error) {
	if url == "" {
		return "", fmt.Errorf("标签页地址尚未就绪")
	}
	targetID, err := w.client.CallString(ctx, "", "Target.createTarget", map[string]any{
		"url": url, "background": true,
	}, "targetId")
	if err != nil {
		return "", err
	}
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := w.track.Attach(actx, targetID); err != nil {
		w.closeTargetBestEffort(targetID, false)
		return "", err
	}
	return targetID, nil
}

func (w *followerWorker) sessionFor(masterTarget string) (string, string, bool) {
	ft, ok := w.mappedTarget(masterTarget)
	if !ok {
		return "", "", false
	}
	sid, ok := w.track.Session(ft)
	return ft, sid, ok
}

func (w *followerWorker) setViewports(masterW, masterH, followerW, followerH float64) {
	w.mu.Lock()
	w.masterVP = [2]float64{masterW, masterH}
	w.followerVP = [2]float64{followerW, followerH}
	w.vpKnown = masterW > 0 && masterH > 0 && followerW > 0 && followerH > 0
	w.mu.Unlock()
}

func (w *followerWorker) scale(x, y float64) (float64, float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.vpKnown {
		return x, y
	}
	return x * w.followerVP[0] / w.masterVP[0], y * w.followerVP[1] / w.masterVP[1]
}

func (w *followerWorker) dispatchLoop(ctx context.Context) {
	defer close(w.loopDone)
	defer func() {
		if r := recover(); r != nil {
			w.markFailed(fmt.Sprintf("内部错误：%v", r))
		}
	}()
	for {
		select {
		case <-w.stopCh:
			w.drainPendingCloses()
			return
		case <-ctx.Done():
			w.drainPendingCloses()
			return
		case <-w.control:
			w.flushPendingCloses()
			w.releaseAllInputs(ctx)
			continue
		default:
		}
		ev, ok := w.queue.tryPop()
		if !ok {
			select {
			case <-w.stopCh:
				w.drainPendingCloses()
				return
			case <-ctx.Done():
				w.drainPendingCloses()
				return
			case <-w.control:
				w.flushPendingCloses()
				w.releaseAllInputs(ctx)
			case <-w.queue.notifyCh():
			}
			continue
		}
		select {
		case <-w.control:
			w.flushPendingCloses()
			w.releaseAllInputs(ctx)
			if w.isFailed() && ev.Kind != "targetclosed" {
				continue
			}
		default:
		}
		if w.isStaleEvent(ev) {
			continue
		}
		w.dispatch(ctx, ev)
	}
}

func (w *followerWorker) dispatch(ctx context.Context, ev PageEvent) {
	if w.isFailed() && ev.Kind != "targetclosed" {
		return
	}
	if w.isStaleEvent(ev) {
		return
	}
	// targetclosed uses an independent context so tab teardown still reaches
	// the follower even after the session ctx has been canceled.
	parentCtx := ctx
	timeout := 3 * time.Second
	if ev.Kind == "targetclosed" {
		parentCtx = context.Background()
	} else if ev.Kind == "targetcreated" {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()
	switch ev.Kind {
	case "targetcreated":
		if _, err := w.ensureTarget(cctx, ev.Source, ev.Text); err != nil && ctx.Err() == nil {
			logger := w.log
			if logger == nil {
				logger = slog.Default()
			}
			logger.Warn("创建跟随实例标签页失败",
				"follower", w.id,
				"error", logging.ScrubErrorText(err.Error()),
			)
			w.markFailed("创建跟随实例标签页失败")
		}
	case "targetclosed":
		w.closeMappedTarget(cctx, ev.Source)
	case "targetactivated":
		if ft, ok := w.mappedTarget(ev.Source); ok {
			_, _ = w.client.Call(cctx, "", "Target.activateTarget", targetIDParam{TargetID: ft})
		}
	case "navigate":
		if ft, sid, ok := w.sessionFor(ev.Source); ok {
			w.clearFollowerInputs(ft)
			_, _ = w.client.Call(cctx, sid, "Page.navigate", urlParam{URL: ev.Text})
		}
	case "reload":
		if ft, sid, ok := w.sessionFor(ev.Source); ok {
			w.clearFollowerInputs(ft)
			_, _ = w.client.Call(cctx, sid, "Page.reload", nil)
		}
	case "historydelta":
		w.dispatchHistoryDelta(cctx, ev.Source, ev.Delta)
	case "release":
		w.releaseAllInputs(cctx)
	default:
		w.dispatchInput(cctx, ev)
	}
}

func (w *followerWorker) closeMappedTarget(ctx context.Context, masterTarget string) {
	ft, ok := w.mappedTarget(masterTarget)
	if !ok {
		return
	}
	w.releaseTargetInputs(ctx, ft)
	raw, err := w.client.Call(ctx, "", "Target.closeTarget", targetIDParam{TargetID: ft})
	if err != nil {
		return
	}
	var res struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || !res.Success {
		return
	}
	w.forgetFollowerTarget(ft)
	w.track.Forget(ft)
}

func (w *followerWorker) flushPendingCloses() {
	targets := w.takePendingCloses()
	if len(targets) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	for _, mt := range targets {
		tctx, tcancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		w.closeMappedTarget(tctx, mt)
		tcancel()
	}
}

// drainPendingCloses runs as the dispatch loop exits, using an independent
// context to execute queued targetclosed events and release held inputs before
// w.client.Close() without replaying other queued events.
func (w *followerWorker) drainPendingCloses() {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	closed := make(map[string]struct{})
	closeOne := func(masterTarget string) {
		if masterTarget == "" {
			return
		}
		if _, dup := closed[masterTarget]; dup {
			return
		}
		closed[masterTarget] = struct{}{}
		tctx, tcancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		w.closeMappedTarget(tctx, masterTarget)
		tcancel()
	}
	for {
		ev, ok := w.queue.tryPop()
		if !ok {
			break
		}
		if ev.Kind == "targetclosed" {
			closeOne(ev.Source)
		}
	}
	for _, mt := range w.takePendingCloses() {
		closeOne(mt)
	}
	w.releaseAllInputs(ctx)
}

// initTargets establishes the initial 1-to-1 mapping for all master tabs.
// On failure, newly created follower tabs are closed; reused tabs stay untouched.
func (w *followerWorker) initTargets(ctx context.Context, master []pageTargetInfo, activeMaster string) error {
	follower, err := listPageTargets(ctx, w.client)
	if err != nil {
		return fmt.Errorf("读取跟随实例已有标签失败：%w", err)
	}
	pairs, toCreate, err := planInitialMapping(master, follower)
	if err != nil {
		return err
	}
	var created []string
	cleanup := func(err error) error {
		for _, ft := range created {
			w.closeTargetBestEffort(ft, true)
		}
		w.mu.Lock()
		w.mapping = map[string]string{}
		w.mu.Unlock()
		return err
	}
	for _, mt := range master {
		ft, ok := pairs[mt.ID]
		if !ok {
			continue
		}
		actx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := w.track.Attach(actx, ft)
		cancel()
		if err != nil {
			return cleanup(fmt.Errorf("接入跟随实例已有标签失败：%w", err))
		}
		w.pairWith(mt.ID, ft)
	}
	for _, mt := range toCreate {
		ft, err := w.ensureTarget(ctx, mt.ID, mt.URL)
		if err != nil {
			return cleanup(fmt.Errorf("创建对应标签失败：%w", err))
		}
		created = append(created, ft)
	}
	if activeMaster != "" {
		if ft, ok := w.mappedTarget(activeMaster); ok {
			_, _ = w.client.Call(ctx, "", "Target.activateTarget", targetIDParam{TargetID: ft})
		}
	}
	return nil
}

func (w *followerWorker) inputsLocked(ft string) *targetInputs {
	st, ok := w.inputs[ft]
	if !ok {
		st = &targetInputs{keys: map[string]heldKey{}}
		w.inputs[ft] = st
	}
	return st
}

func (w *followerWorker) pruneEmptyInputsLocked(ft string) {
	if st := w.inputs[ft]; st != nil && len(st.keys) == 0 && st.buttons == 0 {
		delete(w.inputs, ft)
	}
}

func (w *followerWorker) notePointerPos(ft string, x, y float64) {
	w.mu.Lock()
	if st := w.inputs[ft]; st != nil {
		st.lastX, st.lastY = x, y
	}
	w.mu.Unlock()
}

// recordButton tracks pressed mouse buttons in a 5-bit mask; indices outside
// [0, 5) are ignored to match cdpMouseButtons and prevent out-of-range shifts.
func (w *followerWorker) recordButton(ft string, button int, down bool, x, y float64) {
	if button < 0 || button >= 5 {
		return
	}
	w.mu.Lock()
	if down {
		st := w.inputsLocked(ft)
		st.buttons |= 1 << uint(button)
		st.lastX, st.lastY = x, y
	} else if st := w.inputs[ft]; st != nil {
		st.buttons &^= 1 << uint(button)
		st.lastX, st.lastY = x, y
		w.pruneEmptyInputsLocked(ft)
	}
	w.mu.Unlock()
}

func keyLedgerID(key, code string) string {
	if code != "" {
		return code
	}
	return "key:" + key
}

func (w *followerWorker) recordKey(ft, key, code string, vk int, down bool) {
	id := keyLedgerID(key, code)
	w.mu.Lock()
	if down {
		w.inputsLocked(ft).keys[id] = heldKey{key: key, code: code, vk: vk}
	} else if st := w.inputs[ft]; st != nil {
		delete(st.keys, id)
		w.pruneEmptyInputsLocked(ft)
	}
	w.mu.Unlock()
}

func (w *followerWorker) heldKeyOf(ft, key, code string) (heldKey, bool) {
	id := keyLedgerID(key, code)
	w.mu.Lock()
	defer w.mu.Unlock()
	if st := w.inputs[ft]; st != nil {
		hk, ok := st.keys[id]
		return hk, ok
	}
	return heldKey{}, false
}

func (w *followerWorker) isTargetDead(ft string) bool {
	if _, ok := w.track.Session(ft); !ok {
		return true
	}
	if w.client != nil {
		select {
		case <-w.client.Done():
			return true
		default:
		}
	}
	return false
}

// Typed CDP parameter payloads avoid per-event map[string]any allocations.
type (
	targetIDParam struct {
		TargetID string `json:"targetId"`
	}
	urlParam struct {
		URL string `json:"url"`
	}
	mouseEventParam struct {
		Type       string  `json:"type"`
		X          float64 `json:"x"`
		Y          float64 `json:"y"`
		Button     string  `json:"button,omitempty"`
		Buttons    int     `json:"buttons"`
		Modifiers  int     `json:"modifiers,omitempty"`
		ClickCount int     `json:"clickCount,omitempty"`
	}
	wheelEventParam struct {
		Type      string  `json:"type"`
		X         float64 `json:"x"`
		Y         float64 `json:"y"`
		DeltaX    float64 `json:"deltaX"`
		DeltaY    float64 `json:"deltaY"`
		Modifiers int     `json:"modifiers,omitempty"`
	}
	keyEventParam struct {
		Type                  string `json:"type"`
		Key                   string `json:"key,omitempty"`
		Code                  string `json:"code"`
		Text                  string `json:"text,omitempty"`
		UnmodifiedText        string `json:"unmodifiedText,omitempty"`
		WindowsVirtualKeyCode int    `json:"windowsVirtualKeyCode"`
		Modifiers             int    `json:"modifiers,omitempty"`
		IsKeypad              bool   `json:"isKeypad,omitempty"`
		AutoRepeat            bool   `json:"autoRepeat,omitempty"`
	}
	insertTextParam struct {
		Text string `json:"text"`
	}
)

func (w *followerWorker) dispatchInput(ctx context.Context, ev PageEvent) {
	ft, sid, ok := w.sessionFor(ev.Source)
	if !ok {
		return
	}
	switch ev.Kind {
	case "pointermove", "pointerdown", "pointerup":
		if ev.Kind != "pointermove" && ev.Button == 2 {
			return // right-click opens native context menu
		}
		x, y := w.scale(ev.X, ev.Y)
		btn := cdpMouseButton(ev.Button)
		if ev.Kind == "pointermove" && ev.Button < 0 {
			btn = cdpMouseButtonFromMask(ev.Buttons)
		}
		cc := ev.ClickCount
		if cc < 1 {
			cc = 1
		}
		p := mouseEventParam{
			Type:      "mouseMoved",
			X:         x,
			Y:         y,
			Button:    btn,
			Buttons:   ev.Buttons,
			Modifiers: ev.Modifiers(),
		}
		if ev.Kind == "pointerdown" {
			p.Type, p.ClickCount = "mousePressed", cc
		} else if ev.Kind == "pointerup" {
			p.Type, p.ClickCount = "mouseReleased", cc
		}
		_, err := w.client.Call(ctx, sid, "Input.dispatchMouseEvent", p)
		switch ev.Kind {
		case "pointermove":
			w.notePointerPos(ft, x, y)
		case "pointerdown":
			if err == nil {
				w.recordButton(ft, ev.Button, true, x, y)
			}
		case "pointerup":
			if err == nil || w.isTargetDead(ft) {
				w.recordButton(ft, ev.Button, false, x, y)
			}
		}
	case "pointercancel":
		x, y := w.scale(ev.X, ev.Y)
		w.notePointerPos(ft, x, y)
		w.mu.Lock()
		buttons := 0
		if st := w.inputs[ft]; st != nil {
			buttons = st.buttons
		}
		w.mu.Unlock()
		if ev.Button >= 0 && ev.Button < 5 && ev.Button != 2 {
			buttons |= 1 << uint(ev.Button)
		}
		for b := 0; b < 5; b++ {
			if buttons&(1<<uint(b)) == 0 || b == 2 {
				continue
			}
			_, err := w.client.Call(ctx, sid, "Input.dispatchMouseEvent", mouseEventParam{
				Type:       "mouseReleased",
				X:          x,
				Y:          y,
				Button:     cdpMouseButton(b),
				Buttons:    0,
				Modifiers:  ev.Modifiers(),
				ClickCount: 1,
			})
			if err == nil || w.isTargetDead(ft) {
				w.recordButton(ft, b, false, x, y)
			}
		}
	case "wheel":
		x, y := w.scale(ev.X, ev.Y)
		_, _ = w.client.Call(ctx, sid, "Input.dispatchMouseEvent", wheelEventParam{
			Type: "mouseWheel", X: x, Y: y, DeltaX: ev.DeltaX, DeltaY: ev.DeltaY, Modifiers: ev.Modifiers(),
		})
	case "keydown", "keyup":
		if ev.Code == "ContextMenu" {
			return // menu key opens native context menu on follower
		}
		key := ev.Key
		vk := vkForKey(ev)
		if ev.Composing {
			if ev.Kind == "keydown" {
				return // IME composition keydown is not forwarded
			}
			// A key pressed before IME composition started (isComposing=false)
			// may receive its keyup with isComposing=true (Windows TSF). Still
			// dispatch keyUp and clear the ledger if the key is currently held.
			held, ok := w.heldKeyOf(ft, ev.Key, ev.Code)
			if !ok {
				return
			}
			if key == "" || key == "Process" {
				key = held.key
			}
			if vk == 0 {
				vk = held.vk
			}
		}
		// Printable characters are inserted via Input.insertText, but Enter
		// requires Text:"\r" on keyDown for Chromium form submit and newlines.
		typ := "keyDown"
		if ev.Kind == "keyup" {
			typ = "keyUp"
		}
		keyParam := keyEventParam{
			Type:                  typ,
			Key:                   key,
			Code:                  ev.Code,
			WindowsVirtualKeyCode: vk,
			Modifiers:             ev.Modifiers(),
			IsKeypad:              ev.Location == 3,
			AutoRepeat:            ev.Repeat,
		}
		if typ == "keyDown" && (key == "Enter" || ev.Code == "NumpadEnter") && !ev.Ctrl && !ev.Alt && !ev.Meta {
			keyParam.Text = "\r"
			keyParam.UnmodifiedText = "\r"
		}
		_, err := w.client.Call(ctx, sid, "Input.dispatchKeyEvent", keyParam)
		if ev.Kind == "keydown" {
			if err == nil {
				w.recordKey(ft, key, ev.Code, vk, true)
			}
		} else if err == nil || w.isTargetDead(ft) {
			w.recordKey(ft, key, ev.Code, vk, false)
		}
	case "input", "compositionend":
		if ev.Text != "" {
			_, _ = w.client.Call(ctx, sid, "Input.insertText", insertTextParam{Text: ev.Text})
		}
	case "selectchange":
		x, y := w.scale(ev.X, ev.Y)
		idx := -1
		if ev.SelectedIndex != nil {
			idx = *ev.SelectedIndex
		}
		w.dispatchSelectChange(ctx, sid, x, y, ev.Text, idx, ev.SelectedIndices)
	}
}

func (w *followerWorker) dispatchSelectChange(ctx context.Context, sid string, x, y float64, value string, selectedIndex int, selectedIndices *[]int) {
	valJSON, err := json.Marshal(value)
	if err != nil {
		return
	}
	indicesJSON := "null"
	if selectedIndices != nil {
		slice := *selectedIndices
		if slice == nil {
			slice = []int{}
		}
		b, merr := json.Marshal(slice)
		if merr != nil {
			return
		}
		indicesJSON = string(b)
	}
	expr := fmt.Sprintf(`(function(x,y,val,idx,indices){var el=document.elementFromPoint(x,y);if(el&&el.tagName!=="SELECT"&&el.closest)el=el.closest("select");if(!el||el.tagName!=="SELECT")return;if(el.multiple&&Array.isArray(indices)){var set=new Set(indices);for(var i=0;i<el.options.length;i++){el.options[i].selected=set.has(i);}}else if(idx>=0&&idx<el.options.length){var sd=Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"selectedIndex");if(sd&&sd.set){sd.set.call(el,idx);}else{el.selectedIndex=idx;}}else{var d=Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value");if(d&&d.set){d.set.call(el,val);}else{el.value=val;}}el.dispatchEvent(new Event("input",{bubbles:true}));el.dispatchEvent(new Event("change",{bubbles:true}));})(%v,%v,%s,%d,%s)`, x, y, string(valJSON), selectedIndex, indicesJSON)
	_, _ = w.client.Call(ctx, sid, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	})
}

func (w *followerWorker) dispatchHistoryDelta(ctx context.Context, masterTarget string, delta int) {
	if delta == 0 {
		return
	}
	ft, sid, ok := w.sessionFor(masterTarget)
	if !ok {
		return
	}
	raw, err := w.client.Call(ctx, sid, "Page.getNavigationHistory", nil)
	if err != nil {
		return
	}
	var hist struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int `json:"id"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &hist); err != nil {
		return
	}
	idx := hist.CurrentIndex + delta
	if idx < 0 || idx >= len(hist.Entries) {
		return
	}
	w.clearFollowerInputs(ft)
	_, _ = w.client.Call(ctx, sid, "Page.navigateToHistoryEntry", map[string]any{
		"entryId": hist.Entries[idx].ID,
	})
}

func (w *followerWorker) releaseTargetInputs(ctx context.Context, ft string) {
	// Check an already-expired deadline-bearing context BEFORE dispatching so a
	// subsequent drainPendingCloses releaseAllInputs call with a fresh teardown
	// budget still finds and releases held keys/buttons.
	var (
		cctx   context.Context
		cancel context.CancelFunc
	)
	if ctx != nil {
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			if ctx.Err() != nil {
				return
			}
			cctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		} else {
			cctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		}
	} else {
		cctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	}
	defer cancel()

	w.mu.Lock()
	st := w.inputs[ft]
	if st == nil || (len(st.keys) == 0 && st.buttons == 0) {
		delete(w.inputs, ft)
		w.mu.Unlock()
		return
	}
	keys := make(map[string]heldKey, len(st.keys))
	for code, hk := range st.keys {
		keys[code] = hk
	}
	buttons := st.buttons
	lastX, lastY := st.lastX, st.lastY
	w.mu.Unlock()

	sid, ok := w.track.Session(ft)
	if !ok {
		w.mu.Lock()
		delete(w.inputs, ft)
		w.mu.Unlock()
		return
	}
	for ledgerKey, hk := range keys {
		if cctx.Err() != nil {
			break
		}
		vk := hk.vk
		if vk == 0 {
			vk = vkForCode(hk.code)
		}
		_, err := w.client.Call(cctx, sid, "Input.dispatchKeyEvent", keyEventParam{
			Type:                  "keyUp",
			Key:                   hk.key,
			Code:                  hk.code,
			WindowsVirtualKeyCode: vk,
		})
		if err == nil {
			w.mu.Lock()
			if cur := w.inputs[ft]; cur != nil {
				delete(cur.keys, ledgerKey)
				w.pruneEmptyInputsLocked(ft)
			}
			w.mu.Unlock()
		}
	}
	for b := 0; b < 5; b++ {
		if buttons&(1<<uint(b)) == 0 {
			continue
		}
		if cctx.Err() != nil {
			break
		}
		_, err := w.client.Call(cctx, sid, "Input.dispatchMouseEvent", mouseEventParam{
			Type:       "mouseReleased",
			X:          lastX,
			Y:          lastY,
			Button:     cdpMouseButton(b),
			Buttons:    0,
			ClickCount: 1,
		})
		if err == nil {
			w.mu.Lock()
			if cur := w.inputs[ft]; cur != nil {
				cur.buttons &^= 1 << uint(b)
				w.pruneEmptyInputsLocked(ft)
			}
			w.mu.Unlock()
		}
	}
}

func (w *followerWorker) releaseAllInputs(ctx context.Context) {
	w.mu.Lock()
	targets := make([]string, 0, len(w.inputs))
	for ft := range w.inputs {
		targets = append(targets, ft)
	}
	w.mu.Unlock()
	for _, ft := range targets {
		w.releaseTargetInputs(ctx, ft)
	}
}

func (w *followerWorker) close() {
	w.mu.Lock()
	if !w.failed {
		w.failed = true
		w.failMsg = "同步已停止"
	}
	w.mu.Unlock()
	w.requestRelease()
	if w.started {
		w.stopOnce.Do(func() { close(w.stopCh) })
		timer := time.NewTimer(7 * time.Second)
		select {
		case <-w.loopDone:
		case <-timer.C:
		}
		timer.Stop()
	}
	w.client.Close()
}

var cdpMouseButtons = [...]string{"left", "middle", "right", "back", "forward"}

func cdpMouseButton(b int) string {
	if b >= 0 && b < len(cdpMouseButtons) {
		return cdpMouseButtons[b]
	}
	return "none"
}

func cdpMouseButtonFromMask(mask int) string {
	switch {
	case mask&1 != 0:
		return "left"
	case mask&2 != 0:
		return "right"
	case mask&4 != 0:
		return "middle"
	case mask&8 != 0:
		return "back"
	case mask&16 != 0:
		return "forward"
	default:
		return "none"
	}
}
