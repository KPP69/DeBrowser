package chromebookmarks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveProfileDirRejectsJunctionEscape(t *testing.T) {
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

// TestParseRejectsEmptyOrMissingNodeID is a minimal regression test for the
// empty/missing node ID bug caught by FuzzParseAndValidateBookmarks.
func TestParseRejectsEmptyOrMissingNodeID(t *testing.T) {
	cases := []string{
		`{"version":1,"roots":{"bookmark_bar":{"id":"","name":"Bar","type":"folder","children":[]}}}`,
		`{"version":1,"roots":{"bookmark_bar":{"name":"Bar","type":"folder","children":[]}}}`,
		`{"version":1,"roots":{"bookmark_bar":{"id":"1","name":"Bar","type":"folder","children":[{"id":"   ","name":"Blank","type":"url","url":"https://a.example"}]}}}`,
	}
	for _, raw := range cases {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("Parse unexpectedly accepted empty/missing node id: %s", raw)
		}
	}
}

func TestLockProfileReleasesMapEntriesWhenIdle(t *testing.T) {
	base := t.TempDir()
	for i := 0; i < 50; i++ {
		unlock := LockProfile(filepath.Join(base, fmt.Sprintf("profile-%d", i)))
		unlock()
		// Double-unlock must be a safe no-op and never corrupt refcounts.
		unlock()
	}
	if got := profileLockCount(); got != 0 {
		t.Fatalf("profileLocks retained %d entries after unlocking 50 profiles; want 0", got)
	}
}

