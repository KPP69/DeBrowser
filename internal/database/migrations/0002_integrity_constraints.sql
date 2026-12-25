-- DeBrowser integrity constraints & fail-closed proxy binding migration.
--
-- Upgrades both fresh and populated 0001_baseline databases:
-- 1. Enforces non-empty primary keys and names, positive PID, next_seq >= 1.
-- 2. Enforces COLLATE NOCASE uniqueness on Windows paths and instance names.
-- 3. Enforces nullable browser_instances.kernel_id FK (ON DELETE RESTRICT).
-- 4. Enforces bookmark_nodes folder-parent, no-self/ancestor-cycle triggers,
--    folder-empty-url check, and ON DELETE CASCADE.
-- 5. Changes instance_proxy_bindings.node_id to nullable ON DELETE SET NULL
--    so vanishing proxy nodes fail closed ("invalid node") instead of silently
--    deleting bindings and falling back to direct traffic.

-- 1. external_browsers
CREATE TABLE external_browsers_new (
    id              TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    name            TEXT NOT NULL CHECK (length(trim(name)) > 0),
    executable_path TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (length(trim(executable_path)) > 0),
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO external_browsers_new (id, name, executable_path, created_at, updated_at)
SELECT id, name, executable_path, created_at, updated_at
FROM external_browsers;

DROP TABLE external_browsers;
ALTER TABLE external_browsers_new RENAME TO external_browsers;

-- 2. browser_instances
CREATE TABLE browser_instances_new (
    id              TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    name            TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (length(trim(name)) > 0),
    kernel_id       TEXT REFERENCES external_browsers (id) ON DELETE RESTRICT
                    CHECK (kernel_id IS NULL OR length(trim(kernel_id)) > 0),
    kernel_name     TEXT NOT NULL DEFAULT '',
    kernel_version  TEXT NOT NULL DEFAULT '',
    user_data_dir   TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (length(trim(user_data_dir)) > 0),
    status          TEXT NOT NULL DEFAULT 'stopped'
                    CHECK (status IN ('stopped', 'running', 'error')),
    start_url       TEXT NOT NULL DEFAULT '',
    sort_order      INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO browser_instances_new (
    id, name, kernel_id, kernel_name, kernel_version, user_data_dir,
    status, start_url, sort_order, created_at, updated_at
)
SELECT
    id,
    name,
    CASE
        WHEN kernel_id IS NULL OR length(trim(kernel_id)) = 0 THEN NULL
        WHEN EXISTS (SELECT 1 FROM external_browsers eb WHERE eb.id = browser_instances.kernel_id) THEN kernel_id
        ELSE NULL
    END,
    kernel_name,
    kernel_version,
    user_data_dir,
    status,
    start_url,
    sort_order,
    created_at,
    updated_at
FROM browser_instances;

DROP TABLE browser_instances;
ALTER TABLE browser_instances_new RENAME TO browser_instances;

CREATE INDEX idx_instances_status ON browser_instances (status);
CREATE INDEX idx_instances_kernel_id ON browser_instances (kernel_id);

-- 3. instance_runtime
CREATE TABLE instance_runtime_new (
    instance_id        TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE,
    pid                INTEGER NOT NULL CHECK (pid > 0),
    process_created_at INTEGER NOT NULL,
    platform           TEXT NOT NULL DEFAULT '',
    executable_path    TEXT NOT NULL DEFAULT '',
    user_data_dir      TEXT NOT NULL DEFAULT '',
    started_at         TEXT NOT NULL DEFAULT ''
);

INSERT INTO instance_runtime_new (
    instance_id, pid, process_created_at, platform, executable_path, user_data_dir, started_at
)
SELECT instance_id, pid, process_created_at, platform, executable_path, user_data_dir, started_at
FROM instance_runtime
WHERE pid > 0;

DROP TABLE instance_runtime;
ALTER TABLE instance_runtime_new RENAME TO instance_runtime;

-- 4. profile_counter
CREATE TABLE profile_counter_new (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    next_seq INTEGER NOT NULL CHECK (next_seq >= 1)
);

INSERT INTO profile_counter_new (id, next_seq)
SELECT id, CASE WHEN next_seq < 1 THEN 1 ELSE next_seq END
FROM profile_counter;

DROP TABLE profile_counter;
ALTER TABLE profile_counter_new RENAME TO profile_counter;

-- 5. bookmark_nodes
CREATE TABLE bookmark_nodes_new (
    id         TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    kind       TEXT NOT NULL CHECK (kind IN ('bookmark', 'folder')),
    name       TEXT NOT NULL,
    url        TEXT NOT NULL DEFAULT '',
    parent_id  TEXT REFERENCES bookmark_nodes_new (id) ON DELETE CASCADE,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    CHECK (parent_id IS NULL OR parent_id <> id),
    CHECK (kind <> 'folder' OR url = '')
);

INSERT INTO bookmark_nodes_new (
    id, kind, name, url, parent_id, sort_order, created_at, updated_at
)
SELECT
    id,
    kind,
    name,
    CASE WHEN kind = 'folder' THEN '' ELSE url END,
    CASE WHEN parent_id = id THEN NULL ELSE parent_id END,
    sort_order,
    created_at,
    updated_at
FROM bookmark_nodes;

DROP TABLE bookmark_nodes;
ALTER TABLE bookmark_nodes_new RENAME TO bookmark_nodes;

CREATE INDEX idx_bookmark_nodes_parent_order
    ON bookmark_nodes (parent_id, sort_order, created_at);

CREATE TRIGGER trg_bookmark_nodes_parent_folder_insert
BEFORE INSERT ON bookmark_nodes
WHEN NEW.parent_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'bookmark parent must be a folder')
    WHERE NOT EXISTS (
        SELECT 1 FROM bookmark_nodes WHERE id = NEW.parent_id AND kind = 'folder'
    );
END;

CREATE TRIGGER trg_bookmark_nodes_parent_folder_update
BEFORE UPDATE OF parent_id, kind ON bookmark_nodes
BEGIN
    SELECT RAISE(ABORT, 'bookmark parent must be a folder')
    WHERE NEW.parent_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM bookmark_nodes WHERE id = NEW.parent_id AND kind = 'folder'
      );
    SELECT RAISE(ABORT, 'bookmark folder with children cannot change kind')
    WHERE NEW.kind <> 'folder'
      AND EXISTS (
          SELECT 1 FROM bookmark_nodes WHERE parent_id = NEW.id
      );
    SELECT RAISE(ABORT, 'bookmark cycle detected')
    WHERE NEW.parent_id IS NOT NULL
      AND EXISTS (
          WITH RECURSIVE ancestors(aid) AS (
              SELECT NEW.parent_id
              UNION ALL
              SELECT bn.parent_id
              FROM bookmark_nodes bn
              JOIN ancestors a ON bn.id = a.aid
              WHERE bn.parent_id IS NOT NULL
          )
          SELECT 1 FROM ancestors WHERE aid = NEW.id
      );
