package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/model"
)

func TestApplySearchEditInvalidURLZeroMutation(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "edit-guard")

	dir := profileDirOf(t, bs, inst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bmPath := filepath.Join(dir, chromebookmarks.FileName)
	if err := os.WriteFile(bmPath, []byte(bookmarkFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	search, err := bs.SearchInstanceBookmarks("", "Shared", model.BookmarkKindBookmark)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(search.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(search.Groups))
	}

	// Pass a valid newName alongside an invalid newURL: must fail before
	// mutating the bookmark file or renaming the bookmark.
	if _, err := bs.ApplySearchEdit("", search.Token, []string{search.Groups[0].Key}, "ShouldNotApply", "not-a-valid-url"); err == nil {
		t.Fatal("expected error for invalid newURL, got nil")
	}

	rawAfter, err := os.ReadFile(bmPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rawAfter) != bookmarkFixture {
		t.Fatalf("Bookmarks file was mutated on invalid URL edit:\n%s", string(rawAfter))
	}
}

func TestChromeBookmarksSaveClearsStaleChecksum(t *testing.T) {
	f, err := chromebookmarks.Parse([]byte(bookmarkFixture))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := chromebookmarks.Save(dir, f); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, chromebookmarks.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"checksum"`) {
		t.Fatalf("saved Bookmarks file still contains stale checksum: %s", string(raw))
	}
}

func TestSyncBookmarksReportsFailedBookmarks(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "sync-fail")

	b1, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "One",
		URL:  "https://one.example.com",
	})
	if err != nil {
		t.Fatalf("CreateLibraryNode b1: %v", err)
	}
	b2, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "Two",
		URL:  "https://two.example.com",
	})
	if err != nil {
		t.Fatalf("CreateLibraryNode b2: %v", err)
	}

	// Write a corrupted Bookmarks file so LoadOrEmpty fails during sync.
	dir := profileDirOf(t, bs, inst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, chromebookmarks.FileName), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := bs.SyncBookmarks("", []string{b1.ID, b2.ID}, []string{inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks: %v", err)
	}
	if res.FailedInstances != 1 {
		t.Fatalf("FailedInstances = %d, want 1", res.FailedInstances)
	}
	if res.FailedBookmarks != 2 {
		t.Fatalf("FailedBookmarks = %d, want 2", res.FailedBookmarks)
	}
	if res.AddedBookmarks != 0 {
		t.Fatalf("AddedBookmarks = %d, want 0", res.AddedBookmarks)
	}
}

func TestSyncBookmarksFailedSaveResetsAddedCount(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "sync-save-fail")

	b1, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "One",
		URL:  "https://one.example.com",
	})
	if err != nil {
		t.Fatalf("CreateLibraryNode b1: %v", err)
	}
	b2, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "Two",
		URL:  "https://two.example.com",
	})
	if err != nil {
		t.Fatalf("CreateLibraryNode b2: %v", err)
	}

	// Write a valid Bookmarks file, then block the rolling backup path with a
	// directory so Save fails AFTER addLibraryNode has incremented res.Added.
	dir := profileDirOf(t, bs, inst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, chromebookmarks.FileName), []byte(bookmarkFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "Bookmarks.debwbak"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := bs.SyncBookmarks("", []string{b1.ID, b2.ID}, []string{inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks: %v", err)
	}
	if res.FailedInstances != 1 {
		t.Fatalf("FailedInstances = %d, want 1", res.FailedInstances)
	}
	if res.FailedBookmarks != 2 {
		t.Fatalf("FailedBookmarks = %d, want 2", res.FailedBookmarks)
	}
	if res.AddedBookmarks != 0 {
		t.Fatalf("AddedBookmarks = %d, want 0", res.AddedBookmarks)
	}
	if len(res.Instances) != 1 || res.Instances[0].Added != 0 {
		t.Fatalf("instance result = %+v, want Added=0", res.Instances)
	}
}

func TestSyncBookmarksParentIDCycle(t *testing.T) {
	bs, instSvc, db := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "sync-cycle")

	dir := profileDirOf(t, bs, inst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, chromebookmarks.FileName), []byte(bookmarkFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	fA, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{Kind: model.BookmarkKindFolder, Name: "CycleA"})
	if err != nil {
		t.Fatal(err)
	}
	fB, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{Kind: model.BookmarkKindFolder, Name: "CycleB", ParentID: &fA.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{Kind: model.BookmarkKindBookmark, Name: "InsideB", URL: "https://inside.example/", ParentID: &fB.ID}); err != nil {
		t.Fatal(err)
	}
	// Inject a legacy corrupt DB parent_id cycle: fA.parent_id = fB.id (fA <-> fB).
	// Drop the 0002 cycle-guard trigger in this isolated test DB so we can verify
	// SyncBookmarks' defense-in-depth cycle breaking on corrupted rows.
	if _, err := db.SQL().ExecContext(t.Context(), `DROP TRIGGER IF EXISTS trg_bookmark_nodes_parent_folder_update`); err != nil {
		t.Fatalf("drop cycle trigger for corrupt-row simulation: %v", err)
	}
	if _, err := db.SQL().ExecContext(t.Context(), `UPDATE bookmark_nodes SET parent_id = ? WHERE id = ?`, fB.ID, fA.ID); err != nil {
		t.Fatalf("inject cycle: %v", err)
	}

	// Case 1: Single-node-in-cycle selection must terminate and sync the bookmark.
	res1, err := bs.SyncBookmarks("", []string{fA.ID}, []string{inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks single-node cycle: %v", err)
	}
	if res1.SuccessInstances != 1 || res1.AddedBookmarks != 1 {
		t.Fatalf("single-node cycle = %+v, want success=1 added=1", res1)
	}

	// Case 2: All-nodes-in-cycle selection on a fresh instance must
	// deterministically break the cycle instead of returning empty tops
	// (0 added / 0 skipped).
	inst2 := makeInstance(t, instSvc, "sync-cycle-all")
	dir2 := profileDirOf(t, bs, inst2)
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, chromebookmarks.FileName), []byte(bookmarkFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	res2, err := bs.SyncBookmarks("", []string{fA.ID, fB.ID}, []string{inst2.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks all-nodes cycle: %v", err)
	}
	if res2.SuccessInstances != 1 || res2.AddedBookmarks != 1 {
		t.Fatalf("all-nodes cycle = %+v, want success=1 added=1", res2)
	}
}

func TestApplySearchTokenCannotBeReplayed(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "replay-guard")
	dir := profileDirOf(t, bs, inst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, chromebookmarks.FileName), []byte(bookmarkFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	search, err := bs.SearchInstanceBookmarks("", "Shared", model.BookmarkKindBookmark)
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(search.Groups))
	}
	key := search.Groups[0].Key
	if _, err := bs.ApplySearchEdit("", search.Token, []string{key}, "FirstEdit", ""); err != nil {
		t.Fatalf("first ApplySearchEdit failed: %v", err)
	}
	if _, err := bs.ApplySearchEdit("", search.Token, []string{key}, "ReplayEdit", ""); err == nil {
		t.Fatal("expected error when replaying consumed search token, got nil")
	}
	if _, err := bs.ApplySearchDelete("", search.Token, []string{key}); err == nil {
		t.Fatal("expected error when replaying consumed search token on delete, got nil")
	}
}

func TestPR2C_SyncBookmarksNoOpSkipsDiskWrite(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "noop-sync")
	dir := profileDirOf(t, bs, inst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bmPath := filepath.Join(dir, chromebookmarks.FileName)
	bakPath := filepath.Join(dir, "Bookmarks.debwbak")
	if err := os.WriteFile(bmPath, []byte(bookmarkFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	const sentinelBak = "SENTINEL-PREVIOUS-BACKUP"
	if err := os.WriteFile(bakPath, []byte(sentinelBak), 0o600); err != nil {
		t.Fatal(err)
	}

	// Sync a bookmark whose URL is already in bookmark_bar -> pure no-op.
	dup, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "Shared Duplicate",
		URL:  "https://shared.example/",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := bs.SyncBookmarks("", []string{dup.ID}, []string{inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks: %v", err)
	}
	if res.SuccessInstances != 1 || res.AddedBookmarks != 0 || res.SkippedBookmarks != 1 {
		t.Fatalf("no-op sync result = %+v, want success=1 added=0 skipped=1", res)
	}

	// Disk file MUST remain byte-identical (preserving Chromium checksum) and
	// Bookmarks.debwbak MUST NOT be overwritten!
	afterBM, err := os.ReadFile(bmPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBM) != bookmarkFixture {
		t.Fatalf("no-op SyncBookmarks modified Bookmarks on disk (checksum stripped or rewritten)")
	}
	afterBak, err := os.ReadFile(bakPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBak) != sentinelBak {
		t.Fatalf("no-op SyncBookmarks overwrote Bookmarks.debwbak: got %q, want %q", string(afterBak), sentinelBak)
	}

	// Creating a new empty folder IS a structural change (dirty == true) and MUST write.
	emptyFolder, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindFolder,
		Name: "EmptyNewFolder",
	})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := bs.SyncBookmarks("", []string{emptyFolder.ID}, []string{inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks new empty folder: %v", err)
	}
	if res2.SuccessInstances != 1 {
		t.Fatalf("new empty folder sync = %+v, want success=1", res2)
	}
	loaded, err := chromebookmarks.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if chromebookmarks.FindChildFolder(loaded.Root("bookmark_bar"), "EmptyNewFolder") == nil {
		t.Fatal("new empty folder was not persisted to disk")
	}

	// Re-syncing the now-existing empty folder must be a byte-identical no-op!
	beforeReSync, _ := os.ReadFile(bmPath)
	if err := os.WriteFile(bakPath, []byte(sentinelBak), 0o600); err != nil {
		t.Fatal(err)
	}
	res3, err := bs.SyncBookmarks("", []string{emptyFolder.ID}, []string{inst.ID})
	if err != nil {
		t.Fatal(err)
	}
	if res3.SuccessInstances != 1 {
		t.Fatalf("re-sync empty folder = %+v", res3)
	}
	afterReSync, _ := os.ReadFile(bmPath)
	if string(afterReSync) != string(beforeReSync) {
		t.Fatal("re-syncing existing empty folder mutated Bookmarks on disk")
	}
	afterBak3, _ := os.ReadFile(bakPath)
	if string(afterBak3) != sentinelBak {
		t.Fatal("re-syncing existing empty folder overwrote Bookmarks.debwbak")
	}
}

func TestPR2C_SearchGroupKeyNoCollision(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "key-collision")
	dir := profileDirOf(t, bs, inst)

	// Root folder "foo" (Path=[]) vs child folder "foo" under empty-named folder "" (Path=[""]).
	// Also bookmarks containing NUL bytes in name/URL.
	doc := `{
  "version": 1,
  "roots": {
    "bookmark_bar": {
      "id": "1", "name": "Bookmarks bar", "type": "folder",
      "children": [
        {"id": "10", "name": "foo", "type": "folder", "children": []},
        {"id": "11", "name": "", "type": "folder", "children": [
          {"id": "12", "name": "foo", "type": "folder", "children": []}
        ]},
        {"id": "20", "name": "a\u0000b", "type": "url", "url": "https://c.example/"},
        {"id": "21", "name": "a", "type": "url", "url": "b\u0000https://c.example/"}
      ]
    },
    "other": {"id": "2", "name": "Other", "type": "folder", "children": []},
    "synced": {"id": "3", "name": "Synced", "type": "folder", "children": []}
  }
}`
	writeProfileBookmarks(t, dir, doc)

	fRes, err := bs.SearchInstanceBookmarks("", "foo", model.BookmarkKindFolder)
	if err != nil {
		t.Fatalf("folder search: %v", err)
	}
	if len(fRes.Groups) != 2 {
		t.Fatalf("folder groups = %d (%+v), want 2 distinct groups (root 'foo' vs ''/'foo')", len(fRes.Groups), fRes.Groups)
	}

	bRes, err := bs.SearchInstanceBookmarks("", "c.example", model.BookmarkKindBookmark)
	if err != nil {
		t.Fatalf("bookmark search: %v", err)
	}
	if len(bRes.Groups) != 2 {
		t.Fatalf("bookmark groups = %d (%+v), want 2 distinct groups (no NUL-byte collision)", len(bRes.Groups), bRes.Groups)
	}
}

func TestPR2C_SearchSessionTTLBoundaryAndOrderPrune(t *testing.T) {
	bs, _, _ := bookmarkTestServices(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Insert a session at exactly now - searchSessionTTL: must be treated as expired
	// consistently by lookupSession and consumeSession, and pruned from sessOrder.
	bs.rememberSession("tok-boundary", &bookmarkSearchSession{
		Kind:      model.BookmarkKindBookmark,
		CreatedAt: now.Add(-searchSessionTTL),
	})
	// Re-insert directly so rememberSession doesn't prune it before testing lookup/consume
	// at exact boundary.
	bs.sessMu.Lock()
	bs.sessions["tok-exact"] = &bookmarkSearchSession{
		Kind:      model.BookmarkKindBookmark,
		CreatedAt: time.Now().Add(-searchSessionTTL),
	}
	bs.sessOrder = append(bs.sessOrder, "tok-exact")
	bs.sessMu.Unlock()

	if _, err := bs.lookupSession("tok-exact"); err == nil {
		t.Fatal("lookupSession accepted session at exact >= searchSessionTTL boundary")
	}
	bs.sessMu.Lock()
	_, stillInMap := bs.sessions["tok-exact"]
	stillInOrder := false
	for _, tok := range bs.sessOrder {
		if tok == "tok-exact" {
			stillInOrder = true
		}
	}
	bs.sessMu.Unlock()
	if stillInMap || stillInOrder {
		t.Fatalf("expired session not pruned on lookupSession: inMap=%v inOrder=%v", stillInMap, stillInOrder)
	}

	// Consuming a live session must remove it from sessOrder too so zombies never
	// evict active sessions when filling up to maxSearchSession.
	bs.rememberSession("live-1", &bookmarkSearchSession{Kind: model.BookmarkKindBookmark, CreatedAt: time.Now()})
	if _, err := bs.consumeSession("live-1"); err != nil {
		t.Fatalf("consumeSession(live-1): %v", err)
	}
	bs.sessMu.Lock()
	orderLen := len(bs.sessOrder)
	mapLen := len(bs.sessions)
	bs.sessMu.Unlock()
	if orderLen != mapLen {
		t.Fatalf("sessOrder drifted from sessions after consumeSession: len(sessOrder)=%d len(sessions)=%d", orderLen, mapLen)
	}
}

func TestPR2C_ApplyToInstanceAllOrNothing(t *testing.T) {
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "atomic-apply")
	dir := profileDirOf(t, bs, inst)
	writeProfileBookmarks(t, dir, bookmarkFixtureTwo)

	// Search matches both A (id=5) and B (id=6).
	search, err := bs.SearchInstanceBookmarks("", "example", model.BookmarkKindBookmark)
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(search.Groups))
	}
	keys := []string{search.Groups[0].Key, search.Groups[1].Key}

	// Externally mutate B (id=6) on disk before applying edit so B fails validation
	// while A still matches. All-or-nothing must refuse to mutate A on disk!
	drifted := strings.Replace(bookmarkFixtureTwo, `"name": "B"`, `"name": "B-Externally-Changed"`, 1)
	writeProfileBookmarks(t, dir, drifted)

	res, err := bs.ApplySearchEdit("", search.Token, keys, "NewName", "")
	if err != nil {
		t.Fatalf("ApplySearchEdit: %v", err)
	}
	if res.FailedInstances != 1 || res.UpdatedInstances != 0 || res.AffectedNodes != 0 || res.FailedNodes != 2 {
		t.Fatalf("all-or-nothing edit result = %+v, want failedInst=1 updatedInst=0 affected=0 failedNodes=2", res)
	}
	rawAfterEdit, err := os.ReadFile(filepath.Join(dir, chromebookmarks.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(rawAfterEdit) != drifted {
		t.Fatalf("ApplySearchEdit partially mutated disk while reporting FailedInstances=1:\n%s", string(rawAfterEdit))
	}

	// Same all-or-nothing check for ApplySearchDelete.
	writeProfileBookmarks(t, dir, bookmarkFixtureTwo)
	search2, err := bs.SearchInstanceBookmarks("", "example", model.BookmarkKindBookmark)
	if err != nil {
		t.Fatal(err)
	}
	keys2 := []string{search2.Groups[0].Key, search2.Groups[1].Key}
	writeProfileBookmarks(t, dir, drifted)

	delRes, err := bs.ApplySearchDelete("", search2.Token, keys2)
	if err != nil {
		t.Fatalf("ApplySearchDelete: %v", err)
	}
	if delRes.FailedInstances != 1 || delRes.UpdatedInstances != 0 || delRes.AffectedNodes != 0 || delRes.FailedNodes != 2 {
		t.Fatalf("all-or-nothing delete result = %+v, want failedInst=1 updatedInst=0 affected=0 failedNodes=2", delRes)
	}
	rawAfterDel, err := os.ReadFile(filepath.Join(dir, chromebookmarks.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(rawAfterDel) != drifted {
		t.Fatalf("ApplySearchDelete partially mutated disk while reporting FailedInstances=1:\n%s", string(rawAfterDel))
	}
}