func TestPR2C_ParseAndLocalStateStripUTF8BOM(t *testing.T) {
	bom := []byte{0xEF, 0xBB, 0xBF}

	// Parse accepts single UTF-8 BOM prefix.
	withBOM := append(append([]byte(nil), bom...), []byte(fixture)...)
	f, err := Parse(withBOM)
	if err != nil {
		t.Fatalf("Parse with UTF-8 BOM failed: %v", err)
	}
	if f.CountBookmarks() != 2 {
		t.Fatalf("CountBookmarks = %d, want 2", f.CountBookmarks())
	}

	// Double BOM must still fail.
	doubleBOM := append(append([]byte(nil), bom...), withBOM...)
	if _, err := Parse(doubleBOM); err == nil {
		t.Fatal("Parse unexpectedly accepted double UTF-8 BOM")
	}

	// Local State with UTF-8 BOM resolves Profile 1 cleanly.
	udd := t.TempDir()
	want := writeProfile(t, udd, "Profile 1", profileFixture)
	ls := append(append([]byte(nil), bom...), []byte(`{"profile":{"last_used":"Profile 1"}}`)...)
	if err := os.WriteFile(filepath.Join(udd, LocalStateName), ls, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveProfileDir(udd)
	if err != nil || got != want {
		t.Fatalf("ResolveProfileDir with BOM Local State = %q, %v; want %q", got, err, want)
	}
}

func TestPR2C_ParseRejectsDuplicateGUID(t *testing.T) {
	dupSameRoot := `{
		"version": 1,
		"roots": {
			"bookmark_bar": {
				"id": "1", "guid": "11111111-1111-4111-8111-111111111111", "name": "Bar", "type": "folder",
				"children": [
					{"id": "2", "guid": "22222222-2222-4222-8222-222222222222", "name": "A", "type": "url", "url": "https://a.example/"},
					{"id": "3", "guid": "22222222-2222-4222-8222-222222222222", "name": "B", "type": "url", "url": "https://b.example/"}
				]
			}
		}
	}`
	if _, err := Parse([]byte(dupSameRoot)); err == nil {
		t.Fatal("Parse accepted duplicate guid in same root")
	}

	dupAcrossRootsCase := `{
		"version": 1,
		"roots": {
			"bookmark_bar": {
				"id": "1", "guid": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "name": "Bar", "type": "folder", "children": []
			},
			"other": {
				"id": "2", "guid": "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", "name": "Other", "type": "folder", "children": []
			}
		}
	}`
	if _, err := Parse([]byte(dupAcrossRootsCase)); err == nil {
		t.Fatal("Parse accepted case-insensitive duplicate guid across roots")
	}
}

func buildNestedFolderJSON(t *testing.T, depth int) []byte {
	t.Helper()
	leaf := map[string]any{
		"id":   fmt.Sprintf("%d", depth+2),
		"name": "Leaf",
		"type": "url",
		"url":  "https://leaf.example/",
	}
	cur := map[string]any{
		"id":       fmt.Sprintf("%d", depth+1),
		"name":     fmt.Sprintf("F%d", depth),
		"type":     "folder",
		"children": []any{leaf},
	}
	for d := depth - 1; d >= 0; d-- {
		cur = map[string]any{
			"id":       fmt.Sprintf("%d", d+1),
			"name":     fmt.Sprintf("F%d", d),
			"type":     "folder",
			"children": []any{cur},
		}
	}
	doc := map[string]any{
		"version": 1,
		"roots": map[string]any{
			"bookmark_bar": cur,
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPR2C_EnforcesMaxDepth128(t *testing.T) {
	// Root folder is depth 0; leaf url inside folder at depth 127 is at depth 128 (allowed).
	okRaw := buildNestedFolderJSON(t, 127)
	f, err := Parse(okRaw)
	if err != nil {
		t.Fatalf("Parse at depth 128 failed: %v", err)
	}
	if f.CountBookmarks() != 1 {
		t.Fatalf("CountBookmarks at depth 128 = %d, want 1", f.CountBookmarks())
	}
	if _, _, _, _, ok := f.Locate("129"); !ok {
		t.Fatal("Locate failed for leaf at depth 128")
	}
	if _, err := f.Serialize(); err != nil {
		t.Fatalf("Serialize at depth 128 failed: %v", err)
	}

	// Depth 129 must be rejected by Parse.
	tooDeepRaw := buildNestedFolderJSON(t, 128)
	if _, err := Parse(tooDeepRaw); err == nil {
		t.Fatal("Parse accepted tree exceeding maxDepth (128)")
	}

	// Deeply nested unknown JSON value inside a shallow node must also be rejected by encode/Parse.
	var deepVal any = "leaf"
	for i := 0; i < 300; i++ {
		deepVal = map[string]any{"n": deepVal}
	}
	var buf bytes.Buffer
	if err := writeIndentedJSON(&buf, map[string]any{"x": deepVal}); err == nil {
		t.Fatal("writeIndentedJSON accepted nesting depth 300")
	}
}

func TestPR2C_ResolveProfileDirCaseMismatchOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows case-insensitive path test")
	}
	udd := t.TempDir()
	writeProfile(t, udd, "Default", profileFixture)
	writeLocalState(t, udd, `{"profile":{"last_used":"Default"}}`)

	// Flip casing of the userDataDir argument; on Windows this refers to the
	// exact same directory and must resolve cleanly without spurious escape error.
	flipped := strings.ToUpper(udd)
	if flipped == udd {
		flipped = strings.ToLower(udd)
	}
	got, err := ResolveProfileDir(flipped)
	if err != nil {
		t.Fatalf("ResolveProfileDir(%q) failed on case mismatch: %v", flipped, err)
	}
	if !strings.EqualFold(got, filepath.Join(udd, "Default")) {
		t.Fatalf("ResolveProfileDir = %q, want %q (case-insensitive)", got, filepath.Join(udd, "Default"))
	}

	// Internal junction (pointing to a sibling directory inside userDataDir) must still be rejected.
	p1 := writeProfile(t, udd, "Profile 1", profileFixture)
	internalJunc := filepath.Join(udd, "ProfileJunc")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", internalJunc, p1).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J internal failed: %v (%s)", err, out)
	}
	writeLocalState(t, udd, `{"profile":{"last_used":"ProfileJunc"}}`)
	if got, err := ResolveProfileDir(udd); err == nil {
		t.Fatalf("ResolveProfileDir accepted internal junction profile dir: %q", got)
	}
}
