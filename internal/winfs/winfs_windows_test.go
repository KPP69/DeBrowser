//go:build windows

package winfs

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func createJunction(t *testing.T, linkPath, targetPath string) {
	t.Helper()
	cmd := exec.Command("cmd", "/c", "mklink", "/J", linkPath, targetPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J %s -> %s failed: %v (%s)", linkPath, targetPath, err, strings.TrimSpace(string(out)))
	}
}

func TestIsReparsePointAndResolveFinalPathWindows(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	realFile := filepath.Join(realDir, "hello.txt")
	if err := os.WriteFile(realFile, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	junctionDir := filepath.Join(base, "junc")
	createJunction(t, junctionDir, realDir)

	if isReparse, err := IsReparsePoint(realFile); err != nil || isReparse {
		t.Fatalf("regular file: got (%v, %v), want (false, nil)", isReparse, err)
	}
	if isReparse, err := IsReparsePoint(realDir); err != nil || isReparse {
		t.Fatalf("regular dir: got (%v, %v), want (false, nil)", isReparse, err)
	}
	if isReparse, err := IsReparsePoint(junctionDir); err != nil || !isReparse {
		t.Fatalf("junction dir: got (%v, %v), want (true, nil)", isReparse, err)
	}

	// Fail-closed checks: errors MUST return (true, err).
	if isReparse, err := IsReparsePoint(filepath.Join(base, "does-not-exist")); !isReparse || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing path: got (%v, %v), want (true, ErrNotExist)", isReparse, err)
	}
	if isReparse, err := IsReparsePoint(""); !isReparse || !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("empty path: got (%v, %v), want (true, ErrInvalidPath)", isReparse, err)
	}
	if isReparse, err := IsReparsePoint(filepath.Join(base, "bad\x00name")); !isReparse || err == nil {
		t.Fatalf("NUL path: got (%v, %v), want (true, non-nil)", isReparse, err)
	}

	resolvedReal, err := ResolveFinalPath(realDir)
	if err != nil {
		t.Fatalf("ResolveFinalPath(realDir): %v", err)
	}
	resolvedJunc, err := ResolveFinalPath(junctionDir)
	if err != nil {
		t.Fatalf("ResolveFinalPath(junctionDir): %v", err)
	}
	if !SamePath(resolvedReal, resolvedJunc) {
		t.Fatalf("junction did not resolve to realDir: %q vs %q", resolvedJunc, resolvedReal)
	}
	if _, err := ResolveFinalPath(filepath.Join(base, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ResolveFinalPath(missing): got %v, want os.ErrNotExist", err)
	}
}

