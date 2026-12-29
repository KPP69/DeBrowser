# DeBrowser 数据库

本文档记录 DeBrowser 当前实际使用的数据库结构、SQLite 配置、迁移规则与备份机制。系统架构见 [ARCHITECTURE.md](ARCHITECTURE.md)，开发与测试见 [DEVELOPMENT.md](DEVELOPMENT.md)。

## 1. 概览

- 引擎：SQLite，纯 Go 驱动 `modernc.org/sqlite`，不需要 CGO。
- 文件：`data/debrowser.db`（路径由 `internal/paths` 解析，便携边界详见 [ARCHITECTURE.md](ARCHITECTURE.md)）。
- 当前产品实际使用 **8 张表**：`browser_instances`、`external_browsers`、`bookmark_nodes`、`instance_runtime`、`profile_counter`、`proxy_sources`、`proxy_nodes`、`instance_proxy_bindings`。
- 浏览器 Profile 内容（Cookie、历史、书签文件等）永不进入数据库，只保存实例与文件夹的绑定关系。

## 2. SQLite 配置

在 `internal/database/database.go` 中，每个连接设置：

| Pragma | 值 | 原因 |
| --- | --- | --- |
| `journal_mode` | `WAL` | 读者不阻塞写者；崩溃安全 |
| `synchronous` | `FULL` | 低写入率的本地元数据，用少量提交成本换持久性 |
| `foreign_keys` | `1` | SQLite 默认不执行外键，引用完整性依赖它 |
| `busy_timeout` | `5000` | 短暂锁竞争等待而不是立即失败 |

连接池限制为 **1 个打开连接**：SQLite 只有一个写者，单连接保证 pragma 对每条语句生效。

通用约定：

- 主键是应用生成的 UUID（TEXT）。
- 时间戳是 UTC 文本（`datetime('now')`）；更新时由仓储层刷新 `updated_at`。
- 不使用 ORM；核心 SQL 全部在 `internal/store`。
- 多行原子操作通过 `Store.WithTx`，嵌套事务被拒绝。

## 3. 当前表结构

### 3.1 `browser_instances`

每个浏览器实例一行。

| 列 | 说明 |
| --- | --- |
| `id` | 主键，UUID（非空 CHECK） |
| `name` | 实例名，UNIQUE `COLLATE NOCASE`（非空 CHECK） |
| `kernel_id` | 关联的 `external_browsers.id`，可为 NULL（无关联时为 NULL，Go 层映射为空串）；外键 `ON DELETE RESTRICT` |
| `kernel_name` | 关联时的名称快照，用于显示 |
| `kernel_version` | 保留的旧版版本文本，当前不写入新值 |
| `user_data_dir` | 实例文件相对路径，如 `profiles/P-1`；UNIQUE `COLLATE NOCASE`（非空 CHECK），实例与文件夹一对一 |
| `status` | `stopped` / `running` / `error`，由运行时按已核验的进程事实写入 |
| `start_url` | 可选起始页 |
| `sort_order` | 显示顺序 |
| `created_at`、`updated_at` | 时间戳 |

索引：`status`、`kernel_id`（`idx_instances_kernel_id`）；`name` 与 `user_data_dir` 唯一。

`starting` / `stopping` 只是内存过渡状态，不落库；`unknown`（无法确认）也不落库，由“`running` 行 + 未能通过身份核验的 `instance_runtime` 记录”推导。

### 3.2 `external_browsers`

用户手动登记的浏览器路径。

| 列 | 说明 |
| --- | --- |
| `id` | 主键，UUID |
| `name` | 从文件名派生的显示名 |
| `executable_path` | 用户选择的绝对路径，UNIQUE `COLLATE NOCASE`（非空 CHECK） |
| `created_at`、`updated_at` | 时间戳 |

同一路径重复登记返回既有记录；移除登记只删除这一行，被实例引用的登记由服务层拒绝移除。

### 3.3 `bookmark_nodes`

DeBrowser 书签资源库的树。

| 列 | 说明 |
| --- | --- |
| `id` | 主键，UUID |
| `kind` | `bookmark` / `folder`，CHECK |
| `name` | 名称 |
| `url` | 书签 URL；文件夹为空串 |
| `parent_id` | 父节点，NULL 表示根级；外键 → 自身 `ON DELETE CASCADE`；CHECK 禁止自引用，触发器强制父节点必须为 `folder` 且禁止祖先环 |
| `sort_order` | 同级顺序 |
| `created_at`、`updated_at` | 时间戳 |

索引：`(parent_id, sort_order, created_at)`。文件夹 `url = ''`、非自引用、父节点为文件夹、含子节点文件夹禁止变更 `kind` 及防环由表约束与触发器强制；删除父文件夹时由外键 `ON DELETE CASCADE` 级联清理子树。

### 3.4 `instance_runtime`

每个已启动且尚未观察到退出的实例一行，记录浏览器主进程身份。

| 列 | 说明 |
| --- | --- |
| `instance_id` | 主键，外键 → `browser_instances(id)`，`ON DELETE CASCADE` |
| `pid` | 进程 ID，`CHECK (pid > 0)` |
| `process_created_at` | 进程创建时间；PID 会复用，必须与创建时间一起使用 |
| `platform` | 平台 |
| `executable_path` | 可执行路径 |
| `user_data_dir` | 启动时的 Profile 绝对路径 |
| `started_at` | 启动时间 |

