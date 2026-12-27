package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/store"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

// TestProxyStartStop_NonBlockingCancel verifies that StartCore runs its
// slow download/startup outside s.mu so GetCoreStatus stays fast and StopCore
// cancels an in-flight StartCore promptly.
func TestProxyStartStop_NonBlockingCancel(t *testing.T) {
	svc := testProxyFixture(t).svc
	started := make(chan struct{})
	svc.startCoreFn = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}

	startErrCh := make(chan error, 1)
	go func() {
		_, err := svc.StartCore("op-start")
		startErrCh <- err
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("StartCore did not enter startCoreFn")
	}

	t0 := time.Now()
	st := svc.GetCoreStatus()
	if elapsed := time.Since(t0); elapsed > 2*time.Second {
		t.Fatalf("GetCoreStatus blocked for %v during StartCore", elapsed)
	}
	if st.Running {
		t.Fatalf("expected Running=false while starting")
	}

	t1 := time.Now()
	if _, err := svc.StopCore("op-stop"); err != nil {
		t.Fatalf("StopCore returned error: %v", err)
	}
	if elapsed := time.Since(t1); elapsed > 2*time.Second {
		t.Fatalf("StopCore took %v to cancel StartCore", elapsed)
	}
	select {
	case err := <-startErrCh:
		if err == nil {
			t.Fatalf("expected cancelled StartCore to return error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("StartCore did not exit after StopCore")
	}
}

// TestProxyFetch_NoSilentTruncation verifies that HTTP subscription responses
// exceeding proxyMaxFetchedBytes return an explicit error rather than being
// silently truncated.
func TestProxyFetch_NoSilentTruncation(t *testing.T) {
	oversized := bytes.Repeat([]byte("a"), proxyMaxFetchedBytes+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(oversized)
	}))
	defer srv.Close()

	_, err := fetchSubscriptionHTTP(context.Background(), srv.URL)
	if err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected size-limit error for oversized subscription, got %v", err)
	}
}

// TestProxyReadBoundedSourceFile_RejectsOversized verifies that oversized local
// files are rejected by stat/limit check without reading unbounded bytes.
func TestProxyReadBoundedSourceFile_RejectsOversized(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.yaml")
	if err := os.WriteFile(p, bytes.Repeat([]byte("x"), 1025), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoundedSourceFile(p, 1024); err == nil {
		t.Fatalf("expected error for file exceeding limit")
	}
	data, err := readBoundedSourceFile(p, 2048)
	if err != nil || len(data) != 1025 {
		t.Fatalf("expected 1025 bytes, got len=%d err=%v", len(data), err)
	}
}

func TestAddSubscriptionDownloadDeadlineNotTruncatedByDBTimeout(t *testing.T) {
	fx := testProxyFixture(t)
	var gotRemaining time.Duration
	fx.svc.fetchSubscription = func(ctx context.Context, _ string) ([]byte, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Fatal("expected download context deadline")
		}
		gotRemaining = time.Until(dl)
		return []byte("proxies:\n  - {name: n1, type: ss, server: 1.1.1.1, port: 443, cipher: aes-128-gcm, password: p}\n"), nil
	}
	if _, err := fx.svc.AddSubscriptionSource("", "sub-dl", "https://example.com/sub.yaml"); err != nil {
		t.Fatalf("AddSubscriptionSource: %v", err)
	}
	if gotRemaining < 20*time.Second {
		t.Fatalf("download context deadline remaining = %v, want >= 20s (must not be truncated by 10s proxyDBCtx)", gotRemaining)
	}
}

func TestProxyStart_SuccessDoesNotSelfCancel(t *testing.T) {
	fx := testProxyFixture(t)
	fx.svc.startCoreFn = func(ctx context.Context) error {
		return nil
	}
	view, err := fx.svc.StartCore("op-start-ok")
	if err != nil {
		t.Fatalf("StartCore returned unexpected error: %v", err)
	}
	if !view.Running {
		t.Fatalf("expected CoreStatusView.Running=true, got %+v", view)
	}
}

