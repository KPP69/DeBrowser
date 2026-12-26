package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/winmgr"
)

func bareSession() *syncSession {
	return &syncSession{
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		followers:    map[string]*followerWorker{},
		navSeen:      map[string]time.Time{},
	}
}

func TestCompositionTwinDedup(t *testing.T) {
	sess := bareSession()
	w := newFollowerWorker("f1", nil, nil)
	sess.followers["f1"] = w

	sess.dispatch(PageEvent{Kind: "compositionend", Source: "M", Text: "你好"})
	sess.dispatch(PageEvent{Kind: "input", Source: "M", Text: "你好"}) // twin: dropped
	sess.dispatch(PageEvent{Kind: "input", Source: "M", Text: "!"})  // real: kept

	got := []PageEvent{}
	for i := 0; i < 2; i++ {
		ev, ok := popQueueForTest(w.queue, 2*time.Second)
		if !ok {
			t.Fatalf("expected queued event %d", i)
		}
		got = append(got, ev)
	}
	if got[0].Kind != "compositionend" || got[1].Text != "!" {
		t.Fatalf("queue = %+v, want compositionend + '!'", got)
	}
	if _, ok := popQueueForTest(w.queue, 50*time.Millisecond); ok {
		t.Fatal("unexpected third event in queue")
	}
}

func TestManualPauseSurvivesSystemPauseCycle(t *testing.T) {
	sess := bareSession()
	if !sess.live() {
		t.Fatal("running session should be live")
	}
	sess.setSystemPause("dialog", true)
	if sess.live() {
		t.Fatal("dialog pause must stop liveness")
	}
	sess.setSystemPause("dialog", false)
	if !sess.live() {
		t.Fatal("dialog end should restore liveness when no manual pause")
	}
	sess.manualPaused = true
	sess.setSystemPause("dialog", true)
	sess.setSystemPause("dialog", false)
	if sess.live() {
		t.Fatal("manual pause must survive the system pause cycle")
	}
	if code, label := sess.phaseStatus(); code != "paused" || label != "已暂停" {
		t.Fatalf("phaseStatus = (%q, %q), want (paused, 已暂停)", code, label)
	}
}

func TestWorkerQueueOverflowFailsOnlyThatFollower(t *testing.T) {
	failed := make(chan string, 1)
	w := newFollowerWorker("f1", nil, func(id, reason string) { failed <- id })
	for i := 0; i < 300; i++ {
		w.enqueue(PageEvent{Kind: "keyup", Source: "M", Code: "KeyA"})
	}
	if !w.isFailed() {
		t.Fatal("critical overflow must fail the follower")
	}
	select {
	case id := <-failed:
		if id != "f1" {
			t.Fatalf("failed id = %q", id)
		}
	default:
		t.Fatal("onFail not called")
	}
	// Pointer moves are non-critical: dropping them must not
	// fail a fresh worker.
	w2 := newFollowerWorker("f2", nil, nil)
	for i := 0; i < 300; i++ {
		w2.enqueue(PageEvent{Kind: "pointermove", Source: "M", X: 1, Y: 2})
	}
	if w2.isFailed() {
		t.Fatal("pointer moves must never fail the follower")
	}
}

func TestEnsureTargetSingleFlightAndFailureCleanup(t *testing.T) {
	f := newFakeBrowserCDP(t)
	f.delay = 300 * time.Millisecond
	client := dialFake(t, f)
	w := newFollowerWorker("f1", client, nil)
	ctx := context.Background()

	// Three concurrent triggers share ONE creation.
	var wg sync.WaitGroup
	results := make([]string, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tid, err := w.ensureTarget(ctx, "M1", "https://example.test/")
			if err != nil {
				t.Errorf("ensure: %v", err)
			}
			results[i] = tid
		}(i)
	}
	wg.Wait()
	if f.creates.Load() != 1 {
		t.Fatalf("createTarget calls = %d, want exactly 1", f.creates.Load())
	}
	if results[0] == "" || results[0] != results[1] || results[1] != results[2] {
		t.Fatalf("shared result mismatch: %v", results)
	}
	w.pairWith("M1", results[0])

	// A second master target whose creation fails leaves no
	// mapping and no in-flight residue, and can be retried.
	f.delay = 0
	f.fail = true
	if _, err := w.ensureTarget(ctx, "M2", "https://example.test/"); err == nil {
		t.Fatal("failing creation should error")
	}
	if _, ok := w.mappedTarget("M2"); ok {
		t.Fatal("failed creation must not leave a mapping")
	}
	w.mu.Lock()
	left := len(w.creating)
	w.mu.Unlock()
	if left != 0 {
		t.Fatalf("creating residue = %d", left)
	}
	f.fail = false
	tid, err := w.ensureTarget(ctx, "M2", "https://example.test/")
	if err != nil || tid == "" {
		t.Fatalf("retry after failure = %q, %v", tid, err)
	}
}

func TestTrackerAttachSingleFlight(t *testing.T) {
	f := newFakeBrowserCDP(t)
	client := dialFake(t, f)
	tracker := newPageTracker(client, false, nil, nil)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = tracker.Attach(ctx, "T1")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("attach %d: %v", i, err)
		}
	}
	if !tracker.IsReady("T1") {
		t.Fatal("target should be ready after attach")
	}
	if got := tracker.VisibleTarget(); got != "" {
		t.Fatalf("no visibility reported, VisibleTarget = %q, want \"\"", got)
	}
}

