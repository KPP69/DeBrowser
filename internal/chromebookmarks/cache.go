package chromebookmarks

import (
	"os"
	"path/filepath"
	"sync"
)

// CachedSnapshot holds immutable flattened views of one profile's
// Bookmarks file, keyed by (path, mtimeUnixNano, size). Callers must
// treat the returned slices as read-only.
type CachedSnapshot struct {
	Bookmarks []FlatBookmark
	Folders   []FlatFolder
}

type cacheEntry struct {
	modTime int64
	size    int64
	snap    CachedSnapshot
}

var (
	snapshotCacheMu sync.RWMutex
	snapshotCache   = map[string]cacheEntry{}
)

const maxSnapshotCacheEntries = 512

// LoadSnapshotCached returns an immutable flattened snapshot of the
// profile's Bookmarks file, reusing the cached parse result when the
// file's (mtime, size) is unchanged. If the Bookmarks file does not
// exist, it returns an empty snapshot without error.
func LoadSnapshotCached(profileDir string) (CachedSnapshot, error) {
	path := filepath.Join(profileDir, "Bookmarks")
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return CachedSnapshot{}, nil
		}
		return CachedSnapshot{}, err
	}
	mtime := info.ModTime().UnixNano()
	size := info.Size()

	snapshotCacheMu.RLock()
	if ent, ok := snapshotCache[path]; ok && ent.modTime == mtime && ent.size == size {
		snapshotCacheMu.RUnlock()
		return ent.snap, nil
	}
	snapshotCacheMu.RUnlock()

	f, err := LoadOrEmpty(profileDir)
	if err != nil {
		return CachedSnapshot{}, err
	}
	var snap CachedSnapshot
	f.WalkBookmarks(func(b FlatBookmark) {
		snap.Bookmarks = append(snap.Bookmarks, b)
	})
	f.WalkFolders(func(fl FlatFolder) {
		snap.Folders = append(snap.Folders, fl)
	})

	snapshotCacheMu.Lock()
	if len(snapshotCache) >= maxSnapshotCacheEntries {
		clear(snapshotCache)
	}
	snapshotCache[path] = cacheEntry{modTime: mtime, size: size, snap: snap}
	snapshotCacheMu.Unlock()
	return snap, nil
}
