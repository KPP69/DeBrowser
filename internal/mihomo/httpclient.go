package mihomo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
)

// systemProxyLookupFn is overridden in tests to exercise proxy + direct fallback
// deterministically without touching the Windows registry.
var systemProxyLookupFn = readSystemProxyURL

// proxyHeaderTimeoutCap limits how long a configured proxy gets to connect and
// return response headers before falling back to direct. Body streaming uses
// the full caller timeout plus an idle-read guard.
var proxyHeaderTimeoutCap = 20 * time.Second

// bodyIdleTimeout aborts a stalled response body stream that delivers zero
// bytes for this duration while letting slow but active transfers finish.
var bodyIdleTimeout = 30 * time.Second

var errHTTPSDowngrade = errors.New("refusing HTTPS to HTTP redirect downgrade")

// RequestOption customizes DoWithSystemProxy behavior.
type RequestOption func(*requestOptions)

type requestOptions struct {
	directDialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	checkRedirect     func(req *http.Request, via []*http.Request) error
	noDirectFallback  bool
}

// WithDirectDialContext overrides the dialer used on direct (non-proxy)
// connections, e.g. to enforce SSRF IP filtering on subscription fetches.
func WithDirectDialContext(fn func(ctx context.Context, network, addr string) (net.Conn, error)) RequestOption {
	return func(o *requestOptions) {
		o.directDialContext = fn
	}
}

// WithCheckRedirect installs a per-hop redirect validator invoked before
// following any 3xx redirect (on both proxy and direct paths).
func WithCheckRedirect(fn func(req *http.Request, via []*http.Request) error) RequestOption {
	return func(o *requestOptions) {
		o.checkRedirect = fn
	}
}

// WithNoDirectFallback disables falling back to a direct connection when a
// configured system/environment proxy fails at the transport layer.
func WithNoDirectFallback() RequestOption {
	return func(o *requestOptions) {
		o.noDirectFallback = true
	}
}

