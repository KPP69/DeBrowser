package service

// Subscription download helpers (HTTP fetch, size limits, URL checks).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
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
	awsIPv6IMDS = net.ParseIP("fd00:ec2::254")
	// allowLoopbackSubscriptionForTest is strictly for unit tests using
	// httptest.NewServer. Production code always blocks loopback and
	// private (RFC1918 / IPv6 ULA) addresses.
	allowLoopbackSubscriptionForTest bool
)

func isDisallowedSubscriptionIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() {
		return !allowLoopbackSubscriptionForTest
	}
	return ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		ip.Equal(awsIPv6IMDS)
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
			var firstAllowed net.IP
			for _, ipAddr := range ips {
				if isDisallowedSubscriptionIP(ipAddr.IP) {
					return nil, fmt.Errorf("拒绝访问本机或内网地址")
				}
				if firstAllowed == nil {
					firstAllowed = ipAddr.IP
				}
			}
			if firstAllowed == nil {
				return nil, fmt.Errorf("无法解析订阅服务器地址")
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(firstAllowed.String(), port))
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
