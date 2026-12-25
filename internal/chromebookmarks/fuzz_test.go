package chromebookmarks

import (
	"strings"
	"testing"
)

// FuzzParseAndValidateBookmarks fuzzes Chromium Bookmarks JSON parsing and
// structural validation with arbitrary malformed JSON, deep nesting, duplicate
// IDs, and empty/missing IDs.
// Invariants:
//  1. Parse never panics.
//  2. Any successfully parsed tree has globally unique, non-empty node IDs
//     across every root and descendant node, and serializes without error.
func FuzzParseAndValidateBookmarks(f *testing.F) {
	f.Add([]byte(`{"version":1,"roots":{"bookmark_bar":{"id":"1","name":"Bar","type":"folder","children":[{"id":"2","name":"A","type":"url","url":"https://a.example"}]}}}`))
	f.Add([]byte(`{"version":1,"roots":{"bookmark_bar":{"id":"","name":"Bar","type":"folder","children":[]}}}`))
	f.Add([]byte(`{"version":1,"roots":{"bookmark_bar":{"id":"1","name":"Bar","type":"folder","children":[{"id":"1","name":"Dup","type":"url","url":"https://a.example"}]}}}`))
	f.Add([]byte(`{"version":1,"roots":{"bookmark_bar":{"name":"NoID","type":"folder","children":[]}}}`))
	f.Add([]byte(`{"roots":null}`))
	f.Add([]byte(`{`))
	f.Add([]byte(`{"roots":{"bookmark_bar":{"id":"1","type":"folder","children":[]}}}{"extra":1}`))
	f.Add(append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"version":1,"roots":{"bookmark_bar":{"id":"1","guid":"g-1","name":"Bar","type":"folder","children":[]}}}`)...))
	f.Add([]byte(`{"version":1,"roots":{"bookmark_bar":{"id":"1","guid":"dup","name":"Bar","type":"folder","children":[{"id":"2","guid":"dup","name":"A","type":"url","url":"https://a.example"}]}}}`))

	f.Fuzz(func(t *testing.T, data []byte) {
		parsed, err := Parse(data)
		if err != nil {
			return
		}
		seen := make(map[string]struct{})
		seenGUIDs := make(map[string]struct{})
		var walk func(n map[string]any, depth int)
		walk = func(n map[string]any, depth int) {
			if depth > maxDepth {
				t.Fatalf("Parse accepted node exceeding maxDepth %d (depth=%d)", maxDepth, depth)
			}
			id := strField(n, "id")
			if id == "" {
				t.Fatalf("Parse accepted node with empty/missing id: %#v", n)
			}
			if _, dup := seen[id]; dup {
				t.Fatalf("Parse accepted duplicate node id %q", id)
			}
			seen[id] = struct{}{}
			if guid := lowerASCIIIfNeeded(strings.TrimSpace(strField(n, "guid"))); guid != "" {
				if _, dup := seenGUIDs[guid]; dup {
					t.Fatalf("Parse accepted duplicate node guid %q", guid)
				}
				seenGUIDs[guid] = struct{}{}
			}
			if TypeOf(n) == "folder" {
				rawChildren, _ := n["children"].([]any)
				for _, item := range rawChildren {
					child, ok := item.(map[string]any)
					if !ok {
						t.Fatalf("parsed child is not map[string]any: %T", item)
					}
					walk(child, depth+1)
				}
			}
		}
		for _, raw := range parsed.roots {
			root, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("parsed root is not map[string]any: %T", raw)
			}
			walk(root, 0)
		}
		if _, err := parsed.Serialize(); err != nil {
			t.Fatalf("Serialize failed on parsed file: %v", err)
		}
	})
}
