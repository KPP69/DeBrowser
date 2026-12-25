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
	// allowLoopbackSubscriptionForTest is strictly for unit tests using
	// httptest.NewServer. Production code always blocks loopback and all
	// non-global (private, CGNAT, link-local, transition, reserved) IPs.
	allowLoopbackSubscriptionForTest atomic.Bool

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

func isDisallowedSubscriptionIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return !allowLoopbackSubscriptionForTest.Load()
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

func checkSubscriptionRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= proxyMaxRedirects {
		return fmt.Errorf("订阅重定向次数超过上限（%d）", proxyMaxRedirects)
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("订阅重定向只允许 http/https 协议")
	}
	if len(via) > 0 && strings.ToLower(via[len(via)-1].URL.Scheme) == "https" && scheme == "http" {
		return fmt.Errorf("拒绝从 HTTPS 重定向降级到 HTTP")
	}
	return nil
}

func newSubscriptionHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil {
				if isDisallowedSubscriptionIP(ip) {
					return nil, fmt.Errorf("拒绝访问本机或内网地址")
				}
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			allowed := make([]net.IP, 0, len(ips))
			for _, ipAddr := range ips {
				if isDisallowedSubscriptionIP(ipAddr.IP) {
					return nil, fmt.Errorf("拒绝访问本机或内网地址")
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
		},
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     transport,
		CheckRedirect: checkSubscriptionRedirect,
	}
}

func fetchSubscriptionHTTP(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, unwrapURLErr(err)
	}
	req.Header.Set("User-Agent", "mihomo/"+strings.TrimPrefix(mihomo.CoreVersion, "v"))
	client := newSubscriptionHTTPClient()
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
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
