# 架构文档

本文档描述 DeBrowser 在当前分支（`refactor/debrowser-100x`）上的真实系统架构、进程与数据边界、核心链路及关键并发不变量。

## 1. 系统定位与技术栈

DeBrowser 是面向 Windows（`amd64`）的 Chromium 多实例管理桌面应用，采用 Wails v3 将 Go 后端与 React WebView2 前端打包为单一可执行文件。

| 层级 | 技术栈 | 说明 |
| --- | --- | --- |
| 桌面壳与 RPC | Wails `v3.0.0` | Go 后端暴露 7 个 Service（共 53 个 RPC 方法）和 `app:status` 事件；前端通过 `frontend/bindings/github.com/KPP69/DeBrowser/internal/service/` 调用 |
| 后端语言与存储 | Go `1.26`、`modernc.org/sqlite v1.62.0` | 纯 Go（无 CGO）SQLite；`gopkg.in/yaml.v3` 解析代理配置；`github.com/coder/websocket` 驱动 CDP；`golang.org/x/sys` 处理 Win32 进程/窗口/符号链接 |
| 前端界面 | React `18.3.1`、TypeScript `5.9.3`、Vite `8.3.7`、Tailwind CSS `4.3.5`、Zustand `5.1.0`、`lucide-react 0.469.0` | 7 个常驻页面（`display: none` 切换，保留页面状态），支持 `light` / `dark` / `warm` 三套主题 |
| 外部运行依赖 | 本地 Chromium 系浏览器、本地 `mihomo` 内核 | 由用户注册外部浏览器路径，并在运行目录放置 `mihomo.exe`（位于 `runtime/mihomo/mihomo.exe`） |

## 2. 分层结构与依赖方向

依赖严格单向流动，禁止底层反向引用上层：

```text
frontend/src/ (React + Zustand + Wails v3 bindings)
       │  Wails RPC + app:status 事件
       ▼
main.go (单实例锁、路径初始化、日志初始化、DB 迁移、服务装配、优雅退出)
       │
       ▼
internal/service/ (7 个领域服务，承载业务规则、并发锁与审计日志)
       │
       ├──▶ internal/store/      (SQLite 仓储与事务封装)
       │        └──▶ internal/database/ (连接初始化、PRAGMA、安全备份与迁移)
       ├──▶ internal/model/      (核心领域结构体与状态常量)
       ├──▶ internal/runner/     (Chromium 启动命令组装、进程监控、Win32 Job Object / 优雅关闭)
       ├──▶ internal/cdp/        (Chrome DevTools Protocol 客户端)
       ├──▶ internal/capture/    (多开同步页面事件捕获脚本)
       ├──▶ internal/winmgr/     (Win32 窗口枚举、排列与恢复)
       ├──▶ internal/mihomo/     (mihomo 子进程管理、配置生成与控制器 HTTP 客户端)
       ├──▶ internal/chromebookmarks/ (Chromium Bookmarks 文件解析、原子写回与 Profile 目录校验)
       ├──▶ internal/logging/    (结构化日志、脱敏守卫、分级滚动与容量控制)
       ├──▶ internal/settings/   (settings.json 原子读写)
       ├──▶ internal/paths/      (便携/安装模式目录解析)
       ├──▶ internal/singleinstance/ (Windows 命名互斥锁，防双开)
       └──▶ internal/lifecycle/ & internal/config/ & internal/app/ & internal/version/
```

## 3. 启动与关闭生命周期

### 启动顺序（`main.go`）

1. **目录定位**：`paths.Resolve()` 根据可执行文件所在目录决定数据根目录与运行时目录。
2. **单实例锁**：`singleinstance.Acquire()` 通过 Windows 命名 Mutex 防止重复启动；若已有实例运行则直接退出。
3. **日志系统**：`logging.NewSystem(...)` 初始化 `app`、`audit`、`error` 三类滚动日志文件，并挂载脱敏 `guardHandler`。
4. **数据库打开与迁移**：`database.OpenWithOptions(dbPath, opts)` 以 WAL 模式打开单写连接 + 4 连接只读池（`query_only=1`），在执行待应用迁移前先做 `VACUUM INTO` 备份与 `PRAGMA integrity_check` 校验，再依次运行 `0001_baseline.sql` 与 `0002_perf_indexes.sql`。
5. **服务装配**：依次构建 `Store`、`AppService`、`BrowserService`、`ProxyService`、`InstanceService`、`BookmarkService`、`SyncService`、`DataService`，并注入相互依赖（如 `InstanceService` 引用 `ProxyService` 获取代理端口，`SyncService` 引用 `InstanceService` 获取运行中实例的 CDP 端点）。
6. **运行态对账**：`InstanceService` 对账数据库 `instance_runtime` 与操作系统存活进程，恢复或清理异常退出残留状态。
7. **Wails 启动**：注册 7 个 Service，启动 `AppService` 的 10 秒心跳事件推送（`app:status`），打开主窗口。

### 关闭顺序（`main.go`）

应用退出时严格按以下顺序释放资源：
1. 停止 `SyncService`（关闭同步会话与 CDP 连接）。
2. 停止 `ProxyService`（停止 mihomo 子进程）。
3. 停止 `AppService`（取消后台心跳协程）。
4. 调用 `instanceService.ServiceShutdown()`（在 `db.Close()` 之前停止所有托管浏览器监控协程，避免写已关闭数据库）。
5. 关闭 SQLite 连接 `db.Close()` 并刷新关闭日志系统与单实例锁。

