package service

// Subscription download helpers (HTTP fetch, size limits, URL checks).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/mihomo"
)

const (
	proxyMaxFetchedBytes = 16 << 20
	proxyMaxRedirects    = 10
)

func unwrapURLErr(err error) error {
	// *url.Error embeds the full subscription URL (token included) in its
	// message. Operation errors are recorded verbatim in the unified log,
	// and subscription URLs must never be logged — unwrap to the inner
	// cause only.
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return uerr.Err
	}
	return err
}

var (
	// disallowedSubscriptionPrefixes blocks all IANA special-purpose,
	// private, CGNAT (incl. 100.100.100.200 cloud IMDS), NAT64, 6to4,
	// documentation, benchmarking, and reserved ranges after IPv4 unmapping.
	disallowedSubscriptionPrefixes = []netip.Prefix{
		netip.PrefixFrom(netip.AddrFrom4([4]byte{0, 0, 0, 0}), 8),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, 0, 0}), 8),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{240, 0, 0, 0}), 4),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:2::/48"),
		netip.MustParsePrefix("2001:10::/28"),
		netip.MustParsePrefix("2001:20::/28"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
		netip.MustParsePrefix("5f00::/16"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}
)

func isDeBrowserSelfPort(port int) bool {
	return port == proxyControllerPort || (port >= proxyListenerBase && port < proxyListenerBase+proxyListenerSpan)
}

func isLoopbackHostOrIP(host string) bool {
	lower := strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if addr, ok := parseProxyIPAddr(lower); ok {
		return addr.IsLoopback() || addr.IsUnspecified()
	}
	return false
}

// isExplicitLoopbackHost reports whether host is a literal loopback IP or
// localhost/*.localhost (never relying on DNS resolution or 0.0.0.0/::).
func isExplicitLoopbackHost(host string) bool {
	lower := strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if addr, ok := parseProxyIPAddr(lower); ok {
		return addr.IsLoopback()
	}
	return false
}

func isDisallowedSubscriptionIPWithLoopback(ip net.IP, allowLoopback bool) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return !allowLoopback
	}
	if addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, prefix := range disallowedSubscriptionPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func allLoopbackHops(via []*http.Request) bool {
	if len(via) == 0 {
		return false
	}
	for _, prev := range via {
		if prev == nil || prev.URL == nil || !isExplicitLoopbackHost(prev.URL.Hostname()) {
			return false
		}
	}
	return true
}

func checkSubscriptionRedirect(req *http.Request, via []*http.Request) error {
	allowLoopback := false
	if len(via) > 0 {
		allowLoopback = allLoopbackHops(via)
	} else if req != nil && req.URL != nil {
		allowLoopback = isExplicitLoopbackHost(req.URL.Hostname())
	}
	return checkSubscriptionRedirectWithLoopback(req, via, allowLoopback)
}

func checkSubscriptionRedirectWithLoopback(req *http.Request, via []*http.Request, allowLoopback bool) error {
	if len(via) >= proxyMaxRedirects {
		return fmt.Errorf("订阅重定向次数超过上限（%d）", proxyMaxRedirects)
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("订阅地址只允许 http/https 协议")
	}
	if len(via) > 0 && strings.ToLower(via[len(via)-1].URL.Scheme) == "https" && scheme == "http" {
		return fmt.Errorf("拒绝从 HTTPS 重定向降级到 HTTP")
	}
	host := strings.TrimSuffix(strings.ToLower(req.URL.Hostname()), ".")
	if host == "metadata.google.internal" || host == "metadata.goog" {
		return fmt.Errorf("拒绝访问内网地址")
	}
	if p, perr := strconv.Atoi(req.URL.Port()); perr == nil && isDeBrowserSelfPort(p) && isLoopbackHostOrIP(host) {
		return fmt.Errorf("拒绝访问本地代理服务端口")
	}
	if !allowLoopback && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
		return fmt.Errorf("拒绝访问内网地址")
	}
	if addr, ok := parseProxyIPAddr(host); ok && isDisallowedSubscriptionIPWithLoopback(net.IP(addr.AsSlice()), allowLoopback) {
		return fmt.Errorf("拒绝访问内网地址")
	}
	return nil
}

func subscriptionDirectDialContextFor(allowLoopback *atomic.Bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialer := &net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if p, perr := strconv.Atoi(port); perr == nil && isDeBrowserSelfPort(p) && isLoopbackHostOrIP(host) {
			return nil, fmt.Errorf("拒绝访问本地代理服务端口")
		}
		if ip := net.ParseIP(host); ip != nil {
			if isDisallowedSubscriptionIPWithLoopback(ip, allowLoopback != nil && allowLoopback.Load()) {
				return nil, fmt.Errorf("拒绝访问内网地址")
			}
			return dialer.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		allowed := make([]net.IP, 0, len(ips))
		dialPort, _ := strconv.Atoi(port)
		hostAllowsLoopback := allowLoopback != nil && allowLoopback.Load() && isExplicitLoopbackHost(host)
		for _, ipAddr := range ips {
			if isDeBrowserSelfPort(dialPort) && ipAddr.IP.IsLoopback() {
				return nil, fmt.Errorf("拒绝访问本地代理服务端口")
			}
			if isDisallowedSubscriptionIPWithLoopback(ipAddr.IP, hostAllowsLoopback) {
				return nil, fmt.Errorf("拒绝访问内网地址")
			}
			allowed = append(allowed, ipAddr.IP)
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("无法解析订阅服务器地址")
		}
		var lastErr error
		for _, ip := range allowed {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

func fetchSubscriptionHTTP(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, unwrapURLErr(err)
	}
	var loopbackOK atomic.Bool
	loopbackOK.Store(isExplicitLoopbackHost(req.URL.Hostname()))
	checkRedirect := func(next *http.Request, via []*http.Request) error {
		if len(via) > 0 && !allLoopbackHops(via) {
			loopbackOK.Store(false)
		}
		if err := checkSubscriptionRedirectWithLoopback(next, via, loopbackOK.Load()); err != nil {
			return err
		}
		if next != nil && next.URL != nil && !isExplicitLoopbackHost(next.URL.Hostname()) {
			loopbackOK.Store(false)
		}
		return nil
	}
	if err := checkRedirect(req, nil); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mihomo/"+strings.TrimPrefix(mihomo.CoreVersion, "v"))
	resp, err := mihomo.DoWithSystemProxy(
		ctx,
		req,
		30*time.Second,
		mihomo.WithDirectDialContext(subscriptionDirectDialContextFor(&loopbackOK)),
		mihomo.WithCheckRedirect(checkRedirect),
		mihomo.WithNoDirectFallback(),
	)
	if err != nil {
		return nil, unwrapURLErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, proxyMaxFetchedBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > proxyMaxFetchedBytes {
		return nil, fmt.Errorf("订阅内容超过上限（%d MB）", proxyMaxFetchedBytes>>20)
	}
	return body, nil
}
