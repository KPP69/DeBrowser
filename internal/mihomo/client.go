package mihomo

// A minimal client for the core's control API — only what the
// proxy module uses: proving the core answers (and that it is
// the core DeBrowser started, via the shared secret) and
// asking it to reload its configuration after a change. Errors
// carry only the method, path and status: never the secret and
// never a URL.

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

type Client struct {
	base   string
	secret string
	http   *http.Client
}

func NewClient(port int, secret string) *Client {
	return &Client{
		base:   fmt.Sprintf("http://127.0.0.1:%d", port),
		secret: secret,
		http:   &http.Client{Timeout: 10 * time.Second},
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

func (c *Client) do(ctx context.Context, method, path string) (int, error) {
	status, _, err := c.doRequest(ctx, method, path, nil, false)
	return status, err
}

func (c *Client) doBody(ctx context.Context, method, path string, body io.Reader) (int, error) {
	status, _, err := c.doRequest(ctx, method, path, body, false)
	return status, err
}

// Version reports whether the core answers its version
// endpoint. With the secret configured, a 200 also proves the
// answering process holds the same secret — i.e. it is the
// core DeBrowser started, not a foreign program.
func (c *Client) Version(ctx context.Context) error {
	status, err := c.do(ctx, http.MethodGet, "/version")
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET /version: status %d", status)
	}
	return nil
}

// doRead is doBody but returns the response body (bounded).
func (c *Client) doRead(ctx context.Context, method, path string) (int, []byte, error) {
	return c.doRequest(ctx, method, path, nil, true)
}

// Delay measures the named proxy's connection delay against
// testURL via the core's native per-proxy delay endpoint: the
// core dials the target THROUGH that proxy, so a returned
// delay proves the node itself can carry a connection.
// timeoutMs bounds the core-side measurement.
func (c *Client) Delay(ctx context.Context, name, testURL string, timeoutMs int) (int, error) {
	q := url.Values{}
	q.Set("url", testURL)
	q.Set("timeout", strconv.Itoa(timeoutMs))
	status, body, err := c.doRead(ctx, http.MethodGet, "/proxies/"+url.PathEscape(name)+"/delay?"+q.Encode())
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

// ReloadConfig asks the running core to load the given
// configuration file (used after bindings or nodes change).
// The endpoint requires the path in a JSON body — an empty
// body is a 400.
func (c *Client) ReloadConfig(ctx context.Context, configPath string) error {
	payload, err := json.Marshal(map[string]string{"path": configPath})
	if err != nil {
		return err
	}
	status, err := c.doBody(ctx, http.MethodPut, "/configs?force=true", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return fmt.Errorf("PUT /configs: status %d", status)
	}
	return nil
}
