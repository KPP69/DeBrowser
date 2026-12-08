-- Performance and case-insensitive uniqueness indexes.
--
-- Additive only: preserves full compatibility with 0001_baseline.sql.

CREATE INDEX IF NOT EXISTS idx_instances_kernel_id
    ON browser_instances (kernel_id);

CREATE INDEX IF NOT EXISTS idx_instances_display_order
    ON browser_instances (sort_order, name, id);

CREATE UNIQUE INDEX IF NOT EXISTS idx_instances_name_nocase
    ON browser_instances (name COLLATE NOCASE);

CREATE UNIQUE INDEX IF NOT EXISTS idx_instances_dir_nocase
    ON browser_instances (user_data_dir COLLATE NOCASE);

CREATE UNIQUE INDEX IF NOT EXISTS idx_external_browsers_path_nocase
    ON external_browsers (executable_path COLLATE NOCASE);

CREATE INDEX IF NOT EXISTS idx_proxy_bindings_node_id
    ON instance_proxy_bindings (node_id);

CREATE INDEX IF NOT EXISTS idx_proxy_nodes_source_created
    ON proxy_nodes (source_id, created_at);

DROP INDEX IF EXISTS idx_proxy_nodes_source;
