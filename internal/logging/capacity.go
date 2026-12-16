package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"time"
)

// Global log capacity: the three category streams share one
// user-configurable total capacity (on top of per-category day
// retention). When total disk usage exceeds the limit, enforcement
// deletes closed (already rotated) files oldest-first across all
// categories. The currently active file of each category is never
// deleted or rewritten in place.

// DefaultCapacityBytes is the total log capacity used until the
// user configures one: 100 MB.
const DefaultCapacityBytes int64 = 100 << 20

// MinCapacityBytes is the smallest configurable total capacity.
const MinCapacityBytes int64 = 1 << 20

// MaxCapacityBytes is the largest configurable total capacity.
const MaxCapacityBytes int64 = 1024 << 30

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
	var total int64
	for _, st := range s.Stats() {
		total += st.Bytes
	}
	return total
}

// RemainingBytes returns limit - used, floored at 0.
func (s *System) RemainingBytes() int64 {
	rem := s.CapacityLimit() - s.TotalBytes()
	if rem < 0 {
		return 0
	}
	return rem
}

// SetCapacityLimit validates and installs a new total capacity and
// enforces it immediately by deleting the oldest archived log files
// when current usage exceeds the limit.
func (s *System) SetCapacityLimit(bytes int64) (int64, error) {
	if bytes < MinCapacityBytes || bytes > MaxCapacityBytes {
		return s.TotalBytes(), fmt.Errorf("日志容量必须在 %d MB 到 %d GB 之间", MinCapacityBytes>>20, MaxCapacityBytes>>30)
	}
	atomic.StoreInt64(&s.capacityLimit, bytes)
	err := s.EnforceCapacity()
	return s.TotalBytes(), err
}

// EnforceCapacity brings the total log size within the configured
// limit by deleting the oldest closed (rotated) files across all
// categories. Explicit calls wait for any in-flight enforcement so a
// user-requested limit reduction is never silently skipped.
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
	limit := s.CapacityLimit()
	total := s.TotalBytes()
	if total <= limit {
		return nil
	}

	type closedFile struct {
		cat  Category
		name string
		date time.Time
		vol  int
		size int64
	}
	var closed []closedFile
	for _, cat := range []Category{CategoryRun, CategoryOperation, CategoryError} {
		w := s.writers[cat]
		files, _, _ := w.stats()
		cur := w.currentName()
		for _, f := range files {
			if f.name == cur {
				continue
			}
			closed = append(closed, closedFile{cat: cat, name: f.name, date: f.date, vol: f.vol, size: f.size})
		}
	}
	sort.Slice(closed, func(i, j int) bool {
		if !closed[i].date.Equal(closed[j].date) {
			return closed[i].date.Before(closed[j].date)
		}
		if closed[i].vol != closed[j].vol {
			return closed[i].vol < closed[j].vol
		}
		return closed[i].cat < closed[j].cat
	})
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
	if total > limit && firstErr != nil {
		return fmt.Errorf("清理历史日志文件失败：%w", firstErr)
	}
	return nil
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
	if s.TotalBytes() > s.CapacityLimit() {
		if err := s.enforceCapacity(false); err != nil {
			s.reportCleanupErr(err)
		}
	}
}

func (s *System) reportCleanupErr(err error) {
	now := time.Now()
	s.capMu.Lock()
	s.lastCleanupErr = err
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

// currentName returns the name of the file currently being written.
func (w *categoryWriter) currentName() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.curName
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
		w.cleanupErr = err
		w.cleanupErrN++
		return false, err
	}
	return true, nil
}
