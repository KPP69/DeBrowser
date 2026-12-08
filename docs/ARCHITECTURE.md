# DeBrowser 系统架构文档

## 1. 总体分层架构

DeBrowser 采用前后端同进程桌面架构（Wails v3），所有业务状态与安全边界均由 Go 后端作为唯一权威来源（Single Source of Truth），前端仅通过强类型 RPC 与事件推送交互：

```mermaid
flowchart TB
  subgraph FE["Frontend (React 18 + TS + Zustand)"]
    App["App.tsx (Keep-Mounted + onScroll + app:status)"]
    Pages["7 Pages: Instances / Proxy / Kernels / Bookmarks / Sync / Data / Settings"]
    Store["useAppStore (page / status / theme) + useNotificationStore"]
  end

  subgraph IPC["Wails v3 IPC"]
    RPC["7 Go Services (Typed TS Bindings)"]
    Events["4 Push Events: app:status | instances:changed | proxy:changed | sync:state"]
  end

  subgraph BE["Go Backend (internal/)"]
    Services["internal/service (App / Instance / Browser / Bookmark / Proxy / Sync / Data)"]
    Core["internal/runner | internal/cdp | internal/capture | internal/winmgr"]
    Sub["internal/mihomo | internal/chromebookmarks | internal/logging | internal/singleinstance"]
    DB["internal/store -> internal/database (SQLite WAL: 1 Writer + 4 Readers)"]
  end

  App --> Pages --> RPC --> Services
  Events -. "50ms coalesced push" .-> Pages
  Services --> Core
  Services --> Sub
  Services --> DB
```

## 2. 纯便携目录布局（`internal/paths`）

启动时通过 `paths.Resolve` 以可执行文件所在目录（或开发期 `DEBROWSER_DATA_DIR` 环境变量）定位 `data/` 根目录，并由 `Layout.Ensure()` 一次性创建全部必需子目录：

| 路径 | 用途 |
| :--- | :--- |
| `data/debrowser.db` | SQLite 主库（WAL + `-wal` / `-shm`） |
| `data/settings.json` | 主题（默认 `light`）与日志全局容量上限 |
| `data/profiles/` | 实例独立 `--user-data-dir` 目录；异步删除时临时重命名为 `.debrowser-quarantine-*` |
| `data/mihomo/` | 自动下载校验的 `mihomo.exe`、`controller-secret.txt`、`nodes.yaml`、`config.yaml`、`core.log` |
| `data/logs/` | `run-YYYY-MM-DD*.log`、`operation-YYYY-MM-DD*.log`、`error-YYYY-MM-DD*.log` |
| `data/webview2/` | WebView2 便携用户数据目录 |
| `data/debrowser.lock` | 单实例锁文件（Windows `LockFileEx` 偏移 `4096` 字节独占锁） |
| `data/activate.request` | 二开实例通过 `os.CreateTemp` + 原子重命名写入的窗口唤醒信号 |

## 3. 严格启停生命周期（`main.go` + `internal/app/app.go`）

### 启动序
1. `config.Load(os.Getenv)` 解析配置并调用 `cfg.Layout.Ensure()`（确保 `data/mihomo` 等目录就绪）。
2. **`singleinstance.Acquire(cfg.Layout.InstanceLock)`**：在初始化日志系统之前抢占单实例文件锁；若已有实例运行，则原子写入 `activate.request` 并直接退出，二开进程绝不打开、写入或清理日志文件。
3. `logging.NewSystem(cfg)` 初始化 `run` / `operation` / `error` 三类滚动流并挂载全字段脱敏 `guardHandler`。
4. `database.OpenWithOptions` 打开 1 写连接 + 4 只读连接池，执行 `db.Migrate(ctx)`（非空库升级前执行 `VACUUM INTO` 备份与完整性校验）。
5. 装配 7 个服务：应用持久化日志容量 → `InstanceService` 启动进程身份对账与孤儿隔离目录异步扫尾 → 挂载 `Auditor`、`WireProxy`（含删除联动重载）与 `WireEventEmitter`（50 ms 尾部合并去抖）。
6. 启动 Wails 窗口（浅色背景 `RGB(248, 250, 252)`）及 2 条受管后台循环：`app:status`（10 s 推送）与 `ConsumeActivation`（500 ms 轮询唤醒主窗口）。

