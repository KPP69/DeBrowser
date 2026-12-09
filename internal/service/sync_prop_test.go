package service

import (
	"context"
	"math/rand/v2"
	"testing"
)

// TestProp_DialogPauseSet_NoPermanentFreeze verifies with a deterministic
// fixed-seed state machine that per-(scope, targetID) dialog tracking never
// permanently freezes a sync session after a participant disconnects or a
// target is destroyed, and never unpauses while another live dialog remains.
func TestProp_DialogPauseSet_NoPermanentFreeze(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x007d1a10, 0x20261209))
	scopes := []string{"master", "follower:f1", "follower:f2", "follower:f3"}
	targets := []string{"t1", "t2", "t3", "t4"}

	for round := 0; round < 500; round++ {
		sess := &syncSession{
			phase:        syncRunning,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
			followers:    map[string]*followerWorker{},
		}
		// Ground-truth model: scope -> set of open targetIDs.
		alive := map[string]map[string]struct{}{}
		manual := false

		for step := 0; step < 200; step++ {
			op := rng.IntN(5)
			sc := scopes[rng.IntN(len(scopes))]
			tid := targets[rng.IntN(len(targets))]

			switch op {
			case 0: // openDialog
				sess.openDialog(sc, tid)
				if alive[sc] == nil {
					alive[sc] = map[string]struct{}{}
				}
				alive[sc][tid] = struct{}{}
			case 1: // closeDialog
				sess.closeDialog(sc, tid)
				delete(alive[sc], tid)
			case 2: // dropDialogTarget (tab destroyed)
				sess.dropDialogTarget(sc, tid)
				delete(alive[sc], tid)
			case 3: // dropDialogScope (follower disconnected / crashed)
				sess.dropDialogScope(sc)
				delete(alive, sc)
			case 4: // toggle manual pause
				manual = !manual
				sess.mu.Lock()
				sess.manualPaused = manual
				sess.mu.Unlock()
			}

			wantDialog := false
			for _, ts := range alive {
				if len(ts) > 0 {
					wantDialog = true
					break
				}
			}
			wantPaused := manual || wantDialog
			sess.mu.Lock()
			gotPaused := sess.pausedLocked()
			sess.mu.Unlock()
			if gotPaused != wantPaused {
				t.Fatalf("round %d step %d: paused=%v want %v (manual=%v alive=%v dialogs=%v)",
					round, step, gotPaused, wantPaused, manual, alive, sess.dialogs)
			}
			if !wantPaused && sess.pauseReasonText() != "" {
				t.Fatalf("round %d step %d: unexpected pauseReasonText=%q when unpaused",
					round, step, sess.pauseReasonText())
			}
		}
	}
}

// TestProp_SyncQueue_FIFO_ZeroLeak verifies that syncQueue preserves FIFO order
// for non-coalesced events, never drops critical events without signaling
// overflow, and zeroes popped backing-array slots so payloads are not retained.
func TestProp_SyncQueue_FIFO_ZeroLeak(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x0070900e, 0x20261209))

	for round := 0; round < 200; round++ {
		capSize := 4 + rng.IntN(32)
		q := newSyncQueue(capSize)
		var model []PageEvent

		for step := 0; step < 150; step++ {
			if rng.IntN(2) == 0 {
				// Push a non-coalesced critical event.
				ev := PageEvent{
					Kind:   "input",
					Source: "t1",
					Text:   "payload-" + string(rune('a'+rng.IntN(26))),
				}
				overflow := q.push(ev)
				if len(model) >= capSize {
					if !overflow {
						t.Fatalf("round %d step %d: expected overflow at cap %d", round, step, capSize)
					}
				} else {
					if overflow {
						t.Fatalf("round %d step %d: unexpected overflow (len=%d cap=%d)", round, step, len(model), capSize)
					}
					model = append(model, ev)
				}
			} else {
				ev, ok := q.tryPop()
				if len(model) == 0 {
					if ok {
						t.Fatalf("round %d step %d: unexpected pop on empty queue", round, step)
					}
				} else {
					if !ok || ev != model[0] {
						t.Fatalf("round %d step %d: pop=%+v ok=%v want %+v", round, step, ev, ok, model[0])
					}
					model = model[1:]
				}
			}
		}

		// Drain completely and verify backing array holds no stale Text refs.
		for len(model) > 0 {
			ev, ok := q.tryPop()
			if !ok || ev != model[0] {
				t.Fatalf("round %d drain: pop=%+v ok=%v want %+v", round, ev, ok, model[0])
			}
			model = model[1:]
		}
		q.mu.Lock()
		full := q.items[:cap(q.items)]
		for i, slot := range full {
			if slot != (PageEvent{}) {
				q.mu.Unlock()
				t.Fatalf("round %d: backing slot %d retained non-zero event %+v", round, i, slot)
			}
		}
		q.mu.Unlock()
	}
}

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

// TestProp_SyncAddFollowerIfLive_RejectsAfterTeardown verifies that
// registering a newly dialed follower fails atomically once teardown has
// marked the session tornDown, preventing leaked workers/WebSockets.
func TestProp_SyncAddFollowerIfLive_RejectsAfterTeardown(t *testing.T) {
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

// TestProp_SyncDialogForgetCleansSessionAndTarget verifies that
// pageTracker.Forget returns the forgotten sessionID so targetDestroyed
// drops both targetID and sessionID dialog keys cleanly.
func TestProp_SyncDialogForgetCleansSessionAndTarget(t *testing.T) {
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
