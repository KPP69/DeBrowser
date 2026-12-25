package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/KPP69/DeBrowser/internal/model"
)

const (
	proxySourceColumns  = `id, name, kind, subscription_url, file_name, created_at, updated_at`
	proxyNodeColumns    = `id, source_id, name, config_json, created_at`
	proxyBindingColumns = `instance_id, node_id, listen_port, created_at, updated_at`
)

// --- Sources ---

func scanProxySource(row rowScanner) (model.ProxySource, error) {
	var src model.ProxySource
	err := row.Scan(&src.ID, &src.Name, &src.Kind, &src.SubscriptionURL, &src.FileName, &src.CreatedAt, &src.UpdatedAt)
	return src, err
}

func (s *Store) CreateProxySource(ctx context.Context, src model.ProxySource) error {
	if strings.TrimSpace(src.ID) == "" {
		return fmt.Errorf("store: create proxy source: empty id")
	}
	return execWrap(ctx, s.q, "create proxy source",
		`INSERT INTO proxy_sources (id, name, kind, subscription_url, file_name) VALUES (?, ?, ?, ?, ?)`,
		src.ID, src.Name, src.Kind, src.SubscriptionURL, src.FileName)
}

func (s *Store) GetProxySource(ctx context.Context, id string) (model.ProxySource, error) {
	return queryOne(ctx, s.q, "get proxy source", scanProxySource,
		`SELECT `+proxySourceColumns+` FROM proxy_sources WHERE id = ?`, id)
}

func (s *Store) ListProxySources(ctx context.Context) ([]model.ProxySource, error) {
	return queryList(ctx, s.q, "list proxy sources", scanProxySource,
		`SELECT `+proxySourceColumns+` FROM proxy_sources ORDER BY created_at, id`)
}

// DeleteProxySource removes the source row; nodes cascade and bound
// instances transition to node_id = NULL (fail-closed invalid node).
func (s *Store) DeleteProxySource(ctx context.Context, id string) error {
	return execAffected(ctx, s.q, "delete proxy source",
		`DELETE FROM proxy_sources WHERE id = ?`, id)
}

// --- Nodes ---

func scanProxyNode(row rowScanner) (model.ProxyNode, error) {
	var n model.ProxyNode
	err := row.Scan(&n.ID, &n.SourceID, &n.Name, &n.ConfigJSON, &n.CreatedAt)
	return n, err
}

func (s *Store) CreateProxyNode(ctx context.Context, n model.ProxyNode) error {
	if strings.TrimSpace(n.ID) == "" {
		return fmt.Errorf("store: create proxy node: empty id")
	}
	return execWrap(ctx, s.q, "create proxy node",
		`INSERT INTO proxy_nodes (id, source_id, name, config_json) VALUES (?, ?, ?, ?)`,
		n.ID, n.SourceID, n.Name, n.ConfigJSON)
}

func (s *Store) GetProxyNode(ctx context.Context, id string) (model.ProxyNode, error) {
	return queryOne(ctx, s.q, "get proxy node", scanProxyNode,
		`SELECT `+proxyNodeColumns+` FROM proxy_nodes WHERE id = ?`, id)
}

func (s *Store) ListProxyNodes(ctx context.Context) ([]model.ProxyNode, error) {
	return queryList(ctx, s.q, "list proxy nodes", scanProxyNode,
		`SELECT `+proxyNodeColumns+` FROM proxy_nodes ORDER BY source_id, name`)
}

// ListProxyNodesOfSource returns one source's nodes ordered by name.
func (s *Store) ListProxyNodesOfSource(ctx context.Context, sourceID string) ([]model.ProxyNode, error) {
	return queryList(ctx, s.q, "list proxy nodes of source", scanProxyNode,
		`SELECT `+proxyNodeColumns+` FROM proxy_nodes WHERE source_id = ? ORDER BY name`, sourceID)
}

// UpdateProxyNodeConfig rewrites one node's stored definition while keeping its ID.
func (s *Store) UpdateProxyNodeConfig(ctx context.Context, id, configJSON string) error {
	return execAffected(ctx, s.q, "update proxy node",
		`UPDATE proxy_nodes SET config_json = ? WHERE id = ?`, configJSON, id)
}

// DeleteProxyNode removes one node (returning ErrNotFound when absent);
// bindings pointing to it transition to node_id = NULL (ON DELETE SET NULL).
func (s *Store) DeleteProxyNode(ctx context.Context, id string) error {
	return execAffected(ctx, s.q, "delete proxy node",
		`DELETE FROM proxy_nodes WHERE id = ?`, id)
}

// --- Bindings ---

func scanProxyBinding(row rowScanner) (model.InstanceProxyBinding, error) {
	var (
		b      model.InstanceProxyBinding
		nodeID sql.NullString
	)
	if err := row.Scan(&b.InstanceID, &nodeID, &b.ListenPort, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return model.InstanceProxyBinding{}, err
	}
	if nodeID.Valid {
		b.NodeID = nodeID.String
	}
	return b, nil
}

func (s *Store) GetProxyBinding(ctx context.Context, instanceID string) (model.InstanceProxyBinding, error) {
	return queryOne(ctx, s.q, "get proxy binding", scanProxyBinding,
		`SELECT `+proxyBindingColumns+` FROM instance_proxy_bindings WHERE instance_id = ?`, instanceID)
}

func (s *Store) ListProxyBindings(ctx context.Context) ([]model.InstanceProxyBinding, error) {
	return queryList(ctx, s.q, "list proxy bindings", scanProxyBinding,
		`SELECT `+proxyBindingColumns+` FROM instance_proxy_bindings ORDER BY listen_port`)
}

// UpsertProxyBinding creates the binding or points an existing binding at a
// new node. Updating an existing binding preserves its listen_port even when
// b.ListenPort == 0 (avoiding CHECK evaluation before ON CONFLICT).
func (s *Store) UpsertProxyBinding(ctx context.Context, b model.InstanceProxyBinding) error {
	nodeID := nullEmptyStr(b.NodeID)
	res, err := s.q.ExecContext(ctx,
		`UPDATE instance_proxy_bindings SET node_id = ?, updated_at = datetime('now') WHERE instance_id = ?`,
		nodeID, b.InstanceID)
	if err != nil {
		return fmt.Errorf("store: upsert proxy binding: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: upsert proxy binding rows affected: %w", err)
	}
	if n > 0 {
		return nil
	}
	return execWrap(ctx, s.q, "upsert proxy binding",
		`INSERT INTO instance_proxy_bindings (instance_id, node_id, listen_port) VALUES (?, ?, ?)
		 ON CONFLICT(instance_id) DO UPDATE SET node_id = excluded.node_id, updated_at = datetime('now')`,
		b.InstanceID, nodeID, b.ListenPort)
}

func (s *Store) DeleteProxyBinding(ctx context.Context, instanceID string) error {
	return execWrap(ctx, s.q, "delete proxy binding",
		`DELETE FROM instance_proxy_bindings WHERE instance_id = ?`, instanceID)
}

// UsedProxyPorts returns every listener port currently held by a binding.
func (s *Store) UsedProxyPorts(ctx context.Context) (map[int]bool, error) {
	ports, err := queryList(ctx, s.q, "used proxy ports", func(r rowScanner) (int, error) {
		var p int
		return p, r.Scan(&p)
	}, `SELECT listen_port FROM instance_proxy_bindings`)
	if err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(ports))
	for _, p := range ports {
		out[p] = true
	}
	return out, nil
}
