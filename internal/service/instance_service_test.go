package service

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

func testInstanceService(t *testing.T) (*InstanceService, config.Config) {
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
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc, err := NewInstanceService(db, cfg.Layout, slog.Default())
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	return svc, cfg
}

// testBrowserID registers one pure-path browser through the store
// and returns its registration ID, so service-level creates (which
// require a kernel since Stage 9B) have one to reference. The path
// deliberately does not exist on disk: registration and
// association never check it.
func testBrowserID(t *testing.T, cfg config.Config) string {
	t.Helper()
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()
	st := store.New(db)
	const id = "test-browser"
	if _, err := st.GetExternalBrowser(t.Context(), id); err == nil {
		return id
	}
	if _, err := st.CreateExternalBrowser(t.Context(), model.ExternalBrowser{
		ID: id, Name: "测试浏览器", ExecutablePath: `C:\Test\browser.exe`,
	}); err != nil {
		t.Fatalf("register test browser: %v", err)
	}
	return id
}

func TestInstanceCreateDefaultsAndValidation(t *testing.T) {
	svc, cfg := testInstanceService(t)
	browserID := testBrowserID(t, cfg)

	if _, err := svc.CreateInstance("", CreateInstanceInput{Name: "  "}); err == nil {
		t.Error("empty name accepted, want error")
	}
	// A kernel is required at creation (Stage 9B).
	if _, err := svc.CreateInstance("", CreateInstanceInput{Name: "无内核"}); err == nil ||
		!strings.Contains(err.Error(), "请选择实例内核") {
		t.Errorf("kernel-less create error = %v, want 请选择实例内核", err)
	}
	created, err := svc.CreateInstance("", CreateInstanceInput{Name: "工作号", BrowserID: browserID})
	if err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	// The default instance file is the first sequential folder.
	if created.UserDataDir != "profiles/P-1" {
		t.Errorf("default user_data_dir = %q, want profiles/P-1", created.UserDataDir)
	}
	if _, err := os.Stat(filepath.Join(cfg.Layout.Profiles, "P-1")); err != nil {
		t.Errorf("default instance file was not created on disk: %v", err)
	}
	if created.Status != model.StatusStopped {
		t.Errorf("status = %q, want stopped", created.Status)
	}
	// Duplicate name -> friendly Chinese error.
	if _, err := svc.CreateInstance("", CreateInstanceInput{Name: "工作号", BrowserID: browserID}); err == nil ||
		!strings.Contains(err.Error(), "实例名称已存在") {
		t.Errorf("duplicate name error = %v, want 实例名称已存在", err)
	}
	// A custom instance-file name that is taken -> friendly error.
	if _, err := svc.CreateInstance("", CreateInstanceInput{
		Name: "x", BrowserID: browserID, ProfileMode: ProfileModeCustom, ProfileName: "P-1",
	}); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Errorf("duplicate folder error = %v, want 已存在", err)
	}
	// Unsafe folder names are refused: separators, traversal,
	// dot-prefixed internal names.
	for _, bad := range []string{"/abs/path", "../escape", "..", ".", "a/b", `a\b`, ".hidden", ""} {
		if _, err := svc.CreateInstance("", CreateInstanceInput{
			Name: "bad", BrowserID: browserID, ProfileMode: ProfileModeCustom, ProfileName: bad,
		}); err == nil {
			t.Errorf("unsafe folder name %q accepted, want error", bad)
		}
	}
	// Windows reinterpretation spellings are refused: NTFS ADS
	// (':'), reserved device names, trailing dot/space aliasing,
	// illegal characters.
	for _, bad := range []string{
		"x:stream", "CON", "con.txt", "AUX",
		"COM1", "lpt9.dat", "NUL",
		"name.", "name ", "a<b", "a|b",
		// Reserved-name variants pinned by Microsoft's naming
		// rules: superscript device digits (¹ ² ³ count as digits
		// in COM#/LPT# names), the console device aliases, and
		// reserved stems followed by multiple extensions.
		"com¹", "LPT²", "lpt³.dat",
		"conin$", "CONOUT$", "conout$.txt",
		"nul.tar.gz",
	} {
		if _, err := svc.CreateInstance("", CreateInstanceInput{
			Name: "bad", BrowserID: browserID, ProfileMode: ProfileModeCustom, ProfileName: bad,
		}); err == nil {
			t.Errorf("windows-unsafe folder name %q accepted, want error", bad)
		}
	}
	list, err := svc.ListInstances()
	if err != nil || len(list) != 1 {
		t.Errorf("list = %d (err %v), want exactly the one valid instance", len(list), err)
	}
}

