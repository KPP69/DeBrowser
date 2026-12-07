# 数据库文档

本文档描述 DeBrowser 的 SQLite 数据库配置、迁移与备份机制、当前 Schema（`0001_baseline.sql`）以及仓储层访问约束，严格对应 `refactor/debrowser-100x` 当前代码。

## 1. 引擎与连接配置

实现位于 `internal/database/database.go`，驱动为纯 Go 实现的 `modernc.org/sqlite v1.62.0`（无需 CGO）。

- **唯一打开入口**：`database.OpenWithOptions(path string, opts OpenOptions)`（历史无参包装已移除）。
- **读写分离连接池**：写连接（`db.SQL()`）严格保持 `SetMaxOpenConns(1)` + `WAL` + `synchronous=FULL` + `foreign_keys=1`；读连接池（`db.ReadSQL()`）以 `query_only=1`、`mmap_size=64MB`、`cache_size=-32000` 打开并设置 `SetMaxOpenConns(4)`，`Store` 层所有事务外只读查询自动路由至读池，写操作与 `WithTx` 事务内读写严格走写连接/事务连接。
- **固定 PRAGMA**：
  - `PRAGMA journal_mode = WAL;`
  - `PRAGMA synchronous = FULL;`
  - `PRAGMA foreign_keys = ON;`
  - `PRAGMA busy_timeout = 5000;`

## 2. 迁移与安全备份机制

- **迁移元数据表**：`schema_migrations`（由 `internal/database` 自动建表并维护已应用版本）。
- **迁移脚本位置**：`internal/database/migrations/`，通过 `//go:embed` 编入二进制。当前包含：
  - `0001_baseline.sql`：8 张业务基线表与基础索引。
  - `0002_perf_indexes.sql`：高频查询与关联复合索引（`idx_instances_kernel_id`、`idx_instances_sort_created`、`idx_proxy_bindings_node_id`、`idx_proxy_nodes_source_created`）。
- **升级前强制备份与完整性校验**：
  - 当检测到存在待执行的迁移脚本且目标数据库非新建时，先使用 `VACUUM INTO` 生成一致性快照备份，再执行 `PRAGMA integrity_check` 校验。
  - 只有备份与校验通过后才在事务中按版本号顺序执行迁移，确保升级失败可回滚且有可用备份。

## 3. 业务表结构（`0001_baseline.sql`）

当前数据库共包含 **8 张业务表** + **1 张迁移记录表（`schema_migrations`）**。

### 3.1 `browser_instances`（浏览器实例）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY` | 实例唯一 ID |
| `name` | `TEXT NOT NULL UNIQUE` | 实例名称（全局唯一） |
| `kernel_id` | `TEXT NOT NULL DEFAULT ''` | 关联的外部浏览器内核 ID |
| `kernel_name` | `TEXT NOT NULL DEFAULT ''` | 内核名称冗余快照 |
| `kernel_version` | `TEXT NOT NULL DEFAULT ''` | 内核版本冗余快照 |
| `user_data_dir` | `TEXT NOT NULL UNIQUE` | Profile 目录路径（全局唯一） |
| `status` | `TEXT NOT NULL DEFAULT 'stopped' CHECK (status IN ('stopped', 'running', 'error'))` | 持久化状态（内存过渡态 `starting`/`stopping` 不落库） |
| `start_url` | `TEXT NOT NULL DEFAULT ''` | 启动时自动打开的 URL |
| `sort_order` | `INTEGER NOT NULL DEFAULT 0` | 列表展示排序值 |
| `created_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 创建时间（UTC） |
| `updated_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 更新时间（UTC） |

- **索引**：`idx_instances_status (status)`

### 3.2 `instance_runtime`（实例运行态进程快照）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `instance_id` | `TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE` | 关联实例 ID（级联删除） |
| `pid` | `INTEGER NOT NULL` | 浏览器主进程 PID |
| `process_created_at` | `INTEGER NOT NULL` | 进程创建时间戳（防 PID 复用误杀） |
| `platform` | `TEXT NOT NULL DEFAULT ''` | 平台标识 |
| `executable_path` | `TEXT NOT NULL DEFAULT ''` | 启动时使用的内核路径 |
| `user_data_dir` | `TEXT NOT NULL DEFAULT ''` | 启动时使用的 Profile 目录 |
| `started_at` | `TEXT NOT NULL DEFAULT ''` | 启动时间字符串 |

### 3.3 `profile_counter`（Profile 序列计数器）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `INTEGER PRIMARY KEY CHECK (id = 1)` | 单行约束（固定为 `1`） |
| `next_seq` | `INTEGER NOT NULL` | 下一个自动分配的 Profile 序号（初始值为 `1`） |

