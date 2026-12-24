package service

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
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
		if ev.Kind == "pointermove" && last.Kind == "pointermove" && last.Source == ev.Source {
			*last = ev
			return false
		}
		if ev.Kind == "wheel" && last.Kind == "wheel" && last.Source == ev.Source {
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

type targetInputs struct {
	keys    map[string]bool
	buttons int
}

type targetCreation struct {
	done   chan struct{}
	target string
	err    error
}

// followerWorker owns one follower's CDP connection, page tracker,
// master->follower target mapping, bounded queue, and single serial dispatcher.
type followerWorker struct {
	id     string
	client *cdp.Client
	track  *pageTracker

	queue    *syncQueue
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

func (w *followerWorker) clearPending() { w.queue.clear() }

func (w *followerWorker) clearPendingNonClose() { w.queue.clearNonClose() }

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

func (w *followerWorker) pairWith(masterTarget, followerTarget string) {
	w.mu.Lock()
	w.mapping[masterTarget] = followerTarget
	w.mu.Unlock()
}

func (w *followerWorker) dropMapping(masterTarget string) {
	w.mu.Lock()
	delete(w.mapping, masterTarget)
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

	w.mu.Lock()
	if err == nil && target != "" {
		w.mapping[masterTarget] = target
	}
	delete(w.creating, masterTarget)
	c.target, c.err = target, err
	close(c.done)
	w.mu.Unlock()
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
	if err := w.track.WaitReady(actx, targetID); err != nil {
		w.closeTargetBestEffort(targetID, true)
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
		w.dispatch(ctx, ev)
	}
}

func (w *followerWorker) dispatch(ctx context.Context, ev PageEvent) {
	if w.isFailed() && ev.Kind != "targetclosed" {
		return
	}
	// targetclosed uses an independent context so tab teardown still reaches
	// the follower even after the session ctx has been canceled.
	parentCtx := ctx
	if ev.Kind == "targetclosed" {
		parentCtx = context.Background()
	}
	cctx, cancel := context.WithTimeout(parentCtx, 3*time.Second)
	defer cancel()
	switch ev.Kind {
	case "targetcreated":
		_, _ = w.ensureTarget(cctx, ev.Source, ev.Text)
	case "targetclosed":
		w.closeMappedTarget(cctx, ev.Source)
	case "targetactivated":
		if ft, ok := w.mappedTarget(ev.Source); ok {
			_, _ = w.client.Call(cctx, "", "Target.activateTarget", targetIDParam{TargetID: ft})
		}
	case "navigate":
		if _, sid, ok := w.sessionFor(ev.Source); ok {
			_, _ = w.client.Call(cctx, sid, "Page.navigate", urlParam{URL: ev.Text})
		}
	case "reload":
		if _, sid, ok := w.sessionFor(ev.Source); ok {
			_, _ = w.client.Call(cctx, sid, "Page.reload", nil)
		}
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
	_, _ = w.client.Call(ctx, "", "Target.closeTarget", targetIDParam{TargetID: ft})
	w.dropMapping(masterTarget)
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
		if err == nil {
			err = w.track.WaitReady(actx, ft)
		}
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
		st = &targetInputs{keys: map[string]bool{}}
		w.inputs[ft] = st
	}
	return st
}

// recordButton tracks pressed mouse buttons in a 5-bit mask; indices outside
// [0, 5) are ignored to match cdpMouseButtons and prevent out-of-range shifts.
func (w *followerWorker) recordButton(ft string, button int, down bool) {
	if button < 0 || button >= 5 {
		return
	}
	w.mu.Lock()
	if down {
		w.inputsLocked(ft).buttons |= 1 << uint(button)
	} else if st := w.inputs[ft]; st != nil {
		st.buttons &^= 1 << uint(button)
	}
	w.mu.Unlock()
}

func (w *followerWorker) recordKey(ft, code string, down bool) {
	w.mu.Lock()
	if down {
		w.inputsLocked(ft).keys[code] = true
	} else if st := w.inputs[ft]; st != nil {
		delete(st.keys, code)
	}
	w.mu.Unlock()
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
		p := mouseEventParam{
			Type:      "mouseMoved",
			X:         x,
			Y:         y,
			Button:    cdpMouseButton(ev.Button),
			Buttons:   ev.Buttons,
			Modifiers: ev.Modifiers(),
		}
		if ev.Kind == "pointerdown" {
			p.Type, p.ClickCount = "mousePressed", 1
		} else if ev.Kind == "pointerup" {
			p.Type, p.ClickCount = "mouseReleased", 1
		}
		_, _ = w.client.Call(ctx, sid, "Input.dispatchMouseEvent", p)
		if ev.Kind != "pointermove" {
			w.recordButton(ft, ev.Button, ev.Kind == "pointerdown")
		}
	case "wheel":
		x, y := w.scale(ev.X, ev.Y)
		_, _ = w.client.Call(ctx, sid, "Input.dispatchMouseEvent", wheelEventParam{
			Type: "mouseWheel", X: x, Y: y, DeltaX: ev.DeltaX, DeltaY: ev.DeltaY, Modifiers: ev.Modifiers(),
		})
	case "keydown", "keyup":
		if ev.Composing {
			return // IME composition text is committed via compositionend/input
		}
		if ev.Code == "ContextMenu" {
			return // menu key opens native context menu on follower
		}
		// Key events omit text intentionally: characters are inserted once via
		// Input.insertText on input/compositionend events.
		typ := "keyDown"
		if ev.Kind == "keyup" {
			typ = "keyUp"
		}
		_, _ = w.client.Call(ctx, sid, "Input.dispatchKeyEvent", keyEventParam{
			Type:                  typ,
			Key:                   ev.Key,
			Code:                  ev.Code,
			WindowsVirtualKeyCode: vkForKey(ev),
			Modifiers:             ev.Modifiers(),
			IsKeypad:              ev.Location == 3,
			AutoRepeat:            ev.Repeat,
		})
		w.recordKey(ft, ev.Code, ev.Kind == "keydown")
	case "input", "compositionend":
		if ev.Text != "" {
			_, _ = w.client.Call(ctx, sid, "Input.insertText", insertTextParam{Text: ev.Text})
		}
	}
}

func (w *followerWorker) releaseTargetInputs(ctx context.Context, ft string) {
	// Check an already-expired deadline-bearing context BEFORE consuming
	// w.inputs[ft], so a subsequent drainPendingCloses releaseAllInputs call
	// with a fresh teardown budget still finds and releases held keys/buttons.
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
	delete(w.inputs, ft)
	w.mu.Unlock()
	if st == nil || (len(st.keys) == 0 && st.buttons == 0) {
		return
	}
	sid, ok := w.track.Session(ft)
	if !ok {
		return
	}
	for code := range st.keys {
		_, _ = w.client.Call(cctx, sid, "Input.dispatchKeyEvent", keyEventParam{
			Type: "keyUp", Code: code, WindowsVirtualKeyCode: vkForCode(code),
		})
	}
	for b := 0; b < 5; b++ {
		if st.buttons&(1<<uint(b)) != 0 {
			_, _ = w.client.Call(cctx, sid, "Input.dispatchMouseEvent", mouseEventParam{
				Type: "mouseReleased", Button: cdpMouseButton(b), Buttons: 0,
			})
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
