package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/settings"
)

type dataFixture struct {
	svc    *DataService
	layout paths.Layout
	logs   *logging.System
	db     *database.DB
}

func newDiagFixture(t *testing.T) dataFixture {
	t.Helper()
	layout, err := paths.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Layout: layout, LogLevel: "info"}
	db, err := database.Open(layout.DatabaseFile)
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	logs, err := logging.NewSystem(cfg)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	appSvc, err := NewAppService(cfg, db, logs.Logger())
	if err != nil {
		t.Fatalf("NewAppService: %v", err)
	}
	f := dataFixture{svc: NewDataService(db, logs, appSvc), layout: layout, logs: logs, db: db}
	t.Cleanup(func() {
		_ = logs.Close()
		_ = db.Close()
	})
	return f
}

func TestGetDataView(t *testing.T) {
	f := newDiagFixture(t)
	f.logs.Logger().Info("hello")
	view, err := f.svc.GetDataView()
	if err != nil {
		t.Fatalf("GetDataView: %v", err)
	}
	if view.AppVersion == "" || view.SchemaVersion != 1 {
		t.Fatalf("view = %+v, want version set and schema 1", view)
	}
	if len(view.Categories) != 3 {
		t.Fatalf("categories = %d, want 3", len(view.Categories))
	}
	for _, c := range view.Categories {
		if len(c.FileNames) != c.Files {
			t.Fatalf("category %s: %d file names for %d files", c.Category, len(c.FileNames), c.Files)
		}
		for _, n := range c.FileNames {
			if !strings.HasSuffix(n, ".log") {
				t.Fatalf("category %s: file name %q lacks its .log extension", c.Category, n)
			}
		}
	}
}

func TestGetDataViewProfilesBytes(t *testing.T) {
	f := newDiagFixture(t)

	p1 := filepath.Join(f.layout.Profiles, "P-1")
	sub := filepath.Join(p1, "Default")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(p1, "Local State"), make([]byte, 128), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "Bookmarks"), make([]byte, 256), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// External file & directory linked into profiles must not be followed or counted.
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "big.bin")
	if err := os.WriteFile(outsideFile, make([]byte, 4096), 0o600); err != nil {
		t.Fatalf("WriteFile outside: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(p1, "link-file")); err != nil {
		t.Logf("skip file symlink check (OS/privilege restricted): %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(f.layout.Profiles, "link-dir")); err != nil {
		t.Logf("skip dir symlink check (OS/privilege restricted): %v", err)
	}

	view, err := f.svc.GetDataView()
	if err != nil {
		t.Fatalf("GetDataView: %v", err)
	}
	const want int64 = 128 + 256
	if view.ProfilesBytes != want {
		t.Fatalf("ProfilesBytes = %d, want %d", view.ProfilesBytes, want)
	}
}

func TestOpenDirectoryWhitelist(t *testing.T) {
	f := newDiagFixture(t)
	var opened []string
	f.svc.openDir = func(dir string) error {
		opened = append(opened, dir)
		return nil
	}

	// Remove profiles dir first to verify OpenDirectory recreates managed subdirs.
	if err := os.RemoveAll(f.layout.Profiles); err != nil {
		t.Fatalf("RemoveAll profiles: %v", err)
	}

	valid := []struct {
		target string
		want   string
	}{
		{"root", f.layout.Root},
		{"data", f.layout.Data},
		{"profiles", f.layout.Profiles},
		{"logs", f.layout.Logs},
	}
	for _, tc := range valid {
		if err := f.svc.OpenDirectory(tc.target); err != nil {
			t.Fatalf("OpenDirectory(%q) unexpected error: %v", tc.target, err)
		}
		if got := opened[len(opened)-1]; got != tc.want {
			t.Fatalf("OpenDirectory(%q) opened %q, want %q", tc.target, got, tc.want)
		}
	}
	if fi, err := os.Stat(f.layout.Profiles); err != nil || !fi.IsDir() {
		t.Fatalf("expected profiles dir to be recreated, stat err=%v", err)
	}

	openedBefore := len(opened)
	invalid := []string{"", " ", "../", "config", "webview2", "mihomo", "backups", "ROOT", "data/profiles", f.layout.Root}
	for _, target := range invalid {
		if err := f.svc.OpenDirectory(target); err == nil {
			t.Fatalf("OpenDirectory(%q) = nil, want whitelist rejection error", target)
		}
	}
	if len(opened) != openedBefore {
		t.Fatalf("invalid targets must not invoke openDir, got %d extra calls", len(opened)-openedBefore)
	}
}

func TestSetLogCapacityPersistsAndApplies(t *testing.T) {
	f := newDiagFixture(t)
	view, err := f.svc.SetLogCapacity("", 50<<20)
	if err != nil {
		t.Fatalf("SetLogCapacity: %v", err)
	}
	if view.LimitBytes != 50<<20 {
		t.Fatalf("view limit = %d", view.LimitBytes)
	}
	if got := f.logs.CapacityLimit(); got != 50<<20 {
		t.Fatalf("system limit = %d", got)
	}
	loaded, err := settings.Load(f.layout.SettingsFile)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.LogCapacityBytes != 50<<20 {
		t.Fatalf("persisted capacity = %d", loaded.LogCapacityBytes)
	}
	if got := EffectiveLogCapacityBytes(f.svc.app); got != 50<<20 {
		t.Fatalf("effective capacity = %d", got)
	}
	if _, err := f.svc.SetLogCapacity("", 100); err == nil {
		t.Fatal("tiny capacity accepted")
	}
	_, _, count, _, ok := f.logs.DateRange(logging.EventCategoryOperation)
	if !ok || count == 0 {
		t.Fatal("capacity change was not recorded")
	}
}

func TestRecordClientEvent(t *testing.T) {
	f := newDiagFixture(t)
	if err := f.svc.RecordClientEvent(ClientEventInput{
		Category: "runtime", Module: "界面", Action: "打开页面",
		Status: "info", Metadata: map[string]string{"page": "instances"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RecordClientEvent(ClientEventInput{Category: "bogus"}); err == nil {
		t.Fatal("bogus category accepted")
	}
	_, _, count, _, ok := f.logs.DateRange(logging.EventCategoryRuntime)
	if !ok || count == 0 {
		t.Fatal("client runtime event not recorded")
	}
}

// Logging degradation: when the recording system is broken (here: already closed),
// business operations must still succeed — the failure is counted, never propagated.
func TestBusinessOperationSurvivesBrokenRecording(t *testing.T) {
	instSvc, cfg := testInstanceService(t)
	logs, err := logging.NewSystem(cfg)
	if err != nil {
		t.Fatal(err)
	}
	instSvc.Auditor = logs
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	inst, err := instSvc.CreateInstance("", CreateInstanceInput{Name: "降级实例", BrowserID: testBrowserID(t, cfg)})
	if err != nil {
		t.Fatalf("business operation failed because of logging: %v", err)
	}
	if inst.ID == "" {
		t.Fatal("instance not created")
	}
	if logs.WriteErrors() == 0 {
		t.Fatal("recording failures were not counted")
	}
}
