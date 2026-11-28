package store

import (
	"context"
	"fmt"
)

// This file backs the vault's guarded cleanup for the current proxy
// source table. The vault deletes a credential only when no row
// references its ref any more.

// SecretRefInUse reports whether any proxy source currently
// references the given credential ref.
func (s *Store) SecretRefInUse(ctx context.Context, ref string) (bool, error) {
	if ref == "" {
		return false, nil
	}
	var n int
	if err := s.q.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM proxy_sources WHERE secret_ref = ?`, ref).Scan(&n); err != nil {
		return false, fmt.Errorf("store: secret ref in use: %w", err)
	}
	return n > 0, nil
}

// AllSecretRefs returns the set of credential refs currently
// referenced by proxy sources 鈥?the live set for vault cleanup.
func (s *Store) AllSecretRefs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.q.QueryContext(ctx,
		`SELECT secret_ref FROM proxy_sources WHERE secret_ref <> ''`)
	if err != nil {
		return nil, fmt.Errorf("store: all secret refs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("store: all secret refs: %w", err)
		}
		out[ref] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: all secret refs: %w", err)
	}
	return out, nil
}
