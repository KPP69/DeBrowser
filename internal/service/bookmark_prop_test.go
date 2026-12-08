package service

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/model"
)

func TestBookmarkConcurrentMovePreservesDAGProp(t *testing.T) {
	bs, _, _ := bookmarkTestServices(t)

	folderA, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindFolder,
		Name: "A",
	})
	if err != nil {
		t.Fatal(err)
	}
	folderB, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
		Kind: model.BookmarkKindFolder,
		Name: "B",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Repeatedly race A->under B and B->under A concurrently; the library
	// tree must remain a strict DAG with zero cycles after every round.
	for round := range 20 {
		// Reset both to root.
		if _, err := bs.UpdateLibraryNode("", UpdateLibraryNodeInput{ID: folderA.ID, Name: "A", ParentID: nil}); err != nil {
			t.Fatalf("round %d reset A: %v", round, err)
		}
		if _, err := bs.UpdateLibraryNode("", UpdateLibraryNodeInput{ID: folderB.ID, Name: "B", ParentID: nil}); err != nil {
			t.Fatalf("round %d reset B: %v", round, err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = bs.UpdateLibraryNode("", UpdateLibraryNodeInput{
				ID:       folderA.ID,
				Name:     "A",
				ParentID: &folderB.ID,
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = bs.UpdateLibraryNode("", UpdateLibraryNodeInput{
				ID:       folderB.ID,
				Name:     "B",
				ParentID: &folderA.ID,
			})
		}()
		close(start)
		wg.Wait()

		nodes, err := bs.ListLibrary()
		if err != nil {
			t.Fatalf("round %d list: %v", round, err)
		}
		byID, _ := libraryIndex(nodes)
		for _, n := range nodes {
			seen := map[string]bool{n.ID: true}
			for p := n.ParentID; p != nil; {
				if seen[*p] {
					t.Fatalf("round %d: cycle detected involving node %s", round, *p)
				}
				seen[*p] = true
				parent, ok := byID[*p]
				if !ok {
					break
				}
				p = parent.ParentID
			}
		}
	}
}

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
