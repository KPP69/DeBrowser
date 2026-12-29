// Package winfs provides fail-closed filesystem security primitives for
// Windows (with portable fallbacks on other platforms).
package winfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var (
	ErrInvalidPath    = errors.New("winfs: invalid path")
	ErrReparsePoint   = errors.New("winfs: reparse point or symbolic link")
	ErrPathEscape     = errors.New("winfs: path escapes root directory")
	ErrNotDirectory   = errors.New("winfs: path is not a directory")
	ErrNotRegularFile = errors.New("winfs: path is not a regular file")
	ErrFileTooLarge   = errors.New("winfs: file exceeds size limit")
)

const maxStandardDOSPathLen = 248

// SamePath reports whether a and b refer to the same cleaned path.
// Comparison is case-insensitive on Windows and case-sensitive elsewhere.
func SamePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return equalPath(comparablePath(a), comparablePath(b))
}

// WithinDir reports whether target is equal to or inside baseDir after cleaning.
// Comparison is case-insensitive on Windows and enforces a path separator
// boundary so sibling prefixes (such as C:\foo2 vs C:\foo) return false.
func WithinDir(baseDir, target string) bool {
	if baseDir == "" || target == "" {
		return false
	}
	base := comparablePath(baseDir)
	tgt := comparablePath(target)
	if equalPath(base, tgt) {
		return true
	}
	sep := string(filepath.Separator)
	prefix := base
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	if len(tgt) <= len(prefix) {
		return false
	}
	return equalPath(tgt[:len(prefix)], prefix)
}

// SameResolvedPath reports whether a and b refer to the same path, either
// directly or after resolving symlinks/junctions via ResolveFinalPath.
func SameResolvedPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if SamePath(a, b) {
		return true
	}
	ra, errA := ResolveFinalPath(a)
	rb, errB := ResolveFinalPath(b)
	if errA == nil && errB == nil {
		return SamePath(ra, rb)
	}
	if errA == nil && SamePath(ra, b) {
		return true
	}
	if errB == nil && SamePath(a, rb) {
		return true
	}
	return false
}

// VerifyDirNoReparseUnder resolves rootDir (allowing user/OS-redirected roots
// such as OneDrive Desktop/Documents or subst drives), then verifies every
// existing descendant component under resolved rootDir through targetDir
// contains no reparse points or symbolic links, every existing component is a
// directory, and the final resolved path stays within resolved rootDir.
// Callers may safely invoke os.MkdirAll on the returned path.
func VerifyDirNoReparseUnder(rootDir, targetDir string) (string, error) {
	if strings.TrimSpace(rootDir) == "" || strings.TrimSpace(targetDir) == "" {
		return "", ErrInvalidPath
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return "", fmt.Errorf("winfs: resolve root path: %w", err)
	}
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return "", fmt.Errorf("winfs: resolve target path: %w", err)
	}

	rootInfo, err := os.Stat(absRoot)
	if err != nil {
		return "", fmt.Errorf("winfs: stat root %s: %w", absRoot, err)
	}
	if !rootInfo.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrNotDirectory, absRoot)
	}

	resolvedRoot, err := ResolveFinalPath(absRoot)
	if err != nil {
		return "", fmt.Errorf("winfs: resolve root %s: %w", absRoot, err)
	}

	matchedBase := ""
	switch {
	case WithinDir(resolvedRoot, absTarget):
		matchedBase = resolvedRoot
	case WithinDir(absRoot, absTarget):
		matchedBase = absRoot
	default:
		return "", fmt.Errorf("%w: %s outside %s", ErrPathEscape, absTarget, resolvedRoot)
	}

	if SamePath(matchedBase, absTarget) {
		return resolvedRoot, nil
	}
	rel, ok := relativeSubpath(matchedBase, absTarget)
	if !ok {
		return "", fmt.Errorf("%w: %s outside %s", ErrPathEscape, absTarget, matchedBase)
	}

	parts := strings.Split(rel, string(filepath.Separator))
	cur := resolvedRoot
	deepestResolved := resolvedRoot
	var remaining []string
	missing := false

	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return "", fmt.Errorf("%w: parent traversal in %s", ErrPathEscape, targetDir)
		}
		cur = filepath.Join(cur, part)
		if missing {
			remaining = append(remaining, part)
			continue
		}

		reparse, attrErr := IsReparsePoint(cur)
		if attrErr != nil {
			if errors.Is(attrErr, os.ErrNotExist) {
				missing = true
				remaining = append(remaining, part)
				continue
			}
			return "", fmt.Errorf("winfs: inspect %s: %w", cur, attrErr)
		}
		if reparse {
			return "", fmt.Errorf("%w: %s", ErrReparsePoint, cur)
		}

		fi, statErr := os.Lstat(cur)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				missing = true
				remaining = append(remaining, part)
				continue
			}
			return "", fmt.Errorf("winfs: stat %s: %w", cur, statErr)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s", ErrReparsePoint, cur)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("%w: %s", ErrNotDirectory, cur)
		}

		resolvedCur, resErr := ResolveFinalPath(cur)
		if resErr != nil {
			return "", fmt.Errorf("winfs: resolve %s: %w", cur, resErr)
		}
		if !WithinDir(resolvedRoot, resolvedCur) {
			return "", fmt.Errorf("%w: %s resolves to %s", ErrPathEscape, cur, resolvedCur)
		}
		deepestResolved = resolvedCur
	}

	finalPath := deepestResolved
	if len(remaining) > 0 {
		elems := make([]string, 0, 1+len(remaining))
		elems = append(elems, deepestResolved)
		elems = append(elems, remaining...)
		finalPath = filepath.Join(elems...)
	}
	if !WithinDir(resolvedRoot, finalPath) {
		return "", fmt.Errorf("%w: %s outside %s", ErrPathEscape, finalPath, resolvedRoot)
	}
	return finalPath, nil
}

