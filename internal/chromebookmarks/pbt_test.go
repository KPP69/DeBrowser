package chromebookmarks

import (
	"os"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// BUG-26 & D33: Inserting arbitrary folders and bookmarks produces strictly
// unique monotonically increasing IDs and round-trips cleanly through
// Serialize -> Parse without losing any bookmark.
func TestPBT_BookmarksRoundTripAndUniqueIDs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := EmptyFile()
		bar := f.EnsureBookmarkBar()

		n := rapid.IntRange(1, 20).Draw(rt, "n")
		wantURLs := make(map[string]int)
		seenIDs := make(map[string]bool)

		for i := 0; i < n; i++ {
			name := rapid.StringMatching(`[A-Za-z0-9 _-]{1,20}`).Draw(rt, "name")
			url := "https://example.com/" + rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "slug")
			bm := f.NewBookmark(name, url)
			id := nodeID(bm)
			if seenIDs[id] {
				rt.Fatalf("duplicate node id generated: %q", id)
			}
			if v, err := strconv.Atoi(id); err != nil || v <= 3 {
				rt.Fatalf("unexpected generated id %q", id)
			}
			seenIDs[id] = true
			AppendChild(bar, bm)
			wantURLs[url]++
		}

		raw, err := f.Serialize()
		if err != nil {
			rt.Fatalf("Serialize: %v", err)
		}
		parsed, err := Parse(raw)
		if err != nil {
			rt.Fatalf("Parse round-trip failed: %v", err)
		}

		gotURLs := make(map[string]int)
		parsed.WalkBookmarks(func(b FlatBookmark) {
			gotURLs[b.URL]++
		})
		if len(gotURLs) != len(wantURLs) {
			rt.Fatalf("URL cardinality mismatch: got %d want %d", len(gotURLs), len(wantURLs))
		}
		for u, c := range wantURLs {
			if gotURLs[u] != c {
				rt.Fatalf("URL %q count mismatch: got %d want %d", u, gotURLs[u], c)
			}
		}
	})
}

// BUG-27: checkedProfileDir never accepts path traversal segments or separators.
func TestPBT_ResolveProfileDirNeverEscapesRoot(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		root, err := os.MkdirTemp(base, "prof-*")
		if err != nil {
			rt.Fatalf("MkdirTemp: %v", err)
		}
		badName := rapid.SampledFrom([]string{
			"..",
			"../outside",
			"../../etc",
			"a/b",
			`a\b`,
			"/tmp/abs",
		}).Draw(rt, "badName")

		if _, err := checkedProfileDir(root, badName); err == nil {
			rt.Fatalf("checkedProfileDir unexpectedly accepted %q", badName)
		}
	})
}
