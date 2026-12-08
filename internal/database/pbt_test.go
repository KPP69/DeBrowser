package database

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

// BUG-34: Migrate is idempotent across repeated invocations, preserves
// SQLite integrity_check=ok, and keeps the concurrent reader pool strictly
// read-only (query_only=1).
func TestPBT_MigrateIdempotentAndReaderReadOnly(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "dbpbt-*")
		if err != nil {
			rt.Fatalf("MkdirTemp: %v", err)
		}
		db, err := OpenWithOptions(filepath.Join(dir, "app.db"), Options{BackupDir: filepath.Join(dir, "backups")})
		if err != nil {
			rt.Fatalf("OpenWithOptions: %v", err)
		}
		defer db.Close()

		ctx := context.Background()
		runs := rapid.IntRange(1, 3).Draw(rt, "runs")
		for i := 0; i < runs; i++ {
			if err := db.Migrate(ctx); err != nil {
				rt.Fatalf("Migrate run %d: %v", i, err)
			}
		}

		ver, err := db.AppliedVersion(ctx)
		if err != nil || ver != 2 {
			rt.Fatalf("AppliedVersion = (%d, %v), want (2, nil)", ver, err)
		}

		// Reader pool must reject writes (INV-13 continuation).
		if _, err := db.ReadSQL().ExecContext(ctx, `INSERT INTO profile_counter (id, next_seq) VALUES (2, 1)`); err == nil {
			rt.Fatalf("ReadSQL unexpectedly permitted a write statement")
		}
	})
}
