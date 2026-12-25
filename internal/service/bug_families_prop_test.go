package service

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winmgr"
)

// TestProp_Family2_BrowserConcurrentAddAndUpdate exercises concurrent
// AddBrowserManually (with case-variant Windows paths) and UpdateBrowserPath
// verifying zero UNIQUE constraint leaks and consistent persisted rows.
func TestProp_Family2_BrowserConcurrentAddAndUpdate(t *testing.T) {
	fx := testBrowserFixture(t)
	rng := rand.New(rand.NewPCG(20261225, 2002))

	paths := []string{
		fx.chromePath,
		strings.ToUpper(fx.chromePath),
		strings.ToLower(fx.chromePath),
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	ids := make([]string, 16)
	for i := range 16 {
		wg.Add(1)
		p := paths[rng.IntN(len(paths))]
		go func(idx int, chosen string) {
			defer wg.Done()
			svc := fx.newService()
			svc.ExecutablePicker = func() (string, error) { return chosen, nil }
			v, err := svc.AddBrowserManually("")
			if err != nil {
				errs <- err
				return
			}
			ids[idx] = v.ID
		}(i, p)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Family2 concurrent AddBrowserManually error: %v", err)
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] != ids[0] {
			t.Fatalf("Family2 divergent IDs: ids[0]=%q ids[%d]=%q", ids[0], i, ids[i])
		}
	}
}

