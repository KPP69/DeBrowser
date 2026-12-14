package chromebookmarks

import (
	"fmt"
	"testing"
)

func buildBenchmarkBookmarksFile(nodeCount int) *File {
	f := EmptyFile()
	bar := f.EnsureBookmarkBar()
	folders := make([]map[string]any, 20)
	for i := range folders {
		folders[i] = newFolderNode(fmt.Sprintf("Folder %02d", i), f.nextID())
		AppendChild(bar, folders[i])
	}
	remaining := nodeCount - len(folders) - 3 // 3 root folders
	for i := 0; i < remaining; i++ {
		parent := folders[i%len(folders)]
		AppendChild(parent, newURLNode(fmt.Sprintf("Bookmark %04d", i), fmt.Sprintf("https://example.com/path/%04d?q=test&ref=%d", i, i%17), f.nextID()))
	}
	return f
}

func BenchmarkChromeBookmarksParseAndSave(b *testing.B) {
	src := buildBenchmarkBookmarksFile(1000)
	raw, err := src.Serialize()
	if err != nil {
		b.Fatalf("serialize seed: %v", err)
	}
	dir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := Parse(raw)
		if err != nil {
			b.Fatalf("parse: %v", err)
		}
		if err := Save(dir, f); err != nil {
			b.Fatalf("save: %v", err)
		}
	}
}

func BenchmarkChromeBookmarksParseAndSave5000(b *testing.B) {
	src := buildBenchmarkBookmarksFile(5000)
	raw, err := src.Serialize()
	if err != nil {
		b.Fatalf("serialize seed: %v", err)
	}
	dir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := Parse(raw)
		if err != nil {
			b.Fatalf("parse: %v", err)
		}
		if err := Save(dir, f); err != nil {
			b.Fatalf("save: %v", err)
		}
	}
}
