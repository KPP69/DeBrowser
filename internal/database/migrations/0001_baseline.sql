-- DeBrowser baseline schema.
--
-- This is the initial schema of the first formal release. It contains
-- only the tables the product uses. New migrations are appended after
-- this baseline.
--
-- SQLite pragmas (WAL, synchronous=FULL, foreign_keys, busy_timeout)
-- and schema_migrations are managed by internal/database.

CREATE TABLE browser_instances (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    kernel_id       TEXT NOT NULL DEFAULT '',
    kernel_name     TEXT NOT NULL DEFAULT '',
    kernel_version  TEXT NOT NULL DEFAULT '',
    user_data_dir   TEXT NOT NULL UNIQUE,
    status          TEXT NOT NULL DEFAULT 'stopped'
                    CHECK (status IN ('stopped', 'running', 'error')),
    start_url       TEXT NOT NULL DEFAULT '',
    sort_order      INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX idx_instances_status ON browser_instances (status);

CREATE TABLE external_browsers (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    executable_path TEXT NOT NULL,
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX idx_external_browsers_path
    ON external_browsers (executable_path);

CREATE TABLE bookmark_nodes (
    id         TEXT PRIMARY KEY,
    kind       TEXT NOT NULL CHECK (kind IN ('bookmark', 'folder')),
    name       TEXT NOT NULL,
    url        TEXT NOT NULL DEFAULT '',
    parent_id  TEXT REFERENCES bookmark_nodes (id),
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX idx_bookmark_nodes_parent_order
    ON bookmark_nodes (parent_id, sort_order, created_at);

CREATE TABLE instance_runtime (
    instance_id        TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE,
    pid                INTEGER NOT NULL,
    process_created_at INTEGER NOT NULL,
    platform           TEXT NOT NULL DEFAULT '',
    executable_path    TEXT NOT NULL DEFAULT '',
    user_data_dir      TEXT NOT NULL DEFAULT '',
    started_at         TEXT NOT NULL DEFAULT ''
);

CREATE TABLE profile_counter (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    next_seq INTEGER NOT NULL
);

INSERT INTO profile_counter (id, next_seq) VALUES (1, 1);

CREATE TABLE proxy_sources (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL,
    kind             TEXT NOT NULL CHECK (kind IN ('subscription', 'file')),
    subscription_url TEXT NOT NULL DEFAULT '',
    file_name        TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE proxy_nodes (
    id          TEXT PRIMARY KEY,
    source_id   TEXT NOT NULL REFERENCES proxy_sources (id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    config_json TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (source_id, name)
);

CREATE INDEX idx_proxy_nodes_source ON proxy_nodes (source_id, name);

CREATE TABLE instance_proxy_bindings (
    instance_id TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE,
    node_id     TEXT NOT NULL REFERENCES proxy_nodes (id) ON DELETE CASCADE,
    listen_port INTEGER NOT NULL UNIQUE CHECK (listen_port BETWEEN 1024 AND 65535),
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
