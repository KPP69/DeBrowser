package chromebookmarks

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkBookmarkLoadUncachedVsCached(b *testing.B) {
	dir := b.TempDir()
	f := EmptyFile()
	bar := f.EnsureBookmarkBar()
	for i := 0; i < 500; i++ {
		AppendChild(bar, f.NewBookmark(fmt.Sprintf("Bookmark %d", i), fmt.Sprintf("https://example.com/item/%d", i)))
	}
	raw, err := f.Serialize()
	if err != nil {
		b.Fatalf("serialize: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Bookmarks"), raw, 0o600); err != nil {
		b.Fatalf("write: %v", err)
	}

	b.Run("UncachedLoadOrEmpty", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			loaded, err := LoadOrEmpty(dir)
			if err != nil {
				b.Fatalf("LoadOrEmpty: %v", err)
			}
			n := 0
			loaded.WalkBookmarks(func(FlatBookmark) { n++ })
			if n != 500 {
				b.Fatalf("want 500 got %d", n)
			}
		}
	})

	b.Run("CachedLoadSnapshot", func(b *testing.B) {
		if _, err := LoadSnapshotCached(dir); err != nil {
			b.Fatalf("warmup: %v", err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			snap, err := LoadSnapshotCached(dir)
			if err != nil {
				b.Fatalf("LoadSnapshotCached: %v", err)
			}
			if len(snap.Bookmarks) != 500 {
				b.Fatalf("want 500 got %d", len(snap.Bookmarks))
			}
		}
	})
}
