//go:build windows

package service

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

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
