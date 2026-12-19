package mihomo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChild struct {
	exitCh chan error
	once   sync.Once
	killed atomic.Bool
}

func newFakeChild() *fakeChild {
	return &fakeChild{exitCh: make(chan error, 1)}
}

func (f *fakeChild) Wait() error {
	return <-f.exitCh
}

func (f *fakeChild) Kill() error {
	f.killed.Store(true)
	f.once.Do(func() {
		f.exitCh <- errors.New("killed")
	})
	return nil
}

func (f *fakeChild) exitWith(err error) {
	f.once.Do(func() {
		f.exitCh <- err
	})
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func newNotReadyProbeServer(t *testing.T) (*httptest.Server, *Client, <-chan struct{}) {
	t.Helper()
	probed := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case probed <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	client := &Client{
		base:   srv.URL,
		secret: "test-secret",
		http:   srv.Client(),
	}
	return srv, client, probed
}

func TestManagerStartReadinessCancelsPromptly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("mixed-port: 0\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	child := newFakeChild()
	origStart := startCoreChild
	origEnsure := ensureBinaryFn
	origPoll := readinessPollInterval
	t.Cleanup(func() {
		startCoreChild = origStart
		ensureBinaryFn = origEnsure
		readinessPollInterval = origPoll
	})
	readinessPollInterval = 2 * time.Second
	ensureBinaryFn = func(context.Context, string) error { return nil }
	startCoreChild = func(string, []string, string, *os.File) (childProcess, error) {
		return child, nil
	}

	_, client, probed := newNotReadyProbeServer(t)
	port := freeLocalPort(t)
	mgr := NewManager(dir)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Wait deterministically until the first Version() probe completes and Start
	// enters the 2s readiness wait, then cancel. This avoids OS-dependent TCP
	// connection-refused latency (especially on Windows loopback) racing with a
	// fixed wall-clock timer.
	cancelAtCh := make(chan time.Time, 1)
	go func() {
		<-probed
		time.Sleep(15 * time.Millisecond)
		cancelAtCh <- time.Now()
		cancel()
	}()

	err := mgr.Start(ctx, port, client)
	cancelAt := <-cancelAtCh
	elapsedSinceCancel := time.Since(cancelAt)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Start err = %v, want context.Canceled", err)
	}
	if elapsedSinceCancel >= 500*time.Millisecond {
		t.Fatalf("Start took %v after cancel, want < 500ms (must not sleep full %v)", elapsedSinceCancel, readinessPollInterval)
	}
	if !child.killed.Load() {
		t.Fatal("expected fake child to be killed on context cancellation")
	}
}

func TestManagerStartReadinessExitsPromptlyOnChildExit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("mixed-port: 0\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	child := newFakeChild()
	origStart := startCoreChild
	origEnsure := ensureBinaryFn
	origPoll := readinessPollInterval
	t.Cleanup(func() {
		startCoreChild = origStart
		ensureBinaryFn = origEnsure
		readinessPollInterval = origPoll
	})
	readinessPollInterval = 2 * time.Second
	ensureBinaryFn = func(context.Context, string) error { return nil }
	startCoreChild = func(string, []string, string, *os.File) (childProcess, error) {
		return child, nil
	}

	_, client, probed := newNotReadyProbeServer(t)
	port := freeLocalPort(t)
	mgr := NewManager(dir)

	exitAtCh := make(chan time.Time, 1)
	go func() {
		<-probed
		time.Sleep(15 * time.Millisecond)
		exitAtCh <- time.Now()
		child.exitWith(errors.New("crash exit"))
	}()

	err := mgr.Start(context.Background(), port, client)
	exitAt := <-exitAtCh
	elapsedSinceExit := time.Since(exitAt)

	if err == nil {
		t.Fatal("expected error when child exits during readiness wait")
	}
	if elapsedSinceExit >= 500*time.Millisecond {
		t.Fatalf("Start took %v after child exit, want < 500ms (must not sleep full %v)", elapsedSinceExit, readinessPollInterval)
	}
}

func TestManagerStartNilStartCoreChildReturnsError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("mixed-port: 0\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	origStart := startCoreChild
	origEnsure := ensureBinaryFn
	t.Cleanup(func() {
		startCoreChild = origStart
		ensureBinaryFn = origEnsure
	})
	ensureBinaryFn = func(context.Context, string) error { return nil }
	startCoreChild = nil

	mgr := NewManager(dir)
	port := freeLocalPort(t)
	client := NewClient(port, "test-secret")

	err := mgr.Start(context.Background(), port, client)
	if err == nil {
		t.Fatal("expected error when startCoreChild is nil")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "core.log")); !os.IsNotExist(statErr) {
		t.Fatalf("expected core.log not to be created when startCoreChild is nil, stat err=%v", statErr)
	}
	if mgr.logFile != nil {
		t.Fatal("expected no leaked logFile handle on Manager")
	}
}
