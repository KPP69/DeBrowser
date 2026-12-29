//go:build windows

package winfs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const volumeNameDOS = 0

var (
	kernel32WinFS       = syscall.NewLazyDLL("kernel32.dll")
	procQueryDosDeviceW = kernel32WinFS.NewProc("QueryDosDeviceW")
)

var defaultRenameBackoff = []time.Duration{
	10 * time.Millisecond,
	20 * time.Millisecond,
	40 * time.Millisecond,
	60 * time.Millisecond,
	60 * time.Millisecond,
	60 * time.Millisecond,
}

// IsReparsePoint reports whether path has FILE_ATTRIBUTE_REPARSE_POINT set.
// It is fail-closed: any error returns (true, err).
func IsReparsePoint(path string) (bool, error) {
	if strings.TrimSpace(path) == "" {
		return true, ErrInvalidPath
	}
	ext, err := toExtendedPath(path)
	if err != nil {
		return true, err
	}
	ptr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return true, fmt.Errorf("winfs: invalid UTF-16 path: %w", err)
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil {
		return true, fmt.Errorf("winfs: get file attributes: %w", err)
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}

// ResolveFinalPath returns the normalized final path of path with all reparse
// points expanded via GetFinalPathNameByHandleW. It preserves \\?\Volume{GUID}\
// paths and extended-length paths exceeding 248 characters.
func ResolveFinalPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", ErrInvalidPath
	}
	ext, err := toExtendedPath(path)
	if err != nil {
		return "", err
	}
	ptr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return "", fmt.Errorf("winfs: invalid UTF-16 path: %w", err)
	}
	h, err := windows.CreateFile(
		ptr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", fmt.Errorf("winfs: open for final path: %w", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return getFinalPathByHandle(h)
}

// OpenRegularNoReparse opens path directly without an Lstat-to-Open TOCTOU
// window, verifies the opened handle is a regular disk file with no reparse
// point on the leaf or any ancestor component, and reads at most maxBytes.
func OpenRegularNoReparse(path string, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, ErrInvalidPath
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("winfs: negative maxBytes %d", maxBytes)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("winfs: resolve path: %w", err)
	}
	ext, err := toExtendedPath(absPath)
	if err != nil {
		return nil, err
	}
	ptr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return nil, fmt.Errorf("winfs: invalid UTF-16 path: %w", err)
	}

	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("winfs: open regular file: %w", err)
	}
	closeHandle := true
	defer func() {
		if closeHandle {
			_ = windows.CloseHandle(h)
		}
	}()

	fileType, err := windows.GetFileType(h)
	if err != nil {
		return nil, fmt.Errorf("winfs: get file type: %w", err)
	}
	if fileType != windows.FILE_TYPE_DISK {
		return nil, fmt.Errorf("%w: non-disk handle", ErrNotRegularFile)
	}

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, fmt.Errorf("winfs: get file information: %w", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, fmt.Errorf("%w: %s", ErrReparsePoint, absPath)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, absPath)
	}

	finalPath, err := getFinalPathByHandle(h)
	if err != nil {
		return nil, err
	}
	expectedPath := longPathOrSelf(resolveSubstDrive(absPath))
	if !SamePath(finalPath, expectedPath) {
		return nil, fmt.Errorf("%w: resolved path %s differs from %s", ErrReparsePoint, finalPath, expectedPath)
	}

	fileSize := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	if fileSize > maxBytes {
		return nil, fmt.Errorf("%w: %d exceeds %d bytes", ErrFileTooLarge, fileSize, maxBytes)
	}

	closeHandle = false
	f := os.NewFile(uintptr(h), absPath)
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("winfs: read regular file: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrFileTooLarge, maxBytes)
	}
	return data, nil
}

// ProfileLocked reports whether Chromium's lockfile inside profileDir is held
// or unsafe to treat as unlocked. It is fail-closed: it returns false ONLY when
// the lockfile is genuinely absent (ERROR_FILE_NOT_FOUND / ERROR_PATH_NOT_FOUND)
// or opens exclusively as a regular non-reparse disk file.
func ProfileLocked(profileDir string) bool {
	if strings.TrimSpace(profileDir) == "" {
		return true
	}
	lockPath := filepath.Join(profileDir, "lockfile")
	ext, err := toExtendedPath(lockPath)
	if err != nil {
		return true
	}
	ptr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return true
	}
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && (errno == windows.ERROR_FILE_NOT_FOUND || errno == windows.ERROR_PATH_NOT_FOUND) {
			return false
		}
		return true
	}
	defer func() { _ = windows.CloseHandle(h) }()

	fileType, err := windows.GetFileType(h)
	if err != nil || fileType != windows.FILE_TYPE_DISK {
		return true
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return true
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return true
	}
	return false
}