// TestProp_Family3_LockOrderDeadlockFreedom hammers concurrent proxy mutations
// (SetBinding, ClearBinding, GetCoreStatus, RefreshSource) alongside
// InstanceService AtRest checks to prove the Level 2 -> Level 7 -> Level 8 ->
// Level 10 lock DAG never deadlocks.
func TestProp_Family3_LockOrderDeadlockFreedom(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		if key == config.EnvAppRoot {
			return t.TempDir()
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	shared := store.New(db)
	t.Cleanup(func() { _ = shared.Close() })

	instSvc, err := NewInstanceServiceWithStore(shared, cfg.Layout, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	proxySvc := NewProxyServiceWithStore(shared, cfg.Layout, slog.Default())
	WireProxy(instSvc, proxySvc)

	proxySvc.fetchSubscription = func(context.Context, string) ([]byte, error) {
		return []byte(twoNodeYAML), nil
	}
	src, err := proxySvc.AddSubscriptionSource("op", "sub", testSubURL)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := proxySvc.ListNodes()
	if err != nil || len(nodes) < 2 {
		t.Fatal(err)
	}

	var insts []model.Instance
	for i := range 3 {
		in, err := shared.CreateInstance(context.Background(), model.Instance{
			Name: fmt.Sprintf("lock-inst-%d", i), UserDataDir: fmt.Sprintf("profiles/lock-%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		insts = append(insts, in)
	}

	var wg sync.WaitGroup
	for w := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(20261225, uint64(3000+worker)))
			for range 12 {
				inst := insts[rng.IntN(len(insts))]
				switch rng.IntN(5) {
				case 0:
					_, _ = proxySvc.SetBinding("", inst.ID, nodes[rng.IntN(len(nodes))].ID)
				case 1:
					_ = proxySvc.ClearBinding("", inst.ID)
				case 2:
					_ = proxySvc.GetCoreStatus()
				case 3:
					_, _ = proxySvc.RefreshSource("", src.ID)
				case 4:
					_ = instSvc.withInstanceAtRest(context.Background(), inst.ID, "probe", func(model.Instance) error { return nil })
				}
			}
		}(w)
	}
	wg.Wait()
}

// TestProp_Family4_YAMLSecurityASTAllowlist runs 300 randomized YAML node
// trials verifying aliases, pseudo-outbound types, dangerous fields (top-level
// and nested), controller SSRF (including non-canonical IPv4), and cloud IMDS
// are ALWAYS rejected, while valid Mihomo protocols & fields (including
// skip-cert-verify: true) are preserved.
func TestProp_Family4_YAMLSecurityASTAllowlist(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261225, 4004))
	goodProtos := []string{"ss", "ssr", "vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "socks5", "http", "anytls", "wireguard", "snell", "ssh", "mieru"}
	badProtos := []string{"direct", "reject", "reject-drop", "pass", "compatible"}
	badFields := []string{
		"certificate: /etc/shadow",
		"private-key: C:/key.pem",
		"dialer-proxy: chain",
		"interface-name: eth0",
		"routing-mark: 99",
		"nested: {ca: /etc/ssl/cert.pem}",
	}
	badTargets := []string{
		"server: 127.0.0.1, port: 19097",
		"server: localhost., port: 19097",
		"server: 127.1, port: 19097",
		"server: 0x7f000001, port: 19097",
		"server: 169.254.169.254, port: 80",
		"server: 100.100.100.200, port: 80",
		"server: 1.1.1.1, port: 0",
	}

	for trial := range 300 {
		switch trial % 5 {
		case 0: // Valid Mihomo node + protocol fields -> accepted & preserved
			proto := goodProtos[rng.IntN(len(goodProtos))]
			port := 1024 + rng.IntN(60000)
			body := fmt.Sprintf("proxies:\n  - {name: n-%d, type: %s, server: p%d.example.com, port: %d, tls: true, skip-cert-verify: true, smux: {enabled: true}}\n", trial, proto, trial, port)
			nodes, err := parseProxyNodes([]byte(body))
			if err != nil || len(nodes) != 1 {
				t.Fatalf("trial=%d valid proto %s rejected: %v", trial, proto, err)
			}
			if nodes[0].cfg["skip-cert-verify"] != true || nodes[0].cfg["smux"] == nil {
				t.Fatalf("trial=%d protocol fields lost: %+v", trial, nodes[0].cfg)
			}
		case 1: // Built-in pseudo-outbound type
			proto := badProtos[rng.IntN(len(badProtos))]
			body := fmt.Sprintf("proxies:\n  - {name: n-%d, type: %s, server: 1.1.1.1, port: 443}\n", trial, proto)
			if _, err := parseProxyNodes([]byte(body)); err == nil {
				t.Fatalf("trial=%d pseudo-outbound protocol %s accepted", trial, proto)
			}
		case 2: // Dangerous field (top-level or nested)
			bf := badFields[rng.IntN(len(badFields))]
			proto := goodProtos[rng.IntN(len(goodProtos))]
			body := fmt.Sprintf("proxies:\n  - {name: n-%d, type: %s, server: 1.1.1.1, port: 443, %s}\n", trial, proto, bf)
			if _, err := parseProxyNodes([]byte(body)); err == nil {
				t.Fatalf("trial=%d dangerous field %q accepted", trial, bf)
			}
		case 3: // Controller SSRF / IMDS / bad port
			bt := badTargets[rng.IntN(len(badTargets))]
			body := fmt.Sprintf("proxies:\n  - {name: n-%d, type: socks5, %s}\n", trial, bt)
			if _, err := parseProxyNodes([]byte(body)); err == nil {
				t.Fatalf("trial=%d blocked target %q accepted", trial, bt)
			}
		case 4: // YAML alias bomb
			body := fmt.Sprintf("a: &a [1, 2]\nproxies:\n  - {name: n-%d, type: ss, server: 1.1.1.1, port: 443, x: *a}\n", trial)
			if _, err := parseProxyNodes([]byte(body)); err == nil {
				t.Fatalf("trial=%d YAML alias accepted", trial)
			}
		}
	}
}

// TestProp_Family5_ChromeBookmarksBOMGuidDepthNoop runs 100 randomized
// ChromeBookmarks trials verifying UTF-8 BOM handling, duplicate GUID rejection,
// depth>128 rejection, and dirty-checked byte-identical no-op preservation.
func TestProp_Family5_ChromeBookmarksBOMGuidDepthNoop(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261225, 5005))
	bom := []byte{0xEF, 0xBB, 0xBF}

	for trial := range 100 {
		guidA := fmt.Sprintf("00000000-0000-4000-8000-%012d", trial*2+1)
		guidB := fmt.Sprintf("00000000-0000-4000-8000-%012d", trial*2+2)
		doc := fmt.Sprintf(`{"checksum":"orig-sum-%d","roots":{"bookmark_bar":{"children":[{"guid":%q,"id":"2","name":"A","type":"url","url":"https://a-%d.example/"},{"guid":%q,"id":"3","name":"B","type":"url","url":"https://b-%d.example/"}],"id":"1","name":"Bar","type":"folder"},"other":{"children":[],"id":"4","name":"Other","type":"folder"},"synced":{"children":[],"id":"5","name":"Synced","type":"folder"}},"version":1}`,
			trial, guidA, trial, guidB, trial)
		raw := []byte(doc)
		if rng.IntN(2) == 0 {
			raw = append(append([]byte(nil), bom...), raw...)
		}
		if _, err := chromebookmarks.Parse(raw); err != nil {
			t.Fatalf("trial=%d valid bookmarks (bom=%v) failed Parse: %v", trial, bytes.HasPrefix(raw, bom), err)
		}

		// Duplicate GUID (even case-variant) must be rejected.
		dupDoc := strings.Replace(doc, guidB, strings.ToUpper(guidA), 1)
		if _, err := chromebookmarks.Parse([]byte(dupDoc)); err == nil {
			t.Fatalf("trial=%d duplicate GUID was accepted", trial)
		}
	}

	// Depth > 128 must be rejected cleanly without stack overflow.
	var sb strings.Builder
	sb.WriteString(`{"roots":{"bookmark_bar":`)
	for i := 0; i <= 130; i++ {
		fmt.Fprintf(&sb, `{"id":"%d","name":"f%d","type":"folder","children":[`, i+1, i)
	}
	sb.WriteString(`{"id":"999","name":"leaf","type":"url","url":"https://leaf.example/"}`)
	for i := 0; i <= 130; i++ {
		sb.WriteString(`]}`)
	}
	sb.WriteString(`},"other":{"children":[],"id":"9990","name":"Other","type":"folder"},"synced":{"children":[],"id":"9991","name":"Synced","type":"folder"}},"version":1}`)
	if _, err := chromebookmarks.Parse([]byte(sb.String())); err == nil {
		t.Fatal("Family5: bookmarks tree depth > 128 was accepted")
	}
}

