package mihomo

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseWindowsProxyServer(t *testing.T) {
	cases := []struct {
		raw    string
		scheme string
		want   string
	}{
		{"127.0.0.1:7890", "https", "http://127.0.0.1:7890"},
		{"http://127.0.0.1:7890", "https", "http://127.0.0.1:7890"},
		{"socks5://127.0.0.1:7891", "https", "socks5://127.0.0.1:7891"},
		{"http=127.0.0.1:7890;https=127.0.0.1:7892;socks=127.0.0.1:7891", "https", "http://127.0.0.1:7892"},
		{"http=127.0.0.1:7890;socks=127.0.0.1:7891", "https", "http://127.0.0.1:7890"},
		{"socks=127.0.0.1:7891", "https", "socks5://127.0.0.1:7891"},
		{"", "https", ""},
	}
	for _, tc := range cases {
		got, err := parseWindowsProxyServer(tc.raw, tc.scheme)
		if err != nil {
			t.Fatalf("parseWindowsProxyServer(%q, %q) err: %v", tc.raw, tc.scheme, err)
		}
		gotStr := ""
		if got != nil {
			gotStr = got.String()
		}
		if gotStr != tc.want {
			t.Errorf("parseWindowsProxyServer(%q, %q) = %q, want %q", tc.raw, tc.scheme, gotStr, tc.want)
		}
	}
}

func TestMatchesProxyOverride(t *testing.T) {
	override := "localhost;127.*;*.local;api.*.corp:8443;<local>"
	for _, host := range []string{"localhost", "127.0.0.1", "printer.local", "intranet", "[::1]:8080", "api.cn.corp:8443"} {
		if !matchesProxyOverride(override, host) {
			t.Errorf("expected %q to match override %q", host, override)
		}
	}
	for _, host := range []string{"github.com", "sub.example.com", "10.0.0.1", "2001:4860:4860::8888", "[2606:4700:4700::1111]:443", "api.cn.corp:443"} {
		if matchesProxyOverride(override, host) {
			t.Errorf("expected %q NOT to match override %q", host, override)
		}
	}
}

func TestDoWithSystemProxyUsesProxyAndFallsBackOnlyOnTransportError(t *testing.T) {
	directHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits++
		_, _ = w.Write([]byte("DIRECT-OK"))
	}))
	defer target.Close()

	origLookup := systemProxyLookupFn
	t.Cleanup(func() { systemProxyLookupFn = origLookup })

	// 1. Live proxy serves the request.
	proxyHit := false
	liveProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		_, _ = w.Write([]byte("PROXY-OK"))
	}))
	defer liveProxy.Close()

	liveURL, _ := url.Parse(liveProxy.URL)
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return liveURL, nil }

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target.URL, nil)
	resp, err := DoWithSystemProxy(context.Background(), req, 5*time.Second)
	if err != nil {
		t.Fatalf("via live proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !proxyHit || string(body) != "PROXY-OK" || directHits != 0 {
		t.Fatalf("expected live proxy hit without direct hit, proxyHit=%v directHits=%d body=%q", proxyHit, directHits, string(body))
	}

	// 2. Proxy returns 407/502/503/504 -> MUST NOT fall back to direct.
	for _, code := range []int{http.StatusProxyAuthRequired, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		statusProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		statusURL, _ := url.Parse(statusProxy.URL)
		systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return statusURL, nil }

		reqStatus, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target.URL, nil)
		respStatus, err := DoWithSystemProxy(context.Background(), reqStatus, 5*time.Second)
		statusProxy.Close()
		if err != nil {
			t.Fatalf("status %d returned unexpected err: %v", code, err)
		}
		_ = respStatus.Body.Close()
		if respStatus.StatusCode != code {
			t.Fatalf("expected status %d directly from proxy, got %d", code, respStatus.StatusCode)
		}
		if directHits != 0 {
			t.Fatalf("status %d must never bypass proxy to direct (directHits=%d)", code, directHits)
		}
	}

	// 3. Dead/unreachable proxy (transport error) -> falls back once to direct.
	deadURL, _ := url.Parse("http://127.0.0.1:1")
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return deadURL, nil }

	req3, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target.URL, nil)
	resp3, err := DoWithSystemProxy(context.Background(), req3, 5*time.Second)
	if err != nil {
		t.Fatalf("fallback on dead proxy: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if string(body3) != "DIRECT-OK" || directHits != 1 {
		t.Fatalf("expected DIRECT-OK fallback on dead proxy, directHits=%d body=%q", directHits, string(body3))
	}
}