### 3.4 `external_browsers`（外部浏览器内核注册）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY` | 内核唯一 ID |
| `name` | `TEXT NOT NULL` | 显示名称 |
| `executable_path` | `TEXT NOT NULL` | 可执行文件路径 |
| `created_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 创建时间 |
| `updated_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 更新时间 |

- **唯一索引**：`idx_external_browsers_path ON external_browsers (executable_path)`

### 3.5 `bookmark_nodes`（集中式书签库节点）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY` | 节点 ID |
| `kind` | `TEXT NOT NULL CHECK (kind IN ('bookmark', 'folder'))` | 节点类型：书签或文件夹 |
| `name` | `TEXT NOT NULL` | 标题/名称 |
| `url` | `TEXT NOT NULL DEFAULT ''` | 书签 URL（文件夹为空） |
| `parent_id` | `TEXT REFERENCES bookmark_nodes (id)` | 父节点 ID（根节点为 `NULL`） |
| `sort_order` | `INTEGER NOT NULL DEFAULT 0` | 同级排序值 |
| `created_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 创建时间 |
| `updated_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 更新时间 |

- **索引**：`idx_bookmark_nodes_parent_order (parent_id, sort_order, created_at)`

### 3.6 `proxy_sources`（代理源）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY` | 代理源 ID |
| `name` | `TEXT NOT NULL` | 代理源名称 |
| `kind` | `TEXT NOT NULL CHECK (kind IN ('subscription', 'file'))` | 类型：订阅 URL 或本地文件 |
| `subscription_url` | `TEXT NOT NULL DEFAULT ''` | 订阅地址（文件源为空） |
| `file_name` | `TEXT NOT NULL DEFAULT ''` | 导入文件名（订阅源为空） |
| `created_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 创建时间 |
| `updated_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 更新时间 |

### 3.7 `proxy_nodes`（代理节点）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY` | 节点 ID |
| `source_id` | `TEXT NOT NULL REFERENCES proxy_sources (id) ON DELETE CASCADE` | 所属代理源（删除源时级联删除节点） |
| `name` | `TEXT NOT NULL` | 节点名称（同源下唯一：`UNIQUE (source_id, name)`） |
| `config_json` | `TEXT NOT NULL` | 序列化后的 mihomo 节点配置 JSON |
| `created_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 创建时间 |

- **索引**：`idx_proxy_nodes_source (source_id, name)`

### 3.8 `instance_proxy_bindings`（实例代理绑定）

| 列名 | 类型与约束 | 说明 |
| --- | --- | --- |
| `instance_id` | `TEXT PRIMARY KEY REFERENCES browser_instances (id) ON DELETE CASCADE` | 绑定实例 ID（每实例至多一条绑定，删除实例级联清理） |
| `node_id` | `TEXT NOT NULL REFERENCES proxy_nodes (id) ON DELETE CASCADE` | 绑定代理节点 ID（删除节点级联清理） |
| `listen_port` | `INTEGER NOT NULL UNIQUE CHECK (listen_port BETWEEN 1024 AND 65535)` | 独占本地监听端口 |
| `created_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 创建时间 |
| `updated_at` | `TEXT NOT NULL DEFAULT (datetime('now'))` | 更新时间 |

## 4. 关系与级联删除图

```text
browser_instances (id)
  ├── 1:0..1 ──▶ instance_runtime (instance_id)          [ON DELETE CASCADE]
  └── 1:0..1 ──▶ instance_proxy_bindings (instance_id)   [ON DELETE CASCADE]

proxy_sources (id)
  └── 1:N    ──▶ proxy_nodes (source_id)                 [ON DELETE CASCADE]
                    └── 1:N ──▶ instance_proxy_bindings (node_id) [ON DELETE CASCADE]

bookmark_nodes (id) ── self-ref ──▶ bookmark_nodes (parent_id)
external_browsers (id)          (逻辑关联 browser_instances.kernel_id，删除时由事务清理)
profile_counter (id = 1)        (独立单行序列)
```

## 5. 仓储层（`internal/store`）关键约定

1. **状态字段职责隔离**：`store.UpdateInstance` 仅更新实例元信息，**绝不写入 `status`**；实例运行状态变更统一通过专用状态更新接口完成，避免编辑表单与后台进程退出回调相互覆盖。
2. **多步写操作事务化**：跨表或多步校验写入（如 `BrowserService.RemoveBrowserRegistration`、`BookmarkService.updateLibraryNode`、代理源刷新替换节点等）统一通过 `Store.WithTx` 执行，保证原子性。
3. **迁移追加原则**：`0001_baseline.sql` 作为基线不可破坏性修改；后续 Schema 或索引演进须按 `0002_*.sql`、`0003_*.sql` 顺序追加新迁移文件，并补充 `internal/database` 与 `internal/store` 测试。
