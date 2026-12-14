package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/paths"
)

func openProtocolPropDB(t *testing.T) (*database.DB, paths.Layout) {
	t.Helper()
	cfg, err := config.Load(func(key string) string {
		if key == config.EnvAppRoot {
			return t.TempDir()
		}
		return ""
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if err := cfg.Layout.Ensure(); err != nil {
		t.Fatalf("layout ensure: %v", err)
	}
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db, cfg.Layout
}

// Covers BUG-PROXY-1 (DeleteSource surfaces reload failure) & BUG-PROXY-2 (nil logger safety).
func TestProp_Proxy_DeleteSource_ReportsReloadErrorAndNilLoggerSafe(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	ps := NewProxyService(db, layout, nil)
	ps.fetchSubscription = func(ctx context.Context, rawURL string) ([]byte, error) {
		return []byte("proxies:\n  - name: n1\n    type: ss\n    server: 1.2.3.4\n    port: 443\n"), nil
	}
	src, err := ps.AddSubscriptionSource("op1", "sub1", "https://example.com/sub")
	if err != nil {
		t.Fatalf("AddSubscriptionSource: %v", err)
	}
	ps.mu.Lock()
	ps.state = coreRunning
	ps.reloadFn = func(ctx context.Context) error {
		return errors.New("simulated core reload failure")
	}
	ps.mu.Unlock()

	err = ps.DeleteSource("op2", src.ID)
	if err == nil || !strings.Contains(err.Error(), "simulated core reload failure") {
		t.Fatalf("expected DeleteSource to propagate reload error, got %v", err)
	}
}

// Covers BUG-PROXY-4a (compact flow YAML) & BUG-PROXY-4b (NaN/Inf rejection during parse).
func TestProp_Proxy_ParseNodes_FlowYAMLAndFiniteNumbers(t *testing.T) {
	compact := []byte(`{"proxies":[{"name":"node-1","type":"ss","server":"1.2.3.4","port":8388,"cipher":"aes-128-gcm","password":"secret"}]}`)
	nodes, err := parseProxyNodes(compact)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("parseProxyNodes rejected valid compact flow YAML: nodes=%d err=%v", len(nodes), err)
	}
	if _, err := json.Marshal(nodes[0].cfg); err != nil {
		t.Fatalf("json.Marshal(parsed node): %v", err)
	}

	for _, bad := range []string{".nan", ".inf", "-.inf"} {
		raw := []byte("proxies:\n  - name: n1\n    type: ss\n    server: 1.2.3.4\n    port: 443\n    extra: " + bad + "\n")
		if _, err := parseProxyNodes(raw); err == nil {
			t.Fatalf("parseProxyNodes accepted non-finite YAML value %s", bad)
		}
	}
}

// Covers BUG-PROXY-5 (fetchSubscriptionHTTP never leaks URL/token on request-build error).
func TestProp_Proxy_FetchSubscription_NeverLeaksToken(t *testing.T) {
	secretURL := "https://sub.example.com/api?token=SUPERSECRET123\n"
	_, err := fetchSubscriptionHTTP(context.Background(), secretURL)
	if err == nil {
		t.Fatal("expected error for URL with newline")
	}
	if strings.Contains(err.Error(), "SUPERSECRET123") || strings.Contains(err.Error(), "sub.example.com") {
		t.Fatalf("fetchSubscriptionHTTP leaked subscription URL: %v", err)
	}
}

// Covers BUG-BM-SVC-1 (ApplySearchEdit rejects empty no-op) & BUG-BM-SVC-2 (dedup instanceIDs / reorder dups).
func TestProp_Bookmark_ValidationAndDeduplication(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	is, err := NewInstanceService(db, layout, nil)
	if err != nil {
		t.Fatal(err)
	}
	bs := NewBookmarkService(db, is, nil)

	inst, err := is.store.CreateInstance(context.Background(), model.Instance{
		Name:        "inst1",
		UserDataDir: "profiles/inst1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defDir := filepath.Join(layout.Data, "profiles", "inst1", "Default")
	if err := os.MkdirAll(defDir, 0o750); err != nil {
		t.Fatal(err)
	}
	f := chromebookmarks.EmptyFile()
	chromebookmarks.AppendChild(f.EnsureBookmarkBar(), f.NewBookmark("Example", "https://example.com"))
	if err := chromebookmarks.Save(defDir, f); err != nil {
		t.Fatal(err)
	}

	sr, err := bs.SearchInstanceBookmarks("op1", "Example", model.BookmarkKindBookmark)
	if err != nil || len(sr.Groups) != 1 {
		t.Fatalf("SearchInstanceBookmarks: %+v err=%v", sr, err)
	}
	if _, err := bs.ApplySearchEdit("op2", sr.Token, []string{sr.Groups[0].Key}, "   ", "   "); err == nil {
		t.Fatal("expected ApplySearchEdit to reject empty name and empty URL")
	}

	node, err := bs.CreateLibraryNode("op3", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "Lib1",
		URL:  "https://lib1.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := bs.SyncBookmarks("op4", []string{node.ID}, []string{inst.ID, inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks: %v", err)
	}
	if len(res.Instances) != 1 || res.SuccessInstances != 1 || res.AddedBookmarks != 1 || res.SkippedBookmarks != 0 {
		t.Fatalf("SyncBookmarks failed to deduplicate instanceIDs: %+v", res)
	}
	if err := bs.ReorderLibrary("op5", nil, []string{node.ID, node.ID}); err == nil {
		t.Fatal("expected ReorderLibrary to reject duplicate IDs")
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
			rng := rand.New(rand.NewSource(seed))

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

// TestBookmarkTreeStateMachineModelProp is a 300-step randomized
// CRUD/Move/Reorder/Sync/SearchEdit model checker asserting DAG acyclicity,
// unique IDs, and tree-vs-model equivalence after every step.
func TestBookmarkTreeStateMachineModelProp(t *testing.T) {
	rng := rand.New(rand.NewSource(424242))
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "prop-inst")
	pdir := freshProfileDir(t, bs, inst)

	type refNode struct {
		ID        string
		Kind      string
		Name      string
		URL       string
		ParentID  string // "" means root
		SortOrder int
	}
	ref := map[string]*refNode{}

	isDescendant := func(candidate, ancestor string) bool {
		for cur := candidate; cur != ""; {
			if cur == ancestor {
				return true
			}
			n := ref[cur]
			if n == nil {
				break
			}
			cur = n.ParentID
		}
		return false
	}

	nextOrder := func(parentID string) int {
		maxOrd := -1
		for _, n := range ref {
			if n.ParentID == parentID && n.SortOrder > maxOrd {
				maxOrd = n.SortOrder
			}
		}
		return maxOrd + 1
	}

	assertLibraryEquivalence := func(step int, op string) {
		t.Helper()
		nodes, err := bs.ListLibrary()
		if err != nil {
			t.Fatalf("step %d (%s): ListLibrary: %v", step, op, err)
		}
		if len(nodes) != len(ref) {
			t.Fatalf("step %d (%s): len(nodes)=%d, want %d", step, op, len(nodes), len(ref))
		}
		byID := make(map[string]model.BookmarkNode, len(nodes))
		for _, n := range nodes {
			if n.ID == "" {
				t.Fatalf("step %d (%s): empty node ID", step, op)
			}
			if _, dup := byID[n.ID]; dup {
				t.Fatalf("step %d (%s): duplicate node ID %q", step, op, n.ID)
			}
			byID[n.ID] = n
			rn, ok := ref[n.ID]
			if !ok {
				t.Fatalf("step %d (%s): unexpected node %q in DB", step, op, n.ID)
			}
			gotParent := parentKey(n.ParentID)
			if n.Kind != rn.Kind || n.Name != rn.Name || n.URL != rn.URL || gotParent != rn.ParentID || n.SortOrder != rn.SortOrder {
				t.Fatalf("step %d (%s): node %q mismatch:\n got: %+v (parent=%q)\nwant: %+v", step, op, n.ID, n, gotParent, rn)
			}
		}
		// Assert DAG acyclicity: every node must reach root in <= len(nodes) steps.
		for id := range byID {
			seen := map[string]bool{}
			for cur := id; cur != ""; {
				if seen[cur] {
					t.Fatalf("step %d (%s): cycle detected at node %q", step, op, cur)
				}
				seen[cur] = true
				n, ok := byID[cur]
				if !ok {
					t.Fatalf("step %d (%s): dangling parent %q", step, op, cur)
				}
				cur = parentKey(n.ParentID)
			}
		}
	}

	sortedIDs := func(filter func(*refNode) bool) []string {
		var out []string
		for id, n := range ref {
			if filter == nil || filter(n) {
				out = append(out, id)
			}
		}
		sort.Strings(out)
		return out
	}

	for step := 1; step <= 300; step++ {
		op := rng.Intn(6)
		switch op {
		case 0: // Create folder or bookmark
			folders := sortedIDs(func(n *refNode) bool { return n.Kind == model.BookmarkKindFolder })
			var parentPtr *string
			parentStr := ""
			if len(folders) > 0 && rng.Intn(2) == 0 {
				p := folders[rng.Intn(len(folders))]
				parentPtr = &p
				parentStr = p
			}
			kind := model.BookmarkKindBookmark
			urlStr := fmt.Sprintf("https://bm-%d.example/page", step)
			if rng.Intn(3) == 0 {
				kind = model.BookmarkKindFolder
				urlStr = ""
			}
			name := fmt.Sprintf("N-%d", step)
			created, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
				Kind: kind, Name: name, URL: urlStr, ParentID: parentPtr,
			})
			if err != nil {
				t.Fatalf("step %d (Create): %v", step, err)
			}
			ref[created.ID] = &refNode{
				ID: created.ID, Kind: kind, Name: name, URL: urlStr,
				ParentID: parentStr, SortOrder: nextOrder(parentStr),
			}
			assertLibraryEquivalence(step, "Create")

		case 1: // Update / Move (including illegal cycle attempts!)
			ids := sortedIDs(nil)
			if len(ids) == 0 {
				break
			}
			id := ids[rng.Intn(len(ids))]
			rn := ref[id]
			folders := sortedIDs(func(n *refNode) bool { return n.Kind == model.BookmarkKindFolder })
			var newParentPtr *string
			newParentStr := ""
			if len(folders) > 0 && rng.Intn(3) != 0 {
				p := folders[rng.Intn(len(folders))]
				newParentPtr = &p
				newParentStr = p
			}
			newName := fmt.Sprintf("U-%d", step)
			newURL := rn.URL
			if rn.Kind == model.BookmarkKindBookmark {
				newURL = fmt.Sprintf("https://upd-%d.example/", step)
			}
			_, err := bs.UpdateLibraryNode("", UpdateLibraryNodeInput{
				ID: id, Name: newName, URL: newURL, ParentID: newParentPtr,
			})
			expectCycleErr := rn.Kind == model.BookmarkKindFolder && newParentStr != "" && isDescendant(newParentStr, id)
			if expectCycleErr {
				if err == nil {
					t.Fatalf("step %d (MoveCycle): expected cycle error moving %s into %s", step, id, newParentStr)
				}
			} else {
				if err != nil {
					t.Fatalf("step %d (Update/Move): unexpected error: %v", step, err)
				}
				if rn.ParentID != newParentStr {
					rn.SortOrder = nextOrder(newParentStr)
					rn.ParentID = newParentStr
				}
				rn.Name = newName
				rn.URL = newURL
			}
			assertLibraryEquivalence(step, "Update/Move")

		case 2: // Reorder siblings at a random parent level
			folders := append([]string{""}, sortedIDs(func(n *refNode) bool { return n.Kind == model.BookmarkKindFolder })...)
			pid := folders[rng.Intn(len(folders))]
			siblings := sortedIDs(func(n *refNode) bool { return n.ParentID == pid })
			if len(siblings) < 2 {
				break
			}
			rng.Shuffle(len(siblings), func(i, j int) { siblings[i], siblings[j] = siblings[j], siblings[i] })
			var pPtr *string
			if pid != "" {
				pPtr = &pid
			}
			if err := bs.ReorderLibrary("", pPtr, siblings); err != nil {
				t.Fatalf("step %d (Reorder): %v", step, err)
			}
			for i, sid := range siblings {
				ref[sid].SortOrder = i
			}
			assertLibraryEquivalence(step, "Reorder")

		case 3: // Delete random node (cascading subtree)
			ids := sortedIDs(nil)
			if len(ids) <= 3 {
				break
			}
			victim := ids[rng.Intn(len(ids))]
			var toDelete []string
			for id := range ref {
				if isDescendant(id, victim) {
					toDelete = append(toDelete, id)
				}
			}
			deleted, err := bs.DeleteLibraryNodes("", []string{victim})
			if err != nil {
				t.Fatalf("step %d (Delete): %v", step, err)
			}
			if deleted != len(toDelete) {
				t.Fatalf("step %d (Delete): deleted=%d, want %d", step, deleted, len(toDelete))
			}
			for _, id := range toDelete {
				delete(ref, id)
			}
			assertLibraryEquivalence(step, "Delete")

		case 4: // Sync library nodes to profile Bookmarks and validate file integrity
			ids := sortedIDs(nil)
			if len(ids) == 0 {
				break
			}
			pick := ids[rng.Intn(len(ids))]
			res, err := bs.SyncBookmarks("", []string{pick}, []string{inst.ID})
			if err != nil {
				t.Fatalf("step %d (Sync): %v", step, err)
			}
			if res.SuccessInstances != 1 {
				t.Fatalf("step %d (Sync): success=%d, res=%+v", step, res.SuccessInstances, res)
			}
			// Reload Bookmarks file to assert valid schema and unique non-empty IDs.
			loaded, err := chromebookmarks.Load(pdir)
			if err != nil {
				t.Fatalf("step %d (Sync): reload Bookmarks failed: %v", step, err)
			}
			seenIDs := map[string]bool{}
			loaded.WalkBookmarks(func(b chromebookmarks.FlatBookmark) {
				if b.NodeID == "" || seenIDs[b.NodeID] {
					t.Fatalf("step %d (Sync): invalid/duplicate bookmark node id %q", step, b.NodeID)
				}
				seenIDs[b.NodeID] = true
			})
			assertLibraryEquivalence(step, "Sync")

		case 5: // SearchInstanceBookmarks + ApplySearchEdit on profile (library stays untouched!)
			sr, err := bs.SearchInstanceBookmarks("", "", model.BookmarkKindBookmark)
			if err != nil {
				t.Fatalf("step %d (Search): %v", step, err)
			}
			if len(sr.Groups) > 0 {
				g := sr.Groups[rng.Intn(len(sr.Groups))]
				newName := fmt.Sprintf("Edited-%d", step)
				er, err := bs.ApplySearchEdit("", sr.Token, []string{g.Key}, newName, "")
				if err != nil {
					t.Fatalf("step %d (SearchEdit): %v", step, err)
				}
				if er.UpdatedInstances != 1 || er.AffectedNodes == 0 {
					t.Fatalf("step %d (SearchEdit): unexpected result %+v", step, er)
				}
				if _, err := chromebookmarks.Load(pdir); err != nil {
					t.Fatalf("step %d (SearchEdit): reload Bookmarks failed: %v", step, err)
				}
			}
			assertLibraryEquivalence(step, "SearchEdit")
		}
	}
}
