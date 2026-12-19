package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/cdp"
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

	// Blur from an inactive target must not trigger release.
	svc.onMasterEvent(sess, "M2", PageEvent{Kind: "blur"})
	select {
	case <-w.control:
		t.Fatal("blur on inactive target unexpectedly triggered follower release")
	default:
	}

	// Blur from the active target must trigger release on followers without enqueueing a page event.
	svc.onMasterEvent(sess, "M1", PageEvent{Kind: "blur"})
	select {
	case <-w.control:
	default:
		t.Fatal("blur on active target did not trigger follower release")
	}
	if ev, ok := popQueueForTest(w.queue, 20*time.Millisecond); ok {
		t.Fatalf("unexpected enqueued event for blur: %+v", ev)
	}
}
