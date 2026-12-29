package chromebookmarks

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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
