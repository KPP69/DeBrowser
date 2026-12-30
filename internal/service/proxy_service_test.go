package service

// Tests for the redesigned proxy module: import parsing and
// failure cleanliness, the single binding relation, source
// lifecycle, and the launch gate. The core itself is covered
// by proxy_core_integration_test.go (real binary, env-gated).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

const testSubURL = "https://example.com/sub?token=TESTONLY"

const twoNodeYAML = `
proxies:
  - {name: NodeA, type: socks5, server: 127.0.0.1, port: 18101}
  - {name: NodeB, type: socks5, server: 127.0.0.1, port: 18102}
`

type proxyFixture struct {
	svc   *ProxyService
	db    *database.DB
	store *store.Store
}

func testProxyFixture(t *testing.T) *proxyFixture {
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
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := NewProxyService(db, cfg.Layout, slog.Default())
	return &proxyFixture{svc: svc, db: db, store: store.New(db)}
}

func (f *proxyFixture) makeInstance(t *testing.T, name string) model.Instance {
	t.Helper()
	inst, err := f.store.CreateInstance(context.Background(), model.Instance{
		Name: name, UserDataDir: "profiles/" + name, Status: model.StatusStopped,
	})
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}
	return inst
}

func (f *proxyFixture) stubFetch(body string, err error) {
	f.svc.fetchSubscription = func(ctx context.Context, rawURL string) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		return []byte(body), nil
	}
}

func (f *proxyFixture) addSubscriptionOK(t *testing.T) SourceView {
	t.Helper()
	f.stubFetch(twoNodeYAML, nil)
	view, err := f.svc.AddSubscriptionSource("op", "测试订阅", testSubURL)
	if err != nil {
		t.Fatalf("add subscription: %v", err)
	}
	return view
}

func (f *proxyFixture) nodeByName(t *testing.T, name string) NodeView {
	t.Helper()
	nodes, err := f.svc.ListNodes()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("node %q not found in %+v", name, nodes)
	return NodeView{}
}

// --- parsing ---

func TestParseProxyNodes(t *testing.T) {
	full := "mixed-port: 7890\nproxies:\n  - {name: A, type: ss, server: s.example.com, port: 8388, cipher: aes-128-gcm, password: pw}\nrules:\n  - MATCH,DIRECT\n"
	nodes, err := parseProxyNodes([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].name != "A" || nodes[0].cfg["cipher"] != "aes-128-gcm" {
		t.Fatalf("nodes = %+v, want the one ss node with its full definition", nodes)
	}
}

func TestParseProxyNodesRejections(t *testing.T) {
	cases := map[string]string{
		"not yaml":     "{{{{",
		"no proxies":   "mixed-port: 7890\nrules: []\n",
		"empty list":   "proxies: []\n",
		"missing type": "proxies:\n  - {name: A, server: 127.0.0.1, port: 1}\n",
		"missing name": "proxies:\n  - {type: socks5, server: 127.0.0.1, port: 1}\n",
		"uri list":     "ss://YWVzLTEyOC1nY206cHc@127.0.0.1:8388#A\nvmess://xyz\n",
	}
	for label, body := range cases {
		if _, err := parseProxyNodes([]byte(body)); err == nil {
			t.Errorf("%s: want a parse error", label)
		}
	}
	if _, err := parseProxyNodes([]byte(cases["uri list"])); err == nil || !strings.Contains(err.Error(), "URI") {
		t.Errorf("uri list: want the specific URI-format error, got %v", err)
	}
	dupNodes, err := parseProxyNodes([]byte("proxies:\n  - {name: A, type: socks5, server: 127.0.0.1, port: 1}\n  - {name: A, type: socks5, server: 127.0.0.1, port: 2}\n"))
	if err != nil || len(dupNodes) != 2 || dupNodes[0].name != "A" || dupNodes[1].name != "A (2)" {
		t.Errorf("dup names: want deterministic suffix [A, A (2)], got %+v err=%v", dupNodes, err)
	}
}

// --- subscription import ---

func TestAddSubscriptionFlow(t *testing.T) {
	f := testProxyFixture(t)
	view := f.addSubscriptionOK(t)
	if view.NodeCount != 2 || view.Kind != model.ProxySourceKindSubscription {
		t.Fatalf("view = %+v", view)
	}
	nodes, err := f.svc.ListNodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %+v, want 2", nodes)
	}
	for _, n := range nodes {
		if n.SourceName != "测试订阅" || n.Type != "socks5" {
			t.Fatalf("node view = %+v, want source name and type resolved", n)
		}
	}
	// The URL is stored in SQLite for cross-PC portability, and
	// tagged json:"-" so it never serializes into API responses.
	src, err := f.store.GetProxySource(context.Background(), view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if src.SubscriptionURL != testSubURL {
		t.Fatalf("subscription_url = %q, want %q", src.SubscriptionURL, testSubURL)
	}
	encoded, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "TESTONLY") {
		t.Fatalf("ProxySource JSON leaked subscription URL: %s", encoded)
	}
}