func TestDoWithSystemProxyAllowsSlowBodyBeyondHeaderCap(t *testing.T) {
	origHeaderCap := proxyHeaderTimeoutCap
	origIdle := bodyIdleTimeout
	origLookup := systemProxyLookupFn
	t.Cleanup(func() {
		proxyHeaderTimeoutCap = origHeaderCap
		bodyIdleTimeout = origIdle
		systemProxyLookupFn = origLookup
	})

	proxyHeaderTimeoutCap = 120 * time.Millisecond
	bodyIdleTimeout = 500 * time.Millisecond

	slowProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		if flusher != nil {
			flusher.Flush()
		}
		for range 4 {
			time.Sleep(60 * time.Millisecond)
			_, _ = w.Write([]byte("chunk-"))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer slowProxy.Close()

	proxyURL, _ := url.Parse(slowProxy.URL)
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return proxyURL, nil }

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.invalid/file.zip", nil)
	resp, err := DoWithSystemProxy(context.Background(), req, 3*time.Second)
	if err != nil {
		t.Fatalf("slow streaming via proxy failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("reading slow body failed: %v", err)
	}
	if string(body) != "chunk-chunk-chunk-chunk-" {
		t.Fatalf("unexpected body %q", string(body))
	}
}

func TestDoWithSystemProxyBlocksHTTPSDowngradeRedirect(t *testing.T) {
	fromReq, _ := http.NewRequest(http.MethodGet, "https://example.com/sub", nil)
	toReq, _ := http.NewRequest(http.MethodGet, "http://example.com/sub", nil)
	err := validateRedirectHop(toReq, []*http.Request{fromReq})
	if !errors.Is(err, errHTTPSDowngrade) {
		t.Fatalf("expected errHTTPSDowngrade, got %v", err)
	}
	if !strings.Contains(err.Error(), "https -> http") {
		t.Fatalf("expected downgrade details in error, got %v", err)
	}
}

func TestDoWithSystemProxyManualRedirectStripsCrossOriginAuthAndRunsValidator(t *testing.T) {
	origLookup := systemProxyLookupFn
	defer func() { systemProxyLookupFn = origLookup }()
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return nil, nil }

	var gotAuth, gotCookie string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCookie = r.Header.Get("Cookie")
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/final", http.StatusFound)
	}))
	defer origin.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, origin.URL+"/start", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Cookie", "sid=12345")
	resp, err := DoWithSystemProxy(context.Background(), req, 3*time.Second)
	if err != nil {
		t.Fatalf("redirect failed: %v", err)
	}
	_ = resp.Body.Close()
	if gotAuth != "" || gotCookie != "" {
		t.Fatalf("expected cross-origin credentials stripped, got auth=%q cookie=%q", gotAuth, gotCookie)
	}

	blockedErr := errors.New("blocked redirect")
	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, origin.URL+"/start", nil)
	_, err = DoWithSystemProxy(context.Background(), req2, 3*time.Second, WithCheckRedirect(func(_ *http.Request, _ []*http.Request) error {
		return blockedErr
	}))
	if !errors.Is(err, blockedErr) {
		t.Fatalf("expected WithCheckRedirect error, got %v", err)
	}
}

func TestResolvePCProxyStandaloneNoProxyFallsBackToSystemProxy(t *testing.T) {
	origLookup := systemProxyLookupFn
	defer func() { systemProxyLookupFn = origLookup }()
	sysURL, _ := url.Parse("http://127.0.0.1:7890")
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return sysURL, nil }

	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	t.Setenv("no_proxy", "localhost,127.0.0.1")

	req, _ := http.NewRequest(http.MethodGet, "https://example.com/sub", nil)
	got, err := resolvePCProxy(req)
	if err != nil {
		t.Fatalf("resolvePCProxy err = %v", err)
	}
	if got == nil || got.String() != sysURL.String() {
		t.Fatalf("standalone NO_PROXY skipped Windows system proxy: got %v, want %v", got, sysURL)
	}

	// When an actual proxy env var IS set, NO_PROXY must still be honored by http.ProxyFromEnvironment.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9999")
	t.Setenv("NO_PROXY", "example.com")
	got, err = resolvePCProxy(req)
	if err != nil {
		t.Fatalf("resolvePCProxy with HTTPS_PROXY+NO_PROXY err = %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil proxy when NO_PROXY matches with HTTPS_PROXY set, got %v", got)
	}
}

func TestDoWithSystemProxySharesSingleTimeoutBudgetAcrossFallback(t *testing.T) {
	origLookup := systemProxyLookupFn
	origCap := proxyHeaderTimeoutCap
	defer func() {
		systemProxyLookupFn = origLookup
		proxyHeaderTimeoutCap = origCap
	}()
	proxyHeaderTimeoutCap = 120 * time.Millisecond

	// Proxy stalls past proxyHeaderTimeoutCap; direct server also stalls.
	// With a shared 250ms hop budget, total latency must stay near 250ms (not 120ms + 250ms).
	stallProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer stallProxy.Close()
	stallDirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer stallDirect.Close()

	proxyURL, _ := url.Parse(stallProxy.URL)
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return proxyURL, nil }
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, stallDirect.URL+"/sub", nil)
	start := time.Now()
	_, err := DoWithSystemProxy(context.Background(), req, 250*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error when both proxy and direct stall")
	}
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("shared timeout budget exceeded: elapsed %v", elapsed)
	}
}
