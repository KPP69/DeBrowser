package store

import (
	"context"
	"fmt"

	"github.com/KPP69/DeBrowser/internal/model"
)

const runtimeColumns = `instance_id, pid, process_created_at, platform, executable_path, user_data_dir, started_at`

func scanRuntime(row rowScanner) (model.InstanceRuntime, error) {
	var rt model.InstanceRuntime
	err := row.Scan(&rt.InstanceID, &rt.PID, &rt.ProcessCreatedAt, &rt.Platform,
		&rt.ExecutablePath, &rt.UserDataDir, &rt.StartedAt)
	return rt, err
}

// UpsertInstanceRuntime records (or replaces) the process identity
// of an instance's launched browser main process.
func (s *Store) UpsertInstanceRuntime(ctx context.Context, rt model.InstanceRuntime) error {
	return execWrap(ctx, s.q, "upsert instance runtime", `INSERT INTO instance_runtime
		(`+runtimeColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET
			pid = excluded.pid,
			process_created_at = excluded.process_created_at,
			platform = excluded.platform,
			executable_path = excluded.executable_path,
			user_data_dir = excluded.user_data_dir,
			started_at = excluded.started_at`,
		rt.InstanceID, rt.PID, rt.ProcessCreatedAt, rt.Platform,
		rt.ExecutablePath, rt.UserDataDir, rt.StartedAt)
}

// GetInstanceRuntime returns the runtime record of one instance, or ErrNotFound.
func (s *Store) GetInstanceRuntime(ctx context.Context, instanceID string) (model.InstanceRuntime, error) {
	return queryOne(ctx, s.q, "scan instance runtime", scanRuntime,
		`SELECT `+runtimeColumns+` FROM instance_runtime WHERE instance_id = ?`, instanceID)
}

// ListInstanceRuntimes returns every runtime record.
func (s *Store) ListInstanceRuntimes(ctx context.Context) ([]model.InstanceRuntime, error) {
	return queryList(ctx, s.q, "list instance runtimes", scanRuntime,
		`SELECT `+runtimeColumns+` FROM instance_runtime`)
}

// DeleteInstanceRuntime removes an instance's runtime record (missing is not an error).
func (s *Store) DeleteInstanceRuntime(ctx context.Context, instanceID string) error {
	return execWrap(ctx, s.q, "delete instance runtime",
		`DELETE FROM instance_runtime WHERE instance_id = ?`, instanceID)
}

func (s *Store) nextProfileSeq(ctx context.Context) (int, error) {
	var seq int
	if err := s.q.QueryRowContext(ctx, `SELECT next_seq FROM profile_counter WHERE id = 1`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: read profile counter: %w", err)
	}
	if err := execWrap(ctx, s.q, "advance profile counter",
		`UPDATE profile_counter SET next_seq = ? WHERE id = 1`, seq+1); err != nil {
		return 0, err
	}
	return seq, nil
}

// NextProfileSeq atomically consumes and returns the next default
// instance-file sequence number (monotonic, never reused). Safe to call
// either standalone or inside an existing WithTx transaction.
func (s *Store) NextProfileSeq(ctx context.Context) (int, error) {
	if s.tx {
		return s.nextProfileSeq(ctx)
	}
	var seq int
	err := s.WithTx(ctx, func(tx *Store) error {
		var err error
		seq, err = tx.nextProfileSeq(ctx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return seq, nil
}

// CountInstancesByName counts instances carrying name (ASCII case-insensitive),
// excluding excludeID.
func (s *Store) CountInstancesByName(ctx context.Context, name, excludeID string) (int, error) {
	return s.countQuery(ctx, "count instances by name",
		`SELECT COUNT(*) FROM browser_instances WHERE name = ? COLLATE NOCASE AND id <> ?`, name, excludeID)
}

// ListInstanceUserDataDirs returns the stored user_data_dir of every instance.
func (s *Store) ListInstanceUserDataDirs(ctx context.Context) ([]string, error) {
	return queryList(ctx, s.q, "list instance user data dirs", func(r rowScanner) (string, error) {
		var dir string
		return dir, r.Scan(&dir)
	}, `SELECT user_data_dir FROM browser_instances`)
}
