package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/paths"
)

// TestProp_ProxyStartStop_NonBlockingCancel verifies that StartCore runs its
// slow download/startup outside s.mu so GetCoreStatus stays fast and StopCore
// cancels an in-flight StartCore promptly.
func TestProp_ProxyStartStop_NonBlockingCancel(t *testing.T) {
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

	// GetCoreStatus must not block behind StartCore.
	t0 := time.Now()
	st := svc.GetCoreStatus()
	if elapsed := time.Since(t0); elapsed > 200*time.Millisecond {
		t.Fatalf("GetCoreStatus blocked for %v during StartCore", elapsed)
	}
	if st.Running {
		t.Fatalf("expected Running=false while starting")
	}

	// StopCore must cancel StartCore promptly instead of waiting 90s.
	t1 := time.Now()
	if _, err := svc.StopCore("op-stop"); err != nil {
		t.Fatalf("StopCore returned error: %v", err)
	}
	if elapsed := time.Since(t1); elapsed > 500*time.Millisecond {
		t.Fatalf("StopCore took %v to cancel StartCore", elapsed)
	}
	select {
	case err := <-startErrCh:
		if err == nil {
			t.Fatalf("expected cancelled StartCore to return error")
		}
	case <-time.After(time.Second):
		t.Fatalf("StartCore did not exit after StopCore")
	}
}

// TestProp_ProxyFetch_NoSilentTruncation verifies that HTTP subscription
// responses exceeding proxyMaxFetchedBytes return an explicit error rather than
// being silently truncated.
func TestProp_ProxyFetch_NoSilentTruncation(t *testing.T) {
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

// TestProp_ProxyNodes_NormalizeAnyMap verifies nested map[any]any values are
// normalized to JSON-safe map[string]any and non-string map keys are rejected.
func TestProp_ProxyNodes_NormalizeAnyMap(t *testing.T) {
	raw := map[string]any{
		"name":   "n1",
		"type":   "vmess",
		"server": "127.0.0.1",
		"port":   443,
		"ws-opts": map[any]any{
			"path": "/ws",
			"headers": map[any]any{
				"Host": "example.com",
			},
		},
	}
	norm, err := normalizeYAMLMap(raw)
	if err != nil {
		t.Fatalf("normalizeYAMLMap failed: %v", err)
	}
	if _, err := json.Marshal(norm); err != nil {
		t.Fatalf("json.Marshal failed after normalization: %v", err)
	}
	cfg := mihomo.Generate([]mihomo.NodeDef{{CoreName: "n-1", Config: norm}}, nil, 19097, "secret")
	if strings.Contains(cfg, "ws-opts: null") {
		t.Fatalf("expected ws-opts not degraded to null in generated config:\n%s", cfg)
	}

	bad := map[string]any{
		"name": "bad",
		"type": "vmess",
		"nested": map[any]any{
			123: "non-string-key",
		},
	}
	if _, err := normalizeYAMLMap(bad); err == nil {
		t.Fatalf("expected non-string nested map key to be rejected")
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

func TestProp_ProxyStart_SuccessDoesNotSelfCancel(t *testing.T) {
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

// TestProp_ProxyStart_ReloadsWhenConfigMutatedDuringStart verifies that if
// sources or bindings change while StartCore is unlocked in mgr.Start,
// StartCore detects the configGen increment and triggers a post-start reload.
func TestProp_ProxyStart_ReloadsWhenConfigMutatedDuringStart(t *testing.T) {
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

// TestProp_ProxyStart_ConcurrentStopRace verifies that if StopCore cancels
// StartCore right as startCoreFn returns nil, StartCore reports cancellation
// and leaves state stopped instead of coreRunning.
func TestProp_ProxyStart_ConcurrentStopRace(t *testing.T) {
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
