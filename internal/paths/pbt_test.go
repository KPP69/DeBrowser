package paths

import (
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// BUG-08: Resolve always confines every portable directory (Data, Profiles,
// Logs, Backups, Mihomo, WebView2, DatabaseFile) strictly beneath the given
// portable root and never falls back to %AppData% or external locations.
func TestPBT_PortableLayoutStrictlyContainedUnderRoot(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		sub := rapid.StringMatching(`[A-Za-z0-9_-]{1,12}`).Draw(rt, "sub")
		root := filepath.Join(base, sub)
		layout, err := Resolve(root)
		if err != nil {
			rt.Fatalf("Resolve(%q): %v", root, err)
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			rt.Fatalf("Abs: %v", err)
		}
		prefix := absRoot + string(filepath.Separator)
		for _, p := range []string{
			layout.Data,
			layout.Profiles,
			layout.Logs,
			layout.Backups,
			layout.Mihomo,
			layout.WebView2,
			layout.DatabaseFile,
		} {
			if !strings.HasPrefix(p, prefix) {
				rt.Fatalf("BUG-08 violated: path %q escaped portable root %q", p, absRoot)
			}
		}
	})
}