// DoWithSystemProxy executes req following the PC's active network path:
//  1. Environment proxy (HTTP_PROXY / HTTPS_PROXY / ALL_PROXY / NO_PROXY) if set;
//  2. Windows manual system proxy (Internet Settings registry) if enabled;
//  3. Direct connection otherwise (which naturally traverses an active TUN).
//
// Redirects are followed manually hop-by-hop (up to 10 hops) so every hop
// re-evaluates proxy/NO_PROXY rules and routes direct/NO_PROXY hops through
// cfg.directDialContext without blocking RFC1918 LAN proxies. When traffic
// goes through an external proxy, DeBrowser enforces URL/redirect-layer checks
// while remote DNS resolution and egress control remain with the proxy server.
func DoWithSystemProxy(ctx context.Context, req *http.Request, timeout time.Duration, opts ...RequestOption) (*http.Response, error) {
	var cfg requestOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	curReq := req
	var via []*http.Request
	for hop := 0; hop <= 10; hop++ {
		resp, err := doSingleHopWithSystemProxy(ctx, curReq, timeout, cfg)
		if err != nil {
			return nil, err
		}
		loc := resp.Header.Get("Location")
		if !isRedirectStatus(resp.StatusCode) || loc == "" {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		via = append(via, curReq)
		nextURL, perr := curReq.URL.Parse(loc)
		if perr != nil {
			return nil, fmt.Errorf("invalid redirect location: %w", perr)
		}
		nextMethod := curReq.Method
		if (resp.StatusCode == http.StatusMovedPermanently || resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther) &&
			nextMethod != http.MethodGet && nextMethod != http.MethodHead {
			nextMethod = http.MethodGet
		}
		nextReq := curReq.Clone(ctx)
		nextReq.Method = nextMethod
		nextReq.URL = nextURL
		nextReq.Host = ""
		nextReq.RequestURI = ""
		if nextMethod == http.MethodGet || nextMethod == http.MethodHead {
			nextReq.Body = nil
			nextReq.GetBody = nil
			nextReq.ContentLength = 0
		}
		if !sameOrigin(curReq.URL, nextURL) {
			nextReq.Header.Del("Authorization")
			nextReq.Header.Del("Proxy-Authorization")
			nextReq.Header.Del("Cookie")
		}
		if verr := validateRedirectHop(nextReq, via); verr != nil {
			return nil, verr
		}
		if cfg.checkRedirect != nil {
			if rerr := cfg.checkRedirect(nextReq, via); rerr != nil {
				return nil, rerr
			}
		}
		curReq = nextReq
	}
	return nil, errors.New("stopped after 10 redirects")
}

func doSingleHopWithSystemProxy(ctx context.Context, req *http.Request, timeout time.Duration, cfg requestOptions) (*http.Response, error) {
	hopCtx, hopCancel := contextWithOptionalTimeout(ctx, timeout)
	proxyURL, err := resolvePCProxy(req)
	if err == nil && proxyURL != nil {
		headerTimeout := proxyHeaderTimeoutCap
		if timeout > 0 && timeout < headerTimeout {
			headerTimeout = timeout
		}
		proxyCtx, proxyCancel := context.WithCancel(hopCtx)
		var gotHeaders atomic.Bool
		headerDone := make(chan struct{})
		stopHeaderTimer := sync.OnceFunc(func() { close(headerDone) })
		if headerTimeout > 0 {
			connectTimer := time.NewTimer(headerTimeout)
			lifecycle.SafeGo(nil, "mihomo.proxy-header-timeout", func() {
				defer connectTimer.Stop()
				select {
				case <-connectTimer.C:
					if !gotHeaders.Load() {
						proxyCancel()
					}
				case <-headerDone:
				case <-proxyCtx.Done():
				}
			})
		}
		tracedCtx := httptrace.WithClientTrace(proxyCtx, &httptrace.ClientTrace{
			GotFirstResponseByte: func() {
				if gotHeaders.CompareAndSwap(false, true) {
					stopHeaderTimer()
				}
			},
		})
		proxyReq, cloneErr := cloneRequestWithBody(req, tracedCtx)
		if cloneErr != nil {
			stopHeaderTimer()
			proxyCancel()
			hopCancel()
			return nil, cloneErr
		}
		proxyClient, proxyTr := newTransportClient(http.ProxyURL(proxyURL), 8*time.Second, headerTimeout, nil)
		resp, perr := proxyClient.Do(proxyReq)
		stopHeaderTimer()
		if perr == nil {
			gotHeaders.Store(true)
			resp.Body = newIdleTimeoutBody(resp.Body, bodyIdleTimeout, func() {
				proxyCancel()
				hopCancel()
				proxyTr.CloseIdleConnections()
			})
			return resp, nil
		}
		proxyCancel()
		proxyTr.CloseIdleConnections()
		if hopCtx.Err() != nil || cfg.noDirectFallback {
			hopCancel()
			return nil, perr
		}
		// Unreachable/stalled proxy at transport layer: fall back once to direct
		// within the same hopCtx deadline.
	}

	directReq, cloneErr := cloneRequestWithBody(req, hopCtx)
	if cloneErr != nil {
		hopCancel()
		return nil, cloneErr
	}
	directHeaderTimeout := 30 * time.Second
	if timeout > 0 && timeout < directHeaderTimeout {
		directHeaderTimeout = timeout
	}
	directClient, directTr := newTransportClient(nil, 15*time.Second, directHeaderTimeout, cfg.directDialContext)
	resp, derr := directClient.Do(directReq)
	if derr != nil {
		hopCancel()
		directTr.CloseIdleConnections()
		return nil, derr
	}
	resp.Body = newIdleTimeoutBody(resp.Body, bodyIdleTimeout, func() {
		hopCancel()
		directTr.CloseIdleConnections()
	})
	return resp, nil
}

func validateRedirectHop(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("refusing redirect to unsupported scheme %q", req.URL.Scheme)
	}
	if len(via) > 0 && strings.EqualFold(via[len(via)-1].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("%w: %s -> %s", errHTTPSDowngrade, via[len(via)-1].URL.Scheme, req.URL.Scheme)
	}
	return nil
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func contextWithOptionalTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(parent, timeout)
	}
	return context.WithCancel(parent)
}

func cloneRequestWithBody(req *http.Request, ctx context.Context) (*http.Request, error) {
	cloned := req.Clone(ctx)
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		cloned.Body = body
	}
	return cloned, nil
}

