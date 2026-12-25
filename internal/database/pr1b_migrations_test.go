package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPR1B_LoadMigrationsRejectsDuplicatesAndNonPositive(t *testing.T) {
	// D2-P2-5: duplicate version numbers must be rejected.
	dupFS := fstest.MapFS{
		"migrations/0001_init.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
		"migrations/0002_a.sql":    &fstest.MapFile{Data: []byte("SELECT 1;")},
		"migrations/0002_b.sql":    &fstest.MapFile{Data: []byte("SELECT 1;")},
	}
	if _, err := loadMigrationsFromFS(dupFS, "migrations"); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate version err = %v, want duplicate version error", err)
	}

	// Version 0 must be rejected.
	zeroFS := fstest.MapFS{
		"migrations/0000_zero.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	}
	if _, err := loadMigrationsFromFS(zeroFS, "migrations"); err == nil || !strings.Contains(err.Error(), "non-positive") {
		t.Fatalf("version 0 err = %v, want non-positive version error", err)
	}

	// Negative version must be rejected.
	negFS := fstest.MapFS{
		"migrations/-1_neg.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	}
	if _, err := loadMigrationsFromFS(negFS, "migrations"); err == nil || !strings.Contains(err.Error(), "non-positive") {
		t.Fatalf("negative version err = %v, want non-positive version error", err)
	}
}

func TestPR1B_SnapshotToParameterizedVacuumIntoSpecialPaths(t *testing.T) {
	base := t.TempDir()
	db, err := Open(filepath.Join(base, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx,
		`INSERT INTO external_browsers (id, name, executable_path) VALUES ('b1', 'Chrome', 'C:/Chrome/chrome.exe')`); err != nil {
		t.Fatal(err)
	}

	// Path containing single quote, spaces, #, and % exercises parameterized VACUUM INTO ?.
	specialDir := filepath.Join(base, "dir's #1 %20 backups")
	if err := os.MkdirAll(specialDir, 0o750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(specialDir, "snap'shot #1.db")
	if err := db.snapshotTo(ctx, target); err != nil {
		t.Fatalf("snapshotTo(%q) error = %v", target, err)
	}

	// Verify the snapshot contains the live row.
	ro, err := sql.Open("sqlite", FileURI(target)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	var got string
	if err := ro.QueryRowContext(ctx, `SELECT name FROM external_browsers WHERE id = 'b1'`).Scan(&got); err != nil {
		t.Fatalf("read snapshot row: %v", err)
	}
	if got != "Chrome" {
		t.Fatalf("snapshot row = %q, want Chrome", got)
	}
}

func TestPR1B_Migration0001To0002UpgradeAndIntegrityConstraints(t *testing.T) {
	backupDir := t.TempDir()
	db, err := OpenWithOptions(filepath.Join(t.TempDir(), "upgrade.db"), Options{BackupDir: backupDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()

	// 1. Apply ONLY 0001_baseline.sql first to simulate an existing production database.
	allMigs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(allMigs) < 2 {
		t.Fatalf("expected at least 2 migrations, got %d", len(allMigs))
	}
	if err := db.applyMigrations(ctx, allMigs[:1]); err != nil {
		t.Fatalf("apply 0001: %v", err)
	}

	// Seed real populated 0001 rows (including empty kernel_id and orphaned legacy kernel_id).
	seedSQL := []string{
		`INSERT INTO external_browsers (id, name, executable_path) VALUES ('eb1', 'Chrome', 'C:\Browsers\Chrome\chrome.exe')`,
		`INSERT INTO browser_instances (id, name, kernel_id, user_data_dir) VALUES ('i1', 'Work', 'eb1', 'profiles/work')`,
		`INSERT INTO browser_instances (id, name, kernel_id, user_data_dir) VALUES ('i2', 'Unbound', '', 'profiles/unbound')`,
		`INSERT INTO browser_instances (id, name, kernel_id, user_data_dir) VALUES ('i3', 'OrphanKernel', 'deleted-eb', 'profiles/orphan')`,
		`INSERT INTO instance_runtime (instance_id, pid, process_created_at) VALUES ('i1', 1234, 99999)`,
		`UPDATE profile_counter SET next_seq = 7 WHERE id = 1`,
		`INSERT INTO bookmark_nodes (id, kind, name, url, parent_id) VALUES ('f1', 'folder', 'RootFolder', '', NULL)`,
		`INSERT INTO bookmark_nodes (id, kind, name, url, parent_id) VALUES ('f2', 'folder', 'SubFolder', '', 'f1')`,
		`INSERT INTO bookmark_nodes (id, kind, name, url, parent_id) VALUES ('bm1', 'bookmark', 'Example', 'https://example.com', 'f2')`,
		`INSERT INTO proxy_sources (id, name, kind) VALUES ('ps1', 'Sub1', 'subscription')`,
		`INSERT INTO proxy_nodes (id, source_id, name, config_json) VALUES ('pn1', 'ps1', 'Node1', '{"type":"socks5"}')`,
		`INSERT INTO instance_proxy_bindings (instance_id, node_id, listen_port) VALUES ('i1', 'pn1', 21001)`,
	}
	for _, stmt := range seedSQL {
		if _, err := db.SQL().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	// 2. Run full Migrate to upgrade 0001 -> 0002.
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("upgrade 0001->0002 failed: %v", err)
	}

	// Verify version == 2, pre-migration backup created, foreign_keys restored to 1.
	ver, err := db.AppliedVersion(ctx)
	if err != nil || ver != 2 {
		t.Fatalf("AppliedVersion = (%d, %v), want (2, nil)", ver, err)
	}
	backups, err := os.ReadDir(backupDir)
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 pre-migration backup, got %d (err=%v)", len(backups), err)
	}
	var fkOn int
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fkOn); err != nil || fkOn != 1 {
		t.Fatalf("PRAGMA foreign_keys after Migrate = (%d, %v), want 1", fkOn, err)
	}

	// Verify preserved & normalized legacy rows.
	var k1, k2, k3 sql.NullString
	if err := db.SQL().QueryRowContext(ctx, `SELECT kernel_id FROM browser_instances WHERE id='i1'`).Scan(&k1); err != nil || !k1.Valid || k1.String != "eb1" {
		t.Fatalf("i1 kernel_id = %+v, err=%v; want eb1", k1, err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT kernel_id FROM browser_instances WHERE id='i2'`).Scan(&k2); err != nil || k2.Valid {
		t.Fatalf("i2 empty kernel_id not normalized to NULL: %+v, err=%v", k2, err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT kernel_id FROM browser_instances WHERE id='i3'`).Scan(&k3); err != nil || k3.Valid {
		t.Fatalf("i3 orphaned kernel_id not normalized to NULL: %+v, err=%v", k3, err)
	}
	var nextSeq int
	if err := db.SQL().QueryRowContext(ctx, `SELECT next_seq FROM profile_counter WHERE id=1`).Scan(&nextSeq); err != nil || nextSeq != 7 {
		t.Fatalf("profile_counter.next_seq = %d (err=%v), want 7", nextSeq, err)
	}

	// 3. Enforce external_browsers constraints (D2-P2-1, empty PK/path).
	mustFail := func(label, stmt string) {
		t.Helper()
		if _, err := db.SQL().ExecContext(ctx, stmt); err == nil {
			t.Errorf("expected SQL constraint failure for %s (%s), but succeeded", label, stmt)
		}
	}
	mustFail("external_browsers empty id", `INSERT INTO external_browsers (id, name, executable_path) VALUES ('  ', 'X', 'C:/x.exe')`)
	mustFail("external_browsers empty path", `INSERT INTO external_browsers (id, name, executable_path) VALUES ('eb2', 'X', '  ')`)
	mustFail("external_browsers NOCASE dup path", `INSERT INTO external_browsers (id, name, executable_path) VALUES ('eb2', 'Chrome2', 'c:\browsers\chrome\CHROME.EXE')`)

	// 4. Enforce browser_instances constraints (NOCASE name/user_data_dir, kernel_id FK + ON DELETE RESTRICT).
	mustFail("browser_instances empty id", `INSERT INTO browser_instances (id, name, user_data_dir) VALUES ('', 'N', 'profiles/n')`)
	mustFail("browser_instances NOCASE dup name", `INSERT INTO browser_instances (id, name, user_data_dir) VALUES ('i4', 'WORK', 'profiles/i4')`)
	mustFail("browser_instances NOCASE dup user_data_dir", `INSERT INTO browser_instances (id, name, user_data_dir) VALUES ('i4', 'Unique4', 'PROFILES/WORK')`)
	mustFail("browser_instances nonexistent kernel_id", `INSERT INTO browser_instances (id, name, kernel_id, user_data_dir) VALUES ('i4', 'Unique4', 'missing-eb', 'profiles/i4')`)
	mustFail("external_browsers ON DELETE RESTRICT", `DELETE FROM external_browsers WHERE id = 'eb1'`)

	// 5. Enforce instance_runtime pid > 0 and profile_counter next_seq >= 1.
	mustFail("instance_runtime pid=0", `INSERT INTO instance_runtime (instance_id, pid, process_created_at) VALUES ('i2', 0, 1)`)
	mustFail("instance_runtime pid=-5", `INSERT INTO instance_runtime (instance_id, pid, process_created_at) VALUES ('i2', -5, 1)`)
	mustFail("profile_counter next_seq=0", `UPDATE profile_counter SET next_seq = 0 WHERE id = 1`)

	// 6. Enforce bookmark_nodes constraints & triggers (D2-P2-4).
	mustFail("bookmark_nodes empty id", `INSERT INTO bookmark_nodes (id, kind, name) VALUES ('', 'folder', 'X')`)
	mustFail("bookmark_nodes self parent", `INSERT INTO bookmark_nodes (id, kind, name, parent_id) VALUES ('self1', 'folder', 'Self', 'self1')`)
	mustFail("bookmark_nodes folder with url", `INSERT INTO bookmark_nodes (id, kind, name, url) VALUES ('badf', 'folder', 'F', 'https://x.test')`)
	mustFail("bookmark_nodes insert under bookmark parent", `INSERT INTO bookmark_nodes (id, kind, name, url, parent_id) VALUES ('bm2', 'bookmark', 'Child', 'https://c.test', 'bm1')`)
	mustFail("bookmark_nodes update parent to bookmark", `UPDATE bookmark_nodes SET parent_id = 'bm1' WHERE id = 'f2'`)
	mustFail("bookmark_nodes change folder with children to bookmark", `UPDATE bookmark_nodes SET kind = 'bookmark' WHERE id = 'f1'`)
	// Multi-hop ancestor cycle: f1 -> f2 -> f3, updating f1.parent_id = f3 must abort!
	if _, err := db.SQL().ExecContext(ctx, `INSERT INTO bookmark_nodes (id, kind, name, parent_id) VALUES ('f3', 'folder', 'Deep', 'f2')`); err != nil {
		t.Fatalf("insert f3: %v", err)
	}
	mustFail("bookmark_nodes multi-hop cycle f1->f3", `UPDATE bookmark_nodes SET parent_id = 'f3' WHERE id = 'f1'`)
	// Deleting parent folder cascades cleanly (ON DELETE CASCADE).
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM bookmark_nodes WHERE id = 'f1'`); err != nil {
		t.Fatalf("delete folder f1 cascade: %v", err)
	}
	var remainingBM int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM bookmark_nodes`).Scan(&remainingBM); err != nil || remainingBM != 0 {
		t.Fatalf("bookmark_nodes after folder cascade = %d (err=%v), want 0", remainingBM, err)
	}

	// 7. Enforce proxy_sources / proxy_nodes non-empty PK & name.
	mustFail("proxy_sources empty id", `INSERT INTO proxy_sources (id, name, kind) VALUES ('', 'S', 'file')`)
	mustFail("proxy_sources empty name", `INSERT INTO proxy_sources (id, name, kind) VALUES ('ps2', '  ', 'file')`)
	mustFail("proxy_nodes empty id", `INSERT INTO proxy_nodes (id, source_id, name, config_json) VALUES ('', 'ps1', 'N', '{}')`)
	mustFail("proxy_nodes empty name", `INSERT INTO proxy_nodes (id, source_id, name, config_json) VALUES ('pn2', 'ps1', '', '{}')`)

	// 8. Enforce instance_proxy_bindings ON DELETE SET NULL (D4-P2-5).
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM proxy_nodes WHERE id = 'pn1'`); err != nil {
		t.Fatalf("delete proxy_node pn1: %v", err)
	}
	var boundNode sql.NullString
	var boundPort int
	if err := db.SQL().QueryRowContext(ctx, `SELECT node_id, listen_port FROM instance_proxy_bindings WHERE instance_id = 'i1'`).Scan(&boundNode, &boundPort); err != nil {
		t.Fatalf("D4-P2-5: binding row vanished after deleting proxy_node: %v", err)
	}
	if boundNode.Valid {
		t.Fatalf("D4-P2-5: expected node_id IS NULL after node delete, got %q", boundNode.String)
	}
	if boundPort != 21001 {
		t.Fatalf("D4-P2-5: expected listen_port=21001 preserved, got %d", boundPort)
	}
}