func TestAddSubscriptionFailuresLeaveNothing(t *testing.T) {
	f := testProxyFixture(t)
	// Download failure.
	f.stubFetch("", errors.New("network down"))
	if _, err := f.svc.AddSubscriptionSource("op", "坏订阅", testSubURL); err == nil {
		t.Fatal("want download failure")
	}
	// Parse failure.
	f.stubFetch("not a config at all {{{", nil)
	if _, err := f.svc.AddSubscriptionSource("op", "坏订阅", testSubURL); err == nil {
		t.Fatal("want parse failure")
	}
	// Invalid URL.
	if _, err := f.svc.AddSubscriptionSource("op", "坏订阅", "not-a-url"); err == nil {
		t.Fatal("want URL validation failure")
	}
	sources, err := f.svc.ListSources()
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 0 {
		t.Fatalf("failed imports must leave no source, got %+v", sources)
	}
}

// TestFetchSubscriptionErrorHasNoURL pins the privacy rule:
// subscription URLs (which usually carry a token) must never
// appear in errors — operation errors are recorded verbatim in
// the unified log.
func TestFetchSubscriptionErrorHasNoURL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := fetchSubscriptionHTTP(ctx, "https://127.0.0.1:1/sub?token=SECRETTOKEN")
	if err == nil {
		t.Fatal("want a connection failure")
	}
	if strings.Contains(err.Error(), "SECRETTOKEN") || strings.Contains(err.Error(), "/sub?") {
		t.Fatalf("fetch error leaks the subscription URL: %v", err)
	}
}

// --- node connectivity test ---

func TestTestNodesGuards(t *testing.T) {
	f := testProxyFixture(t)
	// Empty selection is a no-op, not an error.
	results, err := f.svc.TestNodes("op", nil)
	if err != nil || len(results) != 0 {
		t.Fatalf("empty test = %v, %v", results, err)
	}
	// Core stopped: a clear refusal, never a fake result.
	f.pickFile(t, twoNodeYAML)
	view, err := f.svc.AddFileSource("op", "本地配置")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := f.svc.ListNodes()
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %v, %v", nodes, err)
	}
	_ = view
	if _, err := f.svc.TestNodes("op", []string{nodes[0].ID}); err == nil ||
		!strings.Contains(err.Error(), "未启动") {
		t.Fatalf("want core-not-running error, got %v", err)
	}
}

func runNodeDelayTests(nodeIDs []string, indexes []int, delay func(ctx context.Context, coreName string) (int, error), results []NodeTestResultView) {
	positions := make(map[string][]int, len(indexes))
	unique := make([]string, 0, len(indexes))
	for _, idx := range indexes {
		id := nodeIDs[idx]
		if _, seen := positions[id]; !seen {
			unique = append(unique, id)
		}
		positions[id] = append(positions[id], idx)
	}
	if len(unique) == 0 {
		return
	}
	runNodeDelayWorkerPool(context.Background(), unique, positions, delay, results)
}

func TestRunNodeDelayTests(t *testing.T) {
	ids := []string{"a", "b", "c"}
	results := make([]NodeTestResultView, len(ids))
	for i, id := range ids {
		results[i].NodeID = id
	}
	delay := func(_ context.Context, coreName string) (int, error) {
		if coreName == "n-b" {
			return 0, errors.New("timeout")
		}
		return 42, nil
	}
	runNodeDelayTests(ids, []int{0, 1, 2}, delay, results)
	if !results[0].OK || results[0].DelayMs != 42 {
		t.Fatalf("node a = %+v", results[0])
	}
	if results[1].OK {
		t.Fatalf("node b must be not-OK: %+v", results[1])
	}
	if !results[2].OK || results[2].DelayMs != 42 {
		t.Fatalf("node c = %+v", results[2])
	}
}

// --- file reimport (local source update) ---

const reimportYAML = `
proxies:
  - {name: NodeC, type: socks5, server: 127.0.0.1, port: 18103}
`

