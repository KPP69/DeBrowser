package mihomo

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	override := "localhost;127.*;*.local;<local>"
	for _, host := range []string{"localhost", "127.0.0.1", "printer.local", "intranet"} {
		if !matchesProxyOverride(override, host) {
			t.Errorf("expected %q to match override %q", host, override)
		}
	}
	for _, host := range []string{"github.com", "sub.example.com", "10.0.0.1"} {
		if matchesProxyOverride(override, host) {
			t.Errorf("expected %q NOT to match override %q", host, override)
		}
	}
}

func TestDoWithSystemProxyUsesProxyAndFallsBackToDirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("DIRECT-OK"))
	}))
	defer target.Close()

	// 1. Live proxy serves the request.
	proxyHit := false
	liveProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		_, _ = w.Write([]byte("PROXY-OK"))
	}))
	defer liveProxy.Close()

	origLookup := systemProxyLookupFn
	t.Cleanup(func() { systemProxyLookupFn = origLookup })

	liveURL, _ := url.Parse(liveProxy.URL)
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return liveURL, nil }

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target.URL, nil)
	resp, err := DoWithSystemProxy(context.Background(), req, 5*time.Second)
	if err != nil {
		t.Fatalf("via live proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !proxyHit || string(body) != "PROXY-OK" {
		t.Fatalf("expected live proxy hit, proxyHit=%v body=%q", proxyHit, string(body))
	}

	// 2. Proxy returns 502 Bad Gateway -> falls back once to direct.
	badProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer badProxy.Close()
	badURL, _ := url.Parse(badProxy.URL)
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return badURL, nil }

	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target.URL, nil)
	resp2, err := DoWithSystemProxy(context.Background(), req2, 5*time.Second)
	if err != nil {
		t.Fatalf("fallback on 502: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if string(body2) != "DIRECT-OK" {
		t.Fatalf("expected DIRECT-OK fallback on 502, got %q", string(body2))
	}

	// 3. Dead/unreachable proxy -> falls back once to direct.
	deadURL, _ := url.Parse("http://127.0.0.1:1")
	systemProxyLookupFn = func(_ *http.Request) (*url.URL, error) { return deadURL, nil }

	req3, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target.URL, nil)
	resp3, err := DoWithSystemProxy(context.Background(), req3, 5*time.Second)
	if err != nil {
		t.Fatalf("fallback on dead proxy: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if string(body3) != "DIRECT-OK" {
		t.Fatalf("expected DIRECT-OK fallback on dead proxy, got %q", string(body3))
	}
}
