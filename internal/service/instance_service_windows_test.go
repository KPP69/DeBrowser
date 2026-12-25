//go:build windows

package service

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Windows junction (reparse point) coverage for profile deletion.
// Junctions are created with mklink /J, which needs no administrator
// rights. These tests run on the Windows CI runner for real.

func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("mklink /J unavailable: %v (%s)", err, out)
	}
}

func TestPurgeRefusesJunctionEscapeOnWindows(t *testing.T) {
	svc, cfg := testInstanceService(t)
	outside := t.TempDir()
	inner := filepath.Join(outside, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(inner, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	// profiles/jmid is a junction to the OUTSIDE directory; the
	// stored profile path passes through it.
	makeJunction(t, filepath.Join(cfg.Layout.Profiles, "jmid"), outside)
	in := seedInstance(t, cfg, "Junction逃逸", "profiles/jmid/inner")
	err := svc.DeleteInstanceAndProfile("", in.ID)
	if err == nil {
		t.Fatal("purge through junction to outside was allowed, want refusal")
	}
	if !strings.Contains(err.Error(), "拒绝删除") {
		t.Errorf("error = %v, want a 拒绝删除 refusal", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("outside sentinel was touched: %v", err)
	}
	if _, err := svc.getInstance(in.ID); err != nil {
		t.Errorf("metadata removed despite refusal: %v", err)
	}
}

func TestPurgeRefusesJunctionAsProfileDirOnWindows(t *testing.T) {
	svc, cfg := testInstanceService(t)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The profile directory itself is a junction to the outside.
	makeJunction(t, filepath.Join(cfg.Layout.Profiles, "jself"), outside)
	in := seedInstance(t, cfg, "Junction本体", "profiles/jself")
	if err := svc.DeleteInstanceAndProfile("", in.ID); err == nil {
		t.Fatal("purge of junction profile dir was allowed, want refusal")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("outside sentinel was touched: %v", err)
	}
	if _, err := svc.getInstance(in.ID); err != nil {
		t.Errorf("metadata removed despite refusal: %v", err)
	}
	// Sanity: a normal profile still purges on Windows.
	normal, err := svc.CreateInstance("", CreateInstanceInput{Name: "正常", BrowserID: testBrowserID(t, cfg)})
	if err != nil {
		t.Fatalf("create normal: %v", err)
	}
	dir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(normal.UserDataDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInstanceAndProfile("", normal.ID); err != nil {
		t.Fatalf("normal purge on Windows: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("normal profile dir still exists (err=%v)", err)
	}
}

// A junction that stays INSIDE profiles still redirects the delete:
// profiles/jlink -> profiles/jtarget. The old check only looked at
// os.ModeSymlink, which a junction does not necessarily set, so the
// purge used to follow the link and erase the sibling profile. The
// delete must refuse and leave the sibling data untouched.
func TestPurgeRefusesJunctionToSiblingProfileOnWindows(t *testing.T) {
	svc, cfg := testInstanceService(t)
	target := filepath.Join(cfg.Layout.Profiles, "jtarget")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(target, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("sibling profile"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeJunction(t, filepath.Join(cfg.Layout.Profiles, "jlink"), target)
	in := seedInstance(t, cfg, "junction-sibling", "profiles/jlink")
	err := svc.DeleteInstanceAndProfile("", in.ID)
	if err == nil {
		t.Fatal("purge of a junction to a sibling profile was allowed, want refusal")
	}
	if _, statErr := os.Stat(sentinel); statErr != nil {
		t.Errorf("sibling profile data was deleted: %v", statErr)
	}
	if _, getErr := svc.getInstance(in.ID); getErr != nil {
		t.Errorf("metadata removed despite refusal: %v", getErr)
	}
}

func TestPR2B_LockedProfileBlocksKernelIdleLockAndKernelSwitch(t *testing.T) {
	fl := newFakeLauncher()
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-a", "fake-a.exe")
	registerFakeBrowser(t, db, "reg-b", "fake-b.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "locked-kernel", BrowserID: "reg-a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	profDir := resolvedProfileDir(t, cfg, inst)
	if err := os.MkdirAll(profDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lockPath := filepath.Join(profDir, "lockfile")
	ptr, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		t.Fatalf("utf16: %v", err)
	}
	h, err := windows.CreateFile(ptr, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.CREATE_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("hold lockfile: %v", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()

	// NEW-D3-P1-2: withKernelIdleLock must reject when an associated instance's profile is locked.
	if err := svc.withKernelIdleLock("reg-a", func() error {
		t.Fatal("withKernelIdleLock callback ran while profile lockfile was held")
		return nil
	}); err == nil {
		t.Fatal("withKernelIdleLock succeeded while profile lockfile was held")
	}

	// D3-P1-1: UpdateInstance kernel change must also reject while profile lockfile is held.
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-b",
	}); err == nil {
		t.Fatal("UpdateInstance kernel switch succeeded while profile lockfile was held")
	}
}
