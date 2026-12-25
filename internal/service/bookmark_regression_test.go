package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
