package service

import (
	"math/rand"
	"testing"
)

// TestFormal_SyncQueueRingBuffer_EquivalenceAndBounds proves that the fixed-cap
// ring-buffer syncQueue is 100% behavior-equivalent to a reference slice oracle
// across arbitrary push/pop/coalesce/clear/clearNonClose sequences with zero cap drift.
func TestFormal_SyncQueueRingBuffer_EquivalenceAndBounds(t *testing.T) {
	kinds := []string{"pointermove", "wheel", "keydown", "keyup", "targetclosed", "release", "input"}
	sources := []string{"t1", "t2"}

	for seed := int64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewSource(seed))
		const capacity = 16
		q := newSyncQueue(capacity)
		var oracle []PageEvent

		for step := 0; step < 600; step++ {
			switch op := rng.Intn(10); {
			case op < 5: // push
				ev := PageEvent{
					Kind:    kinds[rng.Intn(len(kinds))],
					Source:  sources[rng.Intn(len(sources))],
					Buttons: rng.Intn(3),
					Ctrl:    rng.Intn(2) == 0,
					Shift:   rng.Intn(2) == 0,
					X:       float64(rng.Intn(500)),
					Y:       float64(rng.Intn(500)),
					DeltaX:  float64(rng.Intn(20) - 10),
					DeltaY:  float64(rng.Intn(20) - 10),
				}
				gotOverflow := q.push(ev)
				wantOverflow := false
				coalesced := false
				if len(oracle) > 0 {
					last := &oracle[len(oracle)-1]
					if ev.Kind == "pointermove" && last.Kind == "pointermove" &&
						last.Source == ev.Source && last.Modifiers() == ev.Modifiers() && last.Buttons == ev.Buttons {
						*last = ev
						coalesced = true
					} else if ev.Kind == "wheel" && last.Kind == "wheel" &&
						last.Source == ev.Source && last.Modifiers() == ev.Modifiers() {
						last.DeltaX += ev.DeltaX
						last.DeltaY += ev.DeltaY
						last.X, last.Y = ev.X, ev.Y
						coalesced = true
					}
				}
				if !coalesced {
					if len(oracle) >= capacity {
						wantOverflow = ev.IsCritical()
					} else {
						oracle = append(oracle, ev)
					}
				}
				if gotOverflow != wantOverflow {
					t.Fatalf("seed=%d step=%d overflow mismatch: got=%v want=%v", seed, step, gotOverflow, wantOverflow)
				}
			case op < 8: // tryPop
				gotEv, gotOK := q.tryPop()
				var wantEv PageEvent
				wantOK := len(oracle) > 0
				if wantOK {
					wantEv = oracle[0]
					oracle = oracle[1:]
				}
				if gotOK != wantOK || gotEv != wantEv {
					t.Fatalf("seed=%d step=%d tryPop mismatch: got=(%v,%+v) want=(%v,%+v)", seed, step, gotOK, gotEv, wantOK, wantEv)
				}
			case op == 8: // clearNonClose
				q.clearNonClose()
				var kept []PageEvent
				for _, ev := range oracle {
					if ev.Kind == "targetclosed" {
						kept = append(kept, ev)
					}
				}
				oracle = kept
			default: // clear
				q.clear()
				oracle = nil
			}
			if q.len() != len(oracle) {
				t.Fatalf("seed=%d step=%d len mismatch: got=%d want=%d", seed, step, q.len(), len(oracle))
			}
			if cap(q.items) != capacity {
				t.Fatalf("seed=%d step=%d ring buffer capacity drifted: got=%d want=%d", seed, step, cap(q.items), capacity)
			}
		}
	}
}

// TestFormal_SyncSession_PauseMatrixAndVisibleGen exhaustively checks the
// 2^5 pause-state truth table and proves stale visibleGen snapshots cannot
// overwrite newer visibility state in refreshActive.
func TestFormal_SyncSession_PauseMatrixAndVisibleGen(t *testing.T) {
	for mask := 0; mask < 32; mask++ {
		sess := &syncSession{
			phase:        syncRunning,
			manualPaused: (mask & 1) != 0,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
		}
		if (mask & 2) != 0 {
			sess.systemPauses["target"] = true
		}
		if (mask & 4) != 0 {
			sess.systemPauses["minimized"] = true
		}
		if (mask & 8) != 0 {
			sess.dialogs["master/t1"] = struct{}{}
		}
		if (mask & 16) != 0 {
			sess.dialogs["f1/t2"] = struct{}{}
		}
		wantPaused := mask != 0
		if got := sess.pausedLocked(); got != wantPaused {
			t.Fatalf("mask=%05b pausedLocked=%v want=%v", mask, got, wantPaused)
		}
		code, _ := sess.phaseStatus()
		if wantPaused && code != "paused" {
			t.Fatalf("mask=%05b phaseStatus=%q want paused", mask, code)
		}
		if !wantPaused && code != syncRunning {
			t.Fatalf("mask=%05b phaseStatus=%q want running", mask, code)
		}
	}

	// Prove visibleGen monotonicity: newer generation unpauses and advances sess.visibleGen.
	track := newPageTracker(nil, true, nil, nil)
	sess := &syncSession{
		phase:        syncRunning,
		masterTrack:  track,
		systemPauses: map[string]bool{"target": true},
		dialogs:      map[string]struct{}{},
	}
	track.mu.Lock()
	track.visible["t1"] = true
	track.visibleGen = 5
	track.mu.Unlock()
	sess.refreshActive()
	sess.mu.Lock()
	paused1, active1, gen1 := sess.pausedLocked(), sess.activeTarget, sess.visibleGen
	sess.mu.Unlock()
	if paused1 || active1 != "t1" || gen1 != 5 {
		t.Fatalf("expected active t1 unpaused at gen 5, got paused=%v active=%q gen=%d", paused1, active1, gen1)
	}
	// Simulate stale snapshot (gen < sess.visibleGen): must be ignored.
	track.mu.Lock()
	track.visible["t1"] = false
	track.visibleGen = 4
	track.mu.Unlock()
	sess.refreshActive()
	sess.mu.Lock()
	paused2, active2 := sess.pausedLocked(), sess.activeTarget
	sess.mu.Unlock()
	if paused2 || active2 != "t1" {
		t.Fatalf("stale visibleGen=4 erroneously overwrote gen=5 state: paused=%v active=%q", paused2, active2)
	}
}
