package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenEnablesWALAndForeignKeys(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	var journalMode string
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode error = %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want %q", journalMode, "wal")
	}

	var foreignKeys int
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys error = %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate() error = %v", err)
	}

	var applied int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations`).Scan(&applied); err != nil {
		t.Fatalf("count schema_migrations error = %v", err)
	}
	migs, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations() error = %v", err)
	}
	if applied != len(migs) {
		t.Errorf("applied migrations = %d, want %d", applied, len(migs))
	}

	// The baseline schema must exist and accept rows.
	if _, err := db.SQL().ExecContext(ctx,
		`INSERT INTO external_browsers (id, name, executable_path) VALUES ('b1', 'Browser', 'C:/Browser/browser.exe')`); err != nil {
		t.Fatalf("insert into external_browsers error = %v", err)
	}
}

func TestHealth(t *testing.T) {
	db := openTestDB(t)
	if err := db.Health(context.Background()); err != nil {
		t.Errorf("Health() error = %v", err)
	}
}

func TestWithTxPanicRollsBackAndKeepsDBUsable(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected panic from WithTx callback")
			}
		}()
		_ = db.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO external_browsers (id, name, executable_path) VALUES ('panic-b1', 'Browser', 'C:/Browser/browser.exe')`); err != nil {
				return err
			}
			panic("boom")
		})
	}()

	// Connection must be released immediately so subsequent queries succeed without blocking/hanging.
	var count int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(1) FROM external_browsers WHERE id = 'panic-b1'`).Scan(&count); err != nil {
		t.Fatalf("query after panic error = %v", err)
	}
	if count != 0 {
		t.Fatalf("expected rolled-back row count 0, got %d", count)
	}

	// Normal write after panic must also succeed.
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO external_browsers (id, name, executable_path) VALUES ('ok-b1', 'Browser', 'C:/Browser/browser.exe')`)
		return err
	}); err != nil {
		t.Fatalf("WithTx after panic error = %v", err)
	}
}

func TestBackupBeforeMigrationNoSameSecondCollision(t *testing.T) {
	backupDir := t.TempDir()
	db, err := OpenWithOptions(filepath.Join(t.TempDir(), "test.db"), Options{BackupDir: backupDir})
	if err != nil {
		t.Fatalf("OpenWithOptions() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}

	if err := db.backupBeforeMigration(ctx, 99); err != nil {
		t.Fatalf("first backupBeforeMigration() error = %v", err)
	}
	if err := db.backupBeforeMigration(ctx, 99); err != nil {
		t.Fatalf("second backupBeforeMigration() error = %v", err)
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("ReadDir(backupDir) error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 distinct backup files, got %d", len(entries))
	}
	if entries[0].Name() == entries[1].Name() {
		t.Fatalf("expected distinct backup filenames, both were %q", entries[0].Name())
	}
}