func TestVerifyDirNoReparseUnderWindows(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatalf("mkdir root: %v", err)
	}
	if err := os.MkdirAll(outside, 0o750); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	t.Run("root_itself", func(t *testing.T) {
		got, err := VerifyDirNoReparseUnder(root, root)
		if err != nil {
			t.Fatalf("VerifyDirNoReparseUnder(root, root): %v", err)
		}
		resolvedRoot, _ := ResolveFinalPath(root)
		if !SamePath(got, resolvedRoot) {
			t.Fatalf("got %q, want %q", got, resolvedRoot)
		}
	})

	t.Run("nonexistent_nested_under_clean_ancestors", func(t *testing.T) {
		target := filepath.Join(root, "data", "logs", "sub")
		got, err := VerifyDirNoReparseUnder(root, target)
		if err != nil {
			t.Fatalf("VerifyDirNoReparseUnder clean nested: %v", err)
		}
		if err := os.MkdirAll(got, 0o750); err != nil {
			t.Fatalf("MkdirAll verified path: %v", err)
		}
		gotAfter, err := VerifyDirNoReparseUnder(root, got)
		if err != nil {
			t.Fatalf("re-verify after MkdirAll: %v", err)
		}
		if !SamePath(got, gotAfter) {
			t.Fatalf("path changed after MkdirAll: %q vs %q", got, gotAfter)
		}
	})

	t.Run("blocks_junctioned_ancestor_before_mkdirall", func(t *testing.T) {
		juncData := filepath.Join(root, "junc-data")
		createJunction(t, juncData, outside)
		target := filepath.Join(juncData, "logs")

		if _, err := VerifyDirNoReparseUnder(root, target); !errors.Is(err, ErrReparsePoint) {
			t.Fatalf("expected ErrReparsePoint for junctioned ancestor, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(outside, "logs")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("outside/logs must not exist, stat err=%v", err)
		}
	})

	t.Run("allows_junctioned_root_but_blocks_junctioned_child", func(t *testing.T) {
		juncRoot := filepath.Join(base, "junc-root")
		createJunction(t, juncRoot, outside)
		resolvedOutside, err := ResolveFinalPath(outside)
		if err != nil {
			t.Fatalf("ResolveFinalPath(outside): %v", err)
		}
		gotRoot, err := VerifyDirNoReparseUnder(juncRoot, juncRoot)
		if err != nil {
			t.Fatalf("expected junctioned root itself to succeed, got %v", err)
		}
		if !SamePath(gotRoot, resolvedOutside) {
			t.Fatalf("got %q, want %q", gotRoot, resolvedOutside)
		}
		gotChild, err := VerifyDirNoReparseUnder(juncRoot, filepath.Join(juncRoot, "child"))
		if err != nil {
			t.Fatalf("expected child under junctioned root to succeed, got %v", err)
		}
		if !SamePath(gotChild, filepath.Join(resolvedOutside, "child")) {
			t.Fatalf("got %q, want %q", gotChild, filepath.Join(resolvedOutside, "child"))
		}
		juncChild := filepath.Join(outside, "bad-child")
		createJunction(t, juncChild, root)
		if _, err := VerifyDirNoReparseUnder(juncRoot, filepath.Join(juncRoot, "bad-child", "sub")); !errors.Is(err, ErrReparsePoint) {
			t.Fatalf("expected ErrReparsePoint for junctioned child under junctioned root, got %v", err)
		}
	})

	t.Run("blocks_file_as_ancestor", func(t *testing.T) {
		blocker := filepath.Join(root, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatalf("write blocker: %v", err)
		}
		if _, err := VerifyDirNoReparseUnder(root, filepath.Join(blocker, "child")); !errors.Is(err, ErrNotDirectory) {
			t.Fatalf("expected ErrNotDirectory, got %v", err)
		}
	})

	t.Run("case_insensitive_target_under_root", func(t *testing.T) {
		target := filepath.Join(strings.ToLower(root), "CaseCheck", "Sub")
		got, err := VerifyDirNoReparseUnder(strings.ToUpper(root), target)
		if err != nil {
			t.Fatalf("VerifyDirNoReparseUnder case-insensitive: %v", err)
		}
		resolvedRoot, _ := ResolveFinalPath(root)
		if !WithinDir(resolvedRoot, got) {
			t.Fatalf("got %q not within %q", got, resolvedRoot)
		}
	})

	t.Run("blocks_escape_and_sibling", func(t *testing.T) {
		if _, err := VerifyDirNoReparseUnder(root, outside); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for outside dir, got %v", err)
		}
		if _, err := VerifyDirNoReparseUnder(root, root+"2"); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for sibling prefix, got %v", err)
		}
		if _, err := VerifyDirNoReparseUnder(root, filepath.Join(root, "..", "outside")); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("expected ErrPathEscape for .. traversal, got %v", err)
		}
	})
}