// normalizeFinalPath strips the Win32 extended-length prefix (\\?\) ONLY when
// followed by a DOS drive letter (X:\) or UNC\ share AND the resulting path is
// within the standard 248-character threshold. Volume GUID paths
// (\\?\Volume{...}\) and extended-length paths (>248 chars) are preserved.
func normalizeFinalPath(p string) string {
	if !strings.HasPrefix(p, `\\?\`) {
		return p
	}
	rest := p[4:]
	if isDrivePath(rest) {
		if len(rest) <= maxStandardDOSPathLen {
			return rest
		}
		return p
	}
	if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
		unc := `\\` + rest[4:]
		if len(unc) <= maxStandardDOSPathLen {
			return unc
		}
		return p
	}
	return p
}

func isDrivePath(p string) bool {
	if len(p) < 3 {
		return false
	}
	drive := p[0]
	isLetter := (drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')
	return isLetter && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// ComparablePath normalizes p for equality and map-key comparisons, stripping
// Windows extended-length prefixes (\\?\C:\... and \\?\UNC\server\share).
func ComparablePath(p string) string {
	cleaned := filepath.Clean(p)
	if strings.HasPrefix(cleaned, `\\?\`) {
		rest := cleaned[4:]
		if isDrivePath(rest) {
			return filepath.Clean(rest)
		}
		if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
			return filepath.Clean(`\\` + rest[4:])
		}
	}
	return cleaned
}

func comparablePath(p string) string {
	if runtime.GOOS != "windows" {
		return filepath.Clean(p)
	}
	return ComparablePath(p)
}

func equalPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func relativeSubpath(baseDir, target string) (string, bool) {
	base := comparablePath(baseDir)
	tgt := comparablePath(target)
	sep := string(filepath.Separator)
	prefix := base
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	if len(tgt) <= len(prefix) || !equalPath(tgt[:len(prefix)], prefix) {
		return "", false
	}
	return tgt[len(prefix):], true
}

func renameWithRetry(
	src, dst string,
	renameFn func(string, string) error,
	isTransient func(error) bool,
	delays []time.Duration,
) error {
	var err error
	for attempt := 0; ; attempt++ {
		err = renameFn(src, dst)
		if err == nil || !isTransient(err) || attempt >= len(delays) {
			return err
		}
		time.Sleep(delays[attempt])
	}
}
