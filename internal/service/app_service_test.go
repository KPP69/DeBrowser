package service

import (
	"errors"
	"fmt"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/settings"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func testService(t *testing.T) *AppService {
	t.Helper()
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
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc, err := NewAppService(cfg, db, slog.Default())
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return svc
}

func TestGetStatusReportsIdentityAndDBHealth(t *testing.T) {
	svc := testService(t)
	st := svc.GetStatus()
	if st.Database != "ok" {
		t.Errorf("database = %q, want ok", st.Database)
	}
	if st.Version == "" || st.Name != "DeBrowser" {
		t.Errorf("identity = %+v", st)
	}
}

func TestSettingsDefaultsAndThemePersistence(t *testing.T) {
	svc := testService(t)
	got := svc.GetSettings()
	if got.Theme != settings.ThemeLight {
		t.Errorf("theme = %q, want light default", got.Theme)
	}
	saved, err := svc.SaveTheme("", settings.ThemeWarm)
	if err != nil {
		t.Fatalf("SaveTheme: %v", err)
	}
	if saved.Theme != settings.ThemeWarm {
		t.Errorf("saved theme = %q", saved.Theme)
	}
	// A fresh service over the same root must see the persisted theme.
	reloaded, err := settings.Load(svc.cfg.Layout.SettingsFile)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if reloaded.Theme != settings.ThemeWarm {
		t.Errorf("persisted theme = %q, want warm", reloaded.Theme)
	}
	if _, err := svc.SaveTheme("", "neon"); err == nil {
		t.Error("SaveTheme accepted an unsupported theme")
	}
}

func TestGetStatusHealthCheckReportsClosedDBAndBoundsLatency(t *testing.T) {
	svc := testService(t)
	if err := svc.db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	start := time.Now()
	st := svc.GetStatus()
	elapsed := time.Since(start)
	if st.Database == "ok" || st.Database == "" {
		t.Fatalf("database status = %q, want error description after DB close", st.Database)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("GetStatus took %v, exceeded 2s health timeout", elapsed)
	}
}

func TestPR2A_DataServiceNilGuards(t *testing.T) {
	f := newDiagFixture(t)

	// Nil logs must fail closed (never fake 100MB or silently drop events).
	noLogs := NewDataService(f.db, nil, f.svc.app)
	if _, err := noLogs.GetDataView(); err == nil {
		t.Error("D2-P1-1: GetDataView succeeded with nil logs")
	}
	if err := noLogs.SetLogCapacity("", 20<<20); err == nil {
		t.Error("D2-P1-1: SetLogCapacity succeeded with nil logs")
	}
	if err := noLogs.RecordClientEvent(ClientEventInput{Category: logging.EventCategoryRuntime}); err == nil {
		t.Error("D2-P1-1: RecordClientEvent succeeded with nil logs")
	}

	// Nil app must fail closed (never nil-deref panic).
	noApp := NewDataService(f.db, f.logs, nil)
	if _, err := noApp.GetDataView(); err == nil {
		t.Error("NEW-P1-5: GetDataView succeeded with nil app")
	}
	if err := noApp.SetLogCapacity("", 20<<20); err == nil {
		t.Error("NEW-P1-5: SetLogCapacity succeeded with nil app")
	}
	if err := noApp.OpenDirectory("root"); err == nil {
		t.Error("NEW-P1-5: OpenDirectory succeeded with nil app")
	}
}

func TestPR2A_SetLogCapacityRollbackOnSaveFailure(t *testing.T) {
	f := newDiagFixture(t)
	if err := f.svc.SetLogCapacity("", 40<<20); err != nil {
		t.Fatalf("initial SetLogCapacity: %v", err)
	}

	// Make settings.json unwriteable by replacing it with a non-empty directory.
	if err := os.Remove(f.layout.SettingsFile); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.layout.SettingsFile, "blocker"), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := f.svc.SetLogCapacity("", 20<<20); err == nil {
		t.Fatal("D2-P1-2: SetLogCapacity succeeded despite broken settings file")
	}
	// Runtime logging limit and in-memory settings must both remain rolled back to 40 MB.
	if got := f.logs.CapacityLimit(); got != 40<<20 {
		t.Fatalf("D2-P1-2: logs.CapacityLimit = %d after save failure, want rollback to %d", got, 40<<20)
	}
	if got := EffectiveLogCapacityBytes(f.svc.app); got != 40<<20 {
		t.Fatalf("D2-P1-2: app effective capacity = %d after save failure, want %d", got, 40<<20)
	}
}

