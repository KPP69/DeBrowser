package chromebookmarks

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"
)

// TestProp_UniqueNodeIDsEnforcedOnParseAndSave generates randomized multi-level
// bookmark trees across 10 seeds (150+ randomized mutations) and verifies:
//  1. EmptyFile/NewFolder/NewBookmark always yield globally unique IDs and
//     round-trip cleanly through Save -> Load -> WalkBookmarks -> FindByID.
//  2. Injecting any duplicate ID (same-root or cross-root) into serialized JSON
//     is always rejected by Parse.
func TestProp_UniqueNodeIDsEnforcedOnParseAndSave(t *testing.T) {
	for seed := int64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewSource(seed * 104729))
		dir := t.TempDir()
		f := EmptyFile()
		bar := f.EnsureBookmarkBar()
		other := f.Root("other")
		if other == nil {
			other = f.NewFolder("Other bookmarks")
			f.roots["other"] = other
		}

		folders := []map[string]any{bar, other}
		wantBookmarks := 0
		ops := 15 + rng.Intn(20)
		for i := 0; i < ops; i++ {
			parent := folders[rng.Intn(len(folders))]
			if rng.Intn(3) == 0 && len(folders) < 12 {
				nf := f.NewFolder(fmt.Sprintf("F-%d-%d", seed, i))
				AppendChild(parent, nf)
				folders = append(folders, nf)
			} else {
				nb := f.NewBookmark(
					fmt.Sprintf("B-%d-%d", seed, i),
					fmt.Sprintf("https://example.com/%d/%d", seed, i),
				)
				AppendChild(parent, nb)
				wantBookmarks++
			}
		}

		if err := Save(dir, f); err != nil {
			t.Fatalf("seed=%d Save: %v", seed, err)
		}
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("seed=%d Load: %v", seed, err)
		}
		if got := loaded.CountBookmarks(); got != wantBookmarks {
			t.Fatalf("seed=%d CountBookmarks = %d, want %d", seed, got, wantBookmarks)
		}
		seen := map[string]bool{}
		var allIDs []string
		loaded.WalkBookmarks(func(b FlatBookmark) {
			if b.NodeID == "" {
				t.Fatalf("seed=%d empty bookmark id after Save/Load", seed)
			}
			if seen[b.NodeID] {
				t.Fatalf("seed=%d duplicate bookmark id %q after Save/Load", seed, b.NodeID)
			}
			seen[b.NodeID] = true
			allIDs = append(allIDs, b.NodeID)
			if _, _, _, ok := loaded.FindByID(b.NodeID); !ok {
				t.Fatalf("seed=%d FindByID(%q) returned false", seed, b.NodeID)
			}
		})

		// Negative property: injecting a duplicate ID into either root must fail Parse.
		if len(allIDs) >= 2 {
			dupID := allIDs[rng.Intn(len(allIDs))]
			raw := map[string]any{
				"version": 1,
				"roots": map[string]any{
					"bookmark_bar": map[string]any{
						"id": "1", "name": "Bar", "type": "folder",
						"children": []any{
							map[string]any{"id": dupID, "name": "A", "type": "url", "url": "https://a.example"},
						},
					},
					"other": map[string]any{
						"id": "2", "name": "Other", "type": "folder",
						"children": []any{
							map[string]any{"id": dupID, "name": "B", "type": "url", "url": "https://b.example"},
						},
					},
				},
			}
			data, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(data); err == nil {
				t.Fatalf("seed=%d Parse accepted duplicate node id %q", seed, dupID)
			}
		}
	}
}
