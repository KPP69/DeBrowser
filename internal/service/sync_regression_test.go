package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/winmgr"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// TestSyncSession_TeardownCancelsStartingContext verifies that sess.ctx is
// created before session publication so teardown during syncStarting cancels
// in-flight dials immediately and marks the session torn down.
func TestSyncSession_TeardownCancelsStartingContext(t *testing.T) {
	svc := &SyncService{}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	sess := &syncSession{
		id:           "sync-start-cancel",
		ctx:          sessCtx,
		cancel:       sessCancel,
		phase:        syncStarting,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{},
	}
	svc.mu.Lock()
	svc.sess = sess
	svc.mu.Unlock()

	svc.teardown(sess, "stopped")

	if svc.current() != nil {
		t.Fatalf("expected current session cleared after teardown")
	}
	if !sess.isTornDown() {
		t.Fatalf("expected session marked tornDown")
	}
	select {
	case <-sess.ctx.Done():
	default:
		t.Fatalf("expected sess.ctx cancelled immediately on teardown")
	}
}

// TestSyncAddFollowerIfLive_RejectsAfterTeardown verifies that registering a
// newly dialed follower fails atomically once teardown has marked the session
// tornDown, preventing leaked workers/WebSockets.
func TestSyncAddFollowerIfLive_RejectsAfterTeardown(t *testing.T) {
	sess := &syncSession{
		followers: map[string]*followerWorker{},
		dialogs:   map[string]struct{}{},
	}
	w1 := &followerWorker{}
	if !sess.addFollowerIfLive("f1", w1) {
		t.Fatalf("expected addFollowerIfLive to succeed on live session")
	}
	sess.mu.Lock()
	sess.tornDown = true
	sess.mu.Unlock()

	w2 := &followerWorker{}
	if sess.addFollowerIfLive("f2", w2) {
		t.Fatalf("expected addFollowerIfLive to fail after tornDown")
	}
	if sess.followerByID("f2") != nil {
		t.Fatalf("torn-down session must not retain rejected follower f2")
	}
}

// TestSyncDialogForgetCleansSessionAndTarget verifies that pageTracker.Forget
// returns the forgotten sessionID so targetDestroyed drops both targetID and
// sessionID dialog keys cleanly.
func TestSyncDialogForgetCleansSessionAndTarget(t *testing.T) {
	tr := newPageTracker(nil, true, nil, nil)
	tr.mu.Lock()
	tr.sessions["t-1"] = "s-1"
	tr.bySession["s-1"] = "t-1"
	tr.mu.Unlock()

	sess := &syncSession{dialogs: map[string]struct{}{}}
	sess.openDialog("master", "t-1")
	sess.openDialog("master", "s-1")
	if !sess.pausedLocked() {
		t.Fatalf("expected session paused with open dialogs")
	}

	sid := tr.Forget("t-1")
	if sid != "s-1" {
		t.Fatalf("Forget returned session %q, want %q", sid, "s-1")
	}
	sess.dropDialogTarget("master", "t-1")
	if sid != "" {
		sess.dropDialogTarget("master", sid)
	}
	if sess.pausedLocked() {
		t.Fatalf("expected session unpaused after dropping both targetID and forgotten sessionID")
	}
}

// Covers BUG-SYNC-1 (concurrent ensureTarget creates at most 1 follower tab per masterTarget).
func TestSync_EnsureTarget_SingleFlightAndAtomicMapping(t *testing.T) {
	fb := newFakeBrowserCDP(t)
	fb.delay = 15 * time.Millisecond
	client, err := dialInstance(context.Background(), SyncRuntimeInfo{CDPPort: fb.port})
	if err != nil {
		t.Fatalf("dialInstance: %v", err)
	}
	defer client.Close()
	w := newFollowerWorker("f1", client, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const workers = 8
	start := make(chan struct{})
	results := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = w.ensureTarget(ctx, "M1", "https://example.com")
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d err: %v", i, errs[i])
		}
		if results[i] != results[0] {
			t.Fatalf("worker %d got %q, want %q", i, results[i], results[0])
		}
	}
	ft2, err := w.ensureTarget(ctx, "M1", "https://example.com")
	if err != nil || ft2 != results[0] || fb.creates.Load() != 1 {
		t.Fatalf("follow-up ensureTarget = (%q, %v), creates=%d, want (%q, 1)", ft2, err, fb.creates.Load(), results[0])
	}
}