func TestPR2A_SetLogCapacityConcurrentSerialization(t *testing.T) {
	f := newDiagFixture(t)
	sizes := []int64{10 << 20, 20 << 20, 30 << 20, 50 << 20}
	var wg sync.WaitGroup
	errs := make(chan error, len(sizes)*2)
	for i := 0; i < len(sizes)*2; i++ {
		wg.Add(1)
		sz := sizes[i%len(sizes)]
		go func(b int64) {
			defer wg.Done()
			if err := f.svc.SetLogCapacity("", b); err != nil {
				errs <- err
			}
		}(sz)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SetLogCapacity error: %v", err)
	}
	loaded, err := settings.Load(f.layout.SettingsFile)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.LogCapacityBytes != f.logs.CapacityLimit() || loaded.LogCapacityBytes != EffectiveLogCapacityBytes(f.svc.app) {
		t.Fatalf("disk/memory split-brain: disk=%d logs=%d app=%d",
			loaded.LogCapacityBytes, f.logs.CapacityLimit(), EffectiveLogCapacityBytes(f.svc.app))
	}
}

func TestPR2A_RecordClientEventAllowlistAndCap(t *testing.T) {
	f := newDiagFixture(t)

	for _, allowed := range []string{"", logging.EventTypeClient, "client_result"} {
		if err := f.svc.RecordClientEvent(ClientEventInput{
			Category:  logging.EventCategoryOperation,
			EventType: allowed,
			Module:    "前端",
			Action:    "ui.click",
		}); err != nil {
			t.Fatalf("allowed EventType %q rejected: %v", allowed, err)
		}
	}
	for _, rejected := range []string{"operation_start", "operation_result", "error", "lifecycle", "evil"} {
		if err := f.svc.RecordClientEvent(ClientEventInput{
			Category:  logging.EventCategoryOperation,
			EventType: rejected,
		}); err == nil {
			t.Errorf("NEW-P1-1: disallowed EventType %q accepted", rejected)
		}
	}
	tooMany := make(map[string]string, maxClientEventMetadataEntries+1)
	for i := 0; i <= maxClientEventMetadataEntries; i++ {
		tooMany[fmt.Sprintf("k%d", i)] = "v"
	}
	if err := f.svc.RecordClientEvent(ClientEventInput{
		Category: logging.EventCategoryRuntime,
		Metadata: tooMany,
	}); err == nil {
		t.Error("NEW-P1-1: oversized Metadata map accepted")
	}
}

func TestPR2A_OpenDirectoryRejectsAncestorReparseBeforeMkdirAll(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction test")
	}
	f := newDiagFixture(t)
	// Close logs & DB so data/ can be replaced with an external junction cleanly.
	_ = f.logs.Close()
	_ = f.db.Close()

	outside := t.TempDir()
	if err := os.RemoveAll(f.layout.Data); err != nil {
		t.Fatalf("RemoveAll data: %v", err)
	}
	cmd := exec.Command("cmd", "/c", "mklink", "/J", f.layout.Data, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("cmd", "/c", "rmdir", f.layout.Data).Run()
	})

	opened := false
	f.svc.openDir = func(string) error {
		opened = true
		return nil
	}
	if err := f.svc.OpenDirectory("profiles"); err == nil {
		t.Fatal("NEW-P1-5: OpenDirectory(\"profiles\") succeeded through junctioned data/")
	}
	if opened {
		t.Fatal("NEW-P1-5: openDir was invoked on junctioned data/")
	}
	// Verify MkdirAll NEVER created profiles/ inside the outside junction target!
	if _, err := os.Stat(filepath.Join(outside, "profiles")); !os.IsNotExist(err) {
		t.Fatalf("NEW-P1-5: MkdirAll escaped portable root and created %s", filepath.Join(outside, "profiles"))
	}
}

func TestPR2A_DirRegularFileBytesSkipsQuarantineDirs(t *testing.T) {
	f := newDiagFixture(t)
	realDir := filepath.Join(f.layout.Profiles, "P-1")
	quarantineDir := filepath.Join(f.layout.Profiles, ".debrowser-quarantine-12345")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(quarantineDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "a.bin"), make([]byte, 300), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(quarantineDir, "junk.bin"), make([]byte, 9999), 0o600); err != nil {
		t.Fatal(err)
	}
	view, err := f.svc.GetDataView()
	if err != nil {
		t.Fatal(err)
	}
	if view.ProfilesBytes != 300 {
		t.Fatalf("ProfilesBytes = %d, want 300 (quarantine dir must be skipped)", view.ProfilesBytes)
	}
}

