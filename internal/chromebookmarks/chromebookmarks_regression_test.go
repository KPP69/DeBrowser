package chromebookmarks

import (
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