// Covers BUG-SYNC-2 (targetInfoChanged respects sess.live() and never resurrects destroyed targets).
func TestSync_TargetInfoChanged_RespectsPauseAndDestroy(t *testing.T) {
	evCh := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			select {
			case <-r.Context().Done():
				return
			case ev := <-evCh:
				_ = wsjson.Write(r.Context(), conn, ev)
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	masterClient, err := cdp.Dial(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("Dial master: %v", err)
	}
	defer masterClient.Close()

	fb := newFakeBrowserCDP(t)
	followerClient, err := dialInstance(context.Background(), SyncRuntimeInfo{CDPPort: fb.port})
	if err != nil {
		t.Fatalf("dial follower: %v", err)
	}
	defer followerClient.Close()

	svc := NewSyncService(nil)
	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	w := newFollowerWorker("f1", followerClient, nil)
	sess := &syncSession{
		id:           "s1",
		masterID:     "m1",
		ctx:          sessCtx,
		cancel:       sessCancel,
		phase:        syncRunning,
		manualPaused: true,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{"f1": w},
		navSeen:      map[string]time.Time{},
		targetURLs:   map[string]string{"M_TRACKED": ""},
		masterClient: masterClient,
	}
	sess.masterTrack = newPageTracker(masterClient, true, nil, nil)
	svc.wireMaster(sess)

	evCh <- map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{"targetId": "M_TRACKED", "type": "page", "url": "https://paused.example"},
		},
	}
	deadline := time.Now().Add(2 * time.Second)
	for sess.targetURL("M_TRACKED") == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ev, ok := popQueueForTest(w.queue, 50*time.Millisecond); ok {
		t.Fatalf("unexpected enqueued event while paused: %+v", ev)
	}

	sess.mu.Lock()
	sess.manualPaused = false
	sess.mu.Unlock()
	evCh <- map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{"targetId": "M_DESTROYED", "type": "page", "url": "https://zombie.example"},
		},
	}
	if ev, ok := popQueueForTest(w.queue, 150*time.Millisecond); ok {
		t.Fatalf("unexpected enqueued event for destroyed target: %+v", ev)
	}
	if sess.hasTargetURL("M_DESTROYED") {
		t.Fatal("Target.targetInfoChanged resurrected destroyed target in sess.targetURLs")
	}
}

func TestSyncStart_BlockedDuringTeardown(t *testing.T) {
	svc := NewSyncService(nil)
	sessCtx, sessCancel := context.WithCancel(context.Background())
	sess := &syncSession{
		id:           "sync-teardown-gate",
		ctx:          sessCtx,
		cancel:       sessCancel,
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{},
	}
	svc.mu.Lock()
	svc.sess = sess
	svc.mu.Unlock()

	// Hold winMu so teardown stays in-flight (between marking tornDown and clearing s.sess).
	svc.winMu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.teardown(sess, "stopping")
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !sess.isTornDown() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !sess.isTornDown() {
		svc.winMu.Unlock()
		<-done
		t.Fatal("teardown did not enter tornDown state")
	}

	if _, err := svc.StartSync("op-restart", "m1", []string{"f1"}); err == nil {
		svc.winMu.Unlock()
		<-done
		t.Fatal("expected StartSync to be rejected while prior teardown is still in flight")
	}
	if svc.current() != sess {
		svc.winMu.Unlock()
		<-done
		t.Fatal("expected s.sess to stay occupied until teardown completes")
	}

	svc.winMu.Unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("teardown did not complete after winMu released")
	}
	if svc.current() != nil {
		t.Fatal("expected s.sess cleared after teardown completed")
	}
}

