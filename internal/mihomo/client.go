package mihomo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxDiscardBodyBytes     = 4096
	maxConnectionsBodyBytes = 8 << 20
)

// Client talks to the Mihomo control API over a single pooled HTTP transport;
// errors carry only method, path and status (never secrets or URLs).
type Client struct {
	base      string
	secret    string
	transport *http.Transport
	http      *http.Client
}

func NewClient(port int, secret string) *Client {
	tr := &http.Transport{
		Proxy:               nil,
		IdleConnTimeout:     30 * time.Second,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
	}
	return &Client{
		base:      fmt.Sprintf("http://127.0.0.1:%d", port),
		secret:    secret,
		transport: tr,
		http: &http.Client{
			// Per-call timeouts are enforced via request contexts (e.g. 2s Version, 15s ReloadConfig).
			Timeout:   0,
			Transport: tr,
			// Never follow redirects from the local control API: a redirect
			// could otherwise forward Authorization: Bearer <secret> elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// CloseIdleConnections releases any idle pooled HTTP connections held by Client.
func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	} else if c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func unwrapTransportErr(method, path string, err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		err = uerr.Err
	}
	cleanPath, _, _ := strings.Cut(path, "?")
	return fmt.Errorf("%s %s: %w", method, cleanPath, err)
}

func (c *Client) doRequest(ctx context.Context, method, path string, body io.Reader, readBody bool) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, nil, unwrapTransportErr(method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, unwrapTransportErr(method, path, err)
	}
	defer resp.Body.Close()
	if !readBody {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscardBodyBytes))
		return resp.StatusCode, nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return 0, nil, unwrapTransportErr(method, path, err)
	}
	return resp.StatusCode, data, nil
}

// Version verifies the core answers with the configured shared secret.
func (c *Client) Version(ctx context.Context) error {
	status, _, err := c.doRequest(ctx, http.MethodGet, "/version", nil, false)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET /version: status %d", status)
	}
	return nil
}

// Delay measures the named proxy's connection delay against testURL.
func (c *Client) Delay(ctx context.Context, name, testURL string, timeoutMs int) (int, error) {
	q := url.Values{"url": {testURL}, "timeout": {strconv.Itoa(timeoutMs)}}
	status, body, err := c.doRequest(ctx, http.MethodGet, "/proxies/"+url.PathEscape(name)+"/delay?"+q.Encode(), nil, true)
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("GET /proxies delay: status %d", status)
	}
	var out struct {
		Delay int `json:"delay"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("GET /proxies delay: %w", err)
	}
	return out.Delay, nil
}

// HTTPStatusError reports a non-success HTTP status returned by the Mihomo
// controller API, distinguishing explicit server rejections from transport or
// timeout errors.
type HTTPStatusError struct {
	Method     string
	Path       string
	StatusCode int
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("%s %s: status %d", e.Method, e.Path, e.StatusCode)
}

// ReloadConfig asks the running core to reload configPath.
func (c *Client) ReloadConfig(ctx context.Context, configPath string) error {
	payload, err := json.Marshal(map[string]string{"path": configPath})
	if err != nil {
		return err
	}
	status, _, err := c.doRequest(ctx, http.MethodPut, "/configs?force=true", bytes.NewReader(payload), false)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return &HTTPStatusError{Method: http.MethodPut, Path: "/configs", StatusCode: status}
	}
	return nil
}

// CloseInboundConnections closes active Mihomo connections belonging to the
// given inbound listener name or port so live node switches take effect
// immediately instead of riding stale HTTP/2 or Keep-Alive tunnels.
// Streams GET /connections (capped at 8 MB) outside doRequest's 64 KB limit.
func (c *Client) CloseInboundConnections(ctx context.Context, inboundName string, port int) error {
	if c == nil || (inboundName == "" && port <= 0) {
		return nil
	}
	var names []string
	if inboundName != "" {
		names = []string{inboundName}
	}
	var ports []int
	if port > 0 {
		ports = []int{port}
	}
	return c.closeInboundConnectionsSet(ctx, names, ports)
}

// CloseInboundConnectionsBatch fetches GET /connections once and disconnects
// active tunnels matching any of the given inbound ports ("inst-<port>").
func (c *Client) CloseInboundConnectionsBatch(ctx context.Context, ports []int) error {
	if c == nil || len(ports) == 0 {
		return nil
	}
	names := make([]string, 0, len(ports))
	validPorts := make([]int, 0, len(ports))
	for _, p := range ports {
		if p > 0 {
			names = append(names, fmt.Sprintf("inst-%d", p))
			validPorts = append(validPorts, p)
		}
	}
	if len(validPorts) == 0 {
		return nil
	}
	return c.closeInboundConnectionsSet(ctx, names, validPorts)
}

func (c *Client) closeInboundConnectionsSet(ctx context.Context, inboundNames []string, ports []int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/connections", nil)
	if err != nil {
		return unwrapTransportErr(http.MethodGet, "/connections", err)
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return unwrapTransportErr(http.MethodGet, "/connections", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscardBodyBytes))
		return &HTTPStatusError{Method: http.MethodGet, Path: "/connections", StatusCode: resp.StatusCode}
	}
	var snap struct {
		Connections []struct {
			ID       string `json:"id"`
			Metadata struct {
				InboundName string `json:"inboundName"`
				InboundPort string `json:"inboundPort"`
			} `json:"metadata"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxConnectionsBodyBytes)).Decode(&snap); err != nil {
		return fmt.Errorf("GET /connections: %w", err)
	}
	nameSet := make(map[string]struct{}, len(inboundNames))
	for _, n := range inboundNames {
		if n != "" {
			nameSet[n] = struct{}{}
		}
	}
	portSet := make(map[string]struct{}, len(ports))
	for _, p := range ports {
		if p > 0 {
			portSet[strconv.Itoa(p)] = struct{}{}
		}
	}
	var firstErr error
	for _, conn := range snap.Connections {
		if conn.ID == "" {
			continue
		}
		_, nameMatch := nameSet[conn.Metadata.InboundName]
		_, portMatch := portSet[conn.Metadata.InboundPort]
		if !nameMatch && !portMatch {
			continue
		}
		status, _, derr := c.doRequest(ctx, http.MethodDelete, "/connections/"+url.PathEscape(conn.ID), nil, false)
		if derr != nil {
			if firstErr == nil {
				firstErr = derr
			}
			continue
		}
		if status != http.StatusOK && status != http.StatusNoContent && status != http.StatusNotFound {
			if firstErr == nil {
				firstErr = &HTTPStatusError{Method: http.MethodDelete, Path: "/connections", StatusCode: status}
			}
		}
	}
	return firstErr
}
