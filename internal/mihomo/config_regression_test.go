package mihomo

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClientTransportErrorsNeverLeakURLOrSecret(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	const secret = "top-secret-bearer-token"
	cl := NewClient(port, secret)

	calls := []struct {
		name string
		fn   func() error
	}{
		{"Version", func() error { return cl.Version(context.Background()) }},
		{"ReloadConfig", func() error { return cl.ReloadConfig(context.Background(), `C:\tmp\config.yaml`) }},
		{"Delay", func() error {
			_, err := cl.Delay(context.Background(), "n-1", "http://secret-target.example/probe?token=xyz", 500)
			return err
		}},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil {
				t.Fatal("expected error on closed port")
			}
			msg := err.Error()
			for _, forbidden := range []string{"http://", "https://", "secret-target.example", "token=xyz", secret} {
				if strings.Contains(msg, forbidden) {
					t.Fatalf("%s error leaked %q: %v", tc.name, forbidden, err)
				}
			}
		})
	}
}

func TestPR3A_ClientDoesNotFollowRedirectsWithSecret(t *testing.T) {
	var leakedAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(redirecting.Close)

	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(redirecting.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := os.Stat(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := parsePortForTest(portStr, &port); err != nil {
		t.Fatal(err)
	}
	c := NewClient(port, "top-secret-bearer")
	defer c.CloseIdleConnections()

	if err := c.Version(context.Background()); err == nil {
		t.Fatal("D4-P1-4: Version followed 302 redirect instead of failing on non-200")
	}
	if leakedAuth != "" {
		t.Fatalf("D4-P1-4: redirect leaked Authorization header %q to target server", leakedAuth)
	}
}

func parsePortForTest(s string, out *int) (int, error) {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	*out = n
	return n, nil
}

func TestPR3A_ProbePortFastAndAccurate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	if !ProbePort(port) {
		_ = ln.Close()
		t.Fatalf("D4-P1-5: ProbePort(%d) = false while bound, want true", port)
	}
	_ = ln.Close()

	start := time.Now()
	if ProbePort(port) {
		t.Fatalf("D4-P1-5: ProbePort(%d) = true after close, want false", port)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("D4-P1-5: ProbePort on free port took %v, want <=500ms", elapsed)
	}
}

func TestPR3A_RotatingLogWriterBoundsSizeLive(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "core.log")
	w := newRotatingLogWriter(logPath, 256, nil)
	chunk := []byte(strings.Repeat("L", 100) + "\n")
	for i := 0; i < 10; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("Write[%d]: %v", i, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	fi1, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat core.log: %v", err)
	}
	fi2, err := os.Stat(logPath + ".1")
	if err != nil {
		t.Fatalf("D4-P2-6: expected rotated core.log.1: %v", err)
	}
	if fi1.Size() > 256 || fi2.Size() > 256 {
		t.Fatalf("D4-P2-6: rotated sizes exceeded 256B cap: active=%d backup=%d", fi1.Size(), fi2.Size())
	}
}

type stubbornChild struct {
	exitCh chan error
}

func (s *stubbornChild) Wait() error { return <-s.exitCh }
func (s *stubbornChild) Kill() error { return nil } // refuses to exit on Kill

func TestPR3A_ManagerStartRejectsZombieAfterTimedOutStop(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("mixed-port: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origStart := startCoreChild
	origEnsure := ensureBinaryFn
	origStopWait := stopWaitTimeout
	t.Cleanup(func() {
		startCoreChild = origStart
		ensureBinaryFn = origEnsure
		stopWaitTimeout = origStopWait
	})
	stopWaitTimeout = 40 * time.Millisecond
	ensureBinaryFn = func(context.Context, string) error { return nil }

	zombie := &stubbornChild{exitCh: make(chan error, 1)}
	t.Cleanup(func() { zombie.exitCh <- nil })
	startCoreChild = func(string, []string, string, *os.File) (childProcess, error) {
		return zombie, nil
	}

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(okSrv.Close)
	client := &Client{base: okSrv.URL, secret: "s", http: okSrv.Client()}

	mgr := NewManager(dir)
	port := freeLocalPort(t)
	if err := mgr.Start(context.Background(), port, client); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	if err := mgr.Stop(); err == nil {
		t.Fatal("expected Stop timeout error for stubborn child")
	}
	// D4-P2-2: Start after timed-out Stop must fail closed, never return nil!
	if err := mgr.Start(context.Background(), port, client); err == nil {
		t.Fatal("D4-P2-2: Manager.Start returned nil on zombie child after timed-out Stop")
	}
}