func TestInstanceUpdateAndDeleteMetadataOnly(t *testing.T) {
	svc, cfg := testInstanceService(t)
	created, err := svc.CreateInstance("", CreateInstanceInput{Name: "可删", BrowserID: testBrowserID(t, cfg)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Simulate real profile data on disk.
	profileDir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(created.UserDataDir))
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(profileDir, "Preferences")
	if err := os.WriteFile(marker, []byte("user-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	updated, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: created.ID, Name: "改名后",
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Name != "改名后" || updated.UserDataDir != created.UserDataDir {
		t.Errorf("updated = %+v", updated)
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{ID: "missing", Name: "x"}); err == nil {
		t.Error("update of missing instance accepted, want error")
	}

	// Metadata-only delete must keep the profile files.
	if err := svc.DeleteInstance("", created.ID); err != nil {
		t.Fatalf("DeleteInstance: %v", err)
	}
	if _, err := svc.getInstance(created.ID); err == nil {
		t.Error("instance still readable after metadata delete")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("profile file was removed by metadata-only delete: %v", err)
	}
	if err := svc.DeleteInstance("", created.ID); err == nil {
		t.Error("second metadata delete accepted, want 实例不存在")
	}
}

func TestDeleteInstanceAndProfileSafety(t *testing.T) {
	svc, cfg := testInstanceService(t)
	created, err := svc.CreateInstance("", CreateInstanceInput{Name: "连删", BrowserID: testBrowserID(t, cfg)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	profileDir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(created.UserDataDir))
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "Cookies"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An unrelated directory inside profiles/ must survive.
	other := filepath.Join(cfg.Layout.Profiles, "someone-else")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteInstanceAndProfile("", created.ID); err != nil {
		t.Fatalf("DeleteInstanceAndProfile: %v", err)
	}
	if _, err := os.Stat(profileDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("profile dir still exists after purge (err=%v)", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("unrelated profile dir was removed: %v", err)
	}
	if _, err := svc.getInstance(created.ID); err == nil {
		t.Error("metadata still present after purge")
	}
}

func TestDeleteProfileRefusesRunningAndEscapes(t *testing.T) {
	svc, cfg := testInstanceService(t)
	// Seed rows directly through the store to create states the
	// service API itself would not produce.
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()
	st := store.New(db)
	running, err := st.CreateInstance(t.Context(), model.Instance{
		Name: "运行中", UserDataDir: "profiles/running", Status: model.StatusRunning,
	})
	if err != nil {
		t.Fatalf("seed running: %v", err)
	}
	if err := svc.DeleteInstanceAndProfile("", running.ID); err == nil ||
		!strings.Contains(err.Error(), "正在运行") {
		t.Errorf("purge of running instance error = %v, want refusal", err)
	}
	// A stored path escaping profiles/ must be refused before any
	// filesystem effect.
	esc, err := st.CreateInstance(t.Context(), model.Instance{
		Name: "逃逸", UserDataDir: "../outside",
	})
	if err != nil {
		t.Fatalf("seed escape: %v", err)
	}
	if err := svc.DeleteInstanceAndProfile("", esc.ID); err == nil ||
		!strings.Contains(err.Error(), "不在 profiles 目录之内") {
		t.Errorf("purge of escaping path error = %v, want refusal", err)
	}
}

func seedInstance(t *testing.T, cfg config.Config, name, dir string) model.Instance {
	t.Helper()
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()
	in, err := store.New(db).CreateInstance(t.Context(), model.Instance{Name: name, UserDataDir: dir})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return in
}

func TestPurgeRefusesSymlinkProfileDir(t *testing.T) {
	svc, cfg := testInstanceService(t)
	// An outside directory with data that must survive.
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := seedInstance(t, cfg, "链接目标", "profiles/linked")
	link := filepath.Join(cfg.Layout.Profiles, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	err := svc.DeleteInstanceAndProfile("", in.ID)
	if err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("purge of symlink profile dir error = %v, want 符号链接 refusal", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("outside sentinel was touched: %v", err)
	}
	if _, err := svc.getInstance(in.ID); err != nil {
		t.Errorf("metadata removed despite refusal: %v", err)
	}
}

func TestPurgeRefusesIntermediateSymlinkEscape(t *testing.T) {
	svc, cfg := testInstanceService(t)
	outside := t.TempDir()
	inner := filepath.Join(outside, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(inner, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	// profiles/mid is a symlink to the outside directory; the stored
	// profile path passes through it.
	if err := os.Symlink(outside, filepath.Join(cfg.Layout.Profiles, "mid")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	in := seedInstance(t, cfg, "中间链接", "profiles/mid/inner")
	err := svc.DeleteInstanceAndProfile("", in.ID)
	if err == nil || !strings.Contains(err.Error(), "不在 profiles 目录之内") {
		t.Fatalf("purge through intermediate symlink error = %v, want containment refusal", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("outside sentinel was touched: %v", err)
	}
	if _, err := svc.getInstance(in.ID); err != nil {
		t.Errorf("metadata removed despite refusal: %v", err)
	}
	// The metadata-only delete still works for the same instance.
	if err := svc.DeleteInstance("", in.ID); err != nil {
		t.Errorf("metadata-only delete after refusal: %v", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("outside sentinel touched by metadata delete: %v", err)
	}
}

func TestPurgeAllowsIntermediateSymlinkStayingInside(t *testing.T) {
	svc, cfg := testInstanceService(t)
	// profiles/alias -> profiles/real (both inside): the resolved
	// target stays inside profiles, so the purge is legitimate.
	real := filepath.Join(cfg.Layout.Profiles, "real")
	instDir := filepath.Join(real, "inst")
	if err := os.MkdirAll(instDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instDir, "data.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(cfg.Layout.Profiles, "alias")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	in := seedInstance(t, cfg, "内部链接", "profiles/alias/inst")
	if err := svc.DeleteInstanceAndProfile("", in.ID); err != nil {
		t.Fatalf("purge resolving inside profiles refused: %v", err)
	}
	if _, err := os.Stat(instDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("resolved inside dir still exists (err=%v)", err)
	}
}

func TestPurgeRestoresProfileWhenRecordDeleteFails(t *testing.T) {
	svc, cfg := testInstanceService(t)
	created, err := svc.CreateInstance("", CreateInstanceInput{Name: "可恢复", BrowserID: testBrowserID(t, cfg)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	profileDir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(created.UserDataDir))
	marker := filepath.Join(profileDir, "Preferences")
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("user-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Inject a database failure AFTER the quarantine rename: the
	// operation must abort with profile and record both intact.
	svc.deleteRecord = func(ctx context.Context, id string) error {
		return errors.New("injected database failure")
	}
	if err := svc.DeleteInstanceAndProfile("", created.ID); err == nil {
		t.Fatal("purge with failing record delete succeeded, want error")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("profile was not restored after record-delete failure: %v", err)
	}
	if _, err := svc.getInstance(created.ID); err != nil {
		t.Errorf("metadata missing after aborted purge: %v", err)
	}
	entries, err := os.ReadDir(cfg.Layout.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".debrowser-quarantine-") {
			t.Errorf("quarantine leftover after restore: %s", e.Name())
		}
	}
}

func TestStartupReconcilesRunningToStopped(t *testing.T) {
	svc, cfg := testInstanceService(t)
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()
	st := store.New(db)
	stale, err := st.CreateInstance(t.Context(), model.Instance{
		Name: "残留", UserDataDir: "profiles/stale", Status: model.StatusRunning,
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	// A fresh service (as at app startup) reconciles the stale state.
	fresh, err := NewInstanceService(db, cfg.Layout, slog.Default())
	if err != nil {
		t.Fatalf("fresh service: %v", err)
	}
	_ = svc
	got, err := fresh.getInstance(stale.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status != model.StatusStopped {
		t.Errorf("status after startup reconciliation = %q, want stopped", got.Status)
	}
}

// getInstance is a test-only helper backed by the public ListInstances API.
func (s *InstanceService) getInstance(id string) (model.Instance, error) {
	list, err := s.ListInstances()
	if err != nil {
		return model.Instance{}, err
	}
	for _, in := range list {
		if in.ID == id {
			return in, nil
		}
	}
	return model.Instance{}, store.ErrNotFound
}

func TestUpdateInstanceRejectsKernelChangeWhenNotAtRest(t *testing.T) {
	svc, cfg := testInstanceService(t)
	k1 := testBrowserID(t, cfg)

	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()
	st := store.New(db)
	k2, err := st.CreateExternalBrowser(t.Context(), model.ExternalBrowser{
		Name:           "Kernel2",
		ExecutablePath: filepath.Join(cfg.Layout.Root, "kernel2.exe"),
	})
	if err != nil {
		t.Fatalf("create second kernel: %v", err)
	}

	running, err := st.CreateInstance(t.Context(), model.Instance{
		Name:        "busy-running",
		KernelID:    k1,
		UserDataDir: "profiles/busy-running",
		Status:      model.StatusRunning,
	})
	if err != nil {
		t.Fatalf("seed running instance: %v", err)
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID:        running.ID,
		Name:      running.Name,
		BrowserID: k2.ID,
	}); err == nil {
		t.Fatal("UpdateInstance kernel change succeeded for running instance, want refusal")
	}
	// Renaming without changing kernel remains allowed.
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID:        running.ID,
		Name:      running.Name + "-renamed",
		BrowserID: k1,
	}); err != nil {
		t.Fatalf("UpdateInstance same-kernel rename for running instance failed: %v", err)
	}
	// requireInstanceAtRest fails closed on StatusUnknown for profile mutations.
	if err := svc.requireInstanceAtRest(t.Context(), model.Instance{ID: running.ID, Status: model.StatusUnknown}, "删除实例"); err == nil {
		t.Fatal("requireInstanceAtRest accepted StatusUnknown, want fail-closed refusal")
	}

	// Stopped instance can switch kernels cleanly.
	stopped, err := svc.CreateInstance("", CreateInstanceInput{Name: "idle-inst", BrowserID: k1})
	if err != nil {
		t.Fatalf("create stopped instance: %v", err)
	}
	updated, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID:        stopped.ID,
		Name:      stopped.Name,
		BrowserID: k2.ID,
	})
	if err != nil {
		t.Fatalf("stopped instance kernel switch failed: %v", err)
	}
	if updated.KernelID != k2.ID {
		t.Fatalf("updated BrowserID = %q, want %q", updated.KernelID, k2.ID)
	}
}