// TestProxyStart_ReloadsWhenConfigMutatedDuringStart verifies that if sources
// or bindings change while StartCore is unlocked in mgr.Start, StartCore detects
// the configGen increment and triggers a post-start reload.
func TestProxyStart_ReloadsWhenConfigMutatedDuringStart(t *testing.T) {
	fx := testProxyFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	reloaded := 0

	fx.svc.startCoreFn = func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	}
	fx.svc.reloadFn = func(ctx context.Context) error {
		reloaded++
		return nil
	}

	done := make(chan error, 1)
	go func() {
		_, err := fx.svc.StartCore("op-start-gen")
		done <- err
	}()

	<-started
	st := fx.svc.GetCoreStatus()
	if !st.Starting || st.Running {
		t.Fatalf("expected Starting=true, Running=false during StartCore, got %+v", st)
	}
	fx.svc.mu.Lock()
	rctx, rcancel := proxyDBCtx()
	err := fx.svc.regenerateLocked(rctx)
	rcancel()
	fx.svc.mu.Unlock()
	if err != nil {
		t.Fatalf("regenerateLocked during start: %v", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("StartCore failed: %v", err)
	}
	if reloaded != 1 {
		t.Fatalf("expected 1 post-start reload after concurrent config mutation, got %d", reloaded)
	}
}

// TestProxyStart_ConcurrentStopRace verifies that if StopCore cancels StartCore
// right as startCoreFn returns nil, StartCore reports cancellation and leaves
// state stopped instead of coreRunning.
func TestProxyStart_ConcurrentStopRace(t *testing.T) {
	fx := testProxyFixture(t)
	entered := make(chan struct{})
	fx.svc.startCoreFn = func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return nil
	}

	startErrCh := make(chan error, 1)
	go func() {
		_, err := fx.svc.StartCore("op-start-race")
		startErrCh <- err
	}()

	<-entered
	if _, err := fx.svc.StopCore("op-stop-race"); err != nil {
		t.Fatalf("StopCore: %v", err)
	}
	if err := <-startErrCh; err == nil {
		t.Fatalf("expected StartCore to report cancellation error when StopCore raced nil return")
	} else if err.Error() != "代理核心启动已取消" {
		t.Fatalf("expected Chinese cancellation message, got %q", err.Error())
	}
	if st := fx.svc.GetCoreStatus(); st.Running || st.Starting {
		t.Fatalf("expected core stopped after StopCore race, got %+v", st)
	}
}