进程退出或启动对账证明记录失效时删除。身份无法确认时记录保留，实例推导为 `unknown`。进程跟踪建立失败且退出无法确认时，`process_created_at` 写 0，永远无法完整核验，只用于保持“无法确认”冻结状态。

### 3.5 `profile_counter`

默认 Profile 编号的持久计数器，单行。

| 列 | 说明 |
| --- | --- |
| `id` | 固定为 1，CHECK |
| `next_seq` | 下一个 P-&lt;n&gt; 编号，只增不减，`CHECK (next_seq >= 1)` |

删除实例或文件夹不会回收编号；分配时还会跳过已被绑定或已存在于磁盘的候选名。

### 3.6 `proxy_sources`

导入的代理配置来源。

| 列 | 说明 |
| --- | --- |
| `id` | 主键，UUID |
| `name` | 来源名称 |
| `kind` | `subscription` / `file`，CHECK |
| `subscription_url` | 订阅地址（便携明文存储，敏感字段）；本地文件来源为空 |
| `file_name` | 本地文件来源在 `data/mihomo/sources/` 中副本的文件名；订阅来源为空 |
| `created_at`、`updated_at` | 时间戳 |

### 3.7 `proxy_nodes`

从来源解析出的节点。

| 列 | 说明 |
| --- | --- |
| `id` | 主键，UUID |
| `source_id` | 外键 → `proxy_sources(id)`，`ON DELETE CASCADE` |
| `name` | 节点名 |
| `config_json` | 节点完整定义（便携明文 JSON 存储，敏感字段） |
| `created_at` | 时间戳 |

`UNIQUE(source_id, name)`；索引 `(source_id, name)`。不同来源的同名节点是不同行。节点身份就是行本身。

### 3.8 `instance_proxy_bindings`

全产品唯一一份实例 → 节点绑定，代理页与实例页共用。

| 列 | 说明 |
| --- | --- |
| `instance_id` | 主键，外键 → `browser_instances(id)`，`ON DELETE CASCADE` |
| `node_id` | 可为 NULL；外键 → `proxy_nodes(id)`，`ON DELETE SET NULL` |
| `listen_port` | UNIQUE，CHECK 1024–65535；创建时从 21001 起分配最低空闲端口，生命周期内不变 |
| `created_at`、`updated_at` | 时间戳 |

索引：`node_id`（`idx_proxy_bindings_node_id`）。删除实例时绑定随实例级联删除；删除节点或来源（经节点级联）时 `node_id` 置为 `NULL`（保留绑定与监听端口，表现为“已失效节点”并 fail-closed 拒绝静默直连）。

### 3.9 内部表 `schema_migrations`

由 `internal/database` 自动创建，记录已应用的迁移：

| 列 | 说明 |
| --- | --- |
| `version` | 迁移版本 |
| `name` | 迁移文件名 |
| `applied_at` | 应用时间 |

它不属于业务表，不计入上面的 8 张表。

## 4. 迁移机制

- SQL 文件位于 `internal/database/migrations/`，命名 `NNNN_description.sql`，嵌入二进制，启动时按版本顺序应用。
- 每个迁移在自己的事务中运行，并与 `schema_migrations` 的记录同事务：失败不留半应用 schema，重启不重复应用。
- 已合并的迁移只追加，不修改、不删除；修正以新迁移交付。
- 当前迁移列表：
  - `0001_baseline.sql`：正式版初始 8 表 baseline schema，内置全表完整性约束（非空主键/名称、`COLLATE NOCASE` 路径与实例名唯一、可空 `kernel_id` `ON DELETE RESTRICT`、`pid > 0`、`next_seq >= 1`、`bookmark_nodes` 父目录/防环触发器与 `ON DELETE CASCADE`、`instance_proxy_bindings.node_id` 可空 `ON DELETE SET NULL` fail-closed）。
- 正式发布后，升级只保证已发布版本之间的兼容；内部测试版本不承诺兼容，测试库可直接删除重建。

## 5. 迁移前备份

迁移是本地数据库风险最高的时刻，升级前保护数据：

- 存在待执行迁移且数据库已有已应用迁移时，在第一个待执行迁移前把备份写入 `data/backups/`：`debrowser-pre-migration-<UTC>-<suffix>-from-v<current>-to-v<target>.db`。
- 备份使用 `VACUUM INTO` 产生事务一致的快照（包含仍在 WAL 中的数据），不直接复制 `.db` 文件。
- 快照在迁移继续前经 `PRAGMA integrity_check` 验证；备份失败则中止迁移并明确报错，既有数据库不受影响。
- 全新数据库跳过备份。

迁移前快照是数据层内部的安全设施，不是面向用户的备份/恢复功能。

## 6. 数据约束与安全

- 永不把浏览器 Cookie 或 Profile 内容存入 SQLite；数据库只保存实例与文件夹的绑定关系（相对路径）。
- 订阅地址（`proxy_sources.subscription_url`）与节点完整定义（`proxy_nodes.config_json`）以便携明文形式保存在本地 `data/debrowser.db` 中，不依赖绑定单机的加密机制，确保整个应用文件夹复制到其他电脑后可直接运行。
- 上述敏感字段的 Go 模型隐藏与防泄漏约束见 [ARCHITECTURE.md](ARCHITECTURE.md)（由 `internal/archcheck` 自动校验）。
- 用户数据库、`*.db-wal`、`*.db-shm` 永不提交到 Git。
- 日志与用户设置不进数据库：日志在 `data/logs/`，设置在 `config/settings.json`（主题、日志容量）。