func TestReimportFileSourceReplacesNodes(t *testing.T) {
	f := testProxyFixture(t)
	f.pickFile(t, twoNodeYAML)
	view, err := f.svc.AddFileSource("op", "本地配置")
	if err != nil {
		t.Fatal(err)
	}
	f.pickFile(t, reimportYAML)
	got, err := f.svc.ReimportFileSource("op", view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeCount != 1 {
		t.Fatalf("view = %+v", got)
	}
	nodes, err := f.svc.ListNodes()
	if err != nil || len(nodes) != 1 || nodes[0].Name != "NodeC" {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	// The stored copy now holds the new content.
	src, err := f.store.GetProxySource(context.Background(), view.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(f.svc.sourcesDir(), src.FileName))
	if err != nil || !strings.Contains(string(raw), "NodeC") {
		t.Fatalf("stored copy not refreshed: %v", err)
	}
}

func TestReimportFileSourceFailuresKeepNodes(t *testing.T) {
	f := testProxyFixture(t)
	f.pickFile(t, twoNodeYAML)
	view, err := f.svc.AddFileSource("op", "本地配置")
	if err != nil {
		t.Fatal(err)
	}
	// Invalid new file: old nodes stay.
	f.pickFile(t, "proxies: []\n")
	if _, err := f.svc.ReimportFileSource("op", view.ID); err == nil {
		t.Fatal("want parse failure")
	}
	// Picker cancelled: old nodes stay.
	f.svc.SourceFilePicker = func() (string, error) { return "", nil }
	if _, err := f.svc.ReimportFileSource("op", view.ID); err == nil {
		t.Fatal("want cancel error")
	}
	nodes, err := f.svc.ListNodes()
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes must be untouched: %+v, %v", nodes, err)
	}
	// Subscriptions cannot be reimported from a file.
	sub := f.addSubscriptionOK(t)
	if _, err := f.svc.ReimportFileSource("op", sub.ID); err == nil {
		t.Fatal("want kind error for subscription")
	}
}

// --- file import ---

func (f *proxyFixture) pickFile(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nodes.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f.svc.SourceFilePicker = func() (string, error) { return path, nil }
}

func TestAddFileSourceFlow(t *testing.T) {
	f := testProxyFixture(t)
	f.pickFile(t, twoNodeYAML)
	view, err := f.svc.AddFileSource("op", "本地配置")
	if err != nil {
		t.Fatal(err)
	}
	if view.NodeCount != 2 || view.Kind != model.ProxySourceKindFile {
		t.Fatalf("view = %+v", view)
	}
	// DeBrowser's own copy exists under the core directory.
	src, err := f.store.GetProxySource(context.Background(), view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.svc.sourcesDir(), src.FileName)); err != nil {
		t.Fatalf("stored copy missing: %v", err)
	}
}

func TestAddFileSourceParseFailureLeavesNothing(t *testing.T) {
	f := testProxyFixture(t)
	f.pickFile(t, "proxies: []\n")
	if _, err := f.svc.AddFileSource("op", "空配置"); err == nil {
		t.Fatal("want parse failure")
	}
	sources, err := f.svc.ListSources()
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 0 {
		t.Fatalf("sources = %+v, want none", sources)
	}
	entries, _ := os.ReadDir(f.svc.sourcesDir())
	if len(entries) != 0 {
		t.Fatalf("no file copy may remain after a failed import, got %v", entries)
	}
}

// --- bindings: the single relation ---

