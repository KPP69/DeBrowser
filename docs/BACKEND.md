# 后端文档

本文档描述 DeBrowser Go 后端（`main.go` 与 `internal/`）的包职责、7 个 Wails Service 的 53 个 RPC 契约、并发控制、外部进程集成及日志体系，严格对应 `refactor/debrowser-100x` 当前代码。

## 1. 入口与内部包一览

| 包路径 | 职责 |
| --- | --- |
| `main.go` | 应用启动引导：路径解析、单实例互斥锁、日志系统、数据库打开与迁移、7 个 Service 装配、Wails 窗口启动及有序优雅关闭 |
| `internal/service` | 业务编排层：暴露给前端的 7 个 Service（53 个 RPC）、并发锁控制、审计日志、代理抓取、多开同步调度、日志导出与脱敏 |
| `internal/store` | SQLite 数据访问层：封装 8 张业务表的 CRUD、条件更新与 `Store.WithTx` 事务 |
| `internal/database` | SQLite 生命周期管理：`OpenWithOptions`、PRAGMA 配置、迁移前 `VACUUM INTO` 备份与完整性校验、SQL 迁移执行 |
| `internal/model` | 领域模型定义：实例、内核、书签、代理源/节点/绑定、运行态快照与状态常量 |
| `internal/runner` | Chromium 进程启动与控制：启动参数拼装、Windows Job Object 托管、进程存活检测与句柄安全关闭（`handleMu`） |
| `internal/cdp` | Chrome DevTools Protocol WebSocket 客户端：目标列举、页面事件订阅与命令下发 |
| `internal/capture` | 注入主控页面的 JavaScript 捕获脚本，用于采集点击、输入、滚动与导航事件 |
| `internal/winmgr` | Win32 窗口管理：多显示器枚举、窗口句柄定位、网格/平铺排布与位置恢复 |
| `internal/mihomo` | mihomo 代理内核子进程托管、动态配置渲染、控制器 HTTP API 客户端（测速/重载） |
| `internal/chromebookmarks` | Chromium `Bookmarks` JSON 解析、原子写回与 Profile 目录结构校验 |
| `internal/logging` | 结构化 `slog` 日志系统：`app` / `audit` / `error` 分流、敏感信息脱敏守卫、滚动归档与容量配额 |
| `internal/settings` | `settings.json` 读写（主题与日志容量等本地偏好） |
| `internal/paths` | 可执行文件相对路径解析（数据目录、Profile 根、日志目录、mihomo 运行目录） |
| `internal/singleinstance` | Windows 命名互斥锁，保证同一数据目录仅运行一个 DeBrowser 进程 |
| `internal/lifecycle` / `internal/config` / `internal/app` / `internal/version` | 进程生命周期辅助、配置常量、应用元信息与版本号 |

## 2. 7 个 Service 与 53 个 RPC 方法

以下 7 个 Service 在 `main.go` 中注册到 Wails v3。其中 4 个实现了 `ServiceShutdown() error`（`AppService`、`InstanceService`、`SyncService`、`ProxyService`），不作为前端业务 RPC 调用。

### 2.1 `AppService`（3 个 RPC + `ServiceShutdown`）
- `GetStatus`：返回应用版本、运行实例计数、代理核心状态等全局摘要（同时每 10 秒通过 `app:status` 事件推送）。
- `GetSettings`：读取当前用户设置（主题、日志容量等）。
- `SaveTheme`：校验并持久化主题（`light` / `dark` / `warm`）。

### 2.2 `InstanceService`（8 个 RPC + `ServiceShutdown`）
- `ListInstances`：列出所有实例并合并内存过渡态与运行态信息。
- `CreateInstance`：创建实例记录，自动或指定分配 Profile 目录并持久化。
- `UpdateInstance`：更新实例名称、内核、启动页、排序等元信息（全程持 `lockInstanceFiles(id)`，不覆写运行态 `status`）。
- `DeleteInstance`：仅删除实例数据库记录与绑定（保留磁盘 Profile）。
- `DeleteInstanceAndProfile`：删除实例记录并在严格路径边界校验通过后删除磁盘 Profile 目录。
- `ListAvailableProfiles`：扫描 Profile 根目录中尚未被实例占用的可用 Profile。
- `StartInstance`：校验内核与代理端口后拉起 Chromium 进程并启动退出监控协程。
- `StopInstance`：优雅关闭托管浏览器进程；若实例已处于 `StatusStopping`，等待已有 `w.done` 通道完成后返回。

