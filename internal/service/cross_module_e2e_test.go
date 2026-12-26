package service

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

// TestCrossModuleE2E_FullStackAndRestartRecovery boots the full real backend
// stack (migrated SQLite DB, single shared *store.Store, real logging.System,
// App/Data/Browser/Instance/Bookmark/Proxy/Sync services wired identically to
// main.go), exercises every cross-module contract end-to-end, shuts down via
// ShutdownServices, and reopens a fresh stack on the same root to prove clean
// restart recovery and zero leaked secrets or orphaned state.
func TestCrossModuleE2E_FullStackAndRestartRecovery(t *testing.T) {
	root := t.TempDir()

	bootStack := func() (
		cfg config.Config,
		logSys *logging.System,
		db *database.DB,
		shared *store.Store,
		targets ShutdownTargets,
	) {
		var err error
		cfg, err = config.Parse(func(key string) string {
			if key == config.EnvAppRoot {
				return root
			}
			return ""
		})
		if err != nil {
			t.Fatalf("config.Parse: %v", err)
		}
		if err := cfg.Layout.Ensure(); err != nil {
			t.Fatalf("Layout.Ensure: %v", err)
		}
		logSys, err = logging.NewSystem(cfg)
		if err != nil {
			t.Fatalf("logging.NewSystem: %v", err)
		}
		db, err = database.OpenWithOptions(cfg.Layout.DatabaseFile, database.Options{BackupDir: cfg.Layout.Backups})
		if err != nil {
			t.Fatalf("database.Open: %v", err)
		}
		if err := db.Migrate(context.Background()); err != nil {
			t.Fatalf("db.Migrate: %v", err)
		}
		shared = store.New(db)
		appSvc, err := NewAppService(cfg, db, logSys.Logger())
		if err != nil {
			t.Fatalf("NewAppService: %v", err)
		}
		instSvc, err := NewInstanceServiceWithStore(shared, cfg.Layout, logSys.Logger())
		if err != nil {
			t.Fatalf("NewInstanceServiceWithStore: %v", err)
		}
		browserSvc := NewBrowserServiceWithStore(shared, cfg.Layout, logSys.Logger())
		bookmarkSvc := NewBookmarkServiceWithStore(shared, instSvc, logSys.Logger())
		dataSvc := NewDataServiceWithStore(db, shared, logSys, appSvc)
		syncSvc := NewSyncService(instSvc)
		proxySvc := NewProxyServiceWithStore(shared, cfg.Layout, logSys.Logger())

		appSvc.Auditor = logSys
		instSvc.Auditor = logSys
		browserSvc.Auditor = logSys
		bookmarkSvc.Auditor = logSys
		syncSvc.Auditor = logSys
		proxySvc.Auditor = logSys
		WireProxy(instSvc, proxySvc)
		BindBrowserKernelGuard(browserSvc, instSvc)

		targets = ShutdownTargets{
			Sync:     syncSvc,
			Proxy:    proxySvc,
			Instance: instSvc,
			Data:     dataSvc,
			Bookmark: bookmarkSvc,
			Browser:  browserSvc,
			App:      appSvc,
			Store:    shared,
		}
		return cfg, logSys, db, shared, targets
	}

	// === Session 1 ===
	cfg, logSys, db, shared, s1 := bootStack()
	s1Closed := false
	t.Cleanup(func() {
		if !s1Closed {
			_ = ShutdownServices(logSys.Logger(), s1)
			_ = db.Close()
			_ = logSys.Close()
		}
	})

	// 1. Register external browser manually (idempotent).
	exePath := filepath.Join(root, "browsers", "chrome.exe")
	writeExe(t, exePath)
	s1.Browser.ExecutablePicker = func() (string, error) { return exePath, nil }
	kernel, err := s1.Browser.AddBrowserManually("op-e2e-add-browser")
	if err != nil {
		t.Fatalf("AddBrowserManually: %v", err)
	}

	// 2. Create browser instance bound to registered kernel.
	inst, err := s1.Instance.CreateInstance("op-e2e-create-inst", CreateInstanceInput{
		Name:      "E2E实例",
		BrowserID: kernel.ID,
	})
	if err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}

	// 3. Import proxy subscription (secret token in URL must never appear in logs!) and bind instance.
	const secretSubToken = "E2E_SUB_SECRET_TOKEN_998877"
	s1.Proxy.fetchSubscription = func(context.Context, string) ([]byte, error) {
		return []byte(twoNodeYAML), nil
	}
	src, err := s1.Proxy.AddSubscriptionSource("op-e2e-add-sub", "E2E订阅", "https://sub.example.com/get?token="+secretSubToken)
	if err != nil {
		t.Fatalf("AddSubscriptionSource: %v", err)
	}
	nodes, err := s1.Proxy.ListNodes()
	if err != nil || len(nodes) != 2 {
		t.Fatalf("ListNodes = %v, %v", nodes, err)
	}
	binding, err := s1.Proxy.SetBinding("op-e2e-bind", inst.ID, nodes[0].ID)
	if err != nil {
		t.Fatalf("SetBinding: %v", err)
	}
	cfgYAML, err := os.ReadFile(s1.Proxy.configPath())
	if err != nil || !strings.Contains(string(cfgYAML), coreNodeName(nodes[0].ID)) {
		t.Fatalf("config.yaml missing bound node %s (err=%v)", coreNodeName(nodes[0].ID), err)
	}

	// 4. Verify live node switch works while running, whereas ClearBinding is blocked.
	s1.Instance.rtMu.Lock()
	s1.Instance.transient[inst.ID] = model.StatusStarting
	s1.Instance.rtMu.Unlock()
	if switched, err := s1.Proxy.SetBinding("op-e2e-live-switch", inst.ID, nodes[1].ID); err != nil {
		t.Fatalf("live SetBinding failed while instance was starting: %v", err)
	} else if switched.ListenPort != binding.ListenPort {
		t.Fatalf("live SetBinding changed port %d -> %d", binding.ListenPort, switched.ListenPort)
	}
	if err := s1.Proxy.ClearBinding("op-e2e-blocked", inst.ID); err == nil {
		t.Fatal("ClearBinding succeeded while instance was starting")
	}
	s1.Instance.rtMu.Lock()
	delete(s1.Instance.transient, inst.ID)
	s1.Instance.rtMu.Unlock()

	// 5. Delete proxy source -> ON DELETE SET NULL preserves binding with empty NodeID,
	// omits proxy: "n_" from config.yaml, and refuses launch fail-closed!
	if err := s1.Proxy.DeleteSource("op-e2e-del-src", src.ID); err != nil {
		t.Fatalf("DeleteSource: %v", err)
	}
	bindingsAfterDel, err := s1.Proxy.ListBindings()
	if err != nil || len(bindingsAfterDel) != 1 || bindingsAfterDel[0].NodeID != "" || bindingsAfterDel[0].ListenPort != binding.ListenPort {
		t.Fatalf("bindings after DeleteSource = %+v (err=%v), want preserved invalid binding on port %d", bindingsAfterDel, err, binding.ListenPort)
	}
	if port, err := s1.Proxy.proxyPortForInstance(inst.ID); err == nil || port != 0 {
		t.Fatalf("proxyPortForInstance on invalidated binding = (%d, %v), want fail-closed error", port, err)
	}
	cfgYAMLAfterDel, err := os.ReadFile(s1.Proxy.configPath())
	if err != nil || strings.Contains(string(cfgYAMLAfterDel), `proxy: "n_"`) {
		t.Fatalf("config.yaml emitted invalid proxy: %s (err=%v)", cfgYAMLAfterDel, err)
	}

	// 6. Bookmark sync: first sync writes; second identical sync is a byte-identical zero-write no-op!
	// Simulate Chromium having initialized the Default profile directory on first launch.
	defaultProfileDir := filepath.Join(cfg.Layout.Profiles, profileFolder(inst.UserDataDir), "Default")
	if err := os.MkdirAll(defaultProfileDir, 0o755); err != nil {
		t.Fatalf("MkdirAll Default profile: %v", err)
	}
	bmNode, err := s1.Bookmark.CreateLibraryNode("op-e2e-bm", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "Example",
		URL:  "https://e2e.example/",
	})
	if err != nil {
		t.Fatalf("CreateLibraryNode: %v", err)
	}
	sync1, err := s1.Bookmark.SyncBookmarks("op-e2e-sync1", []string{bmNode.ID}, []string{inst.ID})
	if err != nil || sync1.AddedBookmarks != 1 {
		t.Fatalf("first SyncBookmarks = %+v, err=%v", sync1, err)
	}
	bmPath := filepath.Join(defaultProfileDir, chromebookmarks.FileName)
	beforeNoop, err := os.ReadFile(bmPath)
	if err != nil {
		t.Fatalf("read synced Bookmarks: %v", err)
	}
	sync2, err := s1.Bookmark.SyncBookmarks("op-e2e-sync2", []string{bmNode.ID}, []string{inst.ID})
	if err != nil || sync2.AddedBookmarks != 0 {
		t.Fatalf("second SyncBookmarks = %+v, err=%v", sync2, err)
	}
	afterNoop, err := os.ReadFile(bmPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeNoop, afterNoop) {
		t.Fatal("D5-P1-7: no-op SyncBookmarks modified Bookmarks file bytes")
	}

	// 7. DataService: SetLogCapacity & RecordClientEvent allowlist.
	if err := s1.Data.SetLogCapacity("op-e2e-cap", 16<<20); err != nil {
		t.Fatalf("SetLogCapacity: %v", err)
	}
	if err := s1.Data.RecordClientEvent(ClientEventInput{
		Category: logging.EventCategoryOperation, EventType: "client_result", Module: "E2E", Action: "done",
	}); err != nil {
		t.Fatalf("RecordClientEvent: %v", err)
	}

	// 8. Deterministic ShutdownServices -> shared store MUST be closed fail-closed!
	s1Closed = true
	if err := ShutdownServices(logSys.Logger(), s1); err != nil {
		t.Fatalf("ShutdownServices: %v", err)
	}
	if err := shared.WithTx(context.Background(), func(*store.Store) error { return nil }); err == nil {
		t.Fatal("shared store remained open after ShutdownServices")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}
	if err := logSys.Close(); err != nil {
		t.Fatalf("logSys.Close: %v", err)
	}

	// 9. Verify ZERO leaked secrets across ALL 3 log streams!
	allLogs := readLogsOf(t, cfg.Layout.Logs, "run") +
		readLogsOf(t, cfg.Layout.Logs, "operation") +
		readLogsOf(t, cfg.Layout.Logs, "error")
	if strings.Contains(allLogs, secretSubToken) {
		t.Fatalf("log streams leaked subscription secret token %q", secretSubToken)
	}

	// === Session 2: Full Restart Recovery on Same Portable Root ===
	_, logSys2, db2, _, s2 := bootStack()
	defer func() {
		_ = ShutdownServices(logSys2.Logger(), s2)
		_ = db2.Close()
		_ = logSys2.Close()
	}()

	if st := s2.App.GetStatus(); st.Database != "ok" {
		t.Fatalf("Session 2 GetStatus = %+v, want ok", st)
	}
	if gotCap := EffectiveLogCapacityBytes(s2.App); gotCap != 16<<20 {
		t.Fatalf("Session 2 persisted log capacity = %d, want %d", gotCap, 16<<20)
	}
	insts2, err := s2.Instance.ListInstances()
	if err != nil || len(insts2) != 1 || insts2[0].ID != inst.ID || insts2[0].KernelID != kernel.ID {
		t.Fatalf("Session 2 ListInstances = %+v, err=%v", insts2, err)
	}
	bindings2, err := s2.Proxy.ListBindings()
	if err != nil || len(bindings2) != 1 || bindings2[0].NodeID != "" || bindings2[0].ListenPort != binding.ListenPort {
		t.Fatalf("Session 2 ListBindings = %+v, err=%v (expected persisted invalid binding)", bindings2, err)
	}
	if _, err := s2.Proxy.proxyPortForInstance(inst.ID); err == nil {
		t.Fatal("Session 2: invalidated binding did not fail closed after restart")
	}
}