END;

-- 6. proxy_sources
CREATE TABLE proxy_sources_new (
    id               TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    name             TEXT NOT NULL CHECK (length(trim(name)) > 0),
    kind             TEXT NOT NULL CHECK (kind IN ('subscription', 'file')),
    subscription_url TEXT NOT NULL DEFAULT '',
    file_name        TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO proxy_sources_new (
    id, name, kind, subscription_url, file_name, created_at, updated_at
)
SELECT id, name, kind, subscription_url, file_name, created_at, updated_at
FROM proxy_sources;

DROP TABLE proxy_sources;
ALTER TABLE proxy_sources_new RENAME TO proxy_sources;

-- 7. proxy_nodes
CREATE TABLE proxy_nodes_new (
    id          TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    source_id   TEXT NOT NULL REFERENCES proxy_sources (id) ON DELETE CASCADE,
    name        TEXT NOT NULL CHECK (length(trim(name)) > 0),
    config_json TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (source_id, name)
);

INSERT INTO proxy_nodes_new (id, source_id, name, config_json, created_at)
SELECT id, source_id, name, config_json, created_at
FROM proxy_nodes;

DROP TABLE proxy_nodes;
ALTER TABLE proxy_nodes_new RENAME TO proxy_nodes;

CREATE INDEX idx_proxy_nodes_source ON proxy_nodes (source_id, name);

-- 8. instance_proxy_bindings
CREATE TABLE instance_proxy_bindings_new (
    instance_id TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE,
    node_id     TEXT REFERENCES proxy_nodes (id) ON DELETE SET NULL
                CHECK (node_id IS NULL OR length(trim(node_id)) > 0),
    listen_port INTEGER NOT NULL UNIQUE CHECK (listen_port BETWEEN 1024 AND 65535),
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO instance_proxy_bindings_new (
    instance_id, node_id, listen_port, created_at, updated_at
)
SELECT
    instance_id,
    CASE
        WHEN node_id IS NULL OR length(trim(node_id)) = 0 THEN NULL
        WHEN EXISTS (SELECT 1 FROM proxy_nodes pn WHERE pn.id = instance_proxy_bindings.node_id) THEN node_id
        ELSE NULL
    END,
    listen_port,
    created_at,
    updated_at
FROM instance_proxy_bindings;

DROP TABLE instance_proxy_bindings;
ALTER TABLE instance_proxy_bindings_new RENAME TO instance_proxy_bindings;

CREATE INDEX idx_proxy_bindings_node_id ON instance_proxy_bindings (node_id);
