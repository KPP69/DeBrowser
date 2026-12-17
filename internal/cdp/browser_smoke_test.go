package cdp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func findSystemBrowser() string {
	var candidates []string
	if runtime.GOOS == "windows" {
		for _, bin := range []string{"chrome.exe", "msedge.exe"} {
			if p, err := exec.LookPath(bin); err == nil {
				return p
			}
		}
		pf := os.Getenv("ProgramFiles")
		pf86 := os.Getenv("ProgramFiles(x86)")
		local := os.Getenv("LocalAppData")
		for _, base := range []string{pf, pf86, local} {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
	} else {
		for _, bin := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
			if p, err := exec.LookPath(bin); err == nil {
				return p
			}
		}
		candidates = append(candidates,
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/google-chrome",
		)
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// stderrWSWatcher scans browser stderr for a DevTools WebSocket URL without
// ever blocking writes or racing with cmd.Wait().
type stderrWSWatcher struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wsCh  chan string
	found bool
}

func newStderrWSWatcher() *stderrWSWatcher {
	return &stderrWSWatcher{wsCh: make(chan string, 1)}
}

func (w *stderrWSWatcher) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.found {
		_, _ = w.buf.Write(p)
		s := w.buf.String()
		if idx := strings.Index(s, "ws://127.0.0.1:"); idx >= 0 {
			rest := s[idx:]
			if nl := strings.IndexAny(rest, "\r\n \t"); nl > 0 {
				wsURL := rest[:nl]
				w.found = true
				select {
				case w.wsCh <- wsURL:
				default:
				}
			}
		}
	}
	return len(p), nil
}

func waitBrowserWSURL(ctx context.Context, userDataDir string, watcher *stderrWSWatcher) (string, error) {
	activePortPath := filepath.Join(userDataDir, "DevToolsActivePort")
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case ws := <-watcher.wsCh:
			return ws, nil
		case <-ctx.Done():
			return "", fmt.Errorf("timed out waiting for browser DevTools WebSocket URL: %w", ctx.Err())
		case <-ticker.C:
			raw, err := os.ReadFile(activePortPath)
			if err != nil {
				continue
			}
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) >= 2 {
				port := strings.TrimSpace(lines[0])
				wsPath := strings.TrimSpace(lines[1])
				if port != "" && strings.HasPrefix(wsPath, "/") {
					return fmt.Sprintf("ws://127.0.0.1:%s%s", port, wsPath), nil
				}
			}
		}
	}
}

func evalPageInfo(ctx context.Context, client *Client, sessionID string) (title, href string, ok bool) {
	raw, err := client.Call(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    "JSON.stringify({title: document.title, href: location.href})",
		"returnByValue": true,
	})
	if err != nil {
		return "", "", false
	}
	var evalRes struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &evalRes) != nil || evalRes.Result.Value == "" {
		return "", "", false
	}
	var pageInfo struct {
		Title string `json:"title"`
		Href  string `json:"href"`
	}
	if json.Unmarshal([]byte(evalRes.Result.Value), &pageInfo) != nil {
		return "", "", false
	}
	return pageInfo.Title, pageInfo.Href, true
}

func waitPageMatch(ctx context.Context, client *Client, sessionID, wantTitle, wantURLPrefix string, maxWait time.Duration) (title, href string, blocked bool) {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		if t, u, ok := evalPageInfo(ctx, client, sessionID); ok {
			title, href = t, u
			if title == wantTitle && strings.HasPrefix(href, wantURLPrefix) {
				return title, href, false
			}
			if strings.HasPrefix(href, "chrome-error://") {
				return title, href, true
			}
		}
		select {
		case <-ctx.Done():
			return title, href, false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return title, href, false
}

func TestRealBrowserCDPSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real browser smoke in -short mode")
	}
	browserBin := findSystemBrowser()
	if browserBin == "" {
		t.Skip("no system Chrome/Edge found")
	}

	const wantTitle = "DeBrowser CDP Smoke"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body><h1>OK</h1></body></html>", wantTitle)
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	userDataDir := t.TempDir()
	args := []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-gpu",
		"--remote-debugging-port=0",
		"--user-data-dir=" + userDataDir,
		"--no-first-run",
		"--no-default-browser-check",
	}
	watcher := newStderrWSWatcher()
	cmd := exec.Command(browserBin, args...)
	cmd.Stderr = watcher
	if err := cmd.Start(); err != nil {
		t.Fatalf("start browser %s: %v", browserBin, err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()
	t.Cleanup(func() {
		select {
		case <-waitDone:
		default:
			_ = cmd.Process.Kill()
			select {
			case <-waitDone:
			case <-time.After(2 * time.Second):
			}
		}
	})

	wsURL, err := waitBrowserWSURL(ctx, userDataDir, watcher)
	if err != nil {
		t.Fatalf("discover wsURL: %v", err)
	}

	client, err := Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("cdp.Dial(%s): %v", wsURL, err)
	}
	defer client.Close()

	// 1. Verify Browser.getVersion handshake.
	verRaw, err := client.Call(ctx, "", "Browser.getVersion", nil)
	if err != nil {
		t.Fatalf("Browser.getVersion: %v", err)
	}
	var ver struct {
		Product         string `json:"product"`
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(verRaw, &ver); err != nil {
		t.Fatalf("unmarshal Browser.getVersion: %v", err)
	}
	if ver.Product == "" {
		t.Fatalf("Browser.getVersion returned empty product: %s", string(verRaw))
	}

	// 2. Open local test page on 127.0.0.1 and verify title and URL.
	targetID, err := client.CallString(ctx, "", "Target.createTarget", map[string]any{
		"url": srv.URL,
	}, "targetId")
	if err != nil {
		t.Fatalf("Target.createTarget: %v", err)
	}
	sessionID, err := client.CallString(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": targetID,
		"flatten":  true,
	}, "sessionId")
	if err != nil {
		t.Fatalf("Target.attachToTarget: %v", err)
	}

	wantURL := srv.URL
	gotTitle, gotURL, blocked := waitPageMatch(ctx, client, sessionID, wantTitle, wantURL, 5*time.Second)

	// Some managed environments block literal 127.0.0.1 via browser URLBlocklist;
	// fall back to a secondary loopback address (127.0.0.2) still served locally.
	if blocked {
		if ln, err := net.Listen("tcp", "127.0.0.2:0"); err == nil {
			altSrv := httptest.NewUnstartedServer(handler)
			altSrv.Listener = ln
			altSrv.Start()
			defer altSrv.Close()
			wantURL = altSrv.URL
			if _, err := client.Call(ctx, sessionID, "Page.navigate", map[string]any{"url": wantURL}); err != nil {
				t.Fatalf("Page.navigate fallback(%s): %v", wantURL, err)
			}
			gotTitle, gotURL, _ = waitPageMatch(ctx, client, sessionID, wantTitle, wantURL, 5*time.Second)
		}
	}

	if gotTitle != wantTitle || !strings.HasPrefix(gotURL, wantURL) {
		t.Fatalf("unexpected page state: title=%q (want %q), url=%q (want prefix %q)", gotTitle, wantTitle, gotURL, wantURL)
	}

	// 3. Gracefully close browser via Browser.close and confirm exit within explicit timeout.
	if _, err := client.Call(ctx, "", "Browser.close", nil); err != nil {
		t.Fatalf("Browser.close: %v", err)
	}
	client.Close()

	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-waitDone
		t.Fatal("browser process did not exit within 5s after Browser.close")
	}
}
