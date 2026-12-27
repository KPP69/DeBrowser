package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Policy is the retention rule for one log category: files older
// than RetentionDays are deleted. Total byte capacity across all
// categories is a single user-configurable limit enforced by System
// (see capacity.go).
type Policy struct {
	RetentionDays int
}

// maxFileBytes is the default per-file volume limit: when the current file
// would grow past it, the writer rolls over to the next volume. Under smaller
// global capacity limits, System dynamically caps each writer's roll ceiling
// via setMaxFileBytes (see capacity.go).
const maxFileBytes = 2 << 20 // 2 MB

var readLogDir = os.ReadDir

// fileEntry describes one log file of a category.
type fileEntry struct {
	name string // base name, e.g. run-2026-11-13.002.log
	date time.Time
	vol  int
	size int64
}

// categoryWriter appends JSON Lines to the dated files of one log
// category inside the logs directory. Files are named
// <prefix>-YYYY-MM-DD.log with additional volumes
// <prefix>-YYYY-MM-DD.002.log, .003.log, ... once a file reaches
// maxFileBytes. Retention enforcement runs when the writer opens,
// on every roll-over, and periodically while writing; enforcement
// only ever touches files of this category, never the currently
// open file, and never anything outside the logs directory. All
// methods are safe for concurrent use.
type categoryWriter struct {
	dir      string
	prefix   string
	policy   Policy
	now      func() time.Time // injectable for tests
	pattern  *regexp.Regexp
	maxBytes int64 // atomic: active volume roll ceiling; defaults to maxFileBytes

	retentionBusy atomic.Bool

	mu          sync.Mutex
	file        *os.File
	curName     string
	curDate     time.Time
	curSize     int64
	closed      bool
	writes      int
	cleanupErrN int

	// onThreshold, when set, is invoked (outside the writer lock)
	// every 128 writes; onRoll is invoked on every volume rollover
	// so newly closed volumes are immediately eligible for global
	// capacity enforcement.
	onThreshold func()
	onRoll      func()
}

func newCategoryWriter(dir, prefix string, policy Policy) (*categoryWriter, error) {
	return newCategoryWriterAt(dir, prefix, policy, time.Now)
}

