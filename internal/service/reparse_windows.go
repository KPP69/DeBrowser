//go:build windows

package service

import "syscall"

// isReparsePoint reports whether path itself is a reparse point
// (symbolic link, junction/mount point, or any other reparse tag).
// Fail-closed: if attributes cannot be read, treat the path as unsafe.
func isReparsePoint(path string) bool {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil {
		return true
	}
	return attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
