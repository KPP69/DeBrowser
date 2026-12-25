package service

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
)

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
