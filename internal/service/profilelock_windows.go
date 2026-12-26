//go:build windows

package service

import (
	"errors"
	"path/filepath"
	"syscall"
)

// profileLocked reports whether a Chromium/Chrome process currently
// holds the profile directory's lockfile. Chromium keeps the file
// open with no sharing; a second exclusive open then fails with
// ERROR_SHARING_VIOLATION. Only explicit absence of the lockfile
// (ERROR_FILE_NOT_FOUND / ERROR_PATH_NOT_FOUND) or a successful
// exclusive open proves the profile is unlocked; sharing/lock/access
// errors fail closed to protect live browser profiles.
func profileLocked(dir string) bool {
	path := filepath.Join(dir, "lockfile")
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, // no sharing
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && (errno == syscall.ERROR_FILE_NOT_FOUND || errno == syscall.ERROR_PATH_NOT_FOUND) {
			return false
		}
		return true
	}
	_ = syscall.CloseHandle(h)
	return false
}
