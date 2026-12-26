package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
)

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

// Regression (BUG-1A & BUG-1B): a profile directory with an exclusively held
// lockfile is never offered in ListAvailableProfiles and refuses UpdateInstance
// profile swap/rename.
func TestProfileLockfileGatesUpdateAndAvailable(t *testing.T) {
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

// Regression (BUG-9): if an unverified child exits concurrently with
// holdUnconfirmedInstance + detachWatch, the dead instance never wedges in StatusUnknown.
func TestHoldUnconfirmedDetachWatchRaceNeverWedges(t *testing.T) {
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
		deadline := time.Now().Add(3 * time.Second)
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

func TestIsStrictlyWithinDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "profiles")
	child := filepath.Join(root, "inst_01")
	sibling := root + "_other"

	if !isStrictlyWithinDir(child, root) {
		t.Fatalf("child %q must be strictly within %q", child, root)
	}
	if isStrictlyWithinDir(root, root) {
		t.Fatalf("root itself must not be strictly within root")
	}
	if isStrictlyWithinDir(filepath.Join(sibling, "inst_01"), root) {
		t.Fatalf("sibling prefix path must be rejected")
	}
	if runtime.GOOS == "windows" {
		if !isStrictlyWithinDir(strings.ToLower(child), strings.ToUpper(root)) {
			t.Fatalf("Windows path check must tolerate drive/directory case mismatch")
		}
	}
}

func TestStopAllForShutdownGracefulAndForceFallback(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-all-sd", "fake-browser.exe")

	origSettle := startSettleDelay
	startSettleDelay = 10 * time.Millisecond
	t.Cleanup(func() { startSettleDelay = origSettle })

	graceInst, err := svc.CreateInstance("", CreateInstanceInput{Name: "正常退出实例", BrowserID: "reg-all-sd"})
	if err != nil {
		t.Fatal(err)
	}
	stubbornInst, err := svc.CreateInstance("", CreateInstanceInput{Name: "顽固弹窗实例", BrowserID: "reg-all-sd"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.StartInstance("", graceInst.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.StartInstance("", stubbornInst.ID); err != nil {
		t.Fatal(err)
	}

	svc.rtMu.Lock()
	graceProc := svc.procs[graceInst.ID].proc.(*fakeProcess)
	stubbornProc := svc.procs[stubbornInst.ID].proc.(*fakeProcess)
	svc.rtMu.Unlock()
	stubbornProc.closeErr = fmt.Errorf("blocked by beforeunload confirm")

	StopAllInstancesForShutdown(svc, 50*time.Millisecond)

	if graceProc.closes != 1 || graceProc.forceCloses != 0 {
		t.Fatalf("graceful proc closes=%d forceCloses=%d, want 1 and 0", graceProc.closes, graceProc.forceCloses)
	}
	if stubbornProc.closes != 1 || stubbornProc.forceCloses != 1 {
		t.Fatalf("stubborn proc closes=%d forceCloses=%d, want 1 and 1", stubbornProc.closes, stubbornProc.forceCloses)
	}
	for _, id := range []string{graceInst.ID, stubbornInst.ID} {
		inst, err := svc.store.GetInstance(context.Background(), id)
		if err != nil {
			t.Fatalf("GetInstance(%s): %v", id, err)
		}
		if inst.Status != model.StatusStopped {
			t.Fatalf("instance %s status=%q, want %q", id, inst.Status, model.StatusStopped)
		}
	}
}

func TestStartInstanceRejectedAfterShutdownBegins(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-sd-gate", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "退出后拦截启动", BrowserID: "reg-sd-gate"})
	if err != nil {
		t.Fatal(err)
	}
	StopAllInstancesForShutdown(svc, 50*time.Millisecond)
	if err := svc.StartInstance("", inst.ID); err == nil {
		t.Fatal("expected StartInstance to fail after StopAllInstancesForShutdown")
	}
}
