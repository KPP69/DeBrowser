package mihomo

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// systemProxyLookupFn is overridden in tests to exercise proxy + direct fallback
// deterministically without touching the Windows registry.
var systemProxyLookupFn = readSystemProxyURL

// DoWithSystemProxy executes req following the PC's active network path:
//  1. Environment proxy (HTTP_PROXY / HTTPS_PROXY / ALL_PROXY) if set;
//  2. Windows manual system proxy (Internet Settings registry) if enabled;
//  3. Direct connection otherwise (which naturally traverses an active TUN).
//
// If a configured proxy is dead, stalls, or returns a proxy-layer error
// (407/502/503/504) while ctx is still live, it falls back once to direct.
func DoWithSystemProxy(ctx context.Context, req *http.Request, timeout time.Duration) (*http.Response, error) {
	proxyURL, err := resolvePCProxy(req)
	if err == nil && proxyURL != nil {
		proxyTimeout := timeout
		if proxyTimeout <= 0 || proxyTimeout > 20*time.Second {
			proxyTimeout = 20 * time.Second
		}
		pctx, pcancel := context.WithTimeout(ctx, proxyTimeout)
		proxyReq := req.Clone(pctx)
		resp, perr := newTransportClient(http.ProxyURL(proxyURL), 8*time.Second, 12*time.Second).Do(proxyReq)
		if perr == nil && !isProxyFailureStatus(resp.StatusCode) {
			// Keep pctx alive until the caller finishes reading resp.Body.
			resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: pcancel}
			return resp, nil
		}
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		pcancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Stale/unreachable manual proxy or proxy-layer failure: fall back once to direct.
	}

	dctx := ctx
	var dcancel context.CancelFunc
	if timeout > 0 {
		dctx, dcancel = context.WithTimeout(ctx, timeout)
	}
	directReq := req.Clone(dctx)
	resp, derr := newTransportClient(nil, 15*time.Second, 30*time.Second).Do(directReq)
	if derr != nil {
		if dcancel != nil {
			dcancel()
		}
		return nil, derr
	}
	if dcancel != nil {
		resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: dcancel}
	}
	return resp, nil
}

func resolvePCProxy(req *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
		return u, nil
	}
	return systemProxyLookupFn(req)
}

func newTransportClient(proxyFn func(*http.Request) (*url.URL, error), dialTimeout, headerTimeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: proxyFn,
		DialContext: (&net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		ForceAttemptHTTP2:     true,
		DisableKeepAlives:     true,
	}
	return &http.Client{Transport: tr}
}

func isProxyFailureStatus(code int) bool {
	return code == http.StatusProxyAuthRequired ||
		code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// parseWindowsProxyServer parses Windows Internet Settings ProxyServer strings:
// either a single endpoint ("127.0.0.1:7890", "http://127.0.0.1:7890",
// "socks5://127.0.0.1:7891") or semicolon-separated per-scheme entries
// ("http=127.0.0.1:7890;https=127.0.0.1:7890;socks=127.0.0.1:7891").
func parseWindowsProxyServer(raw, targetScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "=") {
		return parseProxyEndpoint(raw, "http")
	}
	entries := map[string]string{}
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			entries[k] = v
		}
	}
	scheme := strings.ToLower(strings.TrimSpace(targetScheme))
	if scheme == "https" {
		if v, ok := entries["https"]; ok {
			return parseProxyEndpoint(v, "http")
		}
		if v, ok := entries["http"]; ok {
			return parseProxyEndpoint(v, "http")
		}
	} else if v, ok := entries["http"]; ok {
		return parseProxyEndpoint(v, "http")
	}
	if v, ok := entries["socks"]; ok {
		return parseProxyEndpoint(v, "socks5")
	}
	return nil, nil
}

func parseProxyEndpoint(raw, defaultScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = defaultScheme + "://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, err
	}
	return u, nil
}

// matchesProxyOverride reports whether host matches a Windows ProxyOverride
// semicolon-separated bypass list (supporting exact hosts, "<local>", and
// simple "*" prefix/suffix wildcards such as "127.*" or "*.local").
func matchesProxyOverride(override, host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if override == "" || host == "" {
		return false
	}
	for _, rule := range strings.Split(override, ";") {
		rule = strings.ToLower(strings.TrimSpace(rule))
		if rule == "" {
			continue
		}
		if rule == "<local>" {
			if !strings.Contains(host, ".") {
				return true
			}
			continue
		}
		if rule == host {
			return true
		}
		if strings.HasPrefix(rule, "*") && strings.HasSuffix(host, rule[1:]) {
			return true
		}
		if strings.HasSuffix(rule, "*") && strings.HasPrefix(host, rule[:len(rule)-1]) {
			return true
		}
	}
	return false
}
