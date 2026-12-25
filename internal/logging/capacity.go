package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// Global log capacity: the three category streams share one user-configurable
// total capacity (on top of per-category day retention). When total disk usage
// exceeds the limit, enforcement deletes closed (already rotated) files by
// category priority (run first, operation second, error last; within each
// category, oldest date then lowest volume). Each category's active roll
// ceiling is dynamically capped to min(maxFileBytes, limit/4) so even
// MinCapacityBytes (1 MB) stays enforceable across all three active streams.

// DefaultCapacityBytes is the total log capacity used until the
// user configures one: 100 MB.
const DefaultCapacityBytes int64 = 100 << 20

// MinCapacityBytes is the smallest configurable total capacity.
const MinCapacityBytes int64 = 1 << 20

// MaxCapacityBytes is the largest configurable total capacity.
const MaxCapacityBytes int64 = 1024 << 30

// evictionOrder defines category eviction priority: verbose run logs first,
// operation logs second, high-value error logs last.
var evictionOrder = [...]Category{CategoryRun, CategoryOperation, CategoryError}

func activeRollLimit(capacityLimit int64) int64 {
	if capacityLimit <= 0 {
		return maxFileBytes
	}
	return min(maxFileBytes, capacityLimit/4)
}

// CapacityLimit returns the configured total capacity in bytes.
func (s *System) CapacityLimit() int64 {
	if s == nil {
		return DefaultCapacityBytes
	}
	if v := atomic.LoadInt64(&s.capacityLimit); v > 0 {
		return v
	}
	return DefaultCapacityBytes
}

// TotalBytes returns the actual on-disk size of all log files in
// all categories, measured from the filesystem (never estimated).
func (s *System) TotalBytes() int64 {
	if s == nil {
		return 0
	}
	var total int64
	for _, st := range s.Stats() {
		total += st.Bytes
	}
	return total
}

// SetCapacityLimit validates and atomically installs a new total capacity,
// enforcing it immediately by deleting closed log files when usage exceeds the
// limit. If enforcement fails, the previous capacity limit and active roll
// ceilings remain unchanged.
func (s *System) SetCapacityLimit(bytes int64) (int64, error) {
	if s == nil {
		return 0, nil
	}
	if bytes < MinCapacityBytes || bytes > MaxCapacityBytes {
		return s.TotalBytes(), fmt.Errorf("日志容量必须在 %d MB 到 %d GB 之间", MinCapacityBytes>>20, MaxCapacityBytes>>30)
	}
	s.enforceSem.Lock()
	defer s.enforceSem.Unlock()
	total, err := s.enforceCapacityLocked(bytes)
	if err != nil {
		return total, err
	}
	atomic.StoreInt64(&s.capacityLimit, bytes)
	rollLimit := activeRollLimit(bytes)
	for _, w := range s.writers {
		w.setMaxFileBytes(rollLimit)
	}
	return total, nil
}

// EnforceCapacity brings the total log size within the configured
// limit by deleting closed (rotated) files by eviction priority.
// Explicit calls wait for any in-flight enforcement so a user-requested
// limit reduction is never silently skipped.
func (s *System) EnforceCapacity() error {
	return s.enforceCapacity(true)
}

func (s *System) enforceCapacity(wait bool) error {
	if s == nil {
		return nil
	}
	if wait {
		s.enforceSem.Lock()
	} else if !s.enforceSem.TryLock() {
		return nil // background enforcement coalesced
	}
	defer s.enforceSem.Unlock()
	_, err := s.enforceCapacityLocked(s.CapacityLimit())
	return err
}

// enforceCapacityLocked computes total disk usage and collects closed-file
// eviction candidates in a single pass across all three categories, already
// ordered by evictionOrder (run -> operation -> error) and within each
// category by (date ASC, vol ASC).
func (s *System) enforceCapacityLocked(limit int64) (int64, error) {
	type closedFile struct {
		cat  Category
		name string
		size int64
	}
	var total int64
	var closed []closedFile
	for _, cat := range evictionOrder {
		w := s.writers[cat]
		files, cur := w.snapshotFiles()
		for _, f := range files {
			total += f.size
			if f.name != cur {
				closed = append(closed, closedFile{cat: cat, name: f.name, size: f.size})
			}
		}
	}
	if total <= limit {
		return total, nil
	}

	var firstErr error
	for _, cf := range closed {
		if total <= limit {
			break
		}
		deleted, err := s.writers[cf.cat].deleteClosed(cf.name)
		if deleted {
			total -= cf.size
		} else if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	// If active files from a previously larger limit still keep total above
	// limit, roll any oversized active file (in eviction priority order) and
	// evict the newly closed volume so the new limit is immediately enforceable.
	if total > limit {
		rollLimit := activeRollLimit(limit)
		for _, cat := range evictionOrder {
			if total <= limit {
				break
			}
			w := s.writers[cat]
			rolledName, rolledSize, ok := w.rollIfExceeds(rollLimit)
			if !ok {
				continue
			}
			deleted, err := w.deleteClosed(rolledName)
			if deleted {
				total -= rolledSize
			} else if err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if total > limit && firstErr != nil {
		return total, fmt.Errorf("清理历史日志文件失败：%w", firstErr)
	}
	return total, nil
}

const cleanupErrThrottle = 60 * time.Second

var removeLogFile = os.Remove

// enforceThrottled is the writers' write-threshold callback: it
// enforces capacity at most once per second and only when over
// the limit, so steady-state writing pays one directory scan.
func (s *System) enforceThrottled() {
	now := time.Now()
	s.capMu.Lock()
	if now.Sub(s.lastEnforce) < time.Second {
		s.capMu.Unlock()
		return
	}
	s.lastEnforce = now
	s.capMu.Unlock()
	if err := s.enforceCapacity(false); err != nil {
		s.reportCleanupErr(err)
	}
}

func (s *System) reportCleanupErr(err error) {
	now := time.Now()
	s.capMu.Lock()
	shouldLog := s.lastCleanupErrAt.IsZero() || now.Sub(s.lastCleanupErrAt) >= cleanupErrThrottle
	if shouldLog {
		s.lastCleanupErrAt = now
	}
	out := s.errOut
	s.capMu.Unlock()
	if shouldLog {
		if out == nil {
			out = os.Stderr
		}
		_, _ = fmt.Fprintf(out, "logging: background capacity cleanup failed: %v\n", err)
	}
}

// deleteClosed removes a rotated file of this category. It refuses
// the file currently being written and reports whether a file was
// actually removed.
func (w *categoryWriter) deleteClosed(name string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || name == w.curName {
		return false, nil
	}
	if err := removeLogFile(filepath.Join(w.dir, name)); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		w.cleanupErrN++
		return false, err
	}
	return true, nil
}
