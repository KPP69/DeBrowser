package service

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyedMutexRefCountCleanupProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, _ := testRuntimeService(t, fl)

	const (
		goroutines = 24
		iters      = 80
		idSpace    = 12
	)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := range goroutines {
		go func(seed uint64) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(seed+1, seed+101))
			for range iters {
				id := fmt.Sprintf("inst-%d", rng.IntN(idSpace))
				unlock := svc.lockInstanceFiles(id)
				unlock()
			}
		}(uint64(g))
	}
	wg.Wait()

	svc.fileMu.Lock()
	remaining := len(svc.fileLock)
	svc.fileMu.Unlock()
	if remaining != 0 {
		t.Fatalf("fileLock map leaked %d entries after all unlocks", remaining)
	}
}

func TestSafeStartURLProp(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"--load-extension=/tmp/evil", ""},
		{"-incognito", ""},
		{"javascript:alert(1)", ""},
		{"file:///C:/Windows/System32", ""},
		{"chrome://settings", ""},
		{"http://", ""},
		{"https://", ""},
		{"https://example.com", "https://example.com"},
		{"  http://127.0.0.1:8080/path?q=1  ", "http://127.0.0.1:8080/path?q=1"},
	}
	for _, tc := range cases {
		if got := safeStartURL(tc.in); got != tc.want {
			t.Errorf("safeStartURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestServiceShutdownDrainsWatchersWithoutDBWrite(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-sd", "fake-browser.exe")

	origSettle := startSettleDelay
	startSettleDelay = 10 * time.Millisecond
	t.Cleanup(func() { startSettleDelay = origSettle })

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "退出排空", BrowserID: "reg-sd"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.StartInstance("", inst.ID); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- svc.ServiceShutdown()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServiceShutdown returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServiceShutdown hung waiting for watcher goroutine")
	}

	// Browser process must still be alive (shutdown never closes user browsers).
	svc.rtMu.Lock()
	w := svc.procs[inst.ID]
	svc.rtMu.Unlock()
	if w == nil {
		t.Fatal("expected proc watch to remain registered")
	}
	select {
	case <-w.done:
	default:
		t.Fatal("expected watcher done channel to be closed after ServiceShutdown")
	}
	select {
	case <-w.proc.Exited():
		t.Fatal("ServiceShutdown unexpectedly exited browser process")
	default:
	}
}

func TestDeleteInstanceInvokesOnInstanceDeletedHook(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-del", "fake-browser.exe")

	var called atomic.Int32
	var deletedID string
	svc.onInstanceDeleted = func(_ context.Context, id string) {
		deletedID = id
		called.Add(1)
	}

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "删除钩子", BrowserID: "reg-del"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInstance("", inst.ID); err != nil {
		t.Fatal(err)
	}
	if called.Load() != 1 || deletedID != inst.ID {
		t.Fatalf("onInstanceDeleted called=%d id=%q, want 1 and %q", called.Load(), deletedID, inst.ID)
	}
}