func TestBindingLifecycle(t *testing.T) {
	f := testProxyFixture(t)
	src := f.addSubscriptionOK(t)
	_ = src
	instA := f.makeInstance(t, "甲")
	instB := f.makeInstance(t, "乙")
	nodeA := f.nodeByName(t, "NodeA")
	nodeB := f.nodeByName(t, "NodeB")

	bvA, err := f.svc.SetBinding("op", instA.ID, nodeA.ID)
	if err != nil {
		t.Fatal(err)
	}
	bvB, err := f.svc.SetBinding("op", instB.ID, nodeB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bvA.ListenPort == bvB.ListenPort || bvA.ListenPort < 21001 {
		t.Fatalf("ports = %d/%d, want distinct allocations from the base", bvA.ListenPort, bvB.ListenPort)
	}
	// Moving A to NodeB keeps A's port (the listener stays; only
	// its target changes).
	bvA2, err := f.svc.SetBinding("op", instA.ID, nodeB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bvA2.ListenPort != bvA.ListenPort || bvA2.NodeName != "NodeB" {
		t.Fatalf("rebind = %+v, want same port, new node", bvA2)
	}
	// Two instances may share one node.
	bindings, err := f.svc.ListBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 2 {
		t.Fatalf("bindings = %+v, want 2", bindings)
	}
	// Clearing removes exactly that binding.
	if err := f.svc.ClearBinding("op", instA.ID); err != nil {
		t.Fatal(err)
	}
	bindings, err = f.svc.ListBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].InstanceID != instB.ID {
		t.Fatalf("bindings after clear = %+v", bindings)
	}
	// Clearing again is a no-op, and unknown ids are errors.
	if err := f.svc.ClearBinding("op", instA.ID); err != nil {
		t.Fatalf("clearing an unbound instance must be a no-op: %v", err)
	}
	if _, err := f.svc.SetBinding("op", "no-such-instance", nodeA.ID); err == nil {
		t.Fatal("want an error for an unknown instance")
	}
	if _, err := f.svc.SetBinding("op", instB.ID, "no-such-node"); err == nil {
		t.Fatal("want an error for an unknown node")
	}
}

func TestSetBindingAbortsOnBindingReadError(t *testing.T) {
	f := testProxyFixture(t)
	f.addSubscriptionOK(t)
	inst := f.makeInstance(t, "甲")
	node := f.nodeByName(t, "NodeA")
	if _, err := f.svc.SetBinding("op", inst.ID, node.ID); err != nil {
		t.Fatal(err)
	}
	// Corrupt the recorded port (a REAL value the int scan
	// cannot convert) so the binding read fails with a
	// non-NotFound error: SetBinding must abort, not reallocate.
	if _, err := f.db.SQL().ExecContext(context.Background(),
		`UPDATE instance_proxy_bindings SET listen_port = 21001.5 WHERE instance_id = ?`, inst.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.SetBinding("op", inst.ID, node.ID)
	if err == nil || !strings.Contains(err.Error(), "读取实例现有代理绑定失败") {
		t.Fatalf("err = %v, want the binding-read abort", err)
	}
}

// --- launch gate ---

func TestProxyPortForInstanceGate(t *testing.T) {
	f := testProxyFixture(t)
	f.addSubscriptionOK(t)
	inst := f.makeInstance(t, "甲")
	node := f.nodeByName(t, "NodeA")
	// Unbound: direct.
	if port, err := f.svc.proxyPortForInstance(inst.ID); err != nil || port != 0 {
		t.Fatalf("unbound = (%d, %v), want (0, nil)", port, err)
	}
	// Bound but the core is not running: refuse, never direct.
	if _, err := f.svc.SetBinding("op", inst.ID, node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.proxyPortForInstance(inst.ID); err == nil || !strings.Contains(err.Error(), "代理核心未启动") {
		t.Fatalf("bound+stopped err = %v, want the core-not-running refusal", err)
	}
}

// --- source deletion & refresh ---

func TestDeleteSourceCascades(t *testing.T) {
	f := testProxyFixture(t)
	f.addSubscriptionOK(t)
	inst := f.makeInstance(t, "甲")
	node := f.nodeByName(t, "NodeA")
	bound, err := f.svc.SetBinding("op", inst.ID, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := f.svc.ListSources()
	if err := f.svc.DeleteSource("op", sources[0].ID); err != nil {
		t.Fatal(err)
	}
	if nodes, _ := f.svc.ListNodes(); len(nodes) != 0 {
		t.Fatalf("nodes after delete = %+v, want none", nodes)
	}
	// D4-P2-5 (ON DELETE SET NULL): deleting a source must preserve the
	// binding row with empty NodeID (invalid node) so the instance fails
	// closed instead of silently falling back to direct traffic.
	bindings, _ := f.svc.ListBindings()
	if len(bindings) != 1 || bindings[0].InstanceID != inst.ID || bindings[0].NodeID != "" || bindings[0].ListenPort != bound.ListenPort {
		t.Fatalf("bindings after delete = %+v, want preserved invalid binding on port %d", bindings, bound.ListenPort)
	}
	// The source row is gone too.
	src, err := f.store.GetProxySource(context.Background(), sources[0].ID)
	if err == nil {
		t.Fatalf("source row still present: %+v", src)
	}
	// And the launch gate refuses launch fail-closed (never silently direct).
	if port, err := f.svc.proxyPortForInstance(inst.ID); err == nil || port != 0 {
		t.Fatalf("after node deletion = (%d, %v), want fail-closed error", port, err)
	}
	// Regenerated config.yaml must omit the invalidated listener and never emit proxy: "n_".
	cfgBytes, err := os.ReadFile(f.svc.configPath())
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	cfgText := string(cfgBytes)
	if strings.Contains(cfgText, `proxy: "n_"`) || strings.Contains(cfgText, fmt.Sprintf(`"inst-%d"`, bound.ListenPort)) {
		t.Fatalf("config.yaml emitted listener for invalidated binding:\n%s", cfgText)
	}
}

func TestRefreshSourceReplacesNodes(t *testing.T) {
	f := testProxyFixture(t)
	view := f.addSubscriptionOK(t)
	inst := f.makeInstance(t, "甲")
	nodeA := f.nodeByName(t, "NodeA")
	bound, err := f.svc.SetBinding("op", inst.ID, nodeA.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The refreshed subscription drops NodeA, keeps NodeB, adds NodeC.
	f.stubFetch("proxies:\n  - {name: NodeB, type: socks5, server: 127.0.0.1, port: 18102}\n  - {name: NodeC, type: socks5, server: 127.0.0.1, port: 18103}\n", nil)
	out, err := f.svc.RefreshSource("op", view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.NodeCount != 2 {
		t.Fatalf("refreshed count = %d, want 2", out.NodeCount)
	}
	// D4-P2-5 (ON DELETE SET NULL): binding to vanished NodeA stays present
	// with empty NodeID (fail-closed) and keeps its listener port.
	bindings, _ := f.svc.ListBindings()
	if len(bindings) != 1 || bindings[0].InstanceID != inst.ID || bindings[0].NodeID != "" || bindings[0].ListenPort != bound.ListenPort {
		t.Fatalf("bindings after refresh = %+v, want preserved invalid binding on port %d", bindings, bound.ListenPort)
	}
	cfgBytes, err := os.ReadFile(f.svc.configPath())
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	cfgText := string(cfgBytes)
	if strings.Contains(cfgText, `proxy: "n_"`) || strings.Contains(cfgText, fmt.Sprintf(`"inst-%d"`, bound.ListenPort)) {
		t.Fatalf("config.yaml emitted listener for invalidated binding after refresh:\n%s", cfgText)
	}
	// A failed refresh keeps the current nodes.
	f.stubFetch("", errors.New("network down"))
	if _, err := f.svc.RefreshSource("op", view.ID); err == nil {
		t.Fatal("want refresh failure")
	}
	if nodes, _ := f.svc.ListNodes(); len(nodes) != 2 {
		t.Fatalf("nodes after failed refresh = %+v, want the previous 2 kept", nodes)
	}
}

// TestRefreshSourcePreservesBindingsForSurvivingNodes pins the
// refresh contract: a node that still exists after the subscription
// refresh keeps its ID, so the instance bound to it stays bound (and
// keeps its listener port). Only nodes that vanished lose bindings.
func TestRefreshSourcePreservesBindingsForSurvivingNodes(t *testing.T) {
	f := testProxyFixture(t)
	view := f.addSubscriptionOK(t)
	inst := f.makeInstance(t, "丙")
	nodeA := f.nodeByName(t, "NodeA")
	binding, err := f.svc.SetBinding("op", inst.ID, nodeA.ID)
	if err != nil {
		t.Fatal(err)
	}
	// NodeA survives (changed server port), NodeB survives, NodeC is new.
	f.stubFetch("proxies:\n"+
		"  - {name: NodeA, type: socks5, server: 127.0.0.1, port: 18111}\n"+
		"  - {name: NodeB, type: socks5, server: 127.0.0.1, port: 18102}\n"+
		"  - {name: NodeC, type: socks5, server: 127.0.0.1, port: 18103}\n", nil)
	if _, err := f.svc.RefreshSource("op", view.ID); err != nil {
		t.Fatal(err)
	}
	nodes, err := f.svc.ListNodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 {
		t.Fatalf("nodes after refresh = %d, want 3", len(nodes))
	}
	after := f.nodeByName(t, "NodeA")
	if after.ID != nodeA.ID {
		t.Fatalf("NodeA id changed: %s -> %s", nodeA.ID, after.ID)
	}
	bindings, err := f.svc.ListBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].NodeID != nodeA.ID || bindings[0].ListenPort != binding.ListenPort {
		t.Fatalf("binding after refresh = %+v, want node %s on port %d", bindings, nodeA.ID, binding.ListenPort)
	}
}

// Node definitions are stored as portable plain JSON in SQLite (so
// the portable folder works across PCs), tagged json:"-" so they
// never serialize into API responses, and regenerated verbatim into
// the core config.
func TestNodeDefinitionsStoredAndRegenerated(t *testing.T) {
	f := testProxyFixture(t)
	yaml := "proxies:\n" +
		"  - {name: Sec, type: socks5, server: 127.0.0.1, port: 18101, username: user1, password: pass123}\n"
	f.stubFetch(yaml, nil)
	if _, err := f.svc.AddSubscriptionSource("op", "便携存储测试", testSubURL); err != nil {
		t.Fatal(err)
	}
	nodes, err := f.store.ListProxyNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 {
		t.Fatalf("nodes = %d, want 1", len(nodes))
	}
	if !strings.Contains(nodes[0].ConfigJSON, "pass123") {
		t.Fatalf("node definition missing expected password in SQLite: %s", nodes[0].ConfigJSON)
	}
	encoded, err := json.Marshal(nodes[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "pass123") {
		t.Fatalf("ProxyNode JSON leaked config_json: %s", encoded)
	}

	f.svc.mu.Lock()
	err = f.svc.regenerateLocked(context.Background())
	f.svc.mu.Unlock()
	if err != nil {
		t.Fatalf("regenerate: %v", err)
	}
	content, err := os.ReadFile(f.svc.configPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "pass123") {
		t.Fatal("generated core config lost the node password")
	}
}

// regenerateLocked bumps desiredGen and rewrites config.yaml while holding s.mu.
// Test helper simulating concurrent config edits.
func (s *ProxyService) regenerateLocked(ctx context.Context) error {
	if err := s.initCoreLocked(); err != nil {
		return err
	}
	secret := s.secret
	s.desiredGen++
	return s.writeConfigFile(ctx, secret)
}

func TestAuditR2_P1_StartCore_UnhealthyProbeRespectsShutdownAndStopping(t *testing.T) {
	f := testProxyFixture(t)
	startCalled := false
	f.svc.mu.Lock()
	f.svc.state = coreRunning
	f.svc.coreEpoch = 1
	f.svc.shuttingDown = false
	f.svc.startCoreFn = func(_ context.Context) error {
		startCalled = true
		return nil
	}
	f.svc.probeCoreFn = func() bool {
		f.svc.mu.Lock()
		f.svc.shuttingDown = true
		f.svc.mu.Unlock()
		return false
	}
	f.svc.mu.Unlock()

	if _, err := f.svc.startCore("", false); err == nil || !strings.Contains(err.Error(), "正在关闭") {
		t.Fatalf("expected shutdown error after unhealthy probe, got %v", err)
	}
	if startCalled {
		t.Fatal("startCore must not fall through to starting core during shutdown")
	}

	// Verify coreStopping observed after unhealthy probe is also respected.
	f.svc.mu.Lock()
	f.svc.shuttingDown = false
	f.svc.state = coreRunning
	f.svc.coreEpoch = 2
	f.svc.probeCoreFn = func() bool {
		f.svc.mu.Lock()
		f.svc.state = coreStopping
		f.svc.mu.Unlock()
		return false
	}
	f.svc.mu.Unlock()
	if _, err := f.svc.startCore("", false); !errors.Is(err, errCoreStopping) {
		t.Fatalf("expected errCoreStopping after unhealthy probe, got %v", err)
	}
	if startCalled {
		t.Fatal("startCore must not fall through to starting core while stopping")
	}

	// Verify GetCoreStatus reports coreStopping cleanly.
	f.svc.mu.Lock()
	f.svc.state = coreStopping
	f.svc.mu.Unlock()
	st := f.svc.GetCoreStatus()
	if st.Running || st.Starting || st.Message != "代理核心正在停止中" {
		t.Fatalf("expected coreStopping status message, got %+v", st)
	}

	// Verify RFC 2544 (198.18.0.0/15, Mihomo fake-ip) is blocked by subscription SSRF filter.
	if !isDisallowedSubscriptionIPWithLoopback(net.ParseIP("198.18.0.1"), false) {
		t.Fatal("expected 198.18.0.1 (RFC 2544) to be blocked by SSRF filter")
	}
	if !isDisallowedSubscriptionIPWithLoopback(net.ParseIP("198.19.255.254"), false) {
		t.Fatal("expected 198.19.255.254 (RFC 2544) to be blocked by SSRF filter")
	}
}
