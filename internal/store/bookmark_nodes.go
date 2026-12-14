package store

import (
	"context"
	"database/sql"

	"github.com/KPP69/DeBrowser/internal/model"
)

const bookmarkNodeColumns = `id, kind, name, url, parent_id, sort_order, created_at, updated_at`

func scanBookmarkNode(row rowScanner) (model.BookmarkNode, error) {
	var (
		n        model.BookmarkNode
		parentID sql.NullString
	)
	if err := row.Scan(&n.ID, &n.Kind, &n.Name, &n.URL, &parentID, &n.SortOrder, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return model.BookmarkNode{}, err
	}
	if parentID.Valid {
		p := parentID.String
		n.ParentID = &p
	}
	return n, nil
}

// CreateBookmarkNode inserts one library node.
func (s *Store) CreateBookmarkNode(ctx context.Context, n model.BookmarkNode) (model.BookmarkNode, error) {
	id, err := ensureID(n.ID)
	if err != nil {
		return model.BookmarkNode{}, err
	}
	n.ID = id
	if err := execWrap(ctx, s.q, "create bookmark node",
		`INSERT INTO bookmark_nodes (id, kind, name, url, parent_id, sort_order) VALUES (?, ?, ?, ?, ?, ?)`,
		n.ID, n.Kind, n.Name, n.URL, nullStr(n.ParentID), n.SortOrder); err != nil {
		return model.BookmarkNode{}, err
	}
	return s.GetBookmarkNode(ctx, n.ID)
}

// GetBookmarkNode returns one library node by ID.
func (s *Store) GetBookmarkNode(ctx context.Context, id string) (model.BookmarkNode, error) {
	return queryOne(ctx, s.q, "get bookmark node", scanBookmarkNode,
		`SELECT `+bookmarkNodeColumns+` FROM bookmark_nodes WHERE id = ?`, id)
}

// ListBookmarkNodes returns every library node in stable tree order.
func (s *Store) ListBookmarkNodes(ctx context.Context) ([]model.BookmarkNode, error) {
	return queryList(ctx, s.q, "list bookmark nodes", scanBookmarkNode,
		`SELECT `+bookmarkNodeColumns+` FROM bookmark_nodes
		 ORDER BY (parent_id IS NOT NULL), parent_id, sort_order, created_at, id`)
}

// UpdateBookmarkNode rewrites a node's editable fields (name, url, parent, sort order).
func (s *Store) UpdateBookmarkNode(ctx context.Context, n model.BookmarkNode) (model.BookmarkNode, error) {
	if err := execAffected(ctx, s.q, "update bookmark node",
		`UPDATE bookmark_nodes SET name = ?, url = ?, parent_id = ?, sort_order = ?, updated_at = datetime('now') WHERE id = ?`,
		n.Name, n.URL, nullStr(n.ParentID), n.SortOrder, n.ID); err != nil {
		return model.BookmarkNode{}, err
	}
	return s.GetBookmarkNode(ctx, n.ID)
}

// DeleteBookmarkNode removes one node row (children must be removed first).
func (s *Store) DeleteBookmarkNode(ctx context.Context, id string) error {
	return execAffected(ctx, s.q, "delete bookmark node",
		`DELETE FROM bookmark_nodes WHERE id = ?`, id)
}