func hasEnvProxyConfig() bool {
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

const (
	// ControllerPort is the loopback port used by DeBrowser's managed Mihomo API.
	ControllerPort = 19097
	// ListenerPortBase and ListenerPortSpan define DeBrowser's per-instance proxy listener range.
	ListenerPortBase = 21001
	ListenerPortSpan = 1000
)

func isDeBrowserSelfProxyURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return false
	}
	if port != ControllerPort && (port < ListenerPortBase || port >= ListenerPortBase+ListenerPortSpan) {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(strings.Trim(u.Hostname(), "[]")), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsUnspecified()
	}
	return false
}

func resolvePCProxy(req *http.Request) (*url.URL, error) {
	var (
		u   *url.URL
		err error
	)
	if hasEnvProxyConfig() {
		u, err = http.ProxyFromEnvironment(req)
	} else {
		u, err = systemProxyLookupFn(req)
	}
	if err != nil || isDeBrowserSelfProxyURL(u) {
		return nil, err
	}
	return u, nil
}

func newTransportClient(
	proxyFn func(*http.Request) (*url.URL, error),
	dialTimeout, headerTimeout time.Duration,
	dialCtx func(ctx context.Context, network, addr string) (net.Conn, error),
) (*http.Client, *http.Transport) {
	if dialCtx == nil {
		dialCtx = (&net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext
	}
	tr := &http.Transport{
		Proxy:                 proxyFn,
		DialContext:           dialCtx,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		ForceAttemptHTTP2:     true,
		DisableKeepAlives:     true,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, tr
}

type idleTimeoutBody struct {
	rc     io.ReadCloser
	cancel context.CancelFunc
	idle   time.Duration
	reset  chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newIdleTimeoutBody(rc io.ReadCloser, idle time.Duration, cancel context.CancelFunc) io.ReadCloser {
	b := &idleTimeoutBody{
		rc:     rc,
		cancel: cancel,
		idle:   idle,
		reset:  make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	if idle > 0 {
		lifecycle.SafeGo(nil, "mihomo:body-idle-timeout", func() {
			timer := time.NewTimer(idle)
			defer timer.Stop()
			for {
				select {
				case <-b.done:
					return
				case <-b.reset:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(idle)
				case <-timer.C:
					cancel()
					return
				}
			}
		})
	}
	return b
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 && b.idle > 0 {
		select {
		case b.reset <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.once.Do(func() { close(b.done) })
	err := b.rc.Close()
	b.cancel()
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

// matchesProxyOverride reports whether hostPort matches a Windows ProxyOverride
// semicolon-separated bypass list (supporting exact hosts, host:port, "<local>",
// IPv6 literals, and "*" wildcards).
func matchesProxyOverrideURL(override string, u *url.URL) bool {
	if u == nil {
		return false
	}
	hostPort := u.Host
	if _, port := splitOverrideHostPort(hostPort); port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			hostPort = net.JoinHostPort(strings.Trim(hostPort, "[]"), "443")
		case "http":
			hostPort = net.JoinHostPort(strings.Trim(hostPort, "[]"), "80")
		}
	}
	return matchesProxyOverride(override, hostPort)
}

func matchesProxyOverride(override, hostPort string) bool {
	reqHost, reqPort := splitOverrideHostPort(hostPort)
	if override == "" || reqHost == "" {
		return false
	}
	for _, rule := range strings.Split(override, ";") {
		rule = strings.ToLower(strings.TrimSpace(rule))
		if rule == "" {
			continue
		}
		if rule == "<local>" {
			if isLocalOverrideHost(reqHost) {
				return true
			}
			continue
		}
		ruleHost, rulePort := splitOverrideHostPort(rule)
		if rulePort != "" {
			if reqPort == "" || !wildcardMatch(rulePort, reqPort) {
				continue
			}
		}
		if wildcardMatch(ruleHost, reqHost) {
			return true
		}
	}
	return false
}

func splitOverrideHostPort(raw string) (host, port string) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", ""
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return strings.TrimRight(strings.Trim(h, "[]"), "."), p
	}
	return strings.TrimRight(strings.Trim(s, "[]"), "."), ""
}

func isLocalOverrideHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast()
	}
	return !strings.Contains(host, ".")
}

func wildcardMatch(pattern, target string) bool {
	if pattern == target {
		return true
	}
	if !strings.Contains(pattern, "*") {
		return false
	}
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(target) {
		if pi < len(pattern) && pattern[pi] == target[ti] {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