// Covers BUG-PROXY-1 (DeleteSource surfaces reload failure) & BUG-PROXY-2 (nil logger safety).
func TestProxy_DeleteSource_ReportsReloadErrorAndNilLoggerSafe(t *testing.T) {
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

// TestProxy_OnInstanceDeletedDuringStartCore_NoGhostListener reproduces the
// startup-window race where an instance is deleted while StartCore is unlocked
// inside mgr.Start (!Running() && state == coreStarting). onInstanceDeleted
// must advance configGen so StartCore reloads Mihomo and drops the ghost listener.
func TestProxy_OnInstanceDeletedDuringStartCore_NoGhostListener(t *testing.T) {
	fx := testProxyFixture(t)
	fx.addSubscriptionOK(t)
	node := fx.nodeByName(t, "NodeA")
	inst := fx.makeInstance(t, "ghost-inst")
	binding, err := fx.svc.SetBinding("op-bind", inst.ID, node.ID)
	if err != nil {
		t.Fatalf("SetBinding: %v", err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var reloads atomic.Int32
	var lastReloadConfig string

	fx.svc.startCoreFn = func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	}
	fx.svc.reloadFn = func(ctx context.Context) error {
		reloads.Add(1)
		data, rerr := os.ReadFile(fx.svc.configPath())
		if rerr != nil {
			return rerr
		}
		lastReloadConfig = string(data)
		return nil
	}

	done := make(chan error, 1)
	go func() {
		_, err := fx.svc.StartCore("op-start-ghost")
		done <- err
	}()

	<-started

	// Delete the instance in SQLite (cascades binding) and invoke the hook
	// during the StartCore window while manager.Running() is still false.
	if err := fx.store.DeleteInstance(context.Background(), inst.ID); err != nil {
		t.Fatalf("DeleteInstance: %v", err)
	}
	fx.svc.onInstanceDeleted(context.Background(), inst.ID)

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("StartCore failed: %v", err)
	}

	if got := reloads.Load(); got == 0 {
		t.Fatalf("expected post-start reload after instance deletion during StartCore, got reloads=%d (ghost listener left behind)", got)
	}
	portMarker := fmt.Sprintf("port: %d", binding.ListenPort)
	if strings.Contains(lastReloadConfig, portMarker) {
		t.Fatalf("ghost listener %q still present in reloaded config.yaml:\n%s", portMarker, lastReloadConfig)
	}
}

func TestProxyFetch_CheckRedirectRejectsDowngradeAndUnsafeTargets(t *testing.T) {
	httpsPrev, err := http.NewRequest(http.MethodGet, "https://example.com/sub.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	httpNext, err := http.NewRequest(http.MethodGet, "http://example.com/sub.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSubscriptionRedirect(httpNext, []*http.Request{httpsPrev}); err == nil {
		t.Fatal("expected HTTPS -> HTTP redirect downgrade to be rejected")
	}

	ftpNext, err := http.NewRequest(http.MethodGet, "ftp://example.com/sub.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSubscriptionRedirect(ftpNext, []*http.Request{httpsPrev}); err == nil {
		t.Fatal("expected non-http(s) redirect target to be rejected")
	}

	tooMany := make([]*http.Request, proxyMaxRedirects)
	for i := range tooMany {
		tooMany[i] = httpsPrev
	}
	httpsNext, err := http.NewRequest(http.MethodGet, "https://example.com/next.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSubscriptionRedirect(httpsNext, tooMany); err == nil {
		t.Fatal("expected >10 redirects to be rejected")
	}
}

func TestProxyFetch_RejectsLoopbackPrivateAndLinkLocalIP(t *testing.T) {
	// Loopback (127.0.0.1 / ::1) and Fake-IP (198.18.0.0/15) are intentionally
	// allowed so local subscription converters and TUN/Fake-IP proxies work;
	// RFC1918 private LAN, link-local, IMDS, unspecified, and reserved ranges
	// remain fail-closed.
	targets := []string{
		"http://0.0.0.0/sub.yaml",
		"http://0.1.2.3/sub.yaml",
		"http://[::ffff:0.1.2.3]/sub.yaml",
		"http://[::]/sub.yaml",
		"http://10.0.0.1/sub.yaml",
		"http://100.64.0.1/sub.yaml",
		"http://100.100.100.200/latest/meta-data/",
		"http://172.16.0.1/sub.yaml",
		"http://192.168.1.1/sub.yaml",
		"http://240.0.0.1/sub.yaml",
		"http://255.255.255.255/sub.yaml",
		"http://[64:ff9b::127.0.0.1]/sub.yaml",
		"http://[64:ff9b:1::127.0.0.1]/sub.yaml",
		"http://[::127.0.0.1]/sub.yaml",
		"http://[2002:7f00:0001::]/sub.yaml",
		"http://[fc00::1]/sub.yaml",
		"http://[fd12:3456:789a::1]/sub.yaml",
		"http://[fec0::1]/sub.yaml",
		"http://169.254.169.254/latest/meta-data/",
		"http://[fe80::1]/sub.yaml",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[2001::1]/sub.yaml",
		"http://[2001:2::1]/sub.yaml",
		"http://[2001:10::1]/sub.yaml",
		"http://[2001:20::1]/sub.yaml",
		"http://[3fff::1]/sub.yaml",
		"http://[5f00::1]/sub.yaml",
		"http://192.88.99.1/sub.yaml",
	}
	for _, target := range targets {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := fetchSubscriptionHTTP(ctx, target)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "内网") {
			t.Fatalf("fetchSubscriptionHTTP(%q) err = %v, want loopback/private/link-local rejection", target, err)
		}
	}
}

func TestParseProxyNodes_RejectsDeeplyNestedYAML(t *testing.T) {
	const depth = 70
	var b strings.Builder
	b.WriteString("proxies:\n")
	b.WriteString("  - name: deep\n")
	b.WriteString("    type: ss\n")
	b.WriteString("    server: 1.2.3.4\n")
	b.WriteString("    port: 443\n")
	b.WriteString("    nested: ")
	for range depth {
		b.WriteString("{a: ")
	}
	b.WriteString("1")
	for range depth {
		b.WriteString("}")
	}
	b.WriteByte('\n')

	if _, err := parseProxyNodes([]byte(b.String())); err == nil || !strings.Contains(err.Error(), "嵌套深度") {
		t.Fatalf("expected nesting depth error for depth=%d, got %v", depth, err)
	}
}