func TestRestoreWindowsRetainsOnlyFailedRecords(t *testing.T) {
	svc := &SyncService{savedPlacements: map[uintptr]savedWindow{
		101: {InstanceID: "a", PID: 111, CreatedAt: 1, Placement: winmgr.Placement{ShowCmd: 1}},
		102: {InstanceID: "b", PID: 222, CreatedAt: 2, Placement: winmgr.Placement{ShowCmd: 1}},
	}}
	svc.verifySavedWindow = func(uintptr, savedWindow) bool { return true }
	attempts := map[uintptr]int{}
	svc.setWindowPlacement = func(hwnd uintptr, p winmgr.Placement) error {
		attempts[hwnd]++
		if hwnd == 102 && attempts[hwnd] == 1 {
			return errors.New("恢复失败（模拟）")
		}
		return nil
	}
	if err := svc.restore(); err == nil {
		t.Fatal("partial failure must be reported")
	}
	if len(svc.savedPlacements) != 1 {
		t.Fatalf("records left = %d, want exactly the failed one", len(svc.savedPlacements))
	}
	if _, ok := svc.savedPlacements[102]; !ok {
		t.Fatal("the FAILED window's record must be retained for retry")
	}
	if err := svc.restore(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(svc.savedPlacements) != 0 {
		t.Fatal("all records must be gone after a full restore")
	}
}

func TestRestoreDropsRecordsWhoseIdentityDied(t *testing.T) {
	svc := &SyncService{savedPlacements: map[uintptr]savedWindow{
		201: {InstanceID: "gone", PID: 999, CreatedAt: 7, Placement: winmgr.Placement{ShowCmd: 1}},
	}}
	svc.verifySavedWindow = func(uintptr, savedWindow) bool { return false }
	svc.setWindowPlacement = func(uintptr, winmgr.Placement) error {
		t.Fatal("an unverifiable window must never be touched")
		return nil
	}
	if err := svc.restore(); err == nil {
		t.Fatal("a dead identity must be reported, not silently swallowed")
	}
	if len(svc.savedPlacements) != 0 {
		t.Fatal("a dead-identity record must be dropped, not kept for a doomed retry")
	}
}

func TestValidateSavedWindow(t *testing.T) {
	instances, _ := testInstanceService(t)
	svc := &SyncService{instances: instances}
	if svc.defaultVerifySavedWindow(123, savedWindow{InstanceID: "ghost", PID: 10, CreatedAt: 5}) {
		t.Fatal("unknown instance must not validate")
	}
	if svc.defaultVerifySavedWindow(123, savedWindow{}) {
		t.Fatal("empty record must not validate")
	}
	bare := &SyncService{}
	if bare.defaultVerifySavedWindow(123, savedWindow{InstanceID: "x", PID: 1}) {
		t.Fatal("missing runtime must not validate")
	}
}

// State queries, failed starts and stops racing each other
// must never touch the followers map unsynchronized (run
// under -race in CI).
func TestConcurrentStateQueriesDuringStartStop(t *testing.T) {
	svc, _ := testInstanceService(t)
	syncSvc := NewSyncService(svc)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_, _ = syncSvc.GetSyncState()
				_, _ = syncSvc.StopSync("")
			}
		}()
	}
	for j := 0; j < 20; j++ {
		// Fails fast (instances are not running) while the
		// readers above hammer the state path.
		_, _ = syncSvc.StartSync("", "ghost-master", []string{"ghost-follower"})
	}
	wg.Wait()
}

func TestNoteFollowerFailedNotifiesAndAllFollowersFailed(t *testing.T) {
	sess := bareSession()
	notified := 0
	sess.onChange = func() { notified++ }
	w1 := newFollowerWorker("f1", nil, nil)
	w2 := newFollowerWorker("f2", nil, nil)
	sess.followers["f1"] = w1
	sess.followers["f2"] = w2

	if sess.allFollowersFailed() {
		t.Fatal("fresh followers must not be all failed")
	}
	w1.markFailed("disconnected")
	sess.noteFollowerFailed("f1", "disconnected")
	if notified != 1 {
		t.Fatalf("onChange calls = %d, want 1", notified)
	}
	if sess.allFollowersFailed() {
		t.Fatal("one live follower remains")
	}
	w2.markFailed("exited")
	sess.noteFollowerFailed("f2", "exited")
	if notified != 2 {
		t.Fatalf("onChange calls = %d, want 2", notified)
	}
	if !sess.allFollowersFailed() {
		t.Fatal("all followers failed must report true")
	}
}

func TestSyncStateHasSavedPlacementsReflectsRestoreDrop(t *testing.T) {
	svc := &SyncService{savedPlacements: map[uintptr]savedWindow{
		301: {InstanceID: "gone", PID: 999, CreatedAt: 7, Placement: winmgr.Placement{ShowCmd: 1}},
	}}
	svc.verifySavedWindow = func(uintptr, savedWindow) bool { return false }
	if !svc.state().HasSavedPlacements {
		t.Fatal("expected HasSavedPlacements=true before restore")
	}
	_ = svc.restore()
	if svc.state().HasSavedPlacements {
		t.Fatal("expected HasSavedPlacements=false after dead-identity drop")
	}
}

func TestNoteFollowerFailedIdempotentNoRepeatNotify(t *testing.T) {
	sess := bareSession()
	notified := 0
	sess.onChange = func() { notified++ }
	w1 := newFollowerWorker("f1", nil, nil)
	sess.followers["f1"] = w1

	w1.markFailed("实例已退出或身份无法确认")
	sess.noteFollowerFailed("f1", "实例已退出或身份无法确认")
	sess.noteFollowerFailed("f1", "实例已退出或身份无法确认")
	sess.noteFollowerFailed("f1", "实例已退出或身份无法确认")
	if notified != 1 {
		t.Fatalf("repeated identical noteFollowerFailed fired onChange %d times, want 1", notified)
	}
	sess.noteFollowerFailed("f1", "连接已断开")
	if notified != 2 {
		t.Fatalf("changed failure reason fired onChange %d times, want 2", notified)
	}
}
