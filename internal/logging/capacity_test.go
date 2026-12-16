package logging

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// seedClosedFile writes a closed (rotated) log file of the given
// size class directly into the logs dir, as a previous run would
// have left it.
func seedClosedFile(t *testing.T, dir, name string, lines int, lineBytes int) int64 {
	t.Helper()
	var sb strings.Builder
	for i := 0; i < lines; i++ {
		ts := time.Date(2026, 1, 1, 0, 0, i%60, 0, time.Local).Format(time.RFC3339Nano)
		pad := strings.Repeat("x", max(0, lineBytes-90))
		fmt.Fprintf(&sb, "{\"timestamp\":%q,\"level\":\"INFO\",\"event\":\"seed\",\"category\":\"run\",\"pad\":%q}\n", ts, pad)
	}
	data := []byte(sb.String())
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return int64(len(data))
}

func TestCapacityDefaultAndValidation(t *testing.T) {
	sys, _ := testSystem(t)
	defer func() { _ = sys.Close() }()
	if got := sys.CapacityLimit(); got != 100<<20 {
		t.Fatalf("default limit = %d, want 100 MB", got)
	}
	if _, err := sys.SetCapacityLimit(512 << 10); err == nil {
		t.Fatal("below-minimum capacity accepted")
	}
	if _, err := sys.SetCapacityLimit(30 << 20); err != nil {
		t.Fatalf("30 MB capacity rejected: %v", err)
	}
	if got := sys.CapacityLimit(); got != 30<<20 {
		t.Fatalf("limit after set = %d", got)
	}
}

func TestCapacityStatsReflectRealFiles(t *testing.T) {
	sys, layout := testSystem(t)
	defer func() { _ = sys.Close() }()
	seedClosedFile(t, layout.Logs, "run-2026-01-01.log", 10, 200)
	var diskTotal int64
	entries, err := os.ReadDir(layout.Logs)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			diskTotal += info.Size()
		}
	}
	if got := sys.TotalBytes(); got != diskTotal {
		t.Fatalf("TotalBytes = %d, real disk total = %d", got, diskTotal)
	}
	if rem := sys.RemainingBytes(); rem != sys.CapacityLimit()-diskTotal {
		t.Fatalf("RemainingBytes = %d, want %d", rem, sys.CapacityLimit()-diskTotal)
	}
}

func TestCapacityCleanupDeletesOldestClosedFilesFirst(t *testing.T) {
	sys, layout := testSystem(t)
	// Three closed files on different dates, ~1.2 MB each (the
	// minimum configurable capacity is 1 MB, so cleanup scenarios
	// need megabyte-scale data).
	s1 := seedClosedFile(t, layout.Logs, "operation-2025-12-30.log", 6000, 200)
	seedClosedFile(t, layout.Logs, "run-2026-01-01.log", 6000, 200)
	seedClosedFile(t, layout.Logs, "error-2026-01-02.log", 6000, 200)
	totalBefore := sys.TotalBytes()
	// Limit chosen so exactly the two oldest files must go.
	limit := totalBefore - 2*s1 + (200 << 10)
	used, err := sys.SetCapacityLimit(limit)
	if err != nil {
		t.Fatalf("SetCapacityLimit: %v", err)
	}
	if used > limit {
		t.Fatalf("used %d still over limit %d", used, limit)
	}
	// The oldest (2025-12-30) must be gone; the newest closed file
	// (2026-01-02) must survive while the limit allows it.
	if _, err := os.Stat(filepath.Join(layout.Logs, "operation-2025-12-30.log")); !os.IsNotExist(err) {
		t.Fatal("oldest closed file was not deleted first")
	}
	// Current files are never deleted.
	for _, cat := range []Category{CategoryRun, CategoryOperation, CategoryError} {
		if len(sys.Files(cat)) == 0 {
			t.Fatalf("category %s lost its current file", cat)
		}
	}
	_ = sys.Close()
}

func TestCapacityShrinkImmediatelyCleans(t *testing.T) {
	sys, layout := testSystem(t)
	seedClosedFile(t, layout.Logs, "run-2026-01-01.log", 10000, 200) // ~2 MB
	if _, err := sys.SetCapacityLimit(100 << 20); err != nil {
		t.Fatal(err)
	}
	before := sys.TotalBytes()
	if before < 2_000_000 {
		t.Fatalf("seeded total too small: %d", before)
	}
	// Shrink to the minimum: the seeded closed file must be
	// cleaned during the Set call itself.
	used, err := sys.SetCapacityLimit(MinCapacityBytes)
	if err != nil {
		t.Fatalf("shrink: %v", err)
	}
	if used > MinCapacityBytes {
		t.Fatalf("used after shrink = %d over limit", used)
	}
	if _, err := os.Stat(filepath.Join(layout.Logs, "run-2026-01-01.log")); !os.IsNotExist(err) {
		t.Fatal("seeded file survived the shrink cleanup")
	}
	_ = sys.Close()
}

