package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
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
		done <- svc.shutdown()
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
func (p *propRaceProc) Close() error                        { return nil }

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
		_ = svc.shutdown()
	}
}

// Regression: when holdUnconfirmedInstance fails to persist UpsertInstanceRuntime
// during launch abort, closing proc.exited later must clear unverifiedSession
// instead of leaving the instance permanently wedged in StatusUnknown.
func TestHoldUnconfirmedPersistFailureClearsOnExit(t *testing.T) {
	origSettle := startSettleDelay
	origAbort := abortCloseTimeout
	startSettleDelay = 2 * time.Millisecond
	abortCloseTimeout = 2 * time.Millisecond
	t.Cleanup(func() {
		startSettleDelay = origSettle
		abortCloseTimeout = origAbort
	})

	proc := &propRaceProc{pid: 61001, createdAt: 910001, exited: make(chan struct{})}
	svc, _, db := testRuntimeService(t, &propRaceLauncher{proc: proc})
	registerFakeBrowser(t, db, "reg-persist-fail", "fake-browser.exe")
	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "PersistFail", BrowserID: "reg-persist-fail"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(context.Background(), `
		CREATE TRIGGER fail_runtime_insert BEFORE INSERT ON instance_runtime
		BEGIN
			SELECT RAISE(ABORT, 'injected upsert failure');
		END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if err := svc.StartInstance("", inst.ID); err == nil {
		t.Fatal("expected StartInstance to fail when Inspect and UpsertInstanceRuntime fail")
	}
	got, err := svc.getInstance(inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusUnknown {
		t.Fatalf("expected StatusUnknown while process is still alive, got %s", got.Status)
	}

	close(proc.exited)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _ = svc.getInstance(inst.ID)
		if got.Status != model.StatusUnknown {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got.Status == model.StatusUnknown {
		t.Fatal("instance stayed wedged in StatusUnknown after proc.exited closed")
	}
	_ = svc.shutdown()
}

type reconcileRaceLauncher struct {
	info  runner.Info
	err   error
	opens atomic.Int32
}

func (l *reconcileRaceLauncher) Launch(string, ...string) (runner.Process, error) {
	return nil, runner.ErrAccessDenied
}
func (l *reconcileRaceLauncher) Inspect(int) (runner.Info, error) {
	return l.info, l.err
}
func (l *reconcileRaceLauncher) Open(pid int, createdAt int64) (runner.Process, error) {
	l.opens.Add(1)
	return &propRaceProc{pid: pid, createdAt: createdAt, exited: make(chan struct{})}, nil
}

// Regression: concurrent reconcileOne / tryRecoverUnverified calls must not
// overwrite an already-installed watcher or clear its runtime state.
func TestReconcileOneConcurrentDoesNotOverwriteActiveWatcher(t *testing.T) {
	fl := &reconcileRaceLauncher{}
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-rec", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "ReconcileRace", BrowserID: "reg-rec"})
	if err != nil {
		t.Fatal(err)
	}
	absDir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(inst.UserDataDir))
	rt := model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              72001,
		ProcessCreatedAt: 920001,
		Platform:         "windows",
		ExecutablePath:   "fake-browser.exe",
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}
	if err := svc.store.UpsertInstanceRuntime(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	fl.info = runner.Info{
		PID:            rt.PID,
		CreatedAt:      rt.ProcessCreatedAt,
		ExecutablePath: rt.ExecutablePath,
		CommandLine:    `fake-browser.exe --user-data-dir="` + absDir + `"`,
		HasCommandLine: true,
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			svc.reconcileOne(context.Background(), rt)
		}()
	}
	close(start)
	wg.Wait()

	svc.rtMu.Lock()
	active := svc.procs[inst.ID]
	svc.rtMu.Unlock()
	if active == nil {
		t.Fatal("expected an active watcher after concurrent reconcileOne")
	}

	// Now simulate verifyGone while active watcher is still installed: must not clear it.
	fl.err = runner.ErrProcessGone
	svc.reconcileOne(context.Background(), rt)
	svc.rtMu.Lock()
	afterGone := svc.procs[inst.ID]
	svc.rtMu.Unlock()
	if afterGone != active {
		t.Fatal("verifyGone modified or cleared an active watcher")
	}
	if _, err := svc.store.GetInstanceRuntime(context.Background(), inst.ID); err != nil {
		t.Fatalf("expected runtime record to remain while watcher is active, got err=%v", err)
	}
	_ = svc.shutdown()
}

// Regression (P2-2): reconcileOne verifyGone and verifyUnknown must never
// clobber an in-session unverifiedSession hold or an active s.procs entry.
func TestReconcileOneDoesNotClobberSessionHoldOrActiveProc(t *testing.T) {
	fl := &reconcileRaceLauncher{err: runner.ErrProcessGone}
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-rec-hold", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "ReconcileHold", BrowserID: "reg-rec-hold"})
	if err != nil {
		t.Fatal(err)
	}
	rt := model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              73001,
		ProcessCreatedAt: 930001,
		Platform:         "windows",
		ExecutablePath:   "fake-browser.exe",
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}
	if err := svc.store.UpsertInstanceRuntime(context.Background(), rt); err != nil {
		t.Fatal(err)
	}

	// Case 1: unverifiedSession + verifyGone must leave mark and runtime record intact.
	svc.rtMu.Lock()
	svc.unverified[inst.ID] = unverifiedSession
	svc.rtMu.Unlock()
	fl.err = runner.ErrProcessGone
	svc.reconcileOne(context.Background(), rt)
	svc.rtMu.Lock()
	gotMark := svc.unverified[inst.ID]
	svc.rtMu.Unlock()
	if gotMark != unverifiedSession {
		t.Fatalf("verifyGone clobbered unverifiedSession: got %v", gotMark)
	}
	if _, err := svc.store.GetInstanceRuntime(context.Background(), inst.ID); err != nil {
		t.Fatalf("verifyGone deleted runtime record under unverifiedSession: %v", err)
	}

	// Case 2: unverifiedSession + verifyUnknown must not downgrade to unverifiedStartup.
	fl.err = runner.ErrAccessDenied
	svc.reconcileOne(context.Background(), rt)
	svc.rtMu.Lock()
	gotMark = svc.unverified[inst.ID]
	svc.rtMu.Unlock()
	if gotMark != unverifiedSession {
		t.Fatalf("verifyUnknown downgraded unverifiedSession: got %v", gotMark)
	}

	// Case 3: active s.procs[id] + verifyUnknown must not set unverified or clear watcher.
	active := &procWatch{
		proc: &propRaceProc{pid: rt.PID, createdAt: rt.ProcessCreatedAt, exited: make(chan struct{})},
		done: make(chan struct{}),
	}
	svc.rtMu.Lock()
	delete(svc.unverified, inst.ID)
	svc.procs[inst.ID] = active
	svc.rtMu.Unlock()
	fl.err = runner.ErrAccessDenied
	svc.reconcileOne(context.Background(), rt)
	svc.rtMu.Lock()
	gotProc := svc.procs[inst.ID]
	gotMark = svc.unverified[inst.ID]
	svc.rtMu.Unlock()
	if gotProc != active {
		t.Fatal("verifyUnknown cleared or replaced active s.procs entry")
	}
	if gotMark != 0 {
		t.Fatalf("verifyUnknown set unverified=%v on active s.procs entry", gotMark)
	}
	_ = svc.shutdown()
}

// Regression (Wave 3): reconcileOne must preserve runtime record and unverified
// holds on transient (non-ErrNotFound) DB errors, and only clear unverifiedStartup
// on store.ErrNotFound (never clobbering unverifiedSession).
func TestReconcileOneTransientDBErrorAndNotFound(t *testing.T) {
	fl := &reconcileRaceLauncher{err: runner.ErrProcessGone}
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-rec-db", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "ReconcileDBErr", BrowserID: "reg-rec-db"})
	if err != nil {
		t.Fatal(err)
	}
	rt := model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              74001,
		ProcessCreatedAt: 940001,
		Platform:         "windows",
		ExecutablePath:   "fake-browser.exe",
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}
	if err := svc.store.UpsertInstanceRuntime(context.Background(), rt); err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	// Case 1: unverifiedSession + transient DB error (canceled ctx).
	svc.rtMu.Lock()
	svc.unverified[inst.ID] = unverifiedSession
	svc.rtMu.Unlock()
	svc.reconcileOne(canceledCtx, rt)
	svc.rtMu.Lock()
	gotMark := svc.unverified[inst.ID]
	svc.rtMu.Unlock()
	if gotMark != unverifiedSession {
		t.Fatalf("transient DB error cleared unverifiedSession: got %v", gotMark)
	}
	if _, err := svc.store.GetInstanceRuntime(context.Background(), inst.ID); err != nil {
		t.Fatalf("transient DB error deleted runtime record (session): %v", err)
	}

	// Case 2: unverifiedStartup + transient DB error (canceled ctx).
	svc.rtMu.Lock()
	svc.unverified[inst.ID] = unverifiedStartup
	svc.rtMu.Unlock()
	svc.reconcileOne(canceledCtx, rt)
	svc.rtMu.Lock()
	gotMark = svc.unverified[inst.ID]
	svc.rtMu.Unlock()
	if gotMark != unverifiedStartup {
		t.Fatalf("transient DB error cleared unverifiedStartup: got %v", gotMark)
	}
	if _, err := svc.store.GetInstanceRuntime(context.Background(), inst.ID); err != nil {
		t.Fatalf("transient DB error deleted runtime record (startup): %v", err)
	}

	// Case 3: store.ErrNotFound + unverifiedSession must keep session hold.
	missingRT := model.InstanceRuntime{InstanceID: "missing-instance-id", PID: 74002}
	svc.rtMu.Lock()
	svc.unverified[missingRT.InstanceID] = unverifiedSession
	svc.rtMu.Unlock()
	svc.reconcileOne(context.Background(), missingRT)
	svc.rtMu.Lock()
	gotMark = svc.unverified[missingRT.InstanceID]
	svc.rtMu.Unlock()
	if gotMark != unverifiedSession {
		t.Fatalf("ErrNotFound clobbered unverifiedSession: got %v", gotMark)
	}

	// Case 4: store.ErrNotFound + unverifiedStartup must clear startup hold.
	svc.rtMu.Lock()
	svc.unverified[missingRT.InstanceID] = unverifiedStartup
	svc.rtMu.Unlock()
	svc.reconcileOne(context.Background(), missingRT)
	svc.rtMu.Lock()
	gotMark = svc.unverified[missingRT.InstanceID]
	svc.rtMu.Unlock()
	if gotMark != 0 {
		t.Fatalf("ErrNotFound did not clear unverifiedStartup: got %v", gotMark)
	}

	// Case 5: deleted real instance + unverifiedStartup clears both DB runtime and hold.
	if err := svc.store.DeleteInstance(context.Background(), inst.ID); err != nil {
		t.Fatal(err)
	}
	svc.rtMu.Lock()
	svc.unverified[inst.ID] = unverifiedStartup
	svc.rtMu.Unlock()
	svc.reconcileOne(context.Background(), rt)
	svc.rtMu.Lock()
	gotMark = svc.unverified[inst.ID]
	svc.rtMu.Unlock()
	if gotMark != 0 {
		t.Fatalf("deleted instance did not clear unverifiedStartup: got %v", gotMark)
	}
	if _, err := svc.store.GetInstanceRuntime(context.Background(), inst.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected runtime record to be gone after ErrNotFound cleanup, got err=%v", err)
	}
	_ = svc.shutdown()
}

// Regression (Wave 3): CreateInstance and UpdateInstance reject a deleted kernel
// atomically inside WithTx.
func TestCreateAndUpdateInstanceRejectDeletedKernel(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-k-keep", "fake-browser.exe")
	registerFakeBrowser(t, db, "reg-k-del", "fake-browser-del.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "KernelKeep", BrowserID: "reg-k-keep"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.DeleteExternalBrowser(context.Background(), "reg-k-del"); err != nil {
		t.Fatal(err)
	}

	_, err = svc.CreateInstance("", CreateInstanceInput{Name: "KernelDeleted", BrowserID: "reg-k-del"})
	if err == nil || !strings.Contains(err.Error(), "所选浏览器内核登记不存在") {
		t.Fatalf("CreateInstance with deleted kernel: got err=%v, want kernel-not-found error", err)
	}

	_, err = svc.UpdateInstance("", UpdateInstanceInput{ID: inst.ID, Name: inst.Name, BrowserID: "reg-k-del"})
	if err == nil || !strings.Contains(err.Error(), "所选浏览器内核登记不存在") {
		t.Fatalf("UpdateInstance with deleted kernel: got err=%v, want kernel-not-found error", err)
	}

	reloaded, err := svc.store.GetInstance(context.Background(), inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.KernelID != "reg-k-keep" {
		t.Fatalf("UpdateInstance mutated KernelID on failure: got %q, want %q", reloaded.KernelID, "reg-k-keep")
	}
	_ = svc.shutdown()
}

func TestPR2B_RequireAtRestRejectsResidualRuntimeAndUnknownKernelChange(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-a", "fake-a.exe")
	registerFakeBrowser(t, db, "reg-b", "fake-b.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "residual-rt", BrowserID: "reg-a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Insert a residual instance_runtime row while persisted status stays "stopped" (D3-P1-4).
	if err := store.New(db).UpsertInstanceRuntime(t.Context(), model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              99999,
		ProcessCreatedAt: 123456,
		Platform:         runtime.GOOS,
		ExecutablePath:   "fake-a.exe",
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("upsert residual runtime: %v", err)
	}

	if err := svc.DeleteInstance("", inst.ID); err == nil {
		t.Fatal("DeleteInstance allowed despite residual instance_runtime row")
	}
	if err := svc.DeleteInstanceAndProfile("", inst.ID); err == nil {
		t.Fatal("DeleteInstanceAndProfile allowed despite residual instance_runtime row")
	}
	// StatusUnknown / residual runtime blocks kernel change just like running instances.
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-b",
	}); err == nil {
		t.Fatal("UpdateInstance kernel change allowed despite residual instance_runtime row")
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-a", ProfileAction: ProfileActionRename, ProfileName: "renamed-dir",
	}); err == nil {
		t.Fatal("UpdateInstance profile rename allowed despite residual instance_runtime row")
	}
	if err := svc.withInstanceAtRest(t.Context(), inst.ID, "绑定代理", func(model.Instance) error { return nil }); err == nil {
		t.Fatal("withInstanceAtRest allowed despite residual instance_runtime row")
	}
	// Name-only edit keeping the same kernel remains allowed and must not touch status.
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: "residual-rt-renamed", BrowserID: "reg-a",
	}); err != nil {
		t.Fatalf("same-kernel rename failed: %v", err)
	}
}

func TestPR2B_WatchProcessTxFailureEntersUnknownInsteadOfGhostRunning(t *testing.T) {
	origSettle := startSettleDelay
	startSettleDelay = 5 * time.Millisecond
	t.Cleanup(func() { startSettleDelay = origSettle })

	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-a", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "ghost-check", BrowserID: "reg-a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := svc.StartInstance("", inst.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	svc.rtMu.Lock()
	w := svc.procs[inst.ID]
	svc.rtMu.Unlock()
	if w == nil {
		t.Fatal("expected active procWatch")
	}

	// Close the service's store BEFORE the process exits so watchProcess's exit DB tx fails.
	if err := svc.store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	fl.procs[w.proc.PID()].exit(0)

	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not finish after process exit")
	}

	svc.rtMu.Lock()
	_, stillTransient := svc.transient[inst.ID]
	unv := svc.unverified[inst.ID]
	eff := svc.effectiveStatusLocked(model.Instance{ID: inst.ID, Status: model.StatusRunning})
	svc.rtMu.Unlock()

	if stillTransient {
		t.Fatal("transient status was not cleared after exit tx failure")
	}
	if unv != unverifiedSession {
		t.Fatalf("unverified = %v, want unverifiedSession", unv)
	}
	if eff != model.StatusUnknown {
		t.Fatalf("effective status = %q, want %q (must never remain ghost running)", eff, model.StatusUnknown)
	}
}

func TestPR2B_StartWatchLockedRejectsAfterShutdown(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, _ := testRuntimeService(t, fl)
	if err := svc.shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	w := &procWatch{done: make(chan struct{})}
	svc.rtMu.Lock()
	ok := svc.startWatchLocked("inst-1", w)
	svc.rtMu.Unlock()
	if ok {
		t.Fatal("startWatchLocked succeeded after shutdown")
	}
	select {
	case <-w.done:
	default:
		t.Fatal("w.done not closed when startWatchLocked rejected")
	}
}

func TestPR2B_ReconcileOneClosesProcOnEarlyReturn(t *testing.T) {
	fl := newFakeLauncher()
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-a", "fake-browser.exe")
	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "race-reconcile", BrowserID: "reg-a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	profDir := resolvedProfileDir(t, cfg, inst)
	if err := os.MkdirAll(profDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	fp := &fakeProcess{pid: 7777, created: 99999, exited: make(chan struct{})}
	fl.mu.Lock()
	fl.procs[7777] = fp
	fl.infos[7777] = runner.Info{
		PID:            7777,
		CreatedAt:      99999,
		ExecutablePath: "fake-browser.exe",
		CommandLine:    `fake-browser.exe --user-data-dir="` + profDir + `"`,
		HasCommandLine: true,
	}
	fl.mu.Unlock()

	// Put service in shuttingDown state so reconcileOne reaches verifyConfirmed
	// (calling launcher.Open) and then takes the early-return path under rtMu.
	svc.rtMu.Lock()
	svc.shuttingDown = true
	svc.rtMu.Unlock()

	rt := model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              7777,
		ProcessCreatedAt: 99999,
		Platform:         runtime.GOOS,
		ExecutablePath:   "fake-browser.exe",
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}
	svc.reconcileOne(t.Context(), rt)

	if fp.closed.Load() != 1 {
		t.Fatalf("expected reconcileOne early return to call proc.Close() once, got %d", fp.closed.Load())
	}
}

func TestPR2B_StartupSweepsResidualQuarantineDirs(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		if key == config.EnvAppRoot {
			return t.TempDir()
		}
		return ""
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	quarantine := filepath.Join(cfg.Layout.Profiles, ".debrowser-quarantine-stale01")
	if err := os.MkdirAll(filepath.Join(quarantine, "nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(quarantine, "nested", "ro.dat")
	if err := os.WriteFile(roFile, []byte("old"), 0o400); err != nil {
		t.Fatal(err)
	}
	keepProfile := filepath.Join(cfg.Layout.Profiles, "P-1")
	if err := os.MkdirAll(keepProfile, 0o750); err != nil {
		t.Fatal(err)
	}

	svc, err := newInstanceService(db, cfg.Layout, slog.Default(), newFakeLauncher())
	if err != nil {
		t.Fatalf("newInstanceService: %v", err)
	}
	t.Cleanup(func() { _ = svc.shutdown() })

	if _, err := os.Stat(quarantine); !os.IsNotExist(err) {
		t.Fatalf("expected residual quarantine dir to be swept on startup, stat err=%v", err)
	}
	if _, err := os.Stat(keepProfile); err != nil {
		t.Fatalf("normal profile dir P-1 should not be touched: %v", err)
	}
}

func TestPR2B_StopInstanceErrNoWindowFailsFast(t *testing.T) {
	origSettle := startSettleDelay
	origStop := stopConfirmTimeout
	startSettleDelay = 5 * time.Millisecond
	stopConfirmTimeout = 30 * time.Second
	t.Cleanup(func() {
		startSettleDelay = origSettle
		stopConfirmTimeout = origStop
	})

	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-a", "fake-browser.exe")
	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "no-window", BrowserID: "reg-a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.StartInstance("", inst.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	svc.rtMu.Lock()
	w := svc.procs[inst.ID]
	svc.rtMu.Unlock()
	fp := fl.procs[w.proc.PID()]
	fp.closeErr = runner.ErrNoWindow

	t0 := time.Now()
	err = svc.StopInstance("", inst.ID)
	elapsed := time.Since(t0)
	if err == nil || !strings.Contains(err.Error(), "关闭未完成") {
		t.Fatalf("expected ErrNoWindow stop refusal, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("StopInstance waited %v on ErrNoWindow instead of failing fast", elapsed)
	}
	// Transient StatusStopping must be cleared since the process is still running.
	got, err := svc.getInstance(inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusRunning {
		t.Fatalf("status = %q, want running after ErrNoWindow", got.Status)
	}
	fp.exit(0)
	<-w.done
}

func TestPR2B_WithInstanceAndInstancesAtRest(t *testing.T) {
	origSettle := startSettleDelay
	startSettleDelay = 5 * time.Millisecond
	t.Cleanup(func() { startSettleDelay = origSettle })

	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-a", "fake-browser.exe")

	a, err := svc.CreateInstance("", CreateInstanceInput{Name: "inst-a", BrowserID: "reg-a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.CreateInstance("", CreateInstanceInput{Name: "inst-b", BrowserID: "reg-a"})
	if err != nil {
		t.Fatal(err)
	}

	called := false
	if err := svc.withInstancesAtRest(t.Context(), []string{b.ID, a.ID, a.ID, "deleted-id"}, "删除代理源", func(insts []model.Instance) error {
		called = true
		if len(insts) != 2 {
			t.Fatalf("expected 2 existing instances, got %d", len(insts))
		}
		return nil
	}); err != nil {
		t.Fatalf("withInstancesAtRest idle instances: %v", err)
	}
	if !called {
		t.Fatal("callback was not invoked")
	}

	if err := svc.StartInstance("", a.ID); err != nil {
		t.Fatalf("start a: %v", err)
	}
	if err := svc.withInstanceAtRest(t.Context(), a.ID, "修改代理绑定", func(model.Instance) error {
		t.Fatal("callback must not run for running instance")
		return nil
	}); err == nil {
		t.Fatal("withInstanceAtRest allowed running instance")
	}
	if err := svc.withInstancesAtRest(t.Context(), []string{b.ID, a.ID}, "删除代理源", func([]model.Instance) error {
		t.Fatal("callback must not run when any instance is running")
		return nil
	}); err == nil {
		t.Fatal("withInstancesAtRest allowed set containing running instance")
	}

	if err := svc.StopInstance("", a.ID); err != nil {
		t.Fatalf("stop a: %v", err)
	}

	// Verify withInstanceAtRest returns error for missing instance.
	if err := svc.withInstanceAtRest(context.Background(), "nonexistent", "修改代理绑定", nil); err == nil {
		t.Fatal("withInstanceAtRest succeeded for missing instance")
	}
}