### 关闭序
1. Wails `OnShutdown` 取消应用上下文，按服务注册逆序执行 `ServiceShutdown()`：
   - `SyncService`（先停止同步会话、释放按下输入与 CDP 连接）
   - → `ProxyService`（取消在途下载/启动并停止 Mihomo 子进程）
   - → `InstanceService`（关闭 `shutdownCh`，排空 `watchWG` 与异步删除 `deleteWG`；**不关闭用户已打开的浏览器进程**）
   - → `BookmarkService` → `BrowserService` → `DataService` → `AppService`
2. `app.Run()` 等待 2 条后台循环全部排空。
3. `main.go` 依次执行 `db.Close()`（先关只读池再关写连接）→ `lock.Release()` → `logSystem.Close()`。

## 4. 关键子系统设计

### 4.1 浏览器进程管理（`internal/runner` + `internal/service/instance_*`）
- **无 Job Object 绑定**：用户浏览器进程有意独立于 DeBrowser 生命周期，DeBrowser 退出后用户浏览器继续运行，下次启动通过 `instance_runtime` 中的 `(PID, ProcessCreatedAt, ExecutablePath)` 核验并重新接管监控。
- **CDP 端口分配**：启动前通过 `allocateCDPPort()` 在 `127.0.0.1` 探测空闲端口并以 `--remote-debugging-address=127.0.0.1 --remote-debugging-port=<port>` 传给浏览器（不使用 `--remote-debugging-port=0`）。
- **句柄安全**：`runner_windows.go` 通过 `handleMu` 保护进程句柄，防止 `watch()` 关闭句柄与 `CloseGracefully()` 并发竞争；仅向已验证身份的精确进程发 `WM_CLOSE`。

### 4.2 Mihomo 代理核心（`internal/mihomo` + `internal/service/proxy_*`）
- **进程生命周期**：**仅 Mihomo 子进程**挂载 Windows Job Object（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`），确保 DeBrowser 异常退出时代理核心随主进程自动退出；`Manager.OnExit` 在核心意外退出时立即推送 `proxy:changed`。
- **O(B + N) 共享配置与零断连热切**：`nodes.yaml` 存全部节点，`config.yaml` 通过 `proxy-providers.all-nodes` 引用 `./nodes.yaml`，每个绑定端口生成一个 4 行 `sel-<port>` `select` 组并由对应 `127.0.0.1:<port>` `mixed` 监听指向；换绑已有端口时调用 `PUT /proxies/sel-<port>` 零断连热切并仅重写 `config.yaml`。

### 4.3 多开同步（`internal/cdp` + `internal/capture` + `internal/service/sync_*`）
- **隔离世界与反伪造**：每次附加生成随机绑定名，经 `Runtime.addBinding({name, executionContextName: "debrowser-sync"})` 仅注入隔离世界；主世界不可见、不可伪造；监听 `Runtime.executionContextDestroyed` / `executionContextsCleared` 及时回收上下文 ID，并在 JSON 反序列化前校验 `isoCtx` 与 16 KB 载荷上限。
- **高保真事件流**：`capture.Script` 具备 `window.__debrowserSyncInstalled` 幂等守卫与 `requestAnimationFrame` 60 Hz 移动/滚轮合并（离散事件前自动 flush）；CDP 客户端读上限 4 MB，`shutdown()` 立即 `CloseNow()`。

### 4.4 日志与脱敏导出（`internal/logging` + `internal/service/redact.go`）
- 三类流（`run` / `operation` / `error`）共享全局原子字节计数 `FastTotalBytes()`（O(1) 路径）与阻塞式降额收敛 `SetCapacityLimit()`。
- 导出时 `redactPaths` 对每行 JSON 递归清洗 Windows/UNC/Unix 绝对路径（支持中文标点边界），数学上保证输出 100% 合法 JSON Lines，并由 `ScanForSecrets` 执行二次凭据门禁扫描。
