package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	w.recordButtonDown("FT-1", -1)
	w.recordButtonDown("FT-1", 5)
	w.recordButtonDown("FT-1", 99)
	w.mu.Lock()
	st := w.inputs["FT-1"]
	w.mu.Unlock()
	if st != nil && st.buttons != 0 {
		t.Fatalf("out-of-range mouse buttons leaked bitmask %b", st.buttons)
	}
}
