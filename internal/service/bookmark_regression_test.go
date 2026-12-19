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
}
