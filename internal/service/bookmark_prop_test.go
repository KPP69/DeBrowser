package service

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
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

// Covers BUG-BM-SVC-1 (ApplySearchEdit rejects empty no-op) & BUG-BM-SVC-2 (dedup instanceIDs / reorder dups).
func TestProp_Bookmark_ValidationAndDeduplication(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	is, err := NewInstanceService(db, layout, nil)
	if err != nil {
		t.Fatal(err)
	}
	bs := NewBookmarkService(db, is, nil)

	inst, err := is.store.CreateInstance(context.Background(), model.Instance{
		Name:        "inst1",
		UserDataDir: "profiles/inst1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defDir := filepath.Join(layout.Data, "profiles", "inst1", "Default")
	if err := os.MkdirAll(defDir, 0o750); err != nil {
		t.Fatal(err)
	}
	f := chromebookmarks.EmptyFile()
	chromebookmarks.AppendChild(f.EnsureBookmarkBar(), f.NewBookmark("Example", "https://example.com"))
	if err := chromebookmarks.Save(defDir, f); err != nil {
		t.Fatal(err)
	}

	sr, err := bs.SearchInstanceBookmarks("op1", "Example", model.BookmarkKindBookmark)
	if err != nil || len(sr.Groups) != 1 {
		t.Fatalf("SearchInstanceBookmarks: %+v err=%v", sr, err)
	}
	if _, err := bs.ApplySearchEdit("op2", sr.Token, []string{sr.Groups[0].Key}, "   ", "   "); err == nil {
		t.Fatal("expected ApplySearchEdit to reject empty name and empty URL")
	}

	node, err := bs.CreateLibraryNode("op3", CreateLibraryNodeInput{
		Kind: model.BookmarkKindBookmark,
		Name: "Lib1",
		URL:  "https://lib1.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := bs.SyncBookmarks("op4", []string{node.ID}, []string{inst.ID, inst.ID})
	if err != nil {
		t.Fatalf("SyncBookmarks: %v", err)
	}
	if len(res.Instances) != 1 || res.SuccessInstances != 1 || res.AddedBookmarks != 1 || res.SkippedBookmarks != 0 {
		t.Fatalf("SyncBookmarks failed to deduplicate instanceIDs: %+v", res)
	}
	if err := bs.ReorderLibrary("op5", nil, []string{node.ID, node.ID}); err == nil {
		t.Fatal("expected ReorderLibrary to reject duplicate IDs")
	}
}

// TestBookmarkTreeStateMachineModelProp is a 300-step randomized
// CRUD/Move/Reorder/Sync/SearchEdit model checker asserting DAG acyclicity,
// unique IDs, and tree-vs-model equivalence after every step.
func TestBookmarkTreeStateMachineModelProp(t *testing.T) {
	rng := rand.New(rand.NewSource(424242))
	bs, instSvc, _ := bookmarkTestServices(t)
	inst := makeInstance(t, instSvc, "prop-inst")
	pdir := freshProfileDir(t, bs, inst)

	type refNode struct {
		ID        string
		Kind      string
		Name      string
		URL       string
		ParentID  string // "" means root
		SortOrder int
	}
	ref := map[string]*refNode{}

	isDescendant := func(candidate, ancestor string) bool {
		for cur := candidate; cur != ""; {
			if cur == ancestor {
				return true
			}
			n := ref[cur]
			if n == nil {
				break
			}
			cur = n.ParentID
		}
		return false
	}

	nextOrder := func(parentID string) int {
		maxOrd := -1
		for _, n := range ref {
			if n.ParentID == parentID && n.SortOrder > maxOrd {
				maxOrd = n.SortOrder
			}
		}
		return maxOrd + 1
	}

	assertLibraryEquivalence := func(step int, op string) {
		t.Helper()
		nodes, err := bs.ListLibrary()
		if err != nil {
			t.Fatalf("step %d (%s): ListLibrary: %v", step, op, err)
		}
		if len(nodes) != len(ref) {
			t.Fatalf("step %d (%s): len(nodes)=%d, want %d", step, op, len(nodes), len(ref))
		}
		byID := make(map[string]model.BookmarkNode, len(nodes))
		for _, n := range nodes {
			if n.ID == "" {
				t.Fatalf("step %d (%s): empty node ID", step, op)
			}
			if _, dup := byID[n.ID]; dup {
				t.Fatalf("step %d (%s): duplicate node ID %q", step, op, n.ID)
			}
			byID[n.ID] = n
			rn, ok := ref[n.ID]
			if !ok {
				t.Fatalf("step %d (%s): unexpected node %q in DB", step, op, n.ID)
			}
			gotParent := parentKey(n.ParentID)
			if n.Kind != rn.Kind || n.Name != rn.Name || n.URL != rn.URL || gotParent != rn.ParentID || n.SortOrder != rn.SortOrder {
				t.Fatalf("step %d (%s): node %q mismatch:\n got: %+v (parent=%q)\nwant: %+v", step, op, n.ID, n, gotParent, rn)
			}
		}
		// Assert DAG acyclicity: every node must reach root in <= len(nodes) steps.
		for id := range byID {
			seen := map[string]bool{}
			for cur := id; cur != ""; {
				if seen[cur] {
					t.Fatalf("step %d (%s): cycle detected at node %q", step, op, cur)
				}
				seen[cur] = true
				n, ok := byID[cur]
				if !ok {
					t.Fatalf("step %d (%s): dangling parent %q", step, op, cur)
				}
				cur = parentKey(n.ParentID)
			}
		}
	}

	sortedIDs := func(filter func(*refNode) bool) []string {
		var out []string
		for id, n := range ref {
			if filter == nil || filter(n) {
				out = append(out, id)
			}
		}
		sort.Strings(out)
		return out
	}

	for step := 1; step <= 300; step++ {
		op := rng.Intn(6)
		switch op {
		case 0: // Create folder or bookmark
			folders := sortedIDs(func(n *refNode) bool { return n.Kind == model.BookmarkKindFolder })
			var parentPtr *string
			parentStr := ""
			if len(folders) > 0 && rng.Intn(2) == 0 {
				p := folders[rng.Intn(len(folders))]
				parentPtr = &p
				parentStr = p
			}
			kind := model.BookmarkKindBookmark
			urlStr := fmt.Sprintf("https://bm-%d.example/page", step)
			if rng.Intn(3) == 0 {
				kind = model.BookmarkKindFolder
				urlStr = ""
			}
			name := fmt.Sprintf("N-%d", step)
			created, err := bs.CreateLibraryNode("", CreateLibraryNodeInput{
				Kind: kind, Name: name, URL: urlStr, ParentID: parentPtr,
			})
			if err != nil {
				t.Fatalf("step %d (Create): %v", step, err)
			}
			ref[created.ID] = &refNode{
				ID: created.ID, Kind: kind, Name: name, URL: urlStr,
				ParentID: parentStr, SortOrder: nextOrder(parentStr),
			}
			assertLibraryEquivalence(step, "Create")

		case 1: // Update / Move (including illegal cycle attempts!)
			ids := sortedIDs(nil)
			if len(ids) == 0 {
				break
			}
			id := ids[rng.Intn(len(ids))]
			rn := ref[id]
			folders := sortedIDs(func(n *refNode) bool { return n.Kind == model.BookmarkKindFolder })
			var newParentPtr *string
			newParentStr := ""
			if len(folders) > 0 && rng.Intn(3) != 0 {
				p := folders[rng.Intn(len(folders))]
				newParentPtr = &p
				newParentStr = p
			}
			newName := fmt.Sprintf("U-%d", step)
			newURL := rn.URL
			if rn.Kind == model.BookmarkKindBookmark {
				newURL = fmt.Sprintf("https://upd-%d.example/", step)
			}
			_, err := bs.UpdateLibraryNode("", UpdateLibraryNodeInput{
				ID: id, Name: newName, URL: newURL, ParentID: newParentPtr,
			})
			expectCycleErr := rn.Kind == model.BookmarkKindFolder && newParentStr != "" && isDescendant(newParentStr, id)
			if expectCycleErr {
				if err == nil {
					t.Fatalf("step %d (MoveCycle): expected cycle error moving %s into %s", step, id, newParentStr)
				}
			} else {
				if err != nil {
					t.Fatalf("step %d (Update/Move): unexpected error: %v", step, err)
				}
				if rn.ParentID != newParentStr {
					rn.SortOrder = nextOrder(newParentStr)
					rn.ParentID = newParentStr
				}
				rn.Name = newName
				rn.URL = newURL
			}
			assertLibraryEquivalence(step, "Update/Move")

		case 2: // Reorder siblings at a random parent level
			folders := append([]string{""}, sortedIDs(func(n *refNode) bool { return n.Kind == model.BookmarkKindFolder })...)
			pid := folders[rng.Intn(len(folders))]
			siblings := sortedIDs(func(n *refNode) bool { return n.ParentID == pid })
			if len(siblings) < 2 {
				break
			}
			rng.Shuffle(len(siblings), func(i, j int) { siblings[i], siblings[j] = siblings[j], siblings[i] })
			var pPtr *string
			if pid != "" {
				pPtr = &pid
			}
			if err := bs.ReorderLibrary("", pPtr, siblings); err != nil {
				t.Fatalf("step %d (Reorder): %v", step, err)
			}
			for i, sid := range siblings {
				ref[sid].SortOrder = i
			}
			assertLibraryEquivalence(step, "Reorder")

		case 3: // Delete random node (cascading subtree)
			ids := sortedIDs(nil)
			if len(ids) <= 3 {
				break
			}
			victim := ids[rng.Intn(len(ids))]
			var toDelete []string
			for id := range ref {
				if isDescendant(id, victim) {
					toDelete = append(toDelete, id)
				}
			}
			deleted, err := bs.DeleteLibraryNodes("", []string{victim})
			if err != nil {
				t.Fatalf("step %d (Delete): %v", step, err)
			}
			if deleted != len(toDelete) {
				t.Fatalf("step %d (Delete): deleted=%d, want %d", step, deleted, len(toDelete))
			}
			for _, id := range toDelete {
				delete(ref, id)
			}
			assertLibraryEquivalence(step, "Delete")

		case 4: // Sync library nodes to profile Bookmarks and validate file integrity
			ids := sortedIDs(nil)
			if len(ids) == 0 {
				break
			}
			pick := ids[rng.Intn(len(ids))]
			res, err := bs.SyncBookmarks("", []string{pick}, []string{inst.ID})
			if err != nil {
				t.Fatalf("step %d (Sync): %v", step, err)
			}
			if res.SuccessInstances != 1 {
				t.Fatalf("step %d (Sync): success=%d, res=%+v", step, res.SuccessInstances, res)
			}
			// Reload Bookmarks file to assert valid schema and unique non-empty IDs.
			loaded, err := chromebookmarks.Load(pdir)
			if err != nil {
				t.Fatalf("step %d (Sync): reload Bookmarks failed: %v", step, err)
			}
			seenIDs := map[string]bool{}
			loaded.WalkBookmarks(func(b chromebookmarks.FlatBookmark) {
				if b.NodeID == "" || seenIDs[b.NodeID] {
					t.Fatalf("step %d (Sync): invalid/duplicate bookmark node id %q", step, b.NodeID)
				}
				seenIDs[b.NodeID] = true
			})
			assertLibraryEquivalence(step, "Sync")

		case 5: // SearchInstanceBookmarks + ApplySearchEdit on profile (library stays untouched!)
			sr, err := bs.SearchInstanceBookmarks("", "", model.BookmarkKindBookmark)
			if err != nil {
				t.Fatalf("step %d (Search): %v", step, err)
			}
			if len(sr.Groups) > 0 {
				g := sr.Groups[rng.Intn(len(sr.Groups))]
				newName := fmt.Sprintf("Edited-%d", step)
				er, err := bs.ApplySearchEdit("", sr.Token, []string{g.Key}, newName, "")
				if err != nil {
					t.Fatalf("step %d (SearchEdit): %v", step, err)
				}
				if er.UpdatedInstances != 1 || er.AffectedNodes == 0 {
					t.Fatalf("step %d (SearchEdit): unexpected result %+v", step, er)
				}
				if _, err := chromebookmarks.Load(pdir); err != nil {
					t.Fatalf("step %d (SearchEdit): reload Bookmarks failed: %v", step, err)
				}
			}
			assertLibraryEquivalence(step, "SearchEdit")
		}
	}
}
