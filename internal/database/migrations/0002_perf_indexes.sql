-- Performance indexes for high-frequency lookup and join paths.
--
-- Additive only: preserves full compatibility with 0001_baseline.sql.

CREATE INDEX IF NOT EXISTS idx_instances_kernel_id
    ON browser_instances (kernel_id);

CREATE INDEX IF NOT EXISTS idx_instances_sort_created
    ON browser_instances (sort_order, created_at);

CREATE INDEX IF NOT EXISTS idx_proxy_bindings_node_id
    ON instance_proxy_bindings (node_id);

CREATE INDEX IF NOT EXISTS idx_proxy_nodes_source_created
    ON proxy_nodes (source_id, created_at);
