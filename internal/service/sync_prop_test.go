package service

import (
	"context"
	"fmt"
	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	mathrand "math/rand"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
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

// Covers BUG-SYNC-1 (concurrent ensureTarget creates at most 1 follower tab per masterTarget).
func TestProp_Sync_EnsureTarget_SingleFlightAndAtomicMapping(t *testing.T) {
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
	// Follow-up sequential call must reuse the recorded mapping without creating a second tab.
	ft2, err := w.ensureTarget(ctx, "M1", "https://example.com")
	if err != nil || ft2 != results[0] || fb.creates.Load() != 1 {
		t.Fatalf("follow-up ensureTarget = (%q, %v), creates=%d, want (%q, 1)", ft2, err, fb.creates.Load(), results[0])
	}
}

// Covers BUG-SYNC-2 (targetInfoChanged respects sess.live() and never resurrects destroyed targets).
func TestProp_Sync_TargetInfoChanged_RespectsPauseAndDestroy(t *testing.T) {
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

	// 1. Tracked target updated while PAUSED -> must NOT enqueue targetcreated.
	evCh <- map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{"targetId": "M_TRACKED", "type": "page", "url": "https://paused.example"},
		},
	}
	// Wait until targetURLs reflects the event before unpausing.
	deadline := time.Now().Add(2 * time.Second)
	for sess.targetURL("M_TRACKED") == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ev, ok := w.queue.pop(50 * time.Millisecond); ok {
		t.Fatalf("unexpected enqueued event while paused: %+v", ev)
	}
	// 2. Unknown/destroyed target updated while RUNNING -> must NOT resurrect targetURLs.
	sess.mu.Lock()
	sess.manualPaused = false
	sess.mu.Unlock()
	evCh <- map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{"targetId": "M_DESTROYED", "type": "page", "url": "https://zombie.example"},
		},
	}
	if ev, ok := w.queue.pop(150 * time.Millisecond); ok {
		t.Fatalf("unexpected enqueued event for destroyed target: %+v", ev)
	}
	if sess.hasTargetURL("M_DESTROYED") {
		t.Fatal("Target.targetInfoChanged resurrected destroyed target in sess.targetURLs")
	}
}

// Covers BUG-SYNC-3 (StartSync rejects empty/whitespace follower IDs).
func TestProp_Sync_StartSync_RejectsWhitespaceFollowerIDs(t *testing.T) {
	svc := NewSyncService(nil)
	for _, bad := range [][]string{{""}, {"   "}, {"f1", "\t"}} {
		if _, err := svc.start("m1", bad); err == nil {
			t.Fatalf("start(%v) expected error, got nil", bad)
		}
	}
}

// Covers BUG-SYNC-5 (composition dedup drops only immediate matching twin) & BUG-SYNC-7 (button bitmask bounds).
func TestProp_Sync_CompositionDedupAndButtonBounds(t *testing.T) {
	fb := newFakeBrowserCDP(t)
	followerClient, err := dialInstance(context.Background(), SyncRuntimeInfo{CDPPort: fb.port})
	if err != nil {
		t.Fatalf("dial follower: %v", err)
	}
	defer followerClient.Close()
	w := newFollowerWorker("f1", followerClient, nil)

	sess := &syncSession{
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{"f1": w},
	}

	// Matching immediate twin IS dropped once.
	sess.dispatch(PageEvent{Kind: "compositionend", Text: "你好"})
	sess.dispatch(PageEvent{Kind: "input", Text: "你好"})
	sess.dispatch(PageEvent{Kind: "input", Text: "你好"})

	// Non-matching input clears compPending so a subsequent matching input is NOT dropped.
	sess.dispatch(PageEvent{Kind: "compositionend", Text: "测试"})
	sess.dispatch(PageEvent{Kind: "input", Text: "其他"})
	sess.dispatch(PageEvent{Kind: "input", Text: "测试"})

	var got []string
	for {
		ev, ok := w.queue.tryPop()
		if !ok {
			break
		}
		got = append(got, ev.Kind+":"+ev.Text)
	}
	want := []string{"compositionend:你好", "input:你好", "compositionend:测试", "input:其他", "input:测试"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Out-of-range mouse buttons must never set unreleased bits in w.inputs.
	w.recordButton("FT-1", -1, true)
	w.recordButton("FT-1", 5, true)
	w.recordButton("FT-1", 99, true)
	w.mu.Lock()
	st := w.inputs["FT-1"]
	w.mu.Unlock()
	if st != nil && st.buttons != 0 {
		t.Fatalf("out-of-range mouse buttons leaked bitmask %b", st.buttons)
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
					// Assert 1-to-1 mapping invariant on worker.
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
				case 0: // TargetCreated (initially empty URL or known URL)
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

				case 1: // TargetInfoChanged (resolves empty URL -> offers target)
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

				case 2: // TargetDestroyed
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

				case 3: // ManualPause
					m.manualPaused = true
					sess.withPauseTransition(func() { sess.manualPaused = true })
					assertInvariants(step, "ManualPause")

				case 4: // Resume
					m.manualPaused = false
					sess.withPauseTransition(func() { sess.manualPaused = false })
					assertInvariants(step, "Resume")

				case 5: // SystemPause toggle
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

				case 6: // InputEvent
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

				case 7: // CompositionEnd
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

				case 8: // FollowerDisconnect
					fids := []string{"f1", "f2", "f3"}
					fid := fids[rng.Intn(len(fids))]
					fm := m.followers[fid]
					fm.failed = true
					fm.worker.markFailed("disconnected")
					assertInvariants(step, "FollowerDisconnect")

				case 9: // Stop (every ~20 steps on average)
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