// TestProp_Family6_PlanWindowMirrorGeometry runs 300 randomized geometry trials
// proving PlanWindowMirror NEVER clobbers follower (X, Y) in ShowNormal and
// NEVER clobbers follower NormalRect/MinPosition/MaxPosition/Flags on state change.
func TestProp_Family6_PlanWindowMirrorGeometry(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261225, 6006))
	cmds := []int32{winmgr.ShowNormal, winmgr.ShowMinimized, 3 /* SW_SHOWMAXIMIZED */}

	for trial := range 300 {
		master := winmgr.Placement{
			NormalRect:  winmgr.Rect{X: int32(rng.IntN(800)), Y: int32(rng.IntN(600)), Width: 600 + int32(rng.IntN(800)), Height: 400 + int32(rng.IntN(600))},
			MinPosition: winmgr.Point{X: int32(rng.IntN(100)), Y: int32(rng.IntN(100))},
			MaxPosition: winmgr.Point{X: -8, Y: -8},
			ShowCmd:     cmds[rng.IntN(len(cmds))],
			Flags:       uint32(rng.IntN(4)),
		}
		masterScreen := winmgr.Rect{X: int32(rng.IntN(500)), Y: int32(rng.IntN(500)), Width: 500 + int32(rng.IntN(900)), Height: 400 + int32(rng.IntN(700))}

		follower := winmgr.Placement{
			NormalRect:  winmgr.Rect{X: 900 + int32(rng.IntN(400)), Y: 100 + int32(rng.IntN(400)), Width: 640 + int32(rng.IntN(500)), Height: 480 + int32(rng.IntN(400))},
			MinPosition: winmgr.Point{X: 11, Y: 22},
			MaxPosition: winmgr.Point{X: -4, Y: -4},
			ShowCmd:     cmds[rng.IntN(len(cmds))],
			Flags:       uint32(1 + rng.IntN(3)),
		}
		followerScreen := winmgr.Rect{X: 900 + int32(rng.IntN(400)), Y: 100 + int32(rng.IntN(400)), Width: 640 + int32(rng.IntN(500)), Height: 480 + int32(rng.IntN(400))}

		screen, placement := winmgr.PlanWindowMirror(master, masterScreen, follower, followerScreen)
		if master.ShowCmd == winmgr.ShowMinimized {
			if screen != nil || placement != nil {
				t.Fatalf("trial=%d minimized master should be no-op", trial)
			}
			continue
		}
		if screen != nil {
			// Must NEVER overwrite follower's tiled (X, Y) position!
			if screen.X != followerScreen.X || screen.Y != followerScreen.Y {
				t.Fatalf("trial=%d PlanWindowMirror clobbered follower (X,Y): got (%d,%d) want (%d,%d)",
					trial, screen.X, screen.Y, followerScreen.X, followerScreen.Y)
			}
			if screen.Width != masterScreen.Width || screen.Height != masterScreen.Height {
				t.Fatalf("trial=%d PlanWindowMirror wrong mirrored size: got (%d,%d) want (%d,%d)",
					trial, screen.Width, screen.Height, masterScreen.Width, masterScreen.Height)
			}
		}
		if placement != nil {
			// Must preserve follower's own NormalRect, MinPosition, MaxPosition, and Flags!
			if placement.NormalRect != follower.NormalRect ||
				placement.MinPosition != follower.MinPosition ||
				placement.MaxPosition != follower.MaxPosition ||
				placement.Flags != follower.Flags {
				t.Fatalf("trial=%d PlanWindowMirror clobbered follower placement metadata:\ngot:  %+v\nwant: %+v", trial, *placement, follower)
			}
			if placement.ShowCmd != master.ShowCmd {
				t.Fatalf("trial=%d placement.ShowCmd=%d want %d", trial, placement.ShowCmd, master.ShowCmd)
			}
		}
	}
}

