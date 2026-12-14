package chromebookmarks

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestProp_UniqueNodeIDsEnforcedOnParseAndSave(t *testing.T) {
	dup := []byte(`{
		"version": 1,
		"roots": {
			"bookmark_bar": {
				"id": "1",
				"name": "Bookmarks bar",
				"type": "folder",
				"children": [
					{"id": "5", "name": "A", "type": "url", "url": "https://a.example"},
					{"id": "5", "name": "B", "type": "url", "url": "https://b.example"}
				]
			}
		}
	}`)
	if _, err := Parse(dup); err == nil {
		t.Fatal("Parse accepted duplicate node id \"5\"")
	}

	// Cross-root duplicate IDs must also be rejected.
	crossRootDup := []byte(`{
		"version": 1,
		"roots": {
			"bookmark_bar": {"id": "1", "name": "Bar", "type": "folder", "children": [{"id": "9", "name": "A", "type": "url", "url": "https://a.example"}]},
			"other":        {"id": "2", "name": "Other", "type": "folder", "children": [{"id": "9", "name": "B", "type": "url", "url": "https://b.example"}]}
		}
	}`)
	if _, err := Parse(crossRootDup); err == nil {
		t.Fatal("Parse accepted cross-root duplicate node id \"9\"")
	}

	// Property: appending N folders & bookmarks via EmptyFile/NewFolder/NewBookmark
	// always yields strictly unique IDs and survives Save -> Load -> Locate round-trip.
	dir := t.TempDir()
	f := EmptyFile()
	bar := f.EnsureBookmarkBar()
	for i := 0; i < 50; i++ {
		folder := f.NewFolder(fmt.Sprintf("F-%d", i))
		AppendChild(folder, f.NewBookmark(fmt.Sprintf("B-%d", i), fmt.Sprintf("https://example.com/%d", i)))
		AppendChild(bar, folder)
	}
	if err := Save(dir, f); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := loaded.CountBookmarks(); got != 50 {
		t.Fatalf("CountBookmarks = %d, want 50", got)
	}
	seen := map[string]bool{}
	loaded.WalkBookmarks(func(b FlatBookmark) {
		if seen[b.NodeID] {
			t.Fatalf("duplicate bookmark id %q after Save/Load", b.NodeID)
		}
		seen[b.NodeID] = true
		if _, _, _, ok := loaded.FindByID(b.NodeID); !ok {
			t.Fatalf("FindByID(%q) returned false", b.NodeID)
		}
	})
}

func TestProp_ResolveProfileDir_RejectsJunctionEscape(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows junction test")
	}
	base := t.TempDir()
	userData := filepath.Join(base, "userdata")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(userData, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o750); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(userData, "Default")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, out)
	}
	if got, err := ResolveProfileDir(userData); err == nil {
		t.Fatalf("ResolveProfileDir followed junction escaping userDataDir: %q", got)
	}
}