// RenameWithRetry renames src over dst, retrying transient Windows sharing,
// lock, and access-denied errors with bounded backoff.
func RenameWithRetry(src, dst string) error {
	srcExt, err := toExtendedPath(src)
	if err != nil {
		return err
	}
	dstExt, err := toExtendedPath(dst)
	if err != nil {
		return err
	}
	return renameWithRetry(srcExt, dstExt, os.Rename, isTransientRenameErr, defaultRenameBackoff)
}

// WritePrivateFileAtomic writes data to a temporary file in path's directory,
// restricts its NTFS DACL exclusively to the current user SID (blocking
// inherited ACEs), flushes it to disk, and atomically renames it into place.
func WritePrivateFileAtomic(path string, data []byte) error {
	if strings.TrimSpace(path) == "" {
		return ErrInvalidPath
	}
	dir, err := toExtendedPath(filepath.Dir(path))
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".winfs-*.tmp")
	if err != nil {
		return fmt.Errorf("winfs: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := setPrivateFileDACL(tmpName); err != nil {
		_ = tmp.Close()
		return err
	}
	if len(data) > 0 {
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("winfs: write temp file: %w", err)
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("winfs: sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("winfs: close temp file: %w", err)
	}
	if err := RenameWithRetry(tmpName, path); err != nil {
		return fmt.Errorf("winfs: replace %s: %w", path, err)
	}
	cleanup = false
	return nil
}

func setPrivateFileDACL(path string) error {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("winfs: get current user SID: %w", err)
	}
	var pinner runtime.Pinner
	defer pinner.Unpin()
	pinner.Pin(tu.User.Sid)

	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(tu.User.Sid),
			},
		},
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return fmt.Errorf("winfs: build private ACL: %w", err)
	}

	target, err := toExtendedPath(path)
	if err != nil {
		return err
	}
	secInfo := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err := windows.SetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, secInfo, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("winfs: set private file DACL: %w", err)
	}
	return nil
}

func getFinalPathByHandle(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), volumeNameDOS)
		if err != nil {
			return "", fmt.Errorf("winfs: GetFinalPathNameByHandle: %w", err)
		}
		if int(n) < len(buf) {
			return normalizeFinalPath(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, int(n)+1)
	}
}

func longPathOrSelf(absPath string) string {
	ext, err := toExtendedPath(absPath)
	if err != nil {
		return absPath
	}
	inPtr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return absPath
	}
	buf := make([]uint16, len(ext)+windows.MAX_PATH)
	for {
		n, err := windows.GetLongPathName(inPtr, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 {
			return absPath
		}
		if int(n) < len(buf) {
			return normalizeFinalPath(windows.UTF16ToString(buf[:n]))
		}
		buf = make([]uint16, int(n)+1)
	}
}

func toExtendedPath(path string) (string, error) {
	if strings.IndexByte(path, 0) >= 0 {
		return "", fmt.Errorf("winfs: path contains NUL byte: %w", syscall.EINVAL)
	}
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path, nil
	}
	if len(path) < maxStandardDOSPathLen {
		return path, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("winfs: resolve extended path: %w", err)
	}
	if strings.HasPrefix(abs, `\\?\`) || strings.HasPrefix(abs, `\\.\`) {
		return abs, nil
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:], nil
	}
	return `\\?\` + abs, nil
}

func isTransientRenameErr(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == windows.ERROR_ACCESS_DENIED ||
		errno == windows.ERROR_SHARING_VIOLATION ||
		errno == windows.ERROR_LOCK_VIOLATION
}

// resolveSubstDrive expands a Windows subst drive letter (e.g. X:\dir -> C:\real\dir)
// via QueryDosDeviceW so OpenRegularNoReparse does not false-positive on subst
// drives while still rejecting real directory junctions and symlinks.
func resolveSubstDrive(absPath string) string {
	trimmed := strings.TrimPrefix(absPath, `\\?\`)
	if len(trimmed) < 2 || trimmed[1] != ':' || procQueryDosDeviceW.Find() != nil {
		return absPath
	}
	drivePtr, err := windows.UTF16PtrFromString(trimmed[:2])
	if err != nil {
		return absPath
	}
	buf := make([]uint16, 1024)
	n, _, _ := procQueryDosDeviceW.Call(
		uintptr(unsafe.Pointer(drivePtr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if n == 0 {
		return absPath
	}
	target := syscall.UTF16ToString(buf[:n])
	if !strings.HasPrefix(target, `\??\`) {
		return absPath
	}
	realPrefix := strings.TrimPrefix(target, `\??\`)
	if strings.HasPrefix(realPrefix, `UNC\`) {
		realPrefix = `\\` + strings.TrimPrefix(realPrefix, `UNC\`)
	}
	realPrefix = strings.TrimRight(realPrefix, `\`)
	rest := trimmed[2:]
	if rest == "" {
		return realPrefix
	}
	return realPrefix + rest
}
