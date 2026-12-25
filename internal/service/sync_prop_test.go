package service

import (
	"context"
	"fmt"
	mathrand "math/rand"
	"math/rand/v2"
	"sort"
	"strings"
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
		alive := map[string]map[string]struct{}{}
		manual := false

		for step := 0; step < 200; step++ {
			op := rng.IntN(5)
			sc := scopes[rng.IntN(len(scopes))]
			tid := targets[rng.IntN(len(targets))]

			switch op {
			case 0:
				sess.openDialog(sc, tid)
				if alive[sc] == nil {
					alive[sc] = map[string]struct{}{}
				}
				alive[sc][tid] = struct{}{}
			case 1:
				sess.closeDialog(sc, tid)
				delete(alive[sc], tid)
			case 2:
				sess.dropDialogTarget(sc, tid)
				delete(alive[sc], tid)
			case 3:
				sess.dropDialogScope(sc)
				delete(alive, sc)
			case 4:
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

// TestProp_Sync_StartSync_RejectsWhitespaceFollowerIDs tests 10 seeds × 15
// randomized follower ID lists (150 samples) containing at least one empty or
// whitespace-only entry and verifies start always rejects them.
func TestProp_Sync_StartSync_RejectsWhitespaceFollowerIDs(t *testing.T) {
	wsTokens := []string{"", " ", "   ", "\t", "\r\n", " \t "}
	svc := NewSyncService(nil)
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*10007+5))
		for sample := range 15 {
			n := 1 + rng.IntN(5)
			ids := make([]string, n)
			for i := range n {
				ids[i] = fmt.Sprintf("f-%d-%d-%d", seed, sample, i)
			}
			badPos := rng.IntN(n)
			ids[badPos] = wsTokens[rng.IntN(len(wsTokens))]
			if _, err := svc.start("m1", ids); err == nil {
				t.Fatalf("seed=%d sample=%d start(%v) expected error, got nil", seed, sample, ids)
			}
		}
	}
}

// TestProp_Sync_CompositionDedupAndButtonBounds tests 5 seeds × 30 randomized
// compositionend/input sequences and out-of-range button indices (150 samples)
// against an exact reference model.
func TestProp_Sync_CompositionDedupAndButtonBounds(t *testing.T) {
	vocab := []string{"你好", "测试", "alpha", "beta", "其他"}
	for seed := uint64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*3331+13))
		w := newFollowerWorker("f1", nil, nil)
		sess := &syncSession{
			phase:        syncRunning,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
			followers:    map[string]*followerWorker{"f1": w},
		}
		var want []string
		compPending := false
		compText := ""

		for step := range 30 {
			text := vocab[rng.IntN(len(vocab))]
			if rng.IntN(2) == 0 {
				sess.dispatch(PageEvent{Kind: "compositionend", Text: text})
				compPending = true
				compText = text
				want = append(want, "compositionend:"+text)
			} else {
				sess.dispatch(PageEvent{Kind: "input", Text: text})
				if compPending && text == compText {
					compPending = false
				} else {
					compPending = false
					want = append(want, "input:"+text)
				}
			}

			// Out-of-range mouse buttons (< 0 or >= 5) must never set unreleased bits.
			var badBtn int
			if rng.IntN(2) == 0 {
				badBtn = -(1 + rng.IntN(100))
			} else {
				badBtn = 5 + rng.IntN(200)
			}
			w.recordButton("FT-1", badBtn, true, 0, 0)
			w.mu.Lock()
			st := w.inputs["FT-1"]
			w.mu.Unlock()
			if st != nil && st.buttons != 0 {
				t.Fatalf("seed=%d step=%d out-of-range mouse button %d leaked bitmask %b", seed, step, badBtn, st.buttons)
			}
		}

		var got []string
		for {
			ev, ok := w.queue.tryPop()
			if !ok {
				break
			}
			got = append(got, ev.Kind+":"+ev.Text)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("seed=%d got %v, want %v", seed, got, want)
		}
	}
}

