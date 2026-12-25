package store

import (
	"context"

	"github.com/KPP69/DeBrowser/internal/model"
)

const externalBrowserColumns = `id, name, executable_path, created_at, updated_at`

func scanExternalBrowser(row rowScanner) (model.ExternalBrowser, error) {
	var b model.ExternalBrowser
	err := row.Scan(&b.ID, &b.Name, &b.ExecutablePath, &b.CreatedAt, &b.UpdatedAt)
	return b, err
}

// CreateExternalBrowser inserts one manual browser registration.
func (s *Store) CreateExternalBrowser(ctx context.Context, b model.ExternalBrowser) (model.ExternalBrowser, error) {
	id, err := ensureID(b.ID)
	if err != nil {
		return model.ExternalBrowser{}, err
	}
	b.ID = id
	if err := execWrap(ctx, s.q, "create external browser",
		`INSERT INTO external_browsers (id, name, executable_path) VALUES (?, ?, ?)`,
		b.ID, b.Name, b.ExecutablePath); err != nil {
		return model.ExternalBrowser{}, err
	}
	return s.GetExternalBrowser(ctx, b.ID)
}

// EnsureExternalBrowserByPath idempotently registers b.ExecutablePath using
// INSERT ... ON CONFLICT(executable_path) DO NOTHING and returns the persisted
// registration (either newly created or the existing case-insensitive match).
func (s *Store) EnsureExternalBrowserByPath(ctx context.Context, b model.ExternalBrowser) (model.ExternalBrowser, error) {
	id, err := ensureID(b.ID)
	if err != nil {
		return model.ExternalBrowser{}, err
	}
	b.ID = id
	if err := execWrap(ctx, s.q, "ensure external browser",
		`INSERT INTO external_browsers (id, name, executable_path) VALUES (?, ?, ?)
		 ON CONFLICT(executable_path) DO NOTHING`,
		b.ID, b.Name, b.ExecutablePath); err != nil {
		return model.ExternalBrowser{}, err
	}
	return s.GetExternalBrowserByPath(ctx, b.ExecutablePath)
}

// GetExternalBrowser returns one registration by ID.
func (s *Store) GetExternalBrowser(ctx context.Context, id string) (model.ExternalBrowser, error) {
	return queryOne(ctx, s.q, "scan external browser", scanExternalBrowser,
		`SELECT `+externalBrowserColumns+` FROM external_browsers WHERE id = ?`, id)
}

// GetExternalBrowserByPath returns the registration for one executable path, or ErrNotFound.
func (s *Store) GetExternalBrowserByPath(ctx context.Context, path string) (model.ExternalBrowser, error) {
	return queryOne(ctx, s.q, "scan external browser", scanExternalBrowser,
		`SELECT `+externalBrowserColumns+` FROM external_browsers WHERE executable_path = ?`, path)
}

// ListExternalBrowsers returns every manual registration in insertion order.
func (s *Store) ListExternalBrowsers(ctx context.Context) ([]model.ExternalBrowser, error) {
	return queryList(ctx, s.q, "list external browsers", scanExternalBrowser,
		`SELECT `+externalBrowserColumns+` FROM external_browsers ORDER BY created_at, name`)
}

// UpdateExternalBrowserPath records a re-selected path and derived display name.
func (s *Store) UpdateExternalBrowserPath(ctx context.Context, id, name, path string) error {
	return execAffected(ctx, s.q, "update external browser",
		`UPDATE external_browsers SET name = ?, executable_path = ?, updated_at = datetime('now') WHERE id = ?`,
		name, path, id)
}

// DeleteExternalBrowser removes one registration row (never touches the file).
func (s *Store) DeleteExternalBrowser(ctx context.Context, id string) error {
	return execAffected(ctx, s.q, "delete external browser",
		`DELETE FROM external_browsers WHERE id = ?`, id)
}