func newCategoryWriterAt(dir, prefix string, policy Policy, now func() time.Time) (*categoryWriter, error) {
	w := &categoryWriter{
		dir:      dir,
		prefix:   prefix,
		policy:   policy,
		now:      now,
		pattern:  regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `-(\d{4}-\d{2}-\d{2})(?:\.(\d{3,}))?\.log$`),
		maxBytes: maxFileBytes,
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("logging: create log directory: %w", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// Open the current file first so enforcement can never mistake
	// it for a deletable old file.
	if err := w.openCurrentLocked(); err != nil {
		return nil, err
	}
	w.enforceLocked()
	return w, nil
}

func (w *categoryWriter) setMaxFileBytes(n int64) {
	if n <= 0 || n > maxFileBytes {
		n = maxFileBytes
	}
	atomic.StoreInt64(&w.maxBytes, n)
}

func (w *categoryWriter) rollLimit() int64 {
	if n := atomic.LoadInt64(&w.maxBytes); n > 0 {
		return n
	}
	return maxFileBytes
}

func (w *categoryWriter) scan() []fileEntry {
	entries, err := readLogDir(w.dir)
	if err != nil {
		return nil
	}
	pat := w.pattern
	var out []fileEntry
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := pat.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		date, err := time.ParseInLocation("2006-01-02", m[1], time.Local)
		if err != nil {
			continue
		}
		vol := 1
		if m[2] != "" {
			if n, err := fmt.Sscanf(m[2], "%d", &vol); err != nil || n != 1 || vol < 1 {
				vol = 1
			}
		}
		// The size must come from os.Stat, not DirEntry.Info: on
		// Windows the size carried by a directory entry can lag
		// behind writes to a still-open file, which would make
		// capacity accounting (and enforcement) read a stale,
		// smaller size right after heavy writing. Stat queries
		// the file itself and is always current.
		info, err := os.Stat(filepath.Join(w.dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, fileEntry{name: e.Name(), date: date, vol: vol, size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].date.Equal(out[j].date) {
			return out[i].date.Before(out[j].date)
		}
		return out[i].vol < out[j].vol
	})
	return out
}

func (w *categoryWriter) nameFor(date time.Time, vol int) string {
	if vol <= 1 {
		return fmt.Sprintf("%s-%s.log", w.prefix, date.Format("2006-01-02"))
	}
	return fmt.Sprintf("%s-%s.%03d.log", w.prefix, date.Format("2006-01-02"), vol)
}

// openCurrentLocked opens today's latest volume for appending (or
// volume 1 when none exists yet).
func (w *categoryWriter) openCurrentLocked() error {
	today := dayOf(w.now())
	var target fileEntry
	found := false
	for _, f := range w.scan() {
		if dayOf(f.date).Equal(today) {
			target, found = f, true // scan is sorted: last match is the newest volume
		}
	}
	name := w.nameFor(today, 1)
	var size int64
	if found {
		name, size = target.name, target.size
	}
	fh, err := os.OpenFile(filepath.Join(w.dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("logging: open log file %q: %w", name, err)
	}
	w.file, w.curName, w.curDate, w.curSize = fh, name, today, size
	return nil
}

// rollLocked closes the current file and opens the next one: the
// next volume of today, or volume 1 of the new day. The closed file
// becomes eligible for enforcement; the new current file never is.
func (w *categoryWriter) rollLocked() error {
	today := dayOf(w.now())
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	// Determine the next volume for today from what is on disk.
	vol := 1
	for _, f := range w.scan() {
		if dayOf(f.date).Equal(today) && f.vol >= vol {
			vol = f.vol + 1
		}
	}
	name := w.nameFor(today, vol)
	fh, err := os.OpenFile(filepath.Join(w.dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("logging: roll log file %q: %w", name, err)
	}
	st, err := fh.Stat()
	if err != nil {
		_ = fh.Close()
		return fmt.Errorf("logging: stat log file %q: %w", name, err)
	}
	w.file, w.curName, w.curDate, w.curSize = fh, name, today, st.Size()
	w.enforceLocked()
	return nil
}

// Write appends one formatted record (or record fragment). It rolls
// over when the date changed or the current file would exceed
// maxFileBytes.
func (w *categoryWriter) Write(p []byte) (int, error) {
	n, err, cb := w.writeInternal(p)
	if cb != nil {
		cb()
	}
	return n, err
}

func (w *categoryWriter) writeInternal(p []byte) (int, error, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed, nil
	}
	if w.file == nil {
		if err := w.openCurrentLocked(); err != nil {
			return 0, err, nil
		}
	}
	today := dayOf(w.now())
	needRoll := !w.curDate.Equal(today) || (w.curSize > 0 && w.curSize+int64(len(p)) > w.rollLimit())
	if needRoll {
		if err := w.rollLocked(); err != nil {
			return 0, err, nil
		}
	}
	if w.file == nil {
		return 0, os.ErrClosed, nil
	}
	n, err := w.file.Write(p)
	w.curSize += int64(n)
	w.writes++
	if needRoll && w.onRoll != nil {
		return n, err, w.onRoll
	}
	if w.writes%128 == 0 {
		onThresh := w.onThreshold
		return n, err, func() {
			w.enforceRetention()
			if onThresh != nil {
				onThresh()
			}
		}
	}
	return n, err, nil
}

// enforceLocked applies day retention. Failures are counted for the
// settings page and never propagated: log cleanup must not break
// logging or startup.
func (w *categoryWriter) enforceLocked() {
	files := w.scan()
	cutoff := dayOf(w.now()).AddDate(0, 0, -(w.policy.RetentionDays - 1))
	for _, f := range files {
		if f.name == w.curName {
			continue
		}
		if f.date.Before(cutoff) {
			w.removeLocked(f)
		}
	}
}

// enforceRetention runs day retention without holding w.mu across os.ReadDir/os.Stat,
// re-acquiring w.mu briefly only to guard against removing the active file.
func (w *categoryWriter) enforceRetention() {
	if !w.retentionBusy.CompareAndSwap(false, true) {
		return
	}
	defer w.retentionBusy.Store(false)
	files := w.scan()
	cutoff := dayOf(w.now()).AddDate(0, 0, -(w.policy.RetentionDays - 1))
	for _, f := range files {
		if !f.date.Before(cutoff) {
			continue
		}
		w.mu.Lock()
		if f.name != w.curName {
			w.removeLocked(f)
		}
		w.mu.Unlock()
	}
}

func (w *categoryWriter) removeLocked(f fileEntry) {
	if err := os.Remove(filepath.Join(w.dir, f.name)); err != nil && !os.IsNotExist(err) {
		w.cleanupErrN++
	}
}

// stats snapshots the category's files and cleanup error count.
func (w *categoryWriter) stats() (files []fileEntry, cleanupErrN int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scan(), w.cleanupErrN
}

// snapshotFiles returns this category's sorted files and active file name in a
// single locked scan.
func (w *categoryWriter) snapshotFiles() ([]fileEntry, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scan(), w.curName
}

// rollIfExceeds rolls the active file when its current size exceeds limit,
// returning the newly closed file's name and size so capacity enforcement can
// evict it immediately.
func (w *categoryWriter) rollIfExceeds(limit int64) (string, int64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.file == nil || w.curSize <= limit {
		return "", 0, false
	}
	prevName, prevSize := w.curName, w.curSize
	if err := w.rollLocked(); err != nil {
		return "", 0, false
	}
	return prevName, prevSize, true
}

// Close flushes and closes the current file.
func (w *categoryWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

func dayOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}