// TestSyncSessionStateMachineModelProp is a deterministic multi-seed 500-step
// randomized state-machine model checker driving Start, TargetCreated,
// TargetInfoChanged, TargetDestroyed, ManualPause, Resume, SystemPause,
// InputEvent, CompositionEnd, FollowerDisconnect, and Stop against a reference
// model, asserting 1-to-1 mapping, zero paused mutations, and clean teardown
// after every step.
func TestSyncSessionStateMachineModelProp(t *testing.T) {
	seeds := []int64{101, 202, 303, 404}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := mathrand.New(mathrand.NewSource(seed))

			type followerModel struct {
				worker  *followerWorker
				failed  bool
				mapping map[string]string // masterTarget -> followerTarget
			}
			type syncModel struct {
				started      bool
				manualPaused bool
				sysPauses    map[string]bool
				targets      map[string]string // masterTarget -> url
				followers    map[string]*followerModel
				nextTarget   int
				nextFT       int
				compPending  bool
				compText     string
			}

			var svc *SyncService
			var sess *syncSession
			var m *syncModel

			startSession := func() {
				svc = NewSyncService(nil)
				ctx, cancel := context.WithCancel(context.Background())
				sess = &syncSession{
					id:           fmt.Sprintf("model-%d", seed),
					masterID:     "master",
					ctx:          ctx,
					cancel:       cancel,
					phase:        syncRunning,
					systemPauses: map[string]bool{},
					dialogs:      map[string]struct{}{},
					followers:    map[string]*followerWorker{},
					targetURLs:   map[string]string{},
				}
				svc.sess = sess
				m = &syncModel{
					started:   true,
					sysPauses: map[string]bool{},
					targets:   map[string]string{"MT-0": "https://init.example/"},
					followers: map[string]*followerModel{},
				}
				sess.noteTargetURL("MT-0", "https://init.example/")
				for _, fid := range []string{"f1", "f2", "f3"} {
					w := newFollowerWorker(fid, nil, nil)
					ft := fmt.Sprintf("FT-%s-0", fid)
					w.pairWith("MT-0", ft)
					sess.addFollowerIfLive(fid, w)
					m.followers[fid] = &followerModel{
						worker:  w,
						mapping: map[string]string{"MT-0": ft},
					}
				}
			}

			isPaused := func() bool {
				return m.manualPaused || len(m.sysPauses) > 0
			}

			assertInvariants := func(step int, op string) {
				t.Helper()
				if !m.started {
					if svc != nil && svc.current() != nil {
						t.Fatalf("step %d (%s): stopped model but svc.current() != nil", step, op)
					}
					if sess != nil && !sess.isTornDown() {
						t.Fatalf("step %d (%s): stopped model but session not tornDown", step, op)
					}
					return
				}
				if gotLive := sess.live(); gotLive != !isPaused() {
					t.Fatalf("step %d (%s): sess.live()=%v, want %v (manual=%v sys=%v)",
						step, op, gotLive, !isPaused(), m.manualPaused, m.sysPauses)
				}
				for fid, fm := range m.followers {
					if fm.worker.isFailed() != fm.failed {
						t.Fatalf("step %d (%s): follower %s failed=%v, want %v", step, op, fid, fm.worker.isFailed(), fm.failed)
					}
					fm.worker.mu.Lock()
					rev := make(map[string]string, len(fm.worker.mapping))
					if len(fm.worker.mapping) != len(fm.mapping) {
						gotMap := make(map[string]string, len(fm.worker.mapping))
						for k, v := range fm.worker.mapping {
							gotMap[k] = v
						}
						fm.worker.mu.Unlock()
						t.Fatalf("step %d (%s): follower %s mapping=%v, want %v", step, op, fid, gotMap, fm.mapping)
					}
					for mt, ft := range fm.worker.mapping {
						if prev, dup := rev[ft]; dup {
							fm.worker.mu.Unlock()
							t.Fatalf("step %d (%s): follower %s non-injective mapping: %s and %s -> %s", step, op, fid, prev, mt, ft)
						}
						rev[ft] = mt
						if fm.mapping[mt] != ft {
							fm.worker.mu.Unlock()
							t.Fatalf("step %d (%s): follower %s mapping[%s]=%s, want %s", step, op, fid, mt, ft, fm.mapping[mt])
						}
						if _, alive := m.targets[mt]; !alive {
							fm.worker.mu.Unlock()
							t.Fatalf("step %d (%s): follower %s has dangling mapping for destroyed target %s", step, op, fid, mt)
						}
					}
					fm.worker.mu.Unlock()
					if isPaused() && fm.worker.queue.len() != 0 {
						t.Fatalf("step %d (%s): follower %s has %d queued events while paused", step, op, fid, fm.worker.queue.len())
					}
				}
			}

			drainFollowerQueue := func(fm *followerModel) []PageEvent {
				var out []PageEvent
				for {
					ev, ok := fm.worker.queue.tryPop()
					if !ok {
						break
					}
					out = append(out, ev)
				}
				return out
			}

			startSession()
			assertInvariants(0, "Start")

			for step := 1; step <= 500; step++ {
				if !m.started {
					startSession()
					assertInvariants(step, "Start")
					continue
				}
				opIdx := rng.Intn(10)
				switch opIdx {
				case 0:
					m.nextTarget++
					tid := fmt.Sprintf("MT-%d", m.nextTarget)
					initialURL := ""
					if rng.Intn(2) == 0 {
						initialURL = fmt.Sprintf("https://tab-%d.example/", m.nextTarget)
					}
					m.targets[tid] = initialURL
					sess.noteTargetURL(tid, initialURL)
					if initialURL != "" && !isPaused() {
						sess.offerTarget(tid)
						for fid, fm := range m.followers {
							evs := drainFollowerQueue(fm)
							if fm.failed {
								if len(evs) != 0 {
									t.Fatalf("step %d: failed follower %s received targetcreated", step, fid)
								}
								continue
							}
							if len(evs) != 1 || evs[0].Kind != "targetcreated" || evs[0].Source != tid {
								t.Fatalf("step %d: follower %s got %v, want targetcreated %s", step, fid, evs, tid)
							}
							m.nextFT++
							ft := fmt.Sprintf("FT-%s-%d", fid, m.nextFT)
							fm.worker.pairWith(tid, ft)
							fm.mapping[tid] = ft
						}
					}
					assertInvariants(step, "TargetCreated")

				case 1:
					var keys []string
					for tid := range m.targets {
						keys = append(keys, tid)
					}
					if len(keys) == 0 {
						break
					}
					sort.Strings(keys)
					tid := keys[rng.Intn(len(keys))]
					wasKnown := m.targets[tid] != ""
					newURL := fmt.Sprintf("https://resolved-%d.example/", step)
					m.targets[tid] = newURL
					sess.noteTargetURL(tid, newURL)
					if !wasKnown && sess.live() {
						sess.offerTarget(tid)
						for fid, fm := range m.followers {
							evs := drainFollowerQueue(fm)
							if fm.failed {
								continue
							}
							if len(evs) != 1 || evs[0].Kind != "targetcreated" {
								t.Fatalf("step %d: follower %s got %v on URL resolve", step, fid, evs)
							}
							if _, exists := fm.mapping[tid]; !exists {
								m.nextFT++
								ft := fmt.Sprintf("FT-%s-%d", fid, m.nextFT)
								fm.worker.pairWith(tid, ft)
								fm.mapping[tid] = ft
							}
						}
					}
					assertInvariants(step, "TargetInfoChanged")

				case 2:
					var keys []string
					for tid := range m.targets {
						keys = append(keys, tid)
					}
					if len(keys) == 0 {
						break
					}
					sort.Strings(keys)
					tid := keys[rng.Intn(len(keys))]
					delete(m.targets, tid)
					sess.forgetTargetURL(tid)
					for _, fm := range m.followers {
						fm.worker.dropMapping(tid)
						delete(fm.mapping, tid)
					}
					assertInvariants(step, "TargetDestroyed")

				case 3:
					m.manualPaused = true
					sess.withPauseTransition(func() { sess.manualPaused = true })
					assertInvariants(step, "ManualPause")

				case 4:
					m.manualPaused = false
					sess.withPauseTransition(func() { sess.manualPaused = false })
					assertInvariants(step, "Resume")

				case 5:
					reasons := []string{"target", "dialog-master", "dialog-follower"}
					r := reasons[rng.Intn(len(reasons))]
					on := !m.sysPauses[r]
					if on {
						m.sysPauses[r] = true
					} else {
						delete(m.sysPauses, r)
					}
					sess.setSystemPause(r, on)
					assertInvariants(step, "SystemPause")

				case 6:
					ev := PageEvent{Kind: "input", Source: "MT-0", Text: fmt.Sprintf("t%d", step%3)}
					sess.dispatch(ev)
					expectDelivered := !isPaused()
					if expectDelivered && m.compPending {
						m.compPending = false
						if ev.Text == m.compText {
							expectDelivered = false
						}
					}
					for fid, fm := range m.followers {
						evs := drainFollowerQueue(fm)
						if isPaused() && len(evs) != 0 {
							t.Fatalf("step %d: follower %s mutated while paused: %v", step, fid, evs)
						}
						if !fm.failed && expectDelivered && len(evs) != 1 {
							t.Fatalf("step %d: healthy follower %s got %d events, want 1", step, fid, len(evs))
						}
						if (fm.failed || !expectDelivered) && len(evs) != 0 {
							t.Fatalf("step %d: follower %s got unexpected events %v", step, fid, evs)
						}
					}
					assertInvariants(step, "InputEvent")

				case 7:
					text := fmt.Sprintf("t%d", (step+1)%3)
					ev := PageEvent{Kind: "compositionend", Source: "MT-0", Text: text}
					sess.dispatch(ev)
					if !isPaused() {
						m.compPending = true
						m.compText = text
					}
					for fid, fm := range m.followers {
						evs := drainFollowerQueue(fm)
						if isPaused() && len(evs) != 0 {
							t.Fatalf("step %d: follower %s mutated on compositionend while paused", step, fid)
						}
						if !isPaused() && !fm.failed && len(evs) != 1 {
							t.Fatalf("step %d: follower %s got %d events on compositionend, want 1", step, fid, len(evs))
						}
					}
					assertInvariants(step, "CompositionEnd")

				case 8:
					fids := []string{"f1", "f2", "f3"}
					fid := fids[rng.Intn(len(fids))]
					fm := m.followers[fid]
					fm.failed = true
					fm.worker.markFailed("disconnected")
					assertInvariants(step, "FollowerDisconnect")

				case 9:
					if rng.Intn(4) != 0 {
						break
					}
					svc.mu.Lock()
					svc.sess = nil
					svc.mu.Unlock()
					sess.mu.Lock()
					sess.tornDown = true
					sess.phase = syncStopped
					sess.cancel()
					sess.mu.Unlock()
					for _, fm := range m.followers {
						fm.worker.mu.Lock()
						fm.worker.failed = true
						fm.worker.mu.Unlock()
						fm.worker.queue.clear()
					}
					m.started = false
					assertInvariants(step, "Stop")
				}
			}
		})
	}
}