## 4. 核心业务数据流

### 4.1 浏览器实例启停与状态机
- 实例持久化状态（`browser_instances.status`）仅允许 `stopped`、`running`、`error`；内存中额外维护过渡态 `starting`、`stopping`（`model.StatusStarting` / `model.StatusStopping`）。
- 启动时：校验内核与 Profile 路径边界 → 查询 `ProxyService.ProxyPortForInstance` 获取或确认代理监听端口 → `runner.Launch` 启动 Chromium（附带 `--remote-debugging-port=0` 写入 `DevToolsActivePort`）→ 写入 `instance_runtime` → 启动 `watch` 协程等待进程退出并回写状态。
- 停止时：并发 `StopInstance` 若遇到 `StatusStopping` 会等待既有 `w.done` 通道完成后返回，避免重复杀进程或提前宣称停止。

### 4.2 代理调度（mihomo）
- 用户导入订阅 URL 或本地 YAML/文本文件（读取上限 32 MiB，防内存耗尽），解析为 `proxy_sources` 与 `proxy_nodes`。
- 为实例绑定节点时，在 `1024..65535` 范围内分配唯一 `listen_port` 并写入 `instance_proxy_bindings`。
- `mihomo.Manager` 根据当前所有绑定动态生成 `config.yaml`（每条绑定对应一个本地监听端口与专属 `sel-<port>` `select` 代理组，禁用路由规则与 DNS 劫持）；已有端口切换节点优先通过 `PUT /proxies/sel-<port>` 零断连热切换，必要时回退全量重载，并支持通过控制器 API 批量测速。

### 4.3 书签库与多实例同步
- `bookmark_nodes` 维护集中式书签库树（文件夹与书签，支持排序与事务更新）。
- 同步或搜索/编辑/删除实例书签时，通过 `instance_bookmark_gate.go` 对目标实例加文件级锁并检测 Chromium 锁文件（`profilelock_windows.go`），确保不与正在写入书签的浏览器进程冲突；落盘通过临时文件 + 原子替换完成（`replace_windows.go`）。

### 4.4 多开同步（Master → Follower）
- `SyncService` 将一台运行中实例设为主控（Master），其余选中运行实例设为从控（Follower）。
- 通过 `internal/cdp` 连接各实例的 WebSocket 调试端点；在主控页面注入 `internal/capture/script.go` 捕获点击、输入、滚动、导航等事件，经 `sync_engine` 分发给各个 `followerWorker` 并发重放。
- 窗口排布与恢复由 `internal/winmgr` 调用 Win32 API 完成。

## 5. 关键并发与安全不变量

当前代码已通过显式锁序与防御性校验消除 17 类隐式不变量风险，核心约束如下：

1. **锁序约束**：实例文件操作锁 `fileMu`（引用计数 `refFileLock`，归零自动清理）→ 运行态锁 `rtMu`；禁止反向获取，防止死锁。
2. **实例编辑/删除与文件操作互斥**：`updateInstance` 与 `deleteInstance` 全程持有 `lockInstanceFiles(id)`，防止与书签写入或启停流程并发冲突。
3. **Profile 路径边界防护**：`verifiedProfileTarget` 使用大小写不敏感的严格子路径校验（`isStrictSubpath` + `strings.EqualFold`）及重解析点（Reparse Point / Junction）检查，禁止越界删除或读写。
4. **单飞恢复与退出结算**：`recovering` 单飞映射防止并发重复恢复；`detachWatch` 仅在 `persisted && w.exited` 时结算退出，防止提前覆盖运行态。
5. **Win32 句柄与同步会话线程安全**：`winProcess.handleMu`（`sync.RWMutex`）保护进程句柄优雅关闭与释放；`SyncService.startStopMu` 串行化启停；`sess.masterHWND` 在 `sess.mu` 保护下通过 `hasMasterHWND()` 读取；`followerWorker.ensureTarget` 双重检查 `w.mapping` 并在删除 `creating` 标记前写入映射。
6. **数据库字段职责隔离**：`store.UpdateInstance` 不覆写 `status` 字段，运行态变更仅走专用状态接口；`RemoveBrowserRegistration` 与 `updateLibraryNode` 在 `Store.WithTx` 事务中执行。
7. **日志脱敏与容量边界**：`guardHandler` 对日志消息正文、所有字符串属性及 `Bearer` Token 执行脱敏；滚动卷名正则 `(?:\.(\d{3,}))?\.log$` 支持超过 999 卷的日志归档与清理。

## 6. 文档索引

- [README.md](../README.md)：项目简介、目录结构、开发与构建指引。
- [AGENTS.md](../AGENTS.md)：仓库协作规范、红线约束与验证命令。
- [前端文档](FRONTEND.md)：React 页面架构、状态管理、Wails 绑定与轮询策略。
- [后端文档](BACKEND.md)：Go 包职责、7 个 Service 53 个 RPC 契约、并发模型与日志系统。
- [数据库文档](DATABASE.md)：SQLite 配置、8 张业务表结构、约束索引与迁移/备份机制。
