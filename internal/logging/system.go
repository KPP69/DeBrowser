// Package logging sets up DeBrowser's structured logging: three
// categorized JSON Lines streams under data/logs/ — run, operation
// and error — each with its own day retention and a shared total
// capacity policy (see system.go and capacity.go); run records are
// mirrored to stderr for development. Log files never contain
// browser cookies, credentials or proxy subscription URLs.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
)

// ParseLevel converts a config log level string into a slog.Level.
// Unknown values fall back to info level.
func ParseLevel(value string) slog.Level {
	switch value {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Category identifies one of the three log streams.
type Category string

const (
	CategoryRun       Category = "run"
	CategoryOperation Category = "operation"
	CategoryError     Category = "error"
)

// Per-category day retention:
//
//	run:       30 days
//	operation: 90 days
//	error:     90 days
//
// Byte capacity is NOT per-category: one user-configurable total
// limit covers all three streams together (see capacity.go).
var categoryPolicies = map[Category]Policy{
	CategoryRun:       {RetentionDays: 30},
	CategoryOperation: {RetentionDays: 90},
	CategoryError:     {RetentionDays: 90},
}

// System is the logging system: three categorized,
// independently retained JSON Lines streams under data/logs/ plus
// the *slog.Logger the application has always used (now writing to
// the run category through the sanitizing guard handler, with error
// records tee'd into the error category).
type System struct {
	dir     string
	writers map[Category]*categoryWriter
	logger  *slog.Logger

	closeOnce sync.Once
	closeErr  error

	// Unified recording (event.go) and global capacity
	// (capacity.go) state.
	writeErrors      int64 // atomic: failed structured-event writes
	capacityLimit    int64 // atomic: total capacity in bytes
	enforceSem       sync.Mutex
	capMu            sync.Mutex
	lastEnforce      time.Time
	lastCleanupErrAt time.Time
	errOut           io.Writer
}

// NewSystem creates the three category writers under the layout's
// logs directory and builds the application logger. Per-category day
// retention runs during creation, while global capacity enforcement is
// applied by main once AppService loads the user's persisted limit;
// a cleanup failure is recorded for the data page and never fails startup.
func NewSystem(cfg config.Config) (*System, error) {
	dir := cfg.Layout.Logs
	s := &System{dir: dir, writers: make(map[Category]*categoryWriter)}
	for _, cat := range []Category{CategoryRun, CategoryOperation, CategoryError} {
		w, err := newCategoryWriter(dir, string(cat), categoryPolicies[cat])
		if err != nil {
			for _, other := range s.writers {
				_ = other.Close()
			}
			return nil, err
		}
		s.writers[cat] = w
	}
	// Global capacity: default until the app applies the user's
	// persisted setting; writers nudge enforcement as they write.
	// No enforcement runs here: the user's setting is applied by
	// main once AppService has loaded it, so a short session must
	// not trim logs against the 100 MB default first.
	atomic.StoreInt64(&s.capacityLimit, DefaultCapacityBytes)
	rollLimit := activeRollLimit(DefaultCapacityBytes)
	for _, w := range s.writers {
		w.setMaxFileBytes(rollLimit)
		w.onThreshold = s.enforceThrottled
		w.onRoll = func() {
			if err := s.enforceCapacity(false); err != nil {
				s.reportCleanupErr(err)
			}
		}
	}

	level := ParseLevel(cfg.LogLevel)
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: renameAttr}
	runHandler := slog.NewJSONHandler(io.MultiWriter(s.writers[CategoryRun], os.Stderr), opts).
		WithAttrs([]slog.Attr{slog.String("category", string(CategoryRun))})
	errHandler := slog.NewJSONHandler(s.writers[CategoryError], opts).
		WithAttrs([]slog.Attr{slog.String("category", string(CategoryError))})
	tee := &teeHandler{run: runHandler, errs: errHandler, level: level}
	s.logger = slog.New(newGuardHandler(tee))
	return s, nil
}

// Logger returns the application logger (run category; errors are
// also copied into the error category). Existing call sites keep
// using *slog.Logger unchanged.
func (s *System) Logger() *slog.Logger {
	if s == nil {
		return slog.Default()
	}
	return s.logger
}

// CategoryStats is a point-in-time view of one category.
type CategoryStats struct {
	Category      Category
	Files         int
	Bytes         int64
	Policy        Policy
	CleanupErrors int
}

// Stats returns per-category file counts and sizes in a single pass.
func (s *System) Stats() []CategoryStats {
	if s == nil {
		return nil
	}
	out := make([]CategoryStats, 0, 3)
	for _, cat := range []Category{CategoryRun, CategoryOperation, CategoryError} {
		w := s.writers[cat]
		files, errN := w.stats()
		st := CategoryStats{
			Category:      cat,
			Policy:        w.policy,
			CleanupErrors: errN,
		}
		for _, f := range files {
			st.Files++
			st.Bytes += f.size
		}
		out = append(out, st)
	}
	return out
}

// Close closes all category writers. Safe to call more than once.
func (s *System) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		for _, cat := range []Category{CategoryRun, CategoryOperation, CategoryError} {
			if err := s.writers[cat].Close(); err != nil && s.closeErr == nil {
				s.closeErr = fmt.Errorf("logging: close %s log: %w", cat, err)
			}
		}
	})
	return s.closeErr
}
