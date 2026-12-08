# DeBrowser 后端设计文档

## 1. 服务分层与职责（`internal/service`）

后端通过 Wails v3 暴露 7 个领域服务，所有服务均不直接依赖 GUI 对话框（文件/路径选择器通过 `internal/app/app.go` 回调注入，保持服务层可单测）：

| 服务 | 核心职责 |
| :--- | :--- |
| `AppService` | 应用状态（`GetStatus`）、主题与日志容量持久化设置（`GetSettings` / `SetTheme` / `saveLogCapacity`） |
| `InstanceService` | 浏览器实例 CRUD、目录隔离、启动/停止、批量并发启停（并发上限 4）、异步隔离删除、启动进程身份对账、单飞恢复（`recovering map[string]chan struct{}`） |
| `BrowserService` | 外部浏览器内核登记、重选路径与引用保护删除 |
| `BookmarkService` | 本地书签库 CRUD 与排序、向已停止实例同步写入、跨停止实例并发聚合搜索与批量编辑/删除 |
| `ProxyService` | Mihomo 核心生命周期（`EnsureBinary` 在锁外执行）、订阅/本地 YAML 导入与刷新、协议白名单与 SSRF 防护、单核多监听绑定与零断连热切、节点测速 |
| `SyncService` | 基于本机回环 CDP 的主从多开同步、隔离世界事件捕获、输入法与窗口镜像管理、一键排列与恢复窗口 |
| `DataService` | 数据库与三类日志容量概览（`COUNT(*)` 实例计数）、全局日志容量设置（先执行生效再持久化）、前端客户端事件记录、脱敏 ZIP 日志导出 |

## 2. 关键服务行为契约（与代码严格对齐）

### 2.1 `BrowserService`
- **`AddBrowserManually(operationID)`**：通过原生文件选择器选取路径后，仅做**纯路径登记**（不校验可执行文件存在性或版本），并阻止与已有登记路径冲突（`COLLATE NOCASE`）。
- **`UpdateBrowserPath(operationID, id)`**：先核验登记存在，再弹出文件选择器；**10 秒数据库超时上下文在文件选择器返回之后创建**，避免用户选文件超过 10 秒导致超时失败。
- **`RemoveBrowserRegistration(operationID, id)`**：在事务中执行 `CountInstancesByKernelID`；**若仍有实例引用该内核，直接拒绝删除**，绝不自动清理或级联修改实例引用。

### 2.2 `InstanceService`
- **进程启动与停止**：启动前依次经 `lockInstanceFiles` → `verifiedProfileTarget` → `profileLocked`（对 `ERROR_SHARING_VIOLATION`/`ERROR_LOCK_VIOLATION`/`ERROR_ACCESS_DENIED` fail-closed）→ `ProxyPortFor`（绑定代理但核心/监听未就绪时拒绝直连启动）→ `allocateCDPPort()`。
- **异步隔离删除**：`DeleteInstanceAndProfile` 将目标目录原子重命名为 `.debrowser-quarantine-*` 后立即删库并返回，后台 `deleteWG` 异步删除目录；启动时自动清扫上次遗留的孤儿隔离目录；删除实例后通过 `OnInstanceDeleted` 回调通知 `ProxyService` 重载 Mihomo 关闭对应监听端口。
- **单飞恢复**：`tryRecoverUnverified` 使用 `map[string]chan struct{}` 协调并发调用方等待恢复完成，不再误返回 `unknown`。

### 2.3 `ProxyService`
- **双文件配置生成（$O(B + N)$）**：`regenerateLocked` 写入 `data/mihomo/nodes.yaml` 与 `data/mihomo/config.yaml`（权限 `0o600`）；已有端口换绑节点时，先调用 `PUT /proxies/sel-<port>` 零断连切换，再调用 `writeMainConfigLocked` 仅重写紧凑 `config.yaml`（无需反序列化全量节点 JSON）。
- **节点清洗与 SSRF 防护**：`parseProxyNodes` 强制协议白名单（拒绝 `direct`/`reject`/`reject-drop`/`pass`/`compatible`/`ssh`）并剥离 `ca`/`ca-str`/`client-cert`/`client-cert-key`/`private-key`/`dialer-proxy`/`interface-name`/`routing-mark`；`fetchSubscriptionHTTP` 通过自定义 `DialContext` 与 `CheckRedirect` 拦截私网/回环/链路本地 IP，且响应超过 16 MB 硬拒绝。
- **快速端口探测**：`mihomo.ProbePort` 使用 `net.Listen("tcp", "127.0.0.1:<port>")` 实现 `<0.1 ms` 占用检测。