func TestPR2A_AddBrowserManuallyConcurrentIdempotent(t *testing.T) {
	fx := testBrowserFixture(t)
	variants := []string{
		fx.chromePath,
		strings.ToUpper(fx.chromePath),
		strings.ToLower(fx.chromePath),
	}

	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			svc := fx.newService()
			svc.ExecutablePicker = func() (string, error) {
				return variants[idx%len(variants)], nil
			}
			v, err := svc.AddBrowserManually("")
			ids[idx] = v.ID
			errs[idx] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("D2-P1-3: concurrent AddBrowserManually[%d] error = %v", i, err)
		}
		if ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("D2-P1-3: worker %d ID=%q, want consistent %q", i, ids[i], ids[0])
		}
	}
}

func TestPR2A_UpdateBrowserPathGuardAndPostLockCtx(t *testing.T) {
	orig := browserCtxTimeout
	browserCtxTimeout = 250 * time.Millisecond
	t.Cleanup(func() { browserCtxTimeout = orig })

	fx := testBrowserFixture(t)
	fx.svc.ExecutablePicker = func() (string, error) { return fx.chromePath, nil }
	added, err := fx.svc.AddBrowserManually("")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate kernelGuard contention taking longer than browserCtxTimeout before fn runs.
	fx.svc.kernelGuard = func(_ string, fn func() error) error {
		if fn == nil {
			return nil
		}
		time.Sleep(400 * time.Millisecond)
		return fn()
	}
	fx.svc.ExecutablePicker = func() (string, error) { return fx.bravePath, nil }
	updated, err := fx.svc.UpdateBrowserPath("", added.ID)
	if err != nil {
		t.Fatalf("D2-P2-3: UpdateBrowserPath expired while waiting for kernelGuard: %v", err)
	}
	if updated.ExecutablePath != fx.bravePath {
		t.Fatalf("updated path = %q, want %q", updated.ExecutablePath, fx.bravePath)
	}

	// Duplicate path inserted right before kernelGuard acquires lock must produce
	// clean domain error (never raw SQLite UNIQUE error).
	fx.svc.kernelGuard = func(_ string, fn func() error) error {
		if fn == nil {
			return nil
		}
		otherSvc := fx.newService()
		otherSvc.ExecutablePicker = func() (string, error) { return fx.chromePath, nil }
		if _, err := otherSvc.AddBrowserManually(""); err != nil {
			return err
		}
		return fn()
	}
	fx.svc.ExecutablePicker = func() (string, error) { return fx.chromePath, nil }
	if _, err := fx.svc.UpdateBrowserPath("", added.ID); err == nil || !strings.Contains(err.Error(), "已登记为其他浏览器") {
		t.Fatalf("D2-P2-3: expected clean duplicate-path error inside kernelGuard, got %v", err)
	}
}

func TestPR2A_SanitizedErrorProjection(t *testing.T) {
	// 1. AppService.GetStatus must not leak raw SQLite/driver error text.
	appSvc := testService(t)
	if err := appSvc.db.Close(); err != nil {
		t.Fatal(err)
	}
	st := appSvc.GetStatus()
	if st.Database != "数据库连接异常" {
		t.Fatalf("D2-P2-8: GetStatus.Database = %q, want safe summary", st.Database)
	}
	for _, leak := range []string{"sql:", "database:", "closed", `:\`} {
		if strings.Contains(strings.ToLower(st.Database), leak) {
			t.Fatalf("D2-P2-8: GetStatus leaked technical token %q in %q", leak, st.Database)
		}
	}

	// 2. audit.go sanitizeUserMessage strips raw SQLite/path tails while preserving safe domain errors.
	if got := sanitizeUserMessage(errors.New("实例名称不能为空")); got != "实例名称不能为空" {
		t.Fatalf("clean domain error modified: %q", got)
	}
	rawSQL := errors.New("store: create browser: constraint failed: UNIQUE constraint failed: external_browsers.executable_path")
	if got := sanitizeUserMessage(rawSQL); strings.Contains(got, "UNIQUE") || strings.Contains(got, "store:") {
		t.Fatalf("D2-P2-8: sanitizeUserMessage leaked raw SQLite error: %q", got)
	}
	wrappedPath := errors.New(`保存日志容量设置失败：open C:\Users\alice\DeBrowser\config\settings.json: Access is denied`)
	if got := sanitizeUserMessage(wrappedPath); got != "保存日志容量设置失败" {
		t.Fatalf("D2-P2-8: sanitizeUserMessage = %q, want safe prefix only", got)
	}
}
