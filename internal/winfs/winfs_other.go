//go:build !windows

package winfs

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// IsReparsePoint reports whether path is a symbolic link on non-Windows systems.
// It is fail-closed: any error returns (true, err).
func IsReparsePoint(path string) (bool, error) {
	if strings.TrimSpace(path) == "" {
		return true, ErrInvalidPath
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return true, fmt.Errorf("winfs: lstat: %w", err)
	}
	return fi.Mode()&os.ModeSymlink != 0, nil
}

// ResolveFinalPath returns the cleaned, symlink-resolved absolute path.
func ResolveFinalPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", ErrInvalidPath
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("winfs: eval symlinks: %w", err)
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("winfs: abs path: %w", err)
	}
	return abs, nil
}

// OpenRegularNoReparse verifies path is a regular non-symlink file and reads
// at most maxBytes.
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
	linfo, err := os.Lstat(absPath)
	if err != nil {
		return nil, fmt.Errorf("winfs: lstat regular file: %w", err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", ErrReparsePoint, absPath)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, absPath)
	}

	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("winfs: open regular file: %w", err)
	}
	defer func() { _ = f.Close() }()

	finfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("winfs: stat regular file: %w", err)
	}
	if !os.SameFile(linfo, finfo) || !finfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, absPath)
	}
	resolved, err := ResolveFinalPath(absPath)
	if err != nil {
		return nil, err
	}
	if !SamePath(resolved, absPath) {
		return nil, fmt.Errorf("%w: resolved path %s differs from %s", ErrReparsePoint, resolved, absPath)
	}
	if finfo.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %d exceeds %d bytes", ErrFileTooLarge, finfo.Size(), maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("winfs: read regular file: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrFileTooLarge, maxBytes)
	}
	return data, nil
}

// ProfileLocked reports false on non-Windows platforms where Windows exclusive
// lockfile probing does not apply.
func ProfileLocked(string) bool {
	return false
}

// RenameWithRetry renames src over dst.
func RenameWithRetry(src, dst string) error {
	return os.Rename(src, dst)
}

// WritePrivateFileAtomic writes data atomically to path with mode 0600.
func WritePrivateFileAtomic(path string, data []byte) error {
	if strings.TrimSpace(path) == "" {
		return ErrInvalidPath
	}
	dir := filepath.Dir(path)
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

	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("winfs: chmod temp file: %w", err)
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
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("winfs: replace %s: %w", path, err)
	}
	cleanup = false
	return nil
}
