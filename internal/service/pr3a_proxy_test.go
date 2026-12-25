package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

func TestPR3A_StartCoreRollbackOnPostStartReloadFailure(t *testing.T) {
	fx := testProxyFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})

	fx.svc.startCoreFn = func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	}
	fx.svc.reloadFn = func(ctx context.Context) error {
		return errors.New("post-start reload failed")
	}

	done := make(chan error, 1)
	go func() {
		_, err := fx.svc.StartCore("op-rollback")
		done <- err
	}()

	<-started
	// Mutate desiredGen during startup so post-start reload triggers.
	fx.svc.mu.Lock()
	fx.svc.desiredGen++
	fx.svc.mu.Unlock()
	close(release)

	// D4-P1-7: StartCore must fail and roll back to stopped on post-start reload failure.
	if err := <-done; err == nil || !strings.Contains(err.Error(), "post-start reload failed") {
		t.Fatalf("D4-P1-7: StartCore err = %v, want post-start reload error", err)
	}
	if st := fx.svc.GetCoreStatus(); st.Running || st.Starting {
		t.Fatalf("D4-P1-7: expected core rolled back to stopped, got %+v", st)
	}
}

func TestPR3A_ProxyPortForInstanceFailsClosedWhenAppliedBehindDesired(t *testing.T) {
	fx := testProxyFixture(t)
	fx.addSubscriptionOK(t)
	inst := fx.makeInstance(t, "stale-cfg")
	nodeA := fx.nodeByName(t, "NodeA")
	nodeB := fx.nodeByName(t, "NodeB")
	if _, err := fx.svc.SetBinding("op-b1", inst.ID, nodeA.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate running core at current generation.
	fx.svc.startCoreFn = func(context.Context) error { return nil }
	if _, err := fx.svc.StartCore("op-start"); err != nil {
		t.Fatal(err)
	}
	// Inject reload failure on rebind -> appliedGen stays behind desiredGen.
	fx.svc.reloadFn = func(context.Context) error {
		return errors.New("reload boom")
	}
	if _, err := fx.svc.SetBinding("op-b2", inst.ID, nodeB.ID); err == nil {
		t.Fatal("expected SetBinding to surface reload error")
	}
	// D4-P1-1: launch gate must fail closed because appliedGen != desiredGen!
	if port, err := fx.svc.proxyPortForInstance(inst.ID); err == nil || port != 0 {
		t.Fatalf("D4-P1-1: proxyPortForInstance = (%d, %v), want fail-closed error when appliedGen < desiredGen", port, err)
	}
}

func TestPR3A_EphemeralSecretNotPersistedAndRemovesLegacyFile(t *testing.T) {
	fx := testProxyFixture(t)
	legacyPath := filepath.Join(fx.svc.layout.Mihomo, "controller-secret.txt")
	if err := os.MkdirAll(fx.svc.layout.Mihomo, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte("legacy-static-secret-123456"), 0o600); err != nil {
		t.Fatal(err)
	}

	fx.svc.startCoreFn = func(context.Context) error { return nil }
	if _, err := fx.svc.StartCore("op-sec1"); err != nil {
		t.Fatal(err)
	}
	fx.svc.mu.Lock()
	sec1 := fx.svc.secret
	fx.svc.mu.Unlock()
	if len(sec1) < 32 || sec1 == "legacy-static-secret-123456" {
		t.Fatalf("D4-P2-7: expected fresh 256-bit ephemeral secret, got len=%d", len(sec1))
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("D4-P2-7: legacy controller-secret.txt was not removed (err=%v)", err)
	}
	if _, err := fx.svc.StopCore("op-stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.StartCore("op-sec2"); err != nil {
		t.Fatal(err)
	}
	fx.svc.mu.Lock()
	sec2 := fx.svc.secret
	fx.svc.mu.Unlock()
	if sec2 == sec1 || len(sec2) < 32 {
		t.Fatalf("D4-P2-7: expected rotated secret on second StartCore (same=%v)", sec2 == sec1)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("D4-P2-7: controller-secret.txt should never be written on disk")
	}
}

func TestPR3A_WithInstanceAtRestBlocksRunningMutations(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		if key == config.EnvAppRoot {
			return t.TempDir()
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	shared := store.New(db)
	t.Cleanup(func() { _ = shared.Close() })

	instSvc, err := NewInstanceServiceWithStore(shared, cfg.Layout, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	proxySvc := NewProxyServiceWithStore(shared, cfg.Layout, slog.Default())
	WireProxy(instSvc, proxySvc)

	proxySvc.fetchSubscription = func(context.Context, string) ([]byte, error) {
		return []byte(twoNodeYAML), nil
	}
	src, err := proxySvc.AddSubscriptionSource("op", "sub", testSubURL)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := proxySvc.ListNodes()
	if err != nil || len(nodes) < 2 {
		t.Fatalf("ListNodes = %v, %v", nodes, err)
	}

	inst, err := shared.CreateInstance(context.Background(), model.Instance{
		Name: "busy-proxy", UserDataDir: "profiles/busy-proxy", Status: model.StatusStopped,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proxySvc.SetBinding("op", inst.ID, nodes[0].ID); err != nil {
		t.Fatalf("SetBinding while stopped: %v", err)
	}

	// Mark instance running in memory (transient/proc) -> ALL proxy mutations must fail closed!
	instSvc.rtMu.Lock()
	instSvc.transient[inst.ID] = model.StatusStarting
	instSvc.rtMu.Unlock()

	if _, err := proxySvc.SetBinding("op", inst.ID, nodes[1].ID); err == nil {
		t.Error("D4-P1-6: SetBinding succeeded while instance is starting")
	}
	if err := proxySvc.ClearBinding("op", inst.ID); err == nil {
		t.Error("D4-P1-6: ClearBinding succeeded while instance is starting")
	}
	if err := proxySvc.DeleteSource("op", src.ID); err == nil {
		t.Error("D4-P1-6: DeleteSource succeeded while bound instance is starting")
	}
	if _, err := proxySvc.RefreshSource("op", src.ID); err == nil {
		t.Error("D4-P1-6: RefreshSource succeeded while bound instance is starting")
	}

	// Once stopped again, mutations succeed cleanly.
	instSvc.rtMu.Lock()
	delete(instSvc.transient, inst.ID)
	instSvc.rtMu.Unlock()

	if err := proxySvc.ClearBinding("op", inst.ID); err != nil {
		t.Fatalf("ClearBinding after stop: %v", err)
	}
}

func TestPR3A_ReadBoundedSourceFileBlocksJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction test")
	}
	base := t.TempDir()
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "target.yaml")
	if err := os.WriteFile(secretFile, []byte(twoNodeYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(base, "junc")
	cmd := exec.Command("cmd", "/c", "mklink", "/J", junction, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("cmd", "/c", "rmdir", junction).Run()
	})

	if _, err := readBoundedSourceFile(filepath.Join(junction, "target.yaml"), proxyMaxSourceBytes); err == nil {
		t.Fatal("D4-P1-2: readBoundedSourceFile read through Windows junction")
	}
}

func TestPR3A_YAMLSecurityASTAliasBombAndAllowlist(t *testing.T) {
	// 1. YAML alias bomb (billion laughs) must be rejected at AST stage.
	bomb := `
a: &a ["lol", "lol", "lol"]
b: &b [*a, *a, *a]
proxies:
  - name: bomb
    type: ss
    server: 1.1.1.1
    port: 443
    extra: *b
`
	if _, err := parseProxyNodes([]byte(bomb)); err == nil || !strings.Contains(err.Error(), "别名") {
		t.Fatalf("D4-P2-3: YAML alias bomb not rejected: %v", err)
	}

	// 2. Built-in pseudo-outbound types must be rejected, while real Mihomo protocols (e.g. wireguard, hysteria, ssh, snell, mieru) are retained.
	for _, proto := range []string{"direct", "reject", "reject-drop", "pass", "compatible"} {
		body := fmt.Sprintf("proxies:\n  - {name: n1, type: %s, server: 1.1.1.1, port: 443}\n", proto)
		if _, err := parseProxyNodes([]byte(body)); err == nil {
			t.Errorf("D4-P1-3: pseudo-outbound type %q accepted", proto)
		}
	}

	// 3. Dangerous fields (top-level or nested) must be rejected; skip-cert-verify: true is allowed.
	for _, kv := range []string{
		`certificate: /etc/passwd`,
		`private-key: C:\Users\x\id_rsa`,
		`dialer-proxy: evil`,
		`interface-name: eth0`,
		`routing-mark: 123`,
		`ws-opts: {certificate: /etc/shadow}`,
	} {
		body := fmt.Sprintf("proxies:\n  - {name: n1, type: trojan, server: 1.1.1.1, port: 443, password: p, %s}\n", kv)
		if _, err := parseProxyNodes([]byte(body)); err == nil {
			t.Errorf("D4-P1-3: dangerous field %q accepted", kv)
		}
	}

	// 4. Controller loopback SSRF (including localhost., non-canonical IPv4, IPv6 zone) and cloud IMDS must be rejected.
	for _, target := range []string{
		`server: 127.0.0.1, port: 19097`,
		`server: localhost, port: 19097`,
		`server: localhost., port: 19097`,
		`server: 127.1, port: 19097`,
		`server: 0x7f000001, port: 19097`,
		`server: "::1", port: 19097`,
		`server: "fe80::1%eth0", port: 443`,
		`server: 169.254.169.254, port: 80`,
		`server: 100.100.100.200, port: 80`,
		`server: 1.1.1.1, port: 0`,
		`server: 1.1.1.1, port: 70000`,
	} {
		body := fmt.Sprintf("proxies:\n  - {name: n1, type: socks5, %s}\n", target)
		if _, err := parseProxyNodes([]byte(body)); err == nil {
			t.Errorf("D4-P1-3: blocked server/port %q accepted", target)
		}
	}

	// 5. All valid Mihomo protocol fields (including skip-cert-verify: true and custom/new protocols) survive,
	// while individual bad/pseudo entries in the same subscription are skipped cleanly and duplicate names auto-suffix.
	cleanYAML := `
proxies:
  - name: good
    type: vless
    server: proxy.example.com
    port: 443
    uuid: 00000000-0000-4000-8000-000000000001
    tls: true
    skip-cert-verify: true
    smux: {enabled: true}
  - name: good
    type: hysteria
    server: hy.example.com
    port: 8443
    auth-str: secret
  - name: broken-entry
    type: direct
    server: 1.1.1.1
    port: 443
`
	nodes, err := parseProxyNodes([]byte(cleanYAML))
	if err != nil || len(nodes) != 2 {
		t.Fatalf("all-protocol subscription import failed: nodes=%d err=%v", len(nodes), err)
	}
	if nodes[0].name != "good" || nodes[1].name != "good (2)" {
		t.Fatalf("duplicate disambiguation = [%q, %q], want [good, good (2)]", nodes[0].name, nodes[1].name)
	}
	if nodes[0].cfg["skip-cert-verify"] != true || nodes[0].cfg["smux"] == nil {
		t.Fatalf("protocol fields lost: %+v", nodes[0].cfg)
	}
}

func TestPR3A_TestNodesBoundedPoolDedupAndShutdown(t *testing.T) {
	fx := testProxyFixture(t)
	fx.addSubscriptionOK(t)
	nodes, err := fx.svc.ListNodes()
	if err != nil || len(nodes) != 2 {
		t.Fatal(err)
	}

	// 1. Oversized input rejected.
	tooMany := make([]string, proxyMaxNodes+1)
	if _, err := fx.svc.TestNodes("op-big", tooMany); err == nil {
		t.Fatal("D4-P1-8: TestNodes accepted >2000 nodeIDs")
	}

	// 2. Deduplication + bounded concurrency.
	fx.svc.startCoreFn = func(context.Context) error { return nil }
	if _, err := fx.svc.StartCore("op-start"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var active, maxActive atomic.Int32
	fx.svc.delayNode = func(ctx context.Context, coreName string) (int, error) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)
		calls.Add(1)
		time.Sleep(15 * time.Millisecond)
		return 42, nil
	}

	dupIDs := []string{nodes[0].ID, nodes[1].ID, nodes[0].ID, nodes[1].ID, nodes[0].ID}
	res, err := fx.svc.TestNodes("op-dedup", dupIDs)
	if err != nil {
		t.Fatalf("TestNodes: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("D4-P1-8: expected 2 deduplicated probes, got %d", calls.Load())
	}
	if len(res) != len(dupIDs) {
		t.Fatalf("results len = %d, want %d", len(res), len(dupIDs))
	}
	for i, r := range res {
		if !r.OK || r.DelayMs != 42 || r.NodeID != dupIDs[i] {
			t.Fatalf("result[%d] = %+v, want OK/42/%s", i, r, dupIDs[i])
		}
	}
	if maxActive.Load() > nodeTestConcurrency {
		t.Fatalf("D4-P1-8: concurrency exceeded %d: got %d", nodeTestConcurrency, maxActive.Load())
	}

	// 3. Shutdown cancels in-flight TestNodes promptly and drains bgWG.
	entered := make(chan struct{})
	fx.svc.delayNode = func(ctx context.Context, coreName string) (int, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return 0, ctx.Err()
	}
	done := make(chan struct{})
	go func() {
		_, _ = fx.svc.TestNodes("op-cancel", []string{nodes[0].ID})
		close(done)
	}()
	<-entered
	t0 := time.Now()
	if err := fx.svc.shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if elapsed := time.Since(t0); elapsed > 2*time.Second {
		t.Fatalf("D4-P1-8: shutdown stalled %v waiting on TestNodes", elapsed)
	}
	<-done
}

func TestPR3A_SharedStoreClosedOnceInShutdownServices(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		if key == config.EnvAppRoot {
			return t.TempDir()
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	shared := store.New(db)
	appSvc, err := NewAppService(cfg, db, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	instSvc, err := NewInstanceServiceWithStore(shared, cfg.Layout, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	browserSvc := NewBrowserServiceWithStore(shared, cfg.Layout, slog.Default())
	bookmarkSvc := NewBookmarkServiceWithStore(shared, instSvc, slog.Default())
	dataSvc := NewDataServiceWithStore(db, shared, nil, appSvc)
	proxySvc := NewProxyServiceWithStore(shared, cfg.Layout, slog.Default())
	syncSvc := NewSyncService(instSvc)

	// Shutting down proxySvc alone must NOT close shared store (other services still use it).
	if err := proxySvc.shutdown(); err != nil {
		t.Fatalf("proxySvc.shutdown: %v", err)
	}
	if _, err := shared.CountInstances(context.Background()); err != nil {
		t.Fatalf("NEW-P1-3: proxySvc.shutdown prematurely closed shared store: %v", err)
	}

	// ShutdownServices closes shared store once at the end.
	if err := ShutdownServices(slog.Default(), ShutdownTargets{
		Sync:     syncSvc,
		Proxy:    proxySvc,
		Instance: instSvc,
		Data:     dataSvc,
		Bookmark: bookmarkSvc,
		Browser:  browserSvc,
		App:      appSvc,
		Store:    shared,
	}); err != nil {
		t.Fatalf("ShutdownServices: %v", err)
	}
	if err := shared.WithTx(context.Background(), func(*store.Store) error { return nil }); err == nil {
		t.Fatal("expected shared store closed after ShutdownServices, got nil")
	}
}