func TestSyncOnMasterEvent_BlurReleasesFollowers(t *testing.T) {
	svc := NewSyncService(nil)
	w := newFollowerWorker("f1", nil, nil)
	sess := &syncSession{
		phase:        syncRunning,
		activeTarget: "M1",
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{"f1": w},
	}

	// Blur from an inactive target must not enqueue a release event or signal control.
	svc.onMasterEvent(sess, "M2", PageEvent{Kind: "blur"})
	select {
	case <-w.control:
		t.Fatal("blur on inactive target unexpectedly signaled follower control channel")
	default:
	}
	if ev, ok := popQueueForTest(w.queue, 20*time.Millisecond); ok {
		t.Fatalf("unexpected enqueued event for inactive blur: %+v", ev)
	}

	// Blur from the active target must enqueue a FIFO release event without signaling control.
	svc.onMasterEvent(sess, "M1", PageEvent{Kind: "blur"})
	select {
	case <-w.control:
		t.Fatal("blur on active target unexpectedly signaled out-of-band control channel")
	default:
	}
	ev, ok := popQueueForTest(w.queue, 20*time.Millisecond)
	if !ok {
		t.Fatal("blur on active target did not enqueue release event")
	}
	if ev.Kind != "release" || ev.Source != "M1" {
		t.Fatalf("unexpected enqueued event for blur: %+v, want Kind=release Source=M1", ev)
	}
}

