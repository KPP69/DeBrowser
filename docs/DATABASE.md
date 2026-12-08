# DeBrowser 数据库设计文档

## 1. 存储引擎与连接模型（`internal/database`）

- **驱动**：`modernc.org/sqlite`（纯 Go，零 CGO 依赖）。
- **打开入口**：`database.OpenWithOptions(path, database.Options{...})`（兼容无参包装 `database.Open(path)`）。
- **读写分离连接池**：
  - **写连接（`db.SQL()`，单连接 `MaxOpenConns=1`）**：启用 `PRAGMA journal_mode=WAL`、`PRAGMA synchronous=FULL`、`PRAGMA foreign_keys=ON`、`PRAGMA busy_timeout=5000`，保证写串行与断电持久性。
  - **只读连接池（`db.Reader()`，默认 `ReaderConns=4`）**：启用 `PRAGMA query_only=ON`、`PRAGMA busy_timeout=5000`，承接 `internal/store` 的只读查询（`s.rq`），避免读请求阻塞在写锁排队上；事务内（`WithTx`）读查询自动路由到当前事务连接。
- **关闭顺序**：`db.Close()` 先关闭只读连接池，再关闭主写连接。

## 2. 迁移与升级安全（`internal/database/migrations/`）

内嵌迁移脚本由 `db.Migrate(ctx)` 按版本号顺序在事务内执行，并在 `schema_migrations` 表中记录已应用版本：

1. **`0001_init.sql`**：初始化全部核心业务表与基础约束。
2. **`0002_perf_indexes.sql`**：补充查询索引与 Windows 大小写不敏感唯一约束：
   - `idx_instances_kernel_id` ON `browser_instances (kernel_id)`
   - `idx_instances_display_order` ON `browser_instances (sort_order, name, id)`
   - `idx_instances_name_nocase`（UNIQUE）ON `browser_instances (name COLLATE NOCASE)`
   - `idx_instances_dir_nocase`（UNIQUE）ON `browser_instances (user_data_dir COLLATE NOCASE)`
   - `idx_external_browsers_path_nocase`（UNIQUE）ON `external_browsers (executable_path COLLATE NOCASE)`
   - `idx_proxy_bindings_node_id` ON `instance_proxy_bindings (node_id)`
   - `idx_proxy_nodes_source_created` ON `proxy_nodes (source_id, created_at)`
   - 清理冗余旧索引 `DROP INDEX IF EXISTS idx_proxy_nodes_source`

非空数据库发生版本升级前，迁移器自动执行 `VACUUM INTO` 生成升级前备份并对库执行 `PRAGMA integrity_check`，校验通过后再决定清理或留存备份。

## 3. 核心表结构总览

| 表名 | 用途 | 关键字段与约束 |
| :--- | :--- | :--- |
| `schema_migrations` | 迁移版本记录 | `version PRIMARY KEY`, `applied_at` |
| `external_browsers` | 手动登记的外部浏览器内核 | `id PRIMARY KEY`, `name`, `executable_path`（大小写不敏感唯一索引）, `created_at`, `updated_at` |
| `browser_instances` | 浏览器实例元数据 | `id PRIMARY KEY`, `name`（大小写不敏感唯一）, `user_data_dir`（相对路径 `profiles/<folder>`，大小写不敏感唯一）, `kernel_id`, `start_url`, `status`, `sort_order`, `created_at`, `updated_at` |
| `instance_runtime` | 已启动实例的进程身份凭证 | `instance_id PRIMARY KEY`（外键级联删除）, `pid`, `process_created_at`, `platform`, `executable_path`, `user_data_dir`（相对路径 `profiles/<folder>`，与 `browser_instances.user_data_dir` 一致）, `started_at` |
| `bookmark_library` | 本地集中书签库树节点 | `id PRIMARY KEY`, `parent_id`（可空，根为 NULL）, `kind`（`folder`/`bookmark`）, `name`, `url`, `sort_order`, `created_at`, `updated_at` |
| `proxy_sources` | 导入的代理订阅/本地文件源 | `id PRIMARY KEY`, `name`, `kind`（`subscription`/`file`）, `url`, `created_at`, `updated_at` |
| `proxy_nodes` | 解析后的代理节点定义 | `id PRIMARY KEY`, `source_id`（外键级联删除）, `name`, `config_json`（完整节点定义，序列化时不暴露给前端）, `created_at` |
| `instance_proxy_bindings` | 实例到代理节点与监听端口的绑定 | `instance_id PRIMARY KEY`（外键级联删除）, `node_id`（外键级联删除）, `listen_port UNIQUE`, `created_at`, `updated_at` |

## 4. 关键数据不变量

- **相对路径存储**：`browser_instances.user_data_dir` 与 `instance_runtime.user_data_dir` 始终存储相对路径 `profiles/<folder>`，保证整个便携文件夹移动位置后数据库仍完全有效。
- **引用完整性**：`PRAGMA foreign_keys=ON` 强制开启；删除实例自动级联清理 `instance_runtime` 与 `instance_proxy_bindings`；删除代理源自动级联清理 `proxy_nodes` 与关联绑定；删除浏览器内核登记前在事务中校验 `CountInstancesByKernelID == 0`。
- **高效计数**：`DataService.GetDataView` 使用 `Store.CountInstances`（`SELECT COUNT(*) FROM browser_instances`）替代全表扫描。
