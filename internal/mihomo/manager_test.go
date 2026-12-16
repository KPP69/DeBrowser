package mihomo

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChild struct {
	waitCh   chan error
	killOnce sync.Once
	killed   atomic.Bool
}

func newFakeChild() *fakeChild {
	return &fakeChild{waitCh: make(chan error, 1)}
}

func (f *fakeChild) Wait() error {
	return <-f.waitCh
}

func (f *fakeChild) Kill() error {
	f.killed.Store(true)
	f.killOnce.Do(func() {
		f.waitCh <- errors.New("killed")
	})
	return nil
}

func (f *fakeChild) exitWith(err error) {
	f.killOnce.Do(func() {
		f.waitCh <- err
	})
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestManagerStartReadinessCancelsPromptly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("mixed-port: 0\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	child := newFakeChild()
	origStart := startCoreChild
	origEnsure := ensureBinaryFn
	t.Cleanup(func() {
		startCoreChild = origStart
		ensureBinaryFn = origEnsure
	})
	ensureBinaryFn = func(context.Context, string) error { return nil }
	startCoreChild = func(string, []string, string, *os.File) (childProcess, error) {
		return child, nil
	}

	port := freeLocalPort(t)
	mgr := NewManager(dir)
	client := NewClient(port, "test-secret")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Let the first Version() probe fail immediately (connection refused) and
	// enter the 250ms readiness wait, then cancel.
	var cancelAt time.Time
	time.AfterFunc(40*time.Millisecond, func() {
		cancelAt = time.Now()
		cancel()
	})

	err := mgr.Start(ctx, port, client)
	elapsedSinceCancel := time.Since(cancelAt)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Start err = %v, want context.Canceled", err)
	}
	if elapsedSinceCancel >= 100*time.Millisecond {
		t.Fatalf("Start took %v after cancel, want < 100ms (must not sleep full 250ms)", elapsedSinceCancel)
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
	t.Cleanup(func() {
		startCoreChild = origStart
		ensureBinaryFn = origEnsure
	})
	ensureBinaryFn = func(context.Context, string) error { return nil }
	startCoreChild = func(string, []string, string, *os.File) (childProcess, error) {
		return child, nil
	}

	port := freeLocalPort(t)
	mgr := NewManager(dir)
	client := NewClient(port, "test-secret")

	var exitAt time.Time
	time.AfterFunc(40*time.Millisecond, func() {
		exitAt = time.Now()
		child.exitWith(errors.New("crash exit"))
	})

	err := mgr.Start(context.Background(), port, client)
	elapsedSinceExit := time.Since(exitAt)

	if err == nil {
		t.Fatal("expected error when child exits during readiness wait")
	}
	if elapsedSinceExit >= 100*time.Millisecond {
		t.Fatalf("Start took %v after child exit, want < 100ms", elapsedSinceExit)
	}
}
