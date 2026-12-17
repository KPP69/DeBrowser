package chromebookmarks

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