func TestOpenRegularNoReparseWindows(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	secretFile := filepath.Join(realDir, "secret.yaml")
	if err := os.WriteFile(secretFile, []byte("secret: true"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	junctionDir := filepath.Join(base, "junc")
	createJunction(t, junctionDir, realDir)

	// Opening the junction itself must fail with ErrReparsePoint.
	if _, err := OpenRegularNoReparse(junctionDir, 1024); !errors.Is(err, ErrReparsePoint) {
		t.Fatalf("junction itself: got %v, want ErrReparsePoint", err)
	}

	// Opening a regular file through a junctioned ancestor MUST fail with ErrReparsePoint.
	viaJunction := filepath.Join(junctionDir, "secret.yaml")
	if _, err := OpenRegularNoReparse(viaJunction, 1024); !errors.Is(err, ErrReparsePoint) {
		t.Fatalf("file via junctioned ancestor: got %v, want ErrReparsePoint", err)
	}

	// File symlink test (only when OS permits non-elevated symlink creation).
	fileLink := filepath.Join(base, "link.yaml")
	if err := os.Symlink(secretFile, fileLink); err == nil {
		if _, err := OpenRegularNoReparse(fileLink, 1024); !errors.Is(err, ErrReparsePoint) {
			t.Fatalf("file symlink: got %v, want ErrReparsePoint", err)
		}
	}

	// Non-disk device path must fail with ErrNotRegularFile.
	if _, err := OpenRegularNoReparse(`\\.\NUL`, 1024); !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("NUL device: got %v, want ErrNotRegularFile", err)
	}

	// Direct regular file open succeeds.
	data, err := OpenRegularNoReparse(secretFile, 1024)
	if err != nil {
		t.Fatalf("direct regular file: %v", err)
	}
	if string(data) != "secret: true" {
		t.Fatalf("unexpected content %q", data)
	}
}

func TestProfileLockedWindows(t *testing.T) {
	base := t.TempDir()

	// Missing profile dir -> false (ERROR_PATH_NOT_FOUND).
	if ProfileLocked(filepath.Join(base, "nonexistent")) {
		t.Fatal("missing profile dir must report unlocked")
	}

	// Existing dir without lockfile -> false (ERROR_FILE_NOT_FOUND).
	emptyProfile := filepath.Join(base, "empty")
	if err := os.MkdirAll(emptyProfile, 0o750); err != nil {
		t.Fatalf("mkdir empty: %v", err)
	}
	if ProfileLocked(emptyProfile) {
		t.Fatal("profile dir without lockfile must report unlocked")
	}

	// Existing unlocked regular lockfile -> false.
	unlockedProfile := filepath.Join(base, "unlocked")
	if err := os.MkdirAll(unlockedProfile, 0o750); err != nil {
		t.Fatalf("mkdir unlocked: %v", err)
	}
	unlockedLock := filepath.Join(unlockedProfile, "lockfile")
	if err := os.WriteFile(unlockedLock, nil, 0o600); err != nil {
		t.Fatalf("write unlocked lockfile: %v", err)
	}
	if ProfileLocked(unlockedProfile) {
		t.Fatal("unlocked regular lockfile must report unlocked")
	}

	// Held lockfile (no sharing, simulating live Chromium) -> true.
	lockedProfile := filepath.Join(base, "locked")
	if err := os.MkdirAll(lockedProfile, 0o750); err != nil {
		t.Fatalf("mkdir locked: %v", err)
	}
	lockedFile := filepath.Join(lockedProfile, "lockfile")
	ptr, err := windows.UTF16PtrFromString(lockedFile)
	if err != nil {
		t.Fatalf("utf16: %v", err)
	}
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.CREATE_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("hold lockfile: %v", err)
	}
	if !ProfileLocked(lockedProfile) {
		_ = windows.CloseHandle(h)
		t.Fatal("held lockfile must report locked")
	}
	_ = windows.CloseHandle(h)
	if ProfileLocked(lockedProfile) {
		t.Fatal("released lockfile must report unlocked")
	}

	// Directory named "lockfile" -> true (fail-closed on ERROR_ACCESS_DENIED).
	dirLockProfile := filepath.Join(base, "dir-lock")
	if err := os.MkdirAll(filepath.Join(dirLockProfile, "lockfile"), 0o750); err != nil {
		t.Fatalf("mkdir dir-lock/lockfile: %v", err)
	}
	if !ProfileLocked(dirLockProfile) {
		t.Fatal("directory named lockfile must fail closed (locked)")
	}

	// Junction named "lockfile" -> true (fail-closed).
	juncLockProfile := filepath.Join(base, "junc-lock")
	if err := os.MkdirAll(juncLockProfile, 0o750); err != nil {
		t.Fatalf("mkdir junc-lock: %v", err)
	}
	createJunction(t, filepath.Join(juncLockProfile, "lockfile"), emptyProfile)
	if !ProfileLocked(juncLockProfile) {
		t.Fatal("junction named lockfile must fail closed (locked)")
	}

	// Read-only lockfile -> true (fail-closed on ERROR_ACCESS_DENIED).
	roProfile := filepath.Join(base, "ro-lock")
	if err := os.MkdirAll(roProfile, 0o750); err != nil {
		t.Fatalf("mkdir ro-lock: %v", err)
	}
	roFile := filepath.Join(roProfile, "lockfile")
	if err := os.WriteFile(roFile, nil, 0o400); err != nil {
		t.Fatalf("write ro lockfile: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(roFile, 0o600) })
	if !ProfileLocked(roProfile) {
		t.Fatal("read-only lockfile (ERROR_ACCESS_DENIED) must fail closed (locked)")
	}

	// Invalid UTF-16 (NUL byte) and empty path -> true (fail-closed).
	if !ProfileLocked(filepath.Join(base, "bad\x00dir")) {
		t.Fatal("NUL byte path must fail closed (locked)")
	}
	if !ProfileLocked("") {
		t.Fatal("empty profileDir must fail closed (locked)")
	}

	// Extended-length (>260 char) path must work via \\?\ prefix instead of failing with ERROR_FILENAME_EXCED_RANGE.
	longDir := base
	for len(longDir) < 270 {
		longDir = filepath.Join(longDir, strings.Repeat("p", 40))
	}
	extLongDir, err := toExtendedPath(longDir)
	if err != nil {
		t.Fatalf("toExtendedPath: %v", err)
	}
	if err := os.MkdirAll(extLongDir, 0o750); err != nil {
		t.Fatalf("mkdir long dir: %v", err)
	}
	if ProfileLocked(longDir) {
		t.Fatal("long profile dir without lockfile must report unlocked")
	}
	extLongLock, err := toExtendedPath(filepath.Join(longDir, "lockfile"))
	if err != nil {
		t.Fatalf("toExtendedPath lock: %v", err)
	}
	lp, err := windows.UTF16PtrFromString(extLongLock)
	if err != nil {
		t.Fatalf("utf16 long lock: %v", err)
	}
	lh, err := windows.CreateFile(lp, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.CREATE_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("create long lockfile: %v", err)
	}
	if !ProfileLocked(longDir) {
		_ = windows.CloseHandle(lh)
		t.Fatal("held long lockfile must report locked")
	}
	_ = windows.CloseHandle(lh)
	if ProfileLocked(longDir) {
		t.Fatal("released long lockfile must report unlocked")
	}
}

func TestRenameWithRetryWindowsSharingViolation(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.tmp")
	dst := filepath.Join(dir, "dst.json")
	if err := os.WriteFile(src, []byte("new-data"), 0o600); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := os.WriteFile(dst, []byte("old-data"), 0o600); err != nil {
		t.Fatalf("write dst: %v", err)
	}

	// Hold dst without FILE_SHARE_DELETE so MoveFileExW transiently fails with ERROR_SHARING_VIOLATION.
	dstPtr, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		t.Fatalf("utf16 dst: %v", err)
	}
	h, err := windows.CreateFile(
		dstPtr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("open dst to block rename: %v", err)
	}
	go func() {
		time.Sleep(35 * time.Millisecond)
		_ = windows.CloseHandle(h)
	}()

	if err := RenameWithRetry(src, dst); err != nil {
		t.Fatalf("RenameWithRetry failed despite transient lock release: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(got) != "new-data" {
		t.Fatalf("got %q, want %q", got, "new-data")
	}
}

func TestWritePrivateFileAtomicWindows(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.yaml")

	first := []byte("secret: alpha\n")
	if err := WritePrivateFileAtomic(target, first); err != nil {
		t.Fatalf("first WritePrivateFileAtomic: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read first: %v", err)
	}
	if !bytes.Equal(got, first) {
		t.Fatalf("got %q, want %q", got, first)
	}
	assertPrivateFileDACL(t, target)

	// Atomic overwrite preserves private DACL and updates contents.
	second := []byte("secret: beta-updated\n")
	if err := WritePrivateFileAtomic(target, second); err != nil {
		t.Fatalf("second WritePrivateFileAtomic: %v", err)
	}
	got, err = os.ReadFile(target)
	if err != nil {
		t.Fatalf("read second: %v", err)
	}
	if !bytes.Equal(got, second) {
		t.Fatalf("got %q, want %q", got, second)
	}
	assertPrivateFileDACL(t, target)

	// Ensure no leftover temp files remain.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.yaml" {
		t.Fatalf("unexpected files left in dir: %v", entries)
	}

	if err := WritePrivateFileAtomic("", []byte("x")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for empty path, got %v", err)
	}
}

func assertPrivateFileDACL(t *testing.T, path string) {
	t.Helper()
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("sd.Control: %v", err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("expected SE_DACL_PROTECTED to block inherited ACEs, got control=0x%x", ctrl)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("sd.DACL: %v", err)
	}
	if dacl == nil {
		t.Fatal("expected non-nil explicit DACL (nil DACL grants Everyone full access)")
	}
	if dacl.AceCount != 1 {
		t.Fatalf("expected exactly 1 ACE (current user only), got %d", dacl.AceCount)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &ace); err != nil {
		t.Fatalf("GetAce: %v", err)
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
		t.Fatalf("expected ACCESS_ALLOWED_ACE_TYPE, got %d", ace.Header.AceType)
	}
	aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
	if !aceSID.Equals(tu.User.Sid) {
		t.Fatalf("ACE SID %s does not match current user SID %s", aceSID.String(), tu.User.Sid.String())
	}
}
