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

// Client talks to the Mihomo control API; errors carry only method, path and status (never secrets or URLs).
type Client struct {
	base   string
	secret string
	http   *http.Client
}

func NewClient(port int, secret string) *Client {
	return &Client{
		base:   fmt.Sprintf("http://127.0.0.1:%d", port),
		secret: secret,
		http: &http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		},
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
		_, _ = io.Copy(io.Discard, resp.Body)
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
		return fmt.Errorf("PUT /configs: status %d", status)
	}
	return nil
}