func TestDateRangeAndCollect(t *testing.T) {
	sys, layout := testSystem(t)
	// Legacy slog-shaped line + unified events at known times.
	sys.RecordEvent(Event{
		EventType: EventTypeOperationStart, Category: EventCategoryOperation,
		Module: "测试", Action: "a.start", Timestamp: "2026-10-20T08:00:00Z",
	})
	sys.RecordEvent(Event{
		EventType: EventTypeOperationResult, Category: EventCategoryOperation,
		Module: "测试", Action: "a.result", Timestamp: "2026-11-15T09:00:00Z", Status: StatusSuccess,
	})
	// A damaged line must be counted, not treated as a record.
	opFiles := sys.Files(CategoryOperation)
	if len(opFiles) == 0 {
		t.Fatal("no operation files")
	}
	f, err := os.OpenFile(opFiles[len(opFiles)-1].Path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not json\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_ = sys.Close()

	earliest, latest, count, damaged, ok := sys.DateRange(EventCategoryOperation)
	if !ok || count != 2 || damaged != 1 {
		t.Fatalf("range: ok=%v count=%d damaged=%d", ok, count, damaged)
	}
	if earliest.Format("2006-01-02") != "2026-10-20" || latest.Format("2006-01-02") != "2026-11-15" {
		t.Fatalf("range = %s .. %s", earliest, latest)
	}
	var streamed int
	_, err = sys.StreamLines(EventCategoryOperation,
		time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Time{},
		func(_ []byte, _ RecordRef) error {
			streamed++
			return nil
		})
	if err != nil || streamed != 1 {
		t.Fatalf("stream from Nov: %d lines, err=%v", streamed, err)
	}
	if _, _, _, _, ok := sys.DateRange("bogus"); ok {
		t.Fatal("bogus category reported records")
	}
	_ = layout
}

func TestEnforceThrottledReportsAndThrottlesCleanupError(t *testing.T) {
	sys, layout := testSystem(t)
	defer func() { _ = sys.Close() }()

	// Seed a closed file > 1 MB so total exceeds MinCapacityBytes.
	seedClosedFile(t, layout.Logs, "run-2026-01-01.log", 7000, 200)
	atomic.StoreInt64(&sys.capacityLimit, MinCapacityBytes)

	origRemove := removeLogFile
	t.Cleanup(func() { removeLogFile = origRemove })
	removeLogFile = func(string) error {
		return errors.New("simulated remove failure")
	}

	var errBuf bytes.Buffer
	sys.capMu.Lock()
	sys.errOut = &errBuf
	sys.lastEnforce = time.Time{}
	sys.capMu.Unlock()

	// First call must record and output the cleanup error.
	sys.enforceThrottled()

	sys.capMu.Lock()
	recordedErr := sys.lastCleanupErr
	sys.lastEnforce = time.Time{} // bypass 1s enforce throttle for second call
	sys.capMu.Unlock()

	if recordedErr == nil || !strings.Contains(recordedErr.Error(), "simulated remove failure") {
		t.Fatalf("lastCleanupErr = %v, want simulated remove failure", recordedErr)
	}
	lines1 := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(lines1) != 1 || !strings.Contains(lines1[0], "simulated remove failure") {
		t.Fatalf("first errOut = %q, want 1 error line", errBuf.String())
	}

	// Second call within 60s must be throttled (no duplicate stderr line).
	sys.enforceThrottled()
	lines2 := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(lines2) != 1 {
		t.Fatalf("second errOut lines = %d, want 1 (throttled within 60s); got:\n%s", len(lines2), errBuf.String())
	}

	// After 60s throttle window passes, error must be logged again.
	sys.capMu.Lock()
	sys.lastEnforce = time.Time{}
	sys.lastCleanupErrAt = time.Now().Add(-cleanupErrThrottle - time.Second)
	sys.capMu.Unlock()

	sys.enforceThrottled()
	lines3 := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(lines3) != 2 {
		t.Fatalf("third errOut lines = %d, want 2 after throttle window; got:\n%s", len(lines3), errBuf.String())
	}
}