### 2.3 `BrowserService`（4 个 RPC）
- `ListBrowsers`：列出已注册的外部 Chromium 内核。
- `AddBrowserManually`：校验可执行文件存在性并注册新内核。
- `UpdateBrowserPath`：更新已注册内核的可执行文件路径。
- `RemoveBrowserRegistration`：在数据库事务（`Store.WithTx`）中移除内核注册并清理关联引用。

### 2.4 `BookmarkService`（10 个 RPC）
- `ListLibrary` / `CreateLibraryNode` / `UpdateLibraryNode` / `DeleteLibraryNodes` / `ReorderLibrary`：管理集中式书签库树（其中 `updateLibraryNode` 在 `Store.WithTx` 事务中执行）。
- `ListBookmarkInstances`：列出可参与书签同步/检索的实例及运行门控状态。
- `SyncBookmarks`：在文件锁与浏览器锁门控通过后，将书签库写入目标实例的 Chromium `Bookmarks` 文件。
- `SearchInstanceBookmarks` / `ApplySearchEdit` / `ApplySearchDelete`：跨实例检索、批量修改或删除书签。

### 2.5 `ProxyService`（14 个 RPC + `ServiceShutdown`）
- `GetCoreStatus` / `StartCore` / `StopCore`：查询、启动、停止本地 `mihomo` 子进程。
- `ListSources` / `AddSubscriptionSource` / `AddFileSource` / `RefreshSource` / `ReimportFileSource` / `DeleteSource`：管理订阅源与文件源（`readBoundedProxyFile` 通过 `io.LimitReader` 强制限制单文件/响应不超过 32 MiB）。
- `ListNodes` / `TestNodes`：列出解析后的代理节点并调用 mihomo 控制器测速。
- `ListBindings` / `SetBinding` / `ClearBinding`：维护实例与代理节点的端口绑定，并在需要时重载 mihomo 配置。

### 2.6 `SyncService`（9 个 RPC + `ServiceShutdown`）
- `GetSyncCandidates` / `GetSyncState`：获取当前可同步的运行中实例及同步会话状态。
- `StartSync` / `PauseSync` / `ResumeSync` / `StopSync`：控制主从同步会话生命周期（`startStopMu` 串行化启停）。
- `ListSyncMonitors` / `ArrangeSyncWindows` / `RestoreSyncWindows`：枚举显示器、按布局排列多开窗口及恢复窗口位置。

### 2.7 `DataService`（5 个 RPC）
- `GetDataView`：返回数据目录路径、数据库体积、日志占用与容量配置等概览。
- `GetLogExportInfo` / `ExportRecords`：查询并导出结构化运行/审计/错误日志。
- `SetLogCapacity`：调整日志保留容量上限并立即触发容量裁剪。
- `RecordClientEvent`：接收前端关键异常或操作事件并写入结构化日志。

## 3. 核心并发模型与锁规范

1. **实例文件锁与运行态锁序**：
   - `InstanceService` 维护 `fileMu`（保护引用计数表 `fileLocks map[string]*refFileLock`）与 `rtMu`（保护内存运行态与监控表）。
   - 调用 `lockInstanceFiles(id)` 时引用计数 `+1`，解锁时归零自动从 map 删除，避免长期运行内存泄漏。
   - 严格遵循 `fileLock[id]` → `rtMu` 的获取顺序。
2. **退出监控与恢复单飞**：
   - `recovering` 单飞映射保证同一实例不会被并发重复恢复；对账事件在 `rtMu` 保护下收集。
   - `detachWatch` 仅在 `persisted && w.exited` 满足时结算退出状态，防止启动尚未落盘时的竞态回写。
3. **Win32 进程句柄保护**：
   - `internal/runner/runner_windows.go` 中的 `winProcess.handleMu`（`sync.RWMutex`）保护 `CloseGracefully` 与 `CloseHandle`，防止句柄在关闭瞬间被并发释放导致误操作。
