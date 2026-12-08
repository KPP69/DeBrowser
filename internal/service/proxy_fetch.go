package service

// Subscription download helpers (HTTP fetch, SSRF protection, size limits).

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
)

func isDisallowedSubscriptionIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func validateSubscriptionHost(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("订阅地址必须是 http:// 或 https://")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("出于安全限制，禁止访问本机或内网订阅地址")
	}
	if ip := net.ParseIP(host); ip != nil && isDisallowedSubscriptionIP(ip) {
		return fmt.Errorf("出于安全限制，禁止访问本机或内网订阅地址")
	}
	return nil
}

func fetchSubscriptionHTTP(ctx context.Context, rawURL string) ([]byte, error) {
	if err := validateSubscriptionHost(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mihomo/"+strings.TrimPrefix(mihomo.CoreVersion, "v"))
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(dctx, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if isDisallowedSubscriptionIP(ip.IP) {
					return nil, fmt.Errorf("出于安全限制，禁止访问本机或内网订阅地址")
				}
			}
			return dialer.DialContext(dctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("订阅重定向次数过多")
			}
			return validateSubscriptionHost(r.URL.String())
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, proxyMaxFetchedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > proxyMaxFetchedBytes {
		return nil, fmt.Errorf("订阅内容超过 16 MB 大小限制")
	}
	return body, nil
}
