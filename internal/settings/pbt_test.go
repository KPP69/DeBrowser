package settings

import (
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

// Settings round-trip and validation invariant: valid themes always pass
// Validate and round-trip via Save -> Load; invalid themes are always rejected.
func TestPBT_SettingsValidationAndRoundTrip(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "set-*")
		if err != nil {
			rt.Fatalf("MkdirTemp: %v", err)
		}
		file := filepath.Join(dir, "settings.json")

		theme := rapid.SampledFrom([]string{"light", "dark", "warm"}).Draw(rt, "theme")
		capMB := rapid.IntRange(1, 1024).Draw(rt, "capMB")
		s := Default()
		s.Theme = theme
		s.LogCapacityBytes = int64(capMB) << 20

		if err := s.Validate(); err != nil {
			rt.Fatalf("valid settings rejected: %v", err)
		}
		if err := Save(file, s); err != nil {
			rt.Fatalf("Save: %v", err)
		}
		loaded, err := Load(file)
		if err != nil {
			rt.Fatalf("Load: %v", err)
		}
		if loaded.Theme != s.Theme || loaded.LogCapacityBytes != s.LogCapacityBytes {
			rt.Fatalf("round-trip mismatch: got %+v want %+v", loaded, s)
		}

		bad := Default()
		bad.Theme = "invalid-" + rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "badTheme")
		if err := bad.Validate(); err == nil {
			rt.Fatalf("invalid theme %q was unexpectedly accepted", bad.Theme)
		}
	})
}