4. **多开同步会话与 Worker 同步**：
   - `SyncService.startStopMu` 串行化 `StartSync` / `StopSync`。
   - `sess.masterHWND` 在 `sess.mu` 下读写（提供 `hasMasterHWND()` 辅助）。
   - `followerWorker.ensureTarget` 在 `w.mu` 下双重检查 `w.mapping`，且先写入 `w.mapping` 再删除 `creating` 占位，防止重复创建目标连接。
5. **代理端口绑定一致性**：
   - `proxyPortForInstance` 在 `ProxyService.mu` 保护下检查并在必要时重新校验绑定与核心运行状态，保证返回给 Chromium 启动参数的端口与当前 mihomo 监听一致。

## 4. 安全边界与日志脱敏

- **Profile 路径越界防护**：`verifiedProfileTarget` 使用 `isStrictSubpath`（Windows 下 `strings.EqualFold` 大小写不敏感）与重解析点（Reparse Point）检测，确保所有读写与删除操作严格限定在托管 Profile 根目录之内。
- **代理输入体积上限**：`readBoundedProxyFile` 强制 32 MiB 上限，避免超大订阅或文件导致 OOM。
- **日志脱敏（`internal/logging/guard.go`）**：`guardHandler` 对每条日志的 `r.Message` 与所有 `slog.KindString` 属性执行敏感凭据脱敏（包括 URL 凭据与 `Bearer` Token），由 `internal/logging/invariants_test.go` 验证。
- **日志滚动与 O(1) 容量快路径（`internal/logging/writer.go`, `capacity.go`）**：按分类（`app` / `audit` / `error`）分文件写入，正则 `(?:\.(\d{3,}))?\.log$` 支持超过 999 卷识别；`categoryWriter` 维护 `cachedBytes atomic.Int64`，写入节流检查 `enforceThrottled` 通过 `FastTotalBytes()` 实现 O(1) 零 syscall 判断（实测 ~23.5 ns/op，较磁盘扫描提速 >600x）。
- **书签并发缓存搜索（`internal/chromebookmarks/cache.go`, `internal/service/bookmark_search.go`）**：基于 `(path, mtime, size)` 的不可变快照缓存 + 有界多核并发扫描，单 Profile 热读取实测提速 >1,100x。
- **群控事件定长环形缓冲（`internal/service/sync_worker.go`）**：`syncQueue` 使用定长环形数组实现零扩容分配与零底层数组内存滞留。
- **Mihomo `Selector` 组零断连热切换（`internal/mihomo/config.go`, `client.go`, `internal/service/proxy_bindings.go`）**：每个已绑定监听端口生成专属 `sel-<port>` `select` 组，已有端口切换节点优先调用 `PUT /proxies/sel-<port>` 热切（实测 ~35.5 µs/op，零断连），失败自动回退全量重载；路由规则与 DNS 仍严格禁用。
- **实例删档异步隔离目录（`internal/service/instance_delete.go`）**：`DeleteInstanceAndProfile` 原子 `os.Rename` 至 `.debrowser-quarantine-<uuid>` 后立即返回并由受管后台协程清理（`ServiceShutdown` 排空，启动时自动清扫孤儿隔离目录）。
- **Wails 主动事件推送（`internal/service/events.go`, `internal/app/app.go`）**：实例、代理与多开同步状态变更时主动推送 `instances:changed`、`proxy:changed`、`sync:state` 事件。

## 5. 验证与交叉编译

- 跨平台纯逻辑、竞态与 `pgregory.net/rapid` 属性测试（Linux/Windows 均可执行）：
  ```bash
  go test -race ./internal/cdp ./internal/chromebookmarks ./internal/config ./internal/database ./internal/lifecycle ./internal/logging ./internal/mihomo ./internal/paths ./internal/settings ./internal/store
  ```
- Windows 目标静态检查（可在非 Windows 环境交叉验证）：
  ```bash
  GOOS=windows go vet ./internal/...
  GOOS=windows go test -c -o /dev/null ./internal/service
  ```
- 完整 Windows 单元测试与构建由 GitHub Actions `windows-latest` CI（`.github/workflows/ci.yml`）执行。