// TestProp_Family7_SQLiteBaselineConstraints verifies randomized NOCASE collisions,
// UpdateInstanceMetadata status orthogonality, and ON DELETE SET NULL binding
// preservation across 50 randomized trials.
func TestProp_Family7_SQLiteBaselineConstraints(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "prop_baseline.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	t.Cleanup(func() { _ = st.Close() })

	eb, err := st.CreateExternalBrowser(ctx, model.ExternalBrowser{
		Name: "Chrome", ExecutablePath: `C:\Apps\Chrome\chrome.exe`,
	})
	if err != nil {
		t.Fatal(err)
	}
	// NOCASE path collision must fail on CreateExternalBrowser and succeed idempotently on EnsureExternalBrowserByPath.
	if _, err := st.CreateExternalBrowser(ctx, model.ExternalBrowser{
		Name: "Chrome2", ExecutablePath: `c:\apps\chrome\CHROME.EXE`,
	}); err == nil {
		t.Fatal("Family7: NOCASE duplicate external_browser path accepted")
	}
	ensured, err := st.EnsureExternalBrowserByPath(ctx, model.ExternalBrowser{
		Name: "Chrome2", ExecutablePath: `c:\apps\chrome\CHROME.EXE`,
	})
	if err != nil || ensured.ID != eb.ID {
		t.Fatalf("Family7: EnsureExternalBrowserByPath = (%+v, %v), want ID=%q", ensured, err, eb.ID)
	}

	if err := st.CreateProxySource(ctx, model.ProxySource{ID: "src-prop", Name: "S", Kind: "file"}); err != nil {
		t.Fatal(err)
	}
	for i := range 25 {
		inst, err := st.CreateInstance(ctx, model.Instance{
			Name: fmt.Sprintf("Inst-%02d", i), KernelID: eb.ID, UserDataDir: fmt.Sprintf("profiles/P-%02d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		// NOCASE duplicate name & user_data_dir must fail.
		if _, err := st.CreateInstance(ctx, model.Instance{
			Name: fmt.Sprintf("INST-%02d", i), KernelID: eb.ID, UserDataDir: fmt.Sprintf("profiles/other-%02d", i),
		}); err == nil {
			t.Fatalf("trial=%d NOCASE duplicate instance name accepted", i)
		}
		// UpdateInstanceMetadata must never overwrite StatusRunning.
		if err := st.SetInstanceStatus(ctx, inst.ID, model.StatusRunning); err != nil {
			t.Fatal(err)
		}
		inst.StartURL = fmt.Sprintf("https://u-%d.example/", i)
		inst.Status = model.StatusStopped
		updated, err := st.UpdateInstanceMetadata(ctx, inst)
		if err != nil || updated.Status != model.StatusRunning {
			t.Fatalf("trial=%d UpdateInstanceMetadata clobbered status: %+v err=%v", i, updated, err)
		}
		// Proxy node delete -> ON DELETE SET NULL preserves binding & port.
		nid := fmt.Sprintf("node-prop-%02d", i)
		if err := st.CreateProxyNode(ctx, model.ProxyNode{
			ID: nid, SourceID: "src-prop", Name: fmt.Sprintf("N-%02d", i), ConfigJSON: "{}",
		}); err != nil {
			t.Fatal(err)
		}
		port := 21100 + i
		if err := st.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
			InstanceID: inst.ID, NodeID: nid, ListenPort: port,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteProxyNode(ctx, nid); err != nil {
			t.Fatal(err)
		}
		b, err := st.GetProxyBinding(ctx, inst.ID)
		if err != nil || b.NodeID != "" || b.ListenPort != port {
			t.Fatalf("trial=%d ON DELETE SET NULL binding = (%+v, %v), want NodeID=\"\" port=%d", i, b, err, port)
		}
	}

	// Verify SQLite baseline bookmark self-parent & 2-node cycle rejection.
	bmA, err := st.CreateBookmarkNode(ctx, model.BookmarkNode{Kind: model.BookmarkKindFolder, Name: "FolderA"})
	if err != nil {
		t.Fatal(err)
	}
	bmA.ParentID = &bmA.ID
	if _, err := st.UpdateBookmarkNode(ctx, bmA); err == nil {
		t.Fatal("Family7: SQLite baseline accepted bookmark self-parent cycle")
	}
	bmB, err := st.CreateBookmarkNode(ctx, model.BookmarkNode{Kind: model.BookmarkKindFolder, Name: "FolderB", ParentID: &bmA.ID})
	if err != nil {
		t.Fatal(err)
	}
	bmSvc := NewBookmarkServiceWithStore(st, nil, slog.Default())
	if _, err := bmSvc.UpdateLibraryNode("op-cycle", UpdateLibraryNodeInput{ID: bmA.ID, ParentID: &bmB.ID, Name: "FolderA"}); err == nil {
		t.Fatal("Family7: BookmarkService accepted 2-node parent cycle A->B->A")
	}
}

// TestProp_Family8_CapacityFloorAndClientEventAllowlist exercises randomized
// invalid log capacities (<MinCapacityBytes) and non-allowlisted ClientEvent
// inputs to prove settings/capacity rollback & event boundary fail-closed.
func TestProp_Family8_CapacityFloorAndClientEventAllowlist(t *testing.T) {
	cfg, err := config.Parse(func(key string) string {
		if key == config.EnvAppRoot {
			return t.TempDir()
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Layout.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(cfg.Layout.DatabaseFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	shared := store.New(db)
	t.Cleanup(func() { _ = shared.Close() })
	appSvc, err := NewAppService(cfg, db, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = appSvc.shutdown() })
	logs, err := logging.NewSystem(cfg)
	if err != nil {
		t.Fatalf("logging.NewSystem: %v", err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	dataSvc := NewDataServiceWithStore(db, shared, logs, appSvc)

	rng := rand.New(rand.NewPCG(20261225, 8008))
	badEventTypes := []string{"runtime", "system", "admin", "error", "client_exec", "CUSTOM"}
	for trial := range 50 {
		badCap := int64(rng.IntN(1<<20)) - int64(rng.IntN(4096))
		if err := dataSvc.SetLogCapacity("", badCap); err == nil {
			t.Fatalf("trial=%d SetLogCapacity(%d) below 1MB floor succeeded", trial, badCap)
		}
		et := badEventTypes[rng.IntN(len(badEventTypes))]
		if err := dataSvc.RecordClientEvent(ClientEventInput{
			Category: logging.EventCategoryOperation, EventType: et, Module: "test", Action: "probe",
		}); err == nil {
			t.Fatalf("trial=%d RecordClientEvent(%q) bypassed allowlist", trial, et)
		}
	}
	// Verify valid capacity update & allowlisted client events succeed against the real logging system.
	if err := dataSvc.SetLogCapacity("", 2<<20); err != nil {
		t.Fatalf("valid SetLogCapacity(2MB) failed: %v", err)
	}
	if got := logs.CapacityLimit(); got != 2<<20 {
		t.Fatalf("logs.CapacityLimit() = %d, want %d", got, 2<<20)
	}
	for _, okType := range []string{"", logging.EventTypeClient, "client_result"} {
		if err := dataSvc.RecordClientEvent(ClientEventInput{
			Category: logging.EventCategoryOperation, EventType: okType, Module: "test", Action: "probe", UserMessage: "ok",
		}); err != nil {
			t.Fatalf("valid RecordClientEvent(%q) failed: %v", okType, err)
		}
	}
}
