package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/KPP69/DeBrowser/internal/model"
)

const instanceColumns = `id, name, kernel_id, kernel_name, kernel_version, user_data_dir, status, start_url, sort_order, created_at, updated_at`

func scanInstance(row rowScanner) (model.Instance, error) {
	var (
		in       model.Instance
		kernelID sql.NullString
		status   string
	)
	if err := row.Scan(&in.ID, &in.Name, &kernelID, &in.KernelName,
		&in.KernelVersion, &in.UserDataDir, &status,
		&in.StartURL, &in.SortOrder, &in.CreatedAt, &in.UpdatedAt); err != nil {
		return model.Instance{}, err
	}
	if kernelID.Valid {
		in.KernelID = kernelID.String
	}
	in.Status = model.InstanceStatus(status)
	return in, nil
}

// CreateInstance inserts a new browser instance, generating its ID
// when empty. Status defaults to stopped.
func (s *Store) CreateInstance(ctx context.Context, in model.Instance) (model.Instance, error) {
	id, err := ensureID(in.ID)
	if err != nil {
		return model.Instance{}, err
	}
	in.ID = id
	if in.Status == "" {
		in.Status = model.StatusStopped
	}
	if err := execWrap(ctx, s.q, "create instance", `INSERT INTO browser_instances
		(id, name, kernel_id, kernel_name, kernel_version, user_data_dir,
		 status, start_url, sort_order)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.Name, nullEmptyStr(in.KernelID), in.KernelName, in.KernelVersion,
		in.UserDataDir, string(in.Status), in.StartURL, in.SortOrder); err != nil {
		return model.Instance{}, err
	}
	return s.GetInstance(ctx, in.ID)
}

// GetInstance returns one instance by ID, or ErrNotFound.
func (s *Store) GetInstance(ctx context.Context, id string) (model.Instance, error) {
	return queryOne(ctx, s.q, "get instance", scanInstance,
		`SELECT `+instanceColumns+` FROM browser_instances WHERE id = ?`, id)
}

// ListInstances returns all instances in display order.
func (s *Store) ListInstances(ctx context.Context) ([]model.Instance, error) {
	return queryList(ctx, s.q, "list instances", scanInstance,
		`SELECT `+instanceColumns+` FROM browser_instances ORDER BY sort_order, name, id`)
}

// UpdateInstance replaces the editable fields of an instance and
// refreshes its updated_at timestamp.
func (s *Store) UpdateInstance(ctx context.Context, in model.Instance) (model.Instance, error) {
	if err := execAffected(ctx, s.q, "update instance", `UPDATE browser_instances SET
		name = ?, kernel_id = ?, kernel_name = ?, kernel_version = ?,
		user_data_dir = ?, status = ?, start_url = ?,
		sort_order = ?, updated_at = datetime('now')
		WHERE id = ?`,
		in.Name, nullEmptyStr(in.KernelID), in.KernelName, in.KernelVersion,
		in.UserDataDir, string(in.Status), in.StartURL, in.SortOrder, in.ID); err != nil {
		return model.Instance{}, err
	}
	return s.GetInstance(ctx, in.ID)
}

// UpdateInstanceMetadata updates editable metadata fields ONLY and never
// writes the runtime status column, preventing concurrent lifecycle transitions
// (e.g. watchProcess exit) from being clobbered with a stale status.
func (s *Store) UpdateInstanceMetadata(ctx context.Context, in model.Instance) (model.Instance, error) {
	if err := execAffected(ctx, s.q, "update instance metadata", `UPDATE browser_instances SET
		name = ?, kernel_id = ?, kernel_name = ?, kernel_version = ?,
		user_data_dir = ?, start_url = ?,
		sort_order = ?, updated_at = datetime('now')
		WHERE id = ?`,
		in.Name, nullEmptyStr(in.KernelID), in.KernelName, in.KernelVersion,
		in.UserDataDir, in.StartURL, in.SortOrder, in.ID); err != nil {
		return model.Instance{}, err
	}
	return s.GetInstance(ctx, in.ID)
}

// SetInstanceStatus persists a lifecycle state transition.
func (s *Store) SetInstanceStatus(ctx context.Context, id string, status model.InstanceStatus) error {
	return execAffected(ctx, s.q, "set instance status",
		`UPDATE browser_instances SET status = ?, updated_at = datetime('now') WHERE id = ?`,
		string(status), id)
}

// ReconcileInstanceStatuses resets every instance persisted as "running"
// WITHOUT a runtime record back to "stopped" and returns how many rows changed.
func (s *Store) ReconcileInstanceStatuses(ctx context.Context) (int64, error) {
	res, err := s.q.ExecContext(ctx, `UPDATE browser_instances SET
		status = 'stopped', updated_at = datetime('now')
		WHERE status = 'running'
		  AND id NOT IN (SELECT instance_id FROM instance_runtime)`)
	if err != nil {
		return 0, fmt.Errorf("store: reconcile instance statuses: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: reconcile instance statuses: %w", err)
	}
	return n, nil
}

// DeleteInstance removes an instance (bookmarks cascade; profile dir is caller's concern).
func (s *Store) DeleteInstance(ctx context.Context, id string) error {
	return execAffected(ctx, s.q, "delete instance", `DELETE FROM browser_instances WHERE id = ?`, id)
}

// CountInstances returns the total number of browser instances.
func (s *Store) CountInstances(ctx context.Context) (int, error) {
	return s.countQuery(ctx, "count instances", `SELECT COUNT(*) FROM browser_instances`)
}

// CountInstancesByKernelID reports how many instances reference kernelID.
func (s *Store) CountInstancesByKernelID(ctx context.Context, kernelID string) (int, error) {
	return s.countQuery(ctx, "count instances by kernel",
		`SELECT COUNT(*) FROM browser_instances WHERE kernel_id = ?`, kernelID)
}

func (s *Store) countQuery(ctx context.Context, op, query string, args ...any) (int, error) {
	var n int
	if err := s.q.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: %s: %w", op, err)
	}
	return n, nil
}
