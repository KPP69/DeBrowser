package service

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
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

func holdExclusiveProfileLock(t *testing.T, dir string) {
	t.Helper()
	lockPath := filepath.Join(dir, "lockfile")
	p, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.CREATE_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
}

// Property (BUG-1A & BUG-1B): a profile directory with an exclusively held
// lockfile is never offered in ListAvailableProfiles and refuses UpdateInstance
// profile swap/rename.
func TestProfileLockfileGatesUpdateAndAvailableProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-lock", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{
		Name: "LockedInst", BrowserID: "reg-lock",
		ProfileMode: ProfileModeCustom, ProfileName: "p_locked1",
	})
	if err != nil {
		t.Fatal(err)
	}
	prof1 := filepath.Join(cfg.Layout.Profiles, "p_locked1")
	prof2 := filepath.Join(cfg.Layout.Profiles, "p_locked2")
	if err := os.MkdirAll(prof2, 0o755); err != nil {
		t.Fatal(err)
	}
	holdExclusiveProfileLock(t, prof1)
	holdExclusiveProfileLock(t, prof2)

	avail, err := svc.ListAvailableProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range avail {
		if p.Name == "p_locked2" {
			t.Fatalf("locked profile %q must not appear in ListAvailableProfiles", p.Name)
		}
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-lock",
		ProfileAction: ProfileActionSwap, ProfileName: "p_locked2",
	}); err == nil {
		t.Fatal("UpdateInstance(ProfileActionSwap) must fail when profile lockfile is held")
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-lock",
		ProfileAction: ProfileActionRename, ProfileName: "p_renamed",
	}); err == nil {
		t.Fatal("UpdateInstance(ProfileActionRename) must fail when profile lockfile is held")
	}
}

// Property (BUG-2): concurrent UpdateInstance(ProfileActionRename) calls never
// detach the real profile directory or leave the instance bound to an empty dir.
func TestConcurrentUpdateRenamePreservesProfileDataProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-ren", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{
		Name: "RenInst", BrowserID: "reg-ren",
		ProfileMode: ProfileModeCustom, ProfileName: "orig_prof",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Layout.Profiles, "orig_prof", "Bookmarks"), []byte(`{"roots":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	for iter := range 20 {
		targetA := fmt.Sprintf("renA_%d", iter)
		targetB := fmt.Sprintf("renB_%d", iter)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = svc.UpdateInstance("", UpdateInstanceInput{
				ID: inst.ID, Name: inst.Name, BrowserID: "reg-ren",
				ProfileAction: ProfileActionRename, ProfileName: targetA,
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = svc.UpdateInstance("", UpdateInstanceInput{
				ID: inst.ID, Name: inst.Name, BrowserID: "reg-ren",
				ProfileAction: ProfileActionRename, ProfileName: targetB,
			})
		}()
		close(start)
		wg.Wait()

		got, err := svc.getInstance(inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		curDir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(got.UserDataDir))
		if _, err := os.Stat(filepath.Join(curDir, "Bookmarks")); err != nil {
			t.Fatalf("iter %d: profile detached! bound dir %q missing Bookmarks: %v", iter, got.UserDataDir, err)
		}
	}
}

// Property (BUG-8): concurrent CreateInstance calls with case-variant names
// allow strictly one creation and reject the duplicate.
func TestConcurrentCreateCaseInsensitiveUniquenessProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-uniq", "fake-browser.exe")

	for iter := range 20 {
		n1 := fmt.Sprintf("CaseName_%d", iter)
		n2 := strings.ToLower(n1)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var okCount atomic.Int32
		wg.Add(2)
		for _, name := range []string{n1, n2} {
			go func(nm string) {
				defer wg.Done()
				<-start
				if _, err := svc.CreateInstance("", CreateInstanceInput{Name: nm, BrowserID: "reg-uniq"}); err == nil {
					okCount.Add(1)
				}
			}(name)
		}
		close(start)
		wg.Wait()
		if okCount.Load() != 1 {
			t.Fatalf("iter %d: expected exactly 1 creation for %q/%q, got %d", iter, n1, n2, okCount.Load())
		}
	}
}

type propRaceProc struct {
	pid       int
	createdAt int64
	exited    chan struct{}
}

func (p *propRaceProc) PID() int                            { return p.pid }
func (p *propRaceProc) CreatedAt() int64                    { return p.createdAt }
func (p *propRaceProc) Exited() <-chan struct{}             { return p.exited }
func (p *propRaceProc) ExitCode() int                       { return 0 }
func (p *propRaceProc) CloseGracefully(time.Duration) error { return runner.ErrNoWindow }

type propRaceLauncher struct{ proc *propRaceProc }

func (l *propRaceLauncher) Launch(string, ...string) (runner.Process, error) { return l.proc, nil }
func (l *propRaceLauncher) Inspect(int) (runner.Info, error) {
	return runner.Info{}, runner.ErrAccessDenied
}
func (l *propRaceLauncher) Open(int, int64) (runner.Process, error) {
	return nil, runner.ErrProcessGone
}

// Property (BUG-9): if an unverified child exits concurrently with
// holdUnconfirmedInstance + detachWatch, the dead instance never wedges in StatusUnknown.
func TestHoldUnconfirmedDetachWatchRaceNeverWedgesProp(t *testing.T) {
	origSettle := startSettleDelay
	origAbort := abortCloseTimeout
	startSettleDelay = 2 * time.Millisecond
	abortCloseTimeout = 2 * time.Millisecond
	t.Cleanup(func() {
		startSettleDelay = origSettle
		abortCloseTimeout = origAbort
	})

	for iter := range 15 {
		proc := &propRaceProc{pid: 50000 + iter, createdAt: int64(800000 + iter), exited: make(chan struct{})}
		svc, _, db := testRuntimeService(t, &propRaceLauncher{proc: proc})
		registerFakeBrowser(t, db, "reg-race", "fake-browser.exe")
		inst, err := svc.CreateInstance("", CreateInstanceInput{Name: fmt.Sprintf("Race_%d", iter), BrowserID: "reg-race"})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				svc.rtMu.Lock()
				v := svc.unverified[inst.ID]
				svc.rtMu.Unlock()
				if v == unverifiedSession {
					close(proc.exited)
					return
				}
				time.Sleep(100 * time.Microsecond)
			}
		}()
		_ = svc.StartInstance("", inst.ID)
		// Wait briefly for watcher cleanup if watcher ran after detachWatch.
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			got, _ := svc.getInstance(inst.ID)
			if got.Status != model.StatusUnknown {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		got, err := svc.getInstance(inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == model.StatusUnknown {
			t.Fatalf("iter %d: dead process wedged in StatusUnknown", iter)
		}
		_ = svc.ServiceShutdown()
	}
}
