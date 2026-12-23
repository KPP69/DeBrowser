package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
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
	allowLoopbackSubscriptionForTest.Store(true)
	t.Cleanup(func() { allowLoopbackSubscriptionForTest.Store(false) })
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
	targets := []string{
		"http://127.0.0.1/sub.yaml",
		"http://[::1]/sub.yaml",
		"http://[::ffff:127.0.0.1]/sub.yaml",
		"http://0.0.0.0/sub.yaml",
		"http://0.1.2.3/sub.yaml",
		"http://[::ffff:0.1.2.3]/sub.yaml",
		"http://[::]/sub.yaml",
		"http://10.0.0.1/sub.yaml",
		"http://100.64.0.1/sub.yaml",
		"http://100.100.100.200/latest/meta-data/",
		"http://172.16.0.1/sub.yaml",
		"http://192.168.1.1/sub.yaml",
		"http://198.18.0.1/sub.yaml",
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
		if err == nil || !strings.Contains(err.Error(), "本机或内网") {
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
