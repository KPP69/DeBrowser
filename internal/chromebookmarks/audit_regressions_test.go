package chromebookmarks

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/winfs"
)

func TestLockProfileCanonicalizesSymlink(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real-profile")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir realDir: %v", err)
	}
	linkDir := filepath.Join(base, "link-profile")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable on this platform/environment: %v", err)
	}

	unlockReal := LockProfile(realDir)
	acquired := make(chan struct{})
	go func() {
		unlockLink := LockProfile(linkDir)
		close(acquired)
		unlockLink()
	}()

	select {
	case <-acquired:
		t.Fatal("LockProfile(linkDir) acquired lock while LockProfile(realDir) was still held")
	case <-time.After(60 * time.Millisecond):
	}

	unlockReal()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("LockProfile(linkDir) did not acquire lock after realDir unlocked")
	}
}

func TestLockProfileCanonicalizesNonExistentLeafUnderSymlink(t *testing.T) {
	base := t.TempDir()
	realParent := filepath.Join(base, "real-parent")
	if err := os.MkdirAll(realParent, 0o755); err != nil {
		t.Fatalf("mkdir realParent: %v", err)
	}
	linkParent := filepath.Join(base, "link-parent")
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Skipf("symlink unavailable on this platform/environment: %v", err)
	}
	k1 := canonicalProfileLockKey(filepath.Join(realParent, "not-yet-created", "Default"))
	k2 := canonicalProfileLockKey(filepath.Join(linkParent, "not-yet-created", "Default"))
	if k1 != k2 {
		t.Fatalf("canonicalProfileLockKey mismatch for non-existent leaf under symlink: %q != %q", k1, k2)
	}
}

func TestWinfsComparablePathUNCAndDrivePrefix(t *testing.T) {
	if got := winfs.ComparablePath(`\\?\UNC\server\share\dir`); got != `\\server\share\dir` {
		t.Fatalf("ComparablePath(UNC) = %q, want %q", got, `\\server\share\dir`)
	}
	if got := winfs.ComparablePath(`\\?\C:\Profiles\p1`); got != `C:\Profiles\p1` {
		t.Fatalf("ComparablePath(drive) = %q, want %q", got, `C:\Profiles\p1`)
	}
}
