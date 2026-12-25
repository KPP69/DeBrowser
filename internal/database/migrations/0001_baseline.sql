-- DeBrowser baseline schema.
--
-- This is the initial schema of the first formal release. It contains
-- all 8 product tables, integrity constraints, indexes, and triggers.
-- New migrations are appended after this baseline.
--
-- SQLite pragmas (WAL, synchronous=FULL, foreign_keys, busy_timeout)
-- and schema_migrations are managed by internal/database.

CREATE TABLE external_browsers (
    id              TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    name            TEXT NOT NULL CHECK (length(trim(name)) > 0),
    executable_path TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (length(trim(executable_path)) > 0),
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE browser_instances (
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

CREATE INDEX idx_instances_status ON browser_instances (status);
CREATE INDEX idx_instances_kernel_id ON browser_instances (kernel_id);

CREATE TABLE instance_runtime (
    instance_id        TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE,
    pid                INTEGER NOT NULL CHECK (pid > 0),
    process_created_at INTEGER NOT NULL,
    platform           TEXT NOT NULL DEFAULT '',
    executable_path    TEXT NOT NULL DEFAULT '',
    user_data_dir      TEXT NOT NULL DEFAULT '',
    started_at         TEXT NOT NULL DEFAULT ''
);

CREATE TABLE profile_counter (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    next_seq INTEGER NOT NULL CHECK (next_seq >= 1)
);

INSERT INTO profile_counter (id, next_seq) VALUES (1, 1);

CREATE TABLE bookmark_nodes (
    id         TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    kind       TEXT NOT NULL CHECK (kind IN ('bookmark', 'folder')),
    name       TEXT NOT NULL,
    url        TEXT NOT NULL DEFAULT '',
    parent_id  TEXT REFERENCES bookmark_nodes (id) ON DELETE CASCADE,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    CHECK (parent_id IS NULL OR parent_id <> id),
    CHECK (kind <> 'folder' OR url = '')
);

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
              UNION
              SELECT bn.parent_id
              FROM bookmark_nodes bn
              JOIN ancestors a ON bn.id = a.aid
              WHERE bn.parent_id IS NOT NULL
          )
          SELECT 1 FROM ancestors WHERE aid = NEW.id
      );
END;

CREATE TABLE proxy_sources (
    id               TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    name             TEXT NOT NULL CHECK (length(trim(name)) > 0),
    kind             TEXT NOT NULL CHECK (kind IN ('subscription', 'file')),
    subscription_url TEXT NOT NULL DEFAULT '',
    file_name        TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE proxy_nodes (
    id          TEXT PRIMARY KEY CHECK (length(trim(id)) > 0),
    source_id   TEXT NOT NULL REFERENCES proxy_sources (id) ON DELETE CASCADE,
    name        TEXT NOT NULL CHECK (length(trim(name)) > 0),
    config_json TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (source_id, name)
);

CREATE INDEX idx_proxy_nodes_source ON proxy_nodes (source_id, name);

CREATE TABLE instance_proxy_bindings (
    instance_id TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE,
    node_id     TEXT REFERENCES proxy_nodes (id) ON DELETE SET NULL
                CHECK (node_id IS NULL OR length(trim(node_id)) > 0),
    listen_port INTEGER NOT NULL UNIQUE CHECK (listen_port BETWEEN 1024 AND 65535),
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX idx_proxy_bindings_node_id ON instance_proxy_bindings (node_id);
