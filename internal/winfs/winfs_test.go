package winfs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNormalizeFinalPath(t *testing.T) {
	shortDrive := `\\?\C:\Users\alice\DeBrowser\profiles\p1`
	if got := normalizeFinalPath(shortDrive); got != `C:\Users\alice\DeBrowser\profiles\p1` {
		t.Fatalf("short drive: got %q", got)
	}

	// Exact 248-char stripped length should strip \\?\.
	exact248Stripped := `C:\` + strings.Repeat("a", maxStandardDOSPathLen-3)
	if len(exact248Stripped) != maxStandardDOSPathLen {
		t.Fatalf("test setup error: len=%d", len(exact248Stripped))
	}
	if got := normalizeFinalPath(`\\?\` + exact248Stripped); got != exact248Stripped {
		t.Fatalf("exact 248 drive: got %q, want %q", got, exact248Stripped)
	}

	// 249-char stripped length MUST preserve \\?\.
	over248Stripped := `C:\` + strings.Repeat("a", maxStandardDOSPathLen-2)
	over248Full := `\\?\` + over248Stripped
	if got := normalizeFinalPath(over248Full); got != over248Full {
		t.Fatalf("over 248 drive: got %q, want %q", got, over248Full)
	}

	// Volume GUID path MUST preserve \\?\Volume{...}\.
	volGUID := `\\?\Volume{12345678-1234-1234-1234-123456789abc}\DeBrowser\profiles`
	if got := normalizeFinalPath(volGUID); got != volGUID {
		t.Fatalf("volume GUID path corrupted: got %q, want %q", got, volGUID)
	}

	// Short UNC should normalize to \\server\share\...
	shortUNC := `\\?\UNC\fileserver\share\dir`
	if got := normalizeFinalPath(shortUNC); got != `\\fileserver\share\dir` {
		t.Fatalf("short UNC: got %q", got)
	}

	// Long UNC (>248 chars) MUST preserve \\?\UNC\...
	longUNC := `\\?\UNC\fileserver\share\` + strings.Repeat("b", maxStandardDOSPathLen)
	if got := normalizeFinalPath(longUNC); got != longUNC {
		t.Fatalf("long UNC: got %q, want %q", got, longUNC)
	}

	plain := `D:\DeBrowser\data`
	if got := normalizeFinalPath(plain); got != plain {
		t.Fatalf("plain path: got %q", got)
	}
}

func TestSamePathAndWithinDir(t *testing.T) {
	if SamePath("", "") || SamePath("", "a") || SamePath("a", "") {
		t.Fatal("empty paths must never match")
	}
	if WithinDir("", "a") || WithinDir("a", "") {
		t.Fatal("empty paths must never be within dir")
	}

	root := t.TempDir()
	sub := filepath.Join(root, "profiles", "p1")
	sibling := root + "2"
	siblingChild := filepath.Join(sibling, "profiles")

	if !SamePath(root, root+string(filepath.Separator)) {
		t.Fatalf("expected SamePath for trailing separator: %q", root)
	}
	if !WithinDir(root, root) {
		t.Fatalf("expected WithinDir(root, root) == true")
	}
	if !WithinDir(root, sub) {
		t.Fatalf("expected WithinDir(%q, %q) == true", root, sub)
	}
	if WithinDir(root, sibling) {
		t.Fatalf("sibling prefix %q must not be within %q", sibling, root)
	}
	if WithinDir(root, siblingChild) {
		t.Fatalf("sibling child %q must not be within %q", siblingChild, root)
	}
	if WithinDir(sub, filepath.Join(sub, "..")) {
		t.Fatalf("parent traversal must not be within %q", sub)
	}

	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(root)
		lower := strings.ToLower(root)
		if !SamePath(upper, lower) {
			t.Fatalf("expected case-insensitive SamePath on Windows: %q vs %q", upper, lower)
		}
		if !WithinDir(upper, strings.ToLower(sub)) {
			t.Fatalf("expected case-insensitive WithinDir on Windows: %q vs %q", upper, strings.ToLower(sub))
		}
		if !WithinDir(`C:\`, `c:\foo\bar`) {
			t.Fatal("expected drive root containment on Windows")
		}
		if WithinDir(`C:\`, `D:\foo\bar`) {
			t.Fatal("different drive must not be within C:\\")
		}
		if WithinDir(`C:\foo`, `C:\foo2`) {
			t.Fatal(`C:\foo2 must not be within C:\foo`)
		}
		if !WithinDir(`C:\foo`, `\\?\C:\FOO\bar`) {
			t.Fatal(`extended-length path \\?\C:\FOO\bar should be within C:\foo`)
		}
		if !WithinDir(`\\?\Volume{abc}\root`, `\\?\Volume{abc}\ROOT\sub`) {
			t.Fatal("volume GUID containment should work case-insensitively")
		}
		if WithinDir(`\\?\Volume{abc}\root`, `\\?\Volume{abc}\root2\sub`) {
			t.Fatal("volume GUID sibling prefix must not be contained")
		}
	}
}

func TestRenameWithRetryLogic(t *testing.T) {
	transientErr := errors.New("transient sharing violation")
	permanentErr := errors.New("permanent failure")
	isTransient := func(err error) bool { return errors.Is(err, transientErr) }
	delays := []time.Duration{0, 0, 0, 0}

	t.Run("succeeds_after_transient_failures", func(t *testing.T) {
		attempts := 0
		err := renameWithRetry("a", "b", func(_, _ string) error {
			attempts++
			if attempts < 3 {
				return transientErr
			}
			return nil
		}, isTransient, delays)
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if attempts != 3 {
			t.Fatalf("expected 3 attempts, got %d", attempts)
		}
	})

	t.Run("fails_immediately_on_permanent_error", func(t *testing.T) {
		attempts := 0
		err := renameWithRetry("a", "b", func(_, _ string) error {
			attempts++
			return permanentErr
		}, isTransient, delays)
		if !errors.Is(err, permanentErr) {
			t.Fatalf("expected permanentErr, got %v", err)
		}
		if attempts != 1 {
			t.Fatalf("expected 1 attempt on permanent error, got %d", attempts)
		}
	})

	t.Run("exhausts_bounded_retries", func(t *testing.T) {
		attempts := 0
		err := renameWithRetry("a", "b", func(_, _ string) error {
			attempts++
			return transientErr
		}, isTransient, delays)
		if !errors.Is(err, transientErr) {
			t.Fatalf("expected transientErr, got %v", err)
		}
		if attempts != len(delays)+1 {
			t.Fatalf("expected %d attempts, got %d", len(delays)+1, attempts)
		}
	})
}

func TestOpenRegularNoReparseCommon(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "sample.txt")
	want := []byte("hello debrowser")
	if err := os.WriteFile(filePath, want, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	got, err := OpenRegularNoReparse(filePath, int64(len(want)))
	if err != nil {
		t.Fatalf("OpenRegularNoReparse regular file: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("got %q, want %q", got, want)
	}

	if _, err := OpenRegularNoReparse(filePath, int64(len(want)-1)); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}

	if _, err := OpenRegularNoReparse(dir, 1024); !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("expected ErrNotRegularFile for directory, got %v", err)
	}

	if _, err := OpenRegularNoReparse(filepath.Join(dir, "missing.txt"), 1024); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for missing file, got %v", err)
	}

	if _, err := OpenRegularNoReparse("", 1024); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for empty path, got %v", err)
	}

	if _, err := OpenRegularNoReparse(filePath, -1); err == nil {
		t.Fatal("expected error for negative maxBytes")
	}
}
