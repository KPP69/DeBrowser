package chromebookmarks

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// CachedSnapshot holds immutable flattened views of one profile's
// Bookmarks file, keyed by normalized (path, mtimeUnixNano, size).
// Callers must treat the returned slices as read-only.
type CachedSnapshot struct {
	Bookmarks []FlatBookmark
	Folders   []FlatFolder
}

type cacheEntry struct {
	modTime  int64
	size     int64
	lastUsed uint64
	snap     CachedSnapshot
}

var (
	snapshotCacheMu  sync.RWMutex
	snapshotCache    = map[string]cacheEntry{}
	snapshotCacheSeq uint64
)

const (
	maxSnapshotCacheEntries = 512
	evictSnapshotCacheBatch = 128
)

func cacheKeyForProfile(profileDir string) string {
	p := filepath.Join(profileDir, "Bookmarks")
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return strings.ToLower(filepath.Clean(p))
}

// InvalidateSnapshotCache immediately evicts the cached snapshot for
// profileDir. Save() calls this right after persisting Bookmarks so
// same-length edits within Windows' 15.6ms mtime granularity never
// return stale data.
func InvalidateSnapshotCache(profileDir string) {
	key := cacheKeyForProfile(profileDir)
	snapshotCacheMu.Lock()
	delete(snapshotCache, key)
	snapshotCacheMu.Unlock()
}

// LoadSnapshotCached returns an immutable flattened snapshot of the
// profile's Bookmarks file, reusing the cached parse result when the
// file's (mtime, size) is unchanged. If the Bookmarks file does not
// exist, it returns an empty snapshot without error.
func LoadSnapshotCached(profileDir string) (CachedSnapshot, error) {
	path := filepath.Join(profileDir, "Bookmarks")
	key := cacheKeyForProfile(profileDir)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			InvalidateSnapshotCache(profileDir)
			return CachedSnapshot{}, nil
		}
		return CachedSnapshot{}, err
	}
	mtime := info.ModTime().UnixNano()
	size := info.Size()

	snapshotCacheMu.Lock()
	if ent, ok := snapshotCache[key]; ok && ent.modTime == mtime && ent.size == size {
		snapshotCacheSeq++
		ent.lastUsed = snapshotCacheSeq
		snapshotCache[key] = ent
		snapshotCacheMu.Unlock()
		return ent.snap, nil
	}
	snapshotCacheMu.Unlock()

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
		evictOldestLocked(evictSnapshotCacheBatch)
	}
	snapshotCacheSeq++
	snapshotCache[key] = cacheEntry{
		modTime:  mtime,
		size:     size,
		lastUsed: snapshotCacheSeq,
		snap:     snap,
	}
	snapshotCacheMu.Unlock()
	return snap, nil
}

func evictOldestLocked(n int) {
	type kv struct {
		key      string
		lastUsed uint64
	}
	items := make([]kv, 0, len(snapshotCache))
	for k, v := range snapshotCache {
		items = append(items, kv{key: k, lastUsed: v.lastUsed})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].lastUsed < items[j].lastUsed })
	if n > len(items) {
		n = len(items)
	}
	for i := 0; i < n; i++ {
		delete(snapshotCache, items[i].key)
	}
}
