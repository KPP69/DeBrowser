# DeBrowser 工程规范与架构约束（AGENTS.md）

本文档定义 DeBrowser 的不可妥协架构边界、运行机制、安全不变量与开发验收标准。所有代码改动与文档更新必须与本规范保持严格一致。

## 1. 产品定位与发布形态

- **定位**：本地优先（Local-First）的 Windows x64 多配置浏览器管理器，基于 **Go 1.26 + Wails v3 + React 18 + TypeScript + SQLite (pure Go)** 构建。
- **纯绿色便携形态**：所有运行时数据均位于可执行文件同级 `data/` 目录（`data/debrowser.db`、`data/settings.json`、`data/profiles/`、`data/logs/`、`data/mihomo/`、`data/webview2/`、`data/debrowser.lock`、`data/activate.request`）。不提供 NSIS 安装包，不写入 `%APPDATA%` 或注册表。
- **全中文界面**：面向用户的 UI 文案、错误提示、操作审计与通知一律使用简体中文（CI 全量扫描 `frontend/src/**/*.ts(x)`）。
- **首启默认主题**：默认浅色 `light`（`index.html`、`app.go` 窗口底色、`useAppStore` 与 `settings.Default()` 四向一致）。

## 2. 数据库与持久化约束

- **引擎**：`modernc.org/sqlite`（`CGO_ENABLED=0`），通过 `database.OpenWithOptions(path, database.Options{...})` 打开。
- **读写分离连接模型**：
  - **1 个写连接**：`PRAGMA journal_mode=WAL`、`PRAGMA synchronous=FULL`、`PRAGMA foreign_keys=ON`、`PRAGMA busy_timeout=5000`。
  - **4 个只读连接池**：`PRAGMA query_only=ON`、`PRAGMA busy_timeout=5000`，仅承接只读查询。
- **迁移与索引**：内嵌 SQL 迁移 `0001_init.sql` 与 `0002_perf_indexes.sql`（包含 `idx_instances_display_order` 及 3 个 `COLLATE NOCASE` 唯一索引）。非空库版本升级前自动执行 `VACUUM INTO` 备份与 `PRAGMA integrity_check`。

## 3. 代理核心（Mihomo）架构约束

- **单核心、多监听**：DeBrowser 仅管理一个由自身启动的官方固定版本 Mihomo 进程（`data/mihomo/mihomo.exe`，SHA-256 双重校验，Windows Job Object `KILL_ON_JOB_CLOSE` 绑定主进程生命周期）。
- **配置结构（$O(B + N)$ 共享节点池 + 零断连热切换）**：
  - `data/mihomo/nodes.yaml`（权限 `0o600`）：存放全部已导入代理节点（仅在代理源增删改/刷新时重写）。
  - `data/mihomo/config.yaml`（权限 `0o600`）：通过单层 `proxy-providers.all-nodes` 引用 `./nodes.yaml`，为每个已绑定端口生成 4 行 `sel-<port>` `select` 组并由对应 `127.0.0.1:<port>` `mixed` 监听指向。
  - **严禁**：禁止生成 `rules:`、`rule-providers:`、`sub-rules:` 或 `dns:` 分流/劫持配置。
  - **热切换**：已有端口换绑节点时调用 `PUT /proxies/sel-<port>` 零断连切换并仅重写紧凑 `config.yaml`。
- **安全边界**：
  - 节点解析强制协议白名单（拒绝 `direct`/`reject`/`ssh` 等），剥离本地路径与链式代理键（`ca`/`client-cert*`/`private-key`/`dialer-proxy`/`interface-name`/`routing-mark`）。
  - 订阅 HTTP 拉取强制 `DialContext` + `CheckRedirect` 拦截回环/私网/链路本地 IP（防 SSRF），响应超过 16 MB 硬拒绝不截断。

## 4. 六大单点安全门禁

1. **实例文件与状态门禁（`lockInstanceFiles` + `rtMu`）**：串行化实例启停、删除与书签读写；未确认退出的进程进入 `unknown` 保护态，绝不向未知或已复用 PID 发送关闭信号。
2. **目录包含边界（`verifiedProfileTarget` + `isContainedNoSymlink`）**：拒绝 `data/profiles`、`Local State`、Profile 子目录及 `Bookmarks` 文件上的符号链接/Junction 逃逸；`profileLocked` 对 `ERROR_SHARING_VIOLATION`/`ERROR_LOCK_VIOLATION`/`ERROR_ACCESS_DENIED` fail-closed。
3. **日志全字段脱敏与 JSON 合法性保证（`guardHandler` + `redactPaths` + `ScanForSecrets`）**：日志写入时剥离敏感键与凭据；导出时按 JSON 递归清洗绝对路径并保证输出 100% 合法 JSON Lines，二次扫描凭据失败即中止导出。
4. **代理配置与订阅边界（`parseProxyNodes` + `fetchSubscriptionHTTP` + `ProxyPortFor`）**：绑定代理的实例在核心未运行或监听未就绪时拒绝直连降级启动。
5. **CDP 隔离世界绑定（`pageTracker`）**：每会话随机生成绑定名，经 `Runtime.addBinding({name, executionContextName: "debrowser-sync"})` 仅暴露给隔离世界；监听上下文销毁/清空事件并校验 `auxData` 与 16 KB 上限。
6. **合并去抖事件总线（`coalescedEmitter`）**：后端 4 路 Wails 推送事件（`app:status`、`instances:changed`、`proxy:changed`、`sync:state`），后三路经 50 ms 尾部合并去抖推送前端。

## 5. 启停生命周期铁律

- **启动顺序**：`config.Load` → `paths.Resolve` → `Layout.Ensure()`（含 `data/mihomo`）→ **`singleinstance.Acquire`（位于日志系统之前，二开进程绝不写日志）** → `logging.NewSystem` → `database.OpenWithOptions` & `Migrate` → 装配 7 个服务并连线 → 启动 Wails 与 2 条受管后台循环。
- **关闭顺序**：取消应用上下文 → Wails 按服务注册逆序调用 `ServiceShutdown()`（`SyncService` → `ProxyService` → `InstanceService` → `BookmarkService` → `BrowserService` → `DataService` → `AppService`；**绝不关闭用户已启动的浏览器进程**）→ 排空后台循环 → `db.Close()` → `lock.Release()` → `logSystem.Close()`。

## 6. 质量与 CI 验收门禁

所有提交必须满足：
- `gofmt -l .` 为空、`go mod tidy && git diff --exit-code -- go.mod go.sum` 无差异、`go vet ./...` 零告警。
- `wails3 generate bindings -clean=true -ts -i` 后 `frontend/bindings` 无未提交或未跟踪变更。
- `go test ./...`（含全部 `pgregory.net/rapid` 属性测试）与 `frontend/` 下 `npm run typecheck`、`npm test`（含 `fast-check` PBT 与 `jsdom` 测试）、`npm run build` 全绿。
- 仓库仅保留 6 份核心文档（`README.md`、`AGENTS.md`、`docs/ARCHITECTURE.md`、`docs/BACKEND.md`、`docs/FRONTEND.md`、`docs/DATABASE.md`），且全部内容与代码严格一致。