func TestIsSafeSourceFileName(t *testing.T) {
	for _, bad := range []string{
		"", ".", "..", "../evil.yaml", `..\evil.yaml`, `a\b.yaml`, "a/b.yaml",
		"C:foo.yaml", `C:\Windows\evil.yaml`, "foo.", "foo ", "CON", "NUL.yaml", "com1.yaml", "CON .yaml", "NUL .txt", "CONIN$.yaml", "CONOUT$.yaml", "COM¹.yaml", "LPT².yaml", "bad\x00.yaml",
	} {
		if isSafeSourceFileName(bad) {
			t.Fatalf("isSafeSourceFileName(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"abc-123.yaml", "source_1.yml"} {
		if !isSafeSourceFileName(good) {
			t.Fatalf("isSafeSourceFileName(%q) = false, want true", good)
		}
	}
}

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

	// Mark instance running in memory (transient/proc):
	// - live node switch on an existing binding (same ListenPort) succeeds;
	// - RefreshSource keeping the bound node succeeds, while removing it fails;
	// - ClearBinding and DeleteSource remain fail-closed while running.
	instSvc.rtMu.Lock()
	instSvc.transient[inst.ID] = model.StatusStarting
	instSvc.rtMu.Unlock()

	if bv, err := proxySvc.SetBinding("op", inst.ID, nodes[1].ID); err != nil {
		t.Errorf("live SetBinding on existing binding failed while starting: %v", err)
	} else if bv.NodeID != nodes[1].ID {
		t.Errorf("live SetBinding node = %q, want %q", bv.NodeID, nodes[1].ID)
	}
	if err := proxySvc.ClearBinding("op", inst.ID); err == nil {
		t.Error("D4-P1-6: ClearBinding succeeded while instance is starting")
	}
	if err := proxySvc.DeleteSource("op", src.ID); err == nil {
		t.Error("D4-P1-6: DeleteSource succeeded while bound instance is starting")
	}
	if _, err := proxySvc.RefreshSource("op", src.ID); err != nil {
		t.Errorf("non-removing RefreshSource failed while bound instance is starting: %v", err)
	}
	proxySvc.fetchSubscription = func(context.Context, string) ([]byte, error) {
		return []byte("proxies:\n  - {name: only-new, type: ss, server: 1.2.3.4, port: 443, cipher: aes-128-gcm, password: p}\n"), nil
	}
	if _, err := proxySvc.RefreshSource("op", src.ID); err == nil {
		t.Error("D4-P1-6: RefreshSource removing bound node succeeded while bound instance is starting")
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

func TestFetchSubscriptionHTTPBlocksHop0PrivateAndMetadataThroughProxy(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxySrv.Close()

	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)
	t.Setenv("NO_PROXY", "")

	for _, rawURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/sub.yaml",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		_, err := fetchSubscriptionHTTP(context.Background(), rawURL)
		if err == nil || !strings.Contains(err.Error(), "内网") {
			t.Fatalf("hop 0 %s: got err=%v, want 内网 rejection", rawURL, err)
		}
	}
	if got := proxyHits.Load(); got != 0 {
		t.Fatalf("upstream proxy received %d requests for blocked hop-0 URLs, want 0", got)
	}
}

func TestLiveSwitchRollback_ErrorCopyAndCASAndEpochGuards(t *testing.T) {
	fx := testProxyFixture(t)
	fx.addSubscriptionOK(t)
	inst := fx.makeInstance(t, "rollback-guard")
	nodeA := fx.nodeByName(t, "NodeA")
	nodeB := fx.nodeByName(t, "NodeB")
	if _, err := fx.svc.SetBinding("op-init", inst.ID, nodeA.ID); err != nil {
		t.Fatal(err)
	}
	fx.svc.startCoreFn = func(context.Context) error { return nil }
	if _, err := fx.svc.StartCore("op-start"); err != nil {
		t.Fatal(err)
	}

	// 1. Clean live-switch HTTP 400 rejection: rolls back DB + disk, converges appliedGen,
	//    and reports rollback copy (never "修改已保存").
	fx.svc.reloadFn = func(context.Context) error {
		return &mihomo.HTTPStatusError{Method: http.MethodPut, Path: "/configs", StatusCode: http.StatusBadRequest}
	}
	_, err := fx.svc.SetBinding("op-sw1", inst.ID, nodeB.ID)
	if err == nil {
		t.Fatal("expected live switch rejection error")
	}
	if strings.Contains(err.Error(), "修改已保存") {
		t.Fatalf("rolled-back live switch must not claim 修改已保存, got: %v", err)
	}
	if !strings.Contains(err.Error(), "已自动回滚至原节点") {
		t.Fatalf("expected rollback copy, got: %v", err)
	}
	b, gerr := fx.svc.store.GetProxyBinding(context.Background(), inst.ID)
	if gerr != nil || b.NodeID != nodeA.ID {
		t.Fatalf("expected DB rolled back to nodeA, got (%+v, %v)", b, gerr)
	}
	fx.svc.mu.Lock()
	converged := fx.svc.appliedGen == fx.svc.desiredGen
	gotApplied, gotDesired := fx.svc.appliedGen, fx.svc.desiredGen
	fx.svc.mu.Unlock()
	if !converged {
		t.Fatalf("expected converged appliedGen == desiredGen after full rollback, got applied=%d desired=%d", gotApplied, gotDesired)
	}

	// 2. Concurrent CAS loss during reload rejection: preserves newer binding and leaves appliedGen behind.
	fx.svc.reloadFn = func(context.Context) error {
		// Simulate concurrent ClearBinding before rollback TX runs.
		if derr := fx.svc.store.DeleteProxyBinding(context.Background(), inst.ID); derr != nil {
			t.Errorf("DeleteProxyBinding: %v", derr)
		}
		return &mihomo.HTTPStatusError{Method: http.MethodPut, Path: "/configs", StatusCode: http.StatusUnprocessableEntity}
	}
	_, err = fx.svc.SetBinding("op-sw2", inst.ID, nodeB.ID)
	if err == nil || !strings.Contains(err.Error(), "并发修改") {
		t.Fatalf("expected concurrent modification copy on CAS loss, got: %v", err)
	}
	if _, gerr := fx.svc.store.GetProxyBinding(context.Background(), inst.ID); !errors.Is(gerr, store.ErrNotFound) {
		t.Fatalf("expected binding to remain deleted after CAS abort, got err=%v", gerr)
	}
	fx.svc.mu.Lock()
	behind := fx.svc.appliedGen < fx.svc.desiredGen
	fx.svc.mu.Unlock()
	if !behind {
		t.Fatal("expected appliedGen < desiredGen when rollback CAS aborted")
	}

	// 3. Re-bind nodeA and verify 401 auth error does NOT roll back DB.
	fx.svc.reloadFn = func(context.Context) error { return nil }
	if _, err := fx.svc.SetBinding("op-rebind", inst.ID, nodeA.ID); err != nil {
		t.Fatal(err)
	}
	fx.svc.reloadFn = func(context.Context) error {
		return &mihomo.HTTPStatusError{Method: http.MethodPut, Path: "/configs", StatusCode: http.StatusUnauthorized}
	}
	if _, err := fx.svc.SetBinding("op-auth", inst.ID, nodeB.ID); err == nil {
		t.Fatal("expected 401 error")
	}
	b, gerr = fx.svc.store.GetProxyBinding(context.Background(), inst.ID)
	if gerr != nil || b.NodeID != nodeB.ID {
		t.Fatalf("401 must not roll back DB to nodeA, got (%+v, %v)", b, gerr)
	}

	// 4. Verify 500/404 are NOT treated as explicit config rejections.
	for _, code := range []int{http.StatusNotFound, http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway} {
		if isMihomoConfigRejection(&mihomo.HTTPStatusError{Method: http.MethodPut, Path: "/configs", StatusCode: code}) {
			t.Fatalf("status %d must not be treated as config rejection", code)
		}
	}
	for _, code := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		if !isMihomoConfigRejection(&mihomo.HTTPStatusError{Method: http.MethodPut, Path: "/configs", StatusCode: code}) {
			t.Fatalf("status %d must be treated as config rejection", code)
		}
	}
}

func TestCheckSubscriptionRedirect_BlocksNonCanonicalIPAndZone(t *testing.T) {
	cases := []string{
		"http://0xa9fea9fe/latest/meta-data/",
		"http://2852039166/latest/meta-data/",
		"http://10.1/secret",
		"http://[fe80::1%25eth0]/secret",
	}
	for _, raw := range cases {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}
		req := &http.Request{URL: u}
		if err := checkSubscriptionRedirect(req, nil); err == nil {
			t.Fatalf("expected non-canonical/zone private literal %q to be rejected", raw)
		}
	}
}
