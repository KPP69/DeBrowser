package chromebookmarks

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

// TestPBT_SaveInvalidatesSnapshotCacheImmediately verifies that rapid
// same-length Save -> LoadSnapshotCached sequences never serve stale cached
// bookmarks even within the same filesystem timestamp quantum.
func TestPBT_SaveInvalidatesSnapshotCacheImmediately(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		steps := rapid.IntRange(2, 10).Draw(rt, "steps")

		for i := 0; i < steps; i++ {
			// Fixed-width 8-char suffix guarantees identical file size across writes.
			tag := fmt.Sprintf("%08d", rapid.IntRange(0, 99999999).Draw(rt, fmt.Sprintf("tag-%d", i)))
			title := "BM-" + tag
			url := "https://example.com/" + tag

			doc, err := LoadOrEmpty(dir)
			if err != nil {
				rt.Fatalf("LoadOrEmpty: %v", err)
			}
			bar := doc.EnsureBookmarkBar()
			bar["children"] = []any{doc.NewBookmark(title, url)}
			if err := Save(dir, doc); err != nil {
				rt.Fatalf("Save: %v", err)
			}

			snap, err := LoadSnapshotCached(dir)
			if err != nil {
				rt.Fatalf("LoadSnapshotCached: %v", err)
			}
			if len(snap.Bookmarks) != 1 || snap.Bookmarks[0].Name != title || snap.Bookmarks[0].URL != url {
				rt.Fatalf("stale cache read at step %d: got %+v want %q / %q", i, snap.Bookmarks, title, url)
			}
		}
	})
}