// Covers P2-1: back-to-back pointerdown/keydown followed by blur execute in FIFO
// order so the follower releases all inputs after processing the down events.
func TestSyncOnMasterEvent_BlurFIFOAfterDownEvents(t *testing.T) {
	type recordedCall struct {
		method string
		typ    string
		code   string
	}
	var mu sync.Mutex
	var calls []recordedCall
	doneCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
				Params struct {
					Type string `json:"type"`
					Code string `json:"code"`
				} `json:"params"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			if strings.HasPrefix(req.Method, "Input.") {
				mu.Lock()
				calls = append(calls, recordedCall{
					method: req.Method,
					typ:    req.Params.Type,
					code:   req.Params.Code,
				})
				n := len(calls)
				mu.Unlock()
				if n == 4 {
					select {
					case doneCh <- struct{}{}:
					default:
					}
				}
			}
			_ = wsjson.Write(r.Context(), conn, map[string]any{
				"id":     req.ID,
				"result": map[string]any{},
			})
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, err := cdp.Dial(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("cdp.Dial: %v", err)
	}
	defer client.Close()

	w := newFollowerWorker("f1", client, nil)
	w.pairWith("M1", "F1")
	w.track.mu.Lock()
	w.track.sessions["F1"] = "S1"
	w.track.bySession["S1"] = "F1"
	w.track.mu.Unlock()

	svc := NewSyncService(nil)
	sess := &syncSession{
		phase:        syncRunning,
		activeTarget: "M1",
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{"f1": w},
	}

	// Enqueue pointerdown, keydown, and blur back-to-back BEFORE starting dispatchLoop
	// so all three events sit in w.queue simultaneously.
	svc.onMasterEvent(sess, "M1", PageEvent{Kind: "pointerdown", Source: "M1", Button: 0, Buttons: 1})
	svc.onMasterEvent(sess, "M1", PageEvent{Kind: "keydown", Source: "M1", Key: "a", Code: "KeyA"})
	svc.onMasterEvent(sess, "M1", PageEvent{Kind: "blur", Source: "M1"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.start(ctx)
	defer w.close()

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		mu.Lock()
		got := append([]recordedCall(nil), calls...)
		mu.Unlock()
		t.Fatalf("timed out waiting for 4 input events; got %d: %+v", len(got), got)
	}

	mu.Lock()
	got := append([]recordedCall(nil), calls...)
	mu.Unlock()

	if len(got) != 4 {
		t.Fatalf("expected 4 input events, got %d: %+v", len(got), got)
	}
	if got[0].typ != "mousePressed" || got[1].typ != "keyDown" {
		t.Fatalf("expected down events first in FIFO order, got %+v", got)
	}
	releasedKey := false
	releasedMouse := false
	for _, c := range got[2:] {
		if c.typ == "keyUp" && c.code == "KeyA" {
			releasedKey = true
		}
		if c.typ == "mouseReleased" {
			releasedMouse = true
		}
	}
	if !releasedKey || !releasedMouse {
		t.Fatalf("expected both keyUp and mouseReleased after down events, got %+v", got)
	}

	// Verify zero held inputs remain tracked.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		remaining := len(w.inputs)
		w.mu.Unlock()
		if remaining == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Fatalf("expected zero held inputs after blur release, got %+v", w.inputs)
}

func TestSyncReleaseTargetInputs_RespectsCallerDeadline(t *testing.T) {
	callsCh := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			// Intentionally do not reply so client.Call blocks until context expiry.
			select {
			case callsCh <- req.Method:
			default:
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, err := cdp.Dial(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("cdp.Dial: %v", err)
	}
	defer client.Close()

	w := newFollowerWorker("f1", client, nil)
	w.pairWith("M1", "F1")
	w.track.mu.Lock()
	w.track.sessions["F1"] = "S1"
	w.track.bySession["S1"] = "F1"
	w.track.mu.Unlock()

	// 1. Already-expired deadline-bearing context must skip immediately with no CDP call
	// and preserve w.inputs["F1"] so a subsequent teardown pass can still release it.
	w.recordKey("F1", "b", "KeyB", vkForCode("KeyB"), true)
	expiredCtx, expiredCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expiredCancel()
	start := time.Now()
	w.releaseTargetInputs(expiredCtx, "F1")
	if d := time.Since(start); d >= 500*time.Millisecond {
		t.Fatalf("releaseTargetInputs did not return immediately on expired deadline ctx: took %v", d)
	}
	select {
	case m := <-callsCh:
		t.Fatalf("expected no CDP call on already-expired deadline ctx, got %q", m)
	case <-time.After(50 * time.Millisecond):
	}
	w.mu.Lock()
	_, stillHeld := w.inputs["F1"].keys["KeyB"]
	w.mu.Unlock()
	if !stillHeld {
		t.Fatal("expired deadline ctx consumed w.inputs[F1] without releasing it")
	}

	// 2. Tight deadline (80ms) must cap releaseTargetInputs well below the 2s fallback
	// AND retain the un-released key because the CDP call timed out (NEW-3).
	tightCtx, tightCancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer tightCancel()
	start = time.Now()
	w.releaseTargetInputs(tightCtx, "F1")
	elapsed := time.Since(start)
	if elapsed >= 1200*time.Millisecond {
		t.Fatalf("releaseTargetInputs ignored tight caller deadline: took %v, want < 1200ms", elapsed)
	}
	w.mu.Lock()
	_, stillHeldAfterTimeout := w.inputs["F1"].keys["KeyB"]
	w.mu.Unlock()
	if !stillHeldAfterTimeout {
		t.Fatal("timed-out releaseTargetInputs dropped un-released key KeyB from w.inputs[F1]")
	}
}

func TestSyncClearPendingNonClose_PreservesTargetClosed(t *testing.T) {
	if !(PageEvent{Kind: "release"}).IsCritical() {
		t.Fatal("expected PageEvent{Kind: \"release\"}.IsCritical() == true")
	}

	w := newFollowerWorker("f1", nil, nil)
	w.enqueue(PageEvent{Kind: "pointerdown", Source: "M1"})
	w.enqueue(PageEvent{Kind: "targetclosed", Source: "M1"})
	w.enqueue(PageEvent{Kind: "keydown", Source: "M2", Code: "KeyA"})
	w.enqueue(PageEvent{Kind: "input", Source: "M2", Text: "x"})
	w.enqueue(PageEvent{Kind: "targetclosed", Source: "M2"})
	w.enqueue(PageEvent{Kind: "release", Source: "M2"})

	w.clearPendingNonClose()

	if got := w.queue.len(); got != 2 {
		t.Fatalf("expected 2 queued targetclosed events after clearPendingNonClose, got %d", got)
	}
	ev1, ok1 := w.queue.tryPop()
	ev2, ok2 := w.queue.tryPop()
	if !ok1 || !ok2 {
		t.Fatalf("expected two popped events, got ok1=%v ok2=%v", ok1, ok2)
	}
	if ev1.Kind != "targetclosed" || ev1.Source != "M1" || ev2.Kind != "targetclosed" || ev2.Source != "M2" {
		t.Fatalf("unexpected retained events: %+v, %+v", ev1, ev2)
	}
}

func TestSyncTornDownGuardsRejectResumeAndPauseTransitions(t *testing.T) {
	changed := 0
	sess := &syncSession{
		manualPaused: true,
		tornDown:     true,
		onChange:     func() { changed++ },
	}
	s := &SyncService{sess: sess}
	if _, err := s.ResumeSync("op-resume-td"); err == nil {
		t.Fatal("expected ResumeSync on torn-down session to return error")
	}
	sess.setSystemPause("target", true)
	sess.refreshActive()
	sess.refreshViewports("M1")
	sess.mu.Lock()
	stillPaused := sess.manualPaused
	hasTargetPause := sess.systemPauses["target"]
	sess.mu.Unlock()
	if !stillPaused {
		t.Fatal("ResumeSync mutated manualPaused on torn-down session")
	}
	if hasTargetPause {
		t.Fatal("withPauseTransition mutated systemPauses on torn-down session")
	}
	if changed != 0 {
		t.Fatalf("expected 0 onChange callbacks after teardown, got %d", changed)
	}
}

func TestSyncArrangeRollback(t *testing.T) {
	const showMaximized int32 = 3
	normalPl := func(x int32) winmgr.Placement {
		return winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: x, Y: 0, Width: 400, Height: 300}}
	}
	targets := []winmgr.Rect{
		{X: 0, Y: 0, Width: 500, Height: 400},
		{X: 500, Y: 0, Width: 500, Height: 400},
	}

	t.Run("window0_fails_cleans_newlySaved", func(t *testing.T) {
		s := &SyncService{
			savedPlacements: map[uintptr]savedWindow{},
			setWindowPlacement: func(uintptr, winmgr.Placement) error {
				t.Fatal("unexpected setWindowPlacement call")
				return nil
			},
			setWindowRect: func(uintptr, winmgr.Rect) error { return errors.New("rect boom") },
		}
		wins := []arrangeWinRef{{hwnd: 101, current: normalPl(10), screen: winmgr.Rect{X: 10, Y: 0, Width: 400, Height: 300}}}
		pending := map[uintptr]savedWindow{101: {InstanceID: "i1", Placement: wins[0].current}}
		if err := s.applyArrangePlan(wins, targets[:1], pending); err == nil || !strings.Contains(err.Error(), "rect boom") {
			t.Fatalf("expected rect boom error, got %v", err)
		}
		if len(s.savedPlacements) != 0 {
			t.Fatalf("expected newlySaved pruned on window 0 failure, got %+v", s.savedPlacements)
		}
	})

	t.Run("window1_fails_rolls_back_window0_and_preserves_preexisting", func(t *testing.T) {
		preExisting := savedWindow{InstanceID: "i1", Placement: normalPl(999)}
		var rolledBack []uintptr
		s := &SyncService{
			savedPlacements: map[uintptr]savedWindow{101: preExisting},
			setWindowPlacement: func(hwnd uintptr, _ winmgr.Placement) error {
				rolledBack = append(rolledBack, hwnd)
				return nil
			},
			setWindowRect: func(hwnd uintptr, _ winmgr.Rect) error {
				if hwnd == 102 {
					return errors.New("win1 failed")
				}
				return nil
			},
		}
		wins := []arrangeWinRef{
			{hwnd: 101, current: normalPl(10), screen: winmgr.Rect{X: 10, Y: 0, Width: 400, Height: 300}},
			{hwnd: 102, current: normalPl(20), screen: winmgr.Rect{X: 20, Y: 0, Width: 400, Height: 300}},
		}
		pending := map[uintptr]savedWindow{
			101: {InstanceID: "i1", Placement: wins[0].current},
			102: {InstanceID: "i2", Placement: wins[1].current},
		}
		if err := s.applyArrangePlan(wins, targets, pending); err == nil || !strings.Contains(err.Error(), "win1 failed") {
			t.Fatalf("expected win1 failed error, got %v", err)
		}
		if len(rolledBack) != 1 || rolledBack[0] != 101 {
			t.Fatalf("expected rollback of hwnd 101, got %v", rolledBack)
		}
		if got, ok := s.savedPlacements[101]; !ok || got.Placement.NormalRect.X != 999 {
			t.Fatalf("expected preexisting savedPlacement preserved for 101, got %+v", s.savedPlacements)
		}
		if _, ok := s.savedPlacements[102]; ok {
			t.Fatalf("expected newlySaved 102 pruned, got %+v", s.savedPlacements)
		}
	})

	t.Run("partial_rollback_failure_retains_failed_hwnd_and_returns_guidance", func(t *testing.T) {
		s := &SyncService{
			savedPlacements: map[uintptr]savedWindow{},
			setWindowPlacement: func(hwnd uintptr, _ winmgr.Placement) error {
				if hwnd == 201 {
					return errors.New("rollback fail")
				}
				return nil
			},
			setWindowRect: func(hwnd uintptr, _ winmgr.Rect) error {
				if hwnd == 202 {
					return errors.New("win2 failed")
				}
				return nil
			},
		}
		wins := []arrangeWinRef{
			{hwnd: 201, current: normalPl(10), screen: winmgr.Rect{X: 10, Y: 0, Width: 400, Height: 300}},
			{hwnd: 202, current: normalPl(20), screen: winmgr.Rect{X: 20, Y: 0, Width: 400, Height: 300}},
		}
		pending := map[uintptr]savedWindow{
			201: {InstanceID: "i1", Placement: wins[0].current},
			202: {InstanceID: "i2", Placement: wins[1].current},
		}
		err := s.applyArrangePlan(wins, targets, pending)
		if err == nil || !strings.Contains(err.Error(), "恢复窗口") {
			t.Fatalf("expected 恢复窗口 guidance error, got %v", err)
		}
		if _, ok := s.savedPlacements[201]; !ok {
			t.Fatal("expected failed-rollback hwnd 201 retained in savedPlacements")
		}
		if _, ok := s.savedPlacements[202]; ok {
			t.Fatal("expected unmoved hwnd 202 pruned from savedPlacements")
		}
	})

	t.Run("maximized_restore_then_rect_fail_rolls_back", func(t *testing.T) {
		var placements []winmgr.Placement
		s := &SyncService{
			savedPlacements: map[uintptr]savedWindow{},
			setWindowPlacement: func(_ uintptr, p winmgr.Placement) error {
				placements = append(placements, p)
				return nil
			},
			setWindowRect: func(uintptr, winmgr.Rect) error { return errors.New("screen move fail") },
		}
		maxPl := winmgr.Placement{ShowCmd: showMaximized, NormalRect: winmgr.Rect{X: 100, Y: 100, Width: 800, Height: 600}}
		wins := []arrangeWinRef{{hwnd: 301, current: maxPl, screen: winmgr.Rect{X: 0, Y: 0, Width: 1920, Height: 1080}}}
		pending := map[uintptr]savedWindow{301: {InstanceID: "i1", Placement: maxPl}}
		if err := s.applyArrangePlan(wins, targets[:1], pending); err == nil {
			t.Fatal("expected error when applyWindowRect fails after restore")
		}
		if len(placements) != 2 || placements[0].ShowCmd != winmgr.ShowNormal || placements[1].ShowCmd != showMaximized {
			t.Fatalf("expected restore-to-normal then rollback-to-maximized, got %+v", placements)
		}
		if len(s.savedPlacements) != 0 {
			t.Fatalf("expected newlySaved cleaned up after full rollback, got %+v", s.savedPlacements)
		}
	})
}

func TestSyncPrimitivesIgnorePostStopEnqueueAndNotify(t *testing.T) {
	// Closed stopCh must make enqueue a silent no-op even when queue is full,
	// never spuriously calling markFailed on a stopping follower.
	failedCalled := false
	w := &followerWorker{
		id:     "f1",
		queue:  newSyncQueue(1),
		stopCh: make(chan struct{}),
		onFail: func(string, string) { failedCalled = true },
	}
	w.queue.push(PageEvent{Kind: "targetactivated", Source: "M1"})
	close(w.stopCh)
	if ok := w.enqueue(PageEvent{Kind: "targetactivated", Source: "M2"}); ok {
		t.Fatal("expected enqueue on stopped follower to return false")
	}
	if w.isFailed() || failedCalled {
		t.Fatal("enqueue on stopped follower must not mark follower failed")
	}
	// notifyChange must suppress callbacks after teardown.
	notified := 0
	sess := &syncSession{tornDown: true, onChange: func() { notified++ }}
	sess.notifyChange()
	if notified != 0 {
		t.Fatalf("expected 0 notifyChange calls after teardown, got %d", notified)
	}
}