### 2.4 `BookmarkService` & `internal/chromebookmarks`
- **安全路径边界**：`instanceBookmarkAccess` 经 `verifiedProfileTarget` 校验用户数据目录；`ResolveProfileDir` 经 `isContainedNoSymlink` 逐级拒绝 `Local State`、Profile 子目录及 `Bookmarks` 文件的符号链接/Junction 逃逸。
- **缓存与写失效**：`LoadSnapshotCached` 按规范化小写路径与 `(mtime, size)` 缓存（上限 512 项，超限按 LRU 淘汰最旧 128 项）；`chromebookmarks.Save()` 落盘后立即调用 `InvalidateSnapshotCache(profileDir)` 消除同时间戳粒度脏读。
- **并发搜索加锁**：`SearchInstanceBookmarks` 并发扫描各停止实例时，对每个实例持有 `lockInstanceFiles(inst.ID)` + `chromebookmarks.LockProfile(pdir)`。

### 2.5 `SyncService` & `internal/cdp` & `internal/capture`
- **隔离世界防伪造**：`pageTracker` 为每次连接生成随机绑定名并传入 `Runtime.addBinding({name, executionContextName: "debrowser-sync"})`，监听 `Runtime.executionContextDestroyed` / `executionContextsCleared` 回收 `isoCtx`，在 `json.Unmarshal` 前校验 `isoCtx` 与 16 KB 载荷上限，并对丢弃告警限频。
- **CDP 连接加固**：读上限 4 MB，`shutdown()` 调用 `conn.CloseNow()`，`dispatchLoop` 发生 panic 后仍执行 `drainEvents()`。

### 2.6 `DataService` & `internal/logging`
- **容量会计与顺序**：`FastTotalBytes()` 通过原子计数器 O(1) 统计三类日志字节数；`deleteClosed` 删除归档后原子扣减 `cachedBytes`；`rollLocked()` 后触发阈值检查；`SetLogCapacity` 先阻塞执行 `s.logs.SetCapacityLimit` 成功后再持久化 `settings.json`（失败时回滚）。
- **JSON 感知脱敏与二次扫描**：`redactPaths` 按行解析 JSON 并递归清洗所有字符串值中的 Windows/UNC/Unix 绝对路径（支持中文标点边界），确保导出内容 100% 为合法 JSON Lines；`ScanForSecrets` 覆盖 URL 凭据、JSON 凭据键、`Bearer`/`Basic` 令牌与查询参数 `token`/`api_key`（豁免 `[REDACTED]`/`***`）。

## 3. Wails 实时事件推送（4 路）

| 事件名 | 发射源 | 合并策略 | 典型触发点 |
| :--- | :--- | :--- | :--- |
| `app:status` | `internal/app/app.go` 定时循环（10 s） | 直接推送 | 应用运行时间、数据库状态与统计快照 |
| `instances:changed` | `InstanceService.notifyChanged` | 50 ms 尾部去抖 | 创建/编辑/删除、启动/停止、进程退出结算、`unknown` 挂起与恢复 |
| `proxy:changed` | `ProxyService.notifyChanged` | 50 ms 尾部去抖 | 核心启停、Mihomo 意外退出（`Manager.OnExit`）、代理源增删改/刷新、绑定变更、删实例联动重载 |
| `sync:state` | `SyncService.notifyState` | 50 ms 尾部去抖 | 启动中/同步中/手动暂停/系统暂停/恢复/停止/从控失败 |

## 4. 属性测试（PBT）覆盖

后端使用 `pgregory.net/rapid` 对关键不变量进行随机化属性验证：
- `internal/mihomo/pbt_test.go`：`GenerateNodes` + `GenerateMain` 合法 YAML、$O(B + N)$ 结构与 `sel-<port>` / `all-nodes` 不变量。
- `internal/service/redact_pbt_test.go`：`redactPaths` JSON 合法性保持与 `ScanForSecrets` 凭据拦截。
- `internal/service/proxy_pbt_test.go`：节点协议白名单、危险键剥离与订阅 SSRF 拦截。
- `internal/logging/capacity_pbt_test.go`：三类日志 `FastTotalBytes() == TotalBytes()` 与降额收敛。
- `internal/chromebookmarks/cache_pbt_test.go` & `pbt_test.go`：同长度快速 `Save → LoadSnapshotCached` 零脏读与书签树序列化往返。
- `internal/database/pbt_test.go`、`internal/paths/pbt_test.go`、`internal/settings/pbt_test.go`、`internal/store/pbt_test.go`、`internal/cdp/pbt_test.go`。
