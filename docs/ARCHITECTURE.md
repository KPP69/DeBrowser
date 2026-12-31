# DeBrowser 架构

本文档说明 DeBrowser 的系统框架、设计意图与运行机制（机械可检约束见 `internal/archcheck`，表结构见 [DATABASE.md](DATABASE.md)，开发与构建见 [DEVELOPMENT.md](DEVELOPMENT.md)，工程底线见 [AGENTS.md](../AGENTS.md)）。

## 1. 系统概览

DeBrowser 采用模块化单体：单个 Go 二进制内嵌 React 前端，通过 Wails v3 以原生 Windows 桌面应用交付。没有微服务或外部服务器，全部状态保存在可执行文件同级的便携目录，降低部署与迁移复杂度。

```text
┌────────────────────────────────────────────────────────┐
│ React 前端 (frontend/)                                 │
│  六个页面 · 统一 UI 原语 · Zustand 状态 · 顶栏反馈槽    │
└──────────────┬─────────────────────────────────────────┘
               │ 生成的 bindings + 类型化事件
┌──────────────▼─────────────────────────────────────────┐
│ Wails v3 应用 (internal/app)                           │
├────────────────────────────────────────────────────────┤
│ 服务层 (internal/service)                              │
│  AppService · InstanceService · BrowserService         │
│  BookmarkService · SyncService · ProxyService          │
│  DataService                                           │
├────────────────────────────────────────────────────────┤
│ 基础层 (internal/)                                     │
│  paths · config · settings · logging · database        │
│  model · store · runner · cdp · capture · winmgr       │
│  chromebookmarks · mihomo · singleinstance             │
│  lifecycle · winfs · version                           │
├────────────────────────────────────────────────────────┤
│ 便携目录                                                │
│  data/debrowser.db · data/profiles/ · data/logs/       │
│  data/mihomo/ · config/settings.json · webview2-data/  │
└────────────────────────────────────────────────────────┘
```

技术组成：Go 1.26、Wails v3.0.0、React 18、TypeScript 5.9、Vite 8、Tailwind CSS 4、Zustand 5、SQLite（`modernc.org/sqlite`）、CDP、Mihomo v1.19.34。

职责划分：
- Go 负责浏览器进程管理、实例生命周期、Profile 隔离、浏览器登记、书签文件、多开同步、代理核心、数据库与日志。
- React 仅负责渲染、交互、前端状态与通知，不直接执行系统命令；调用后端仅走 Wails bindings，异步变更仅走 Wails 事件。

## 2. 目录结构

| 目录 | 职责 |
| --- | --- |
| `main.go` | 程序入口与按序启动装配 |
| `internal/app` | Wails 应用组装、主窗口、原生文件选择器、后台循环 |
| `internal/service` | 七个面向前端的服务（业务逻辑与统一记录） |
| `internal/store` | SQLite 仓储层（核心 SQL 唯一归口） |
| `internal/model` | 纯数据类型，无行为、无内部包依赖 |
| `internal/database` | 打开数据库、pragma、只追加迁移、迁移前备份 |
| `internal/runner` | 浏览器进程启动、四项身份探查与优雅关闭 |
| `internal/cdp`、`internal/capture` | CDP 客户端与页面观察脚本 |
| `internal/winmgr` | 原生窗口枚举、几何排列与镜像 |
| `internal/chromebookmarks` | Chromium 原生书签解析、校验与原子读写 |
| `internal/mihomo` | Mihomo 下载校验、配置生成与子进程管理 |
| `internal/logging` | 统一记录系统（三流 JSONL） |
| `internal/paths` | 便携数据布局的唯一路径来源 |
| `internal/config`、`internal/settings` | 配置解析与 `config/settings.json` |
| `internal/singleinstance`、`internal/lifecycle` | 单实例锁、后台循环治理与 `SafeGo` panic 保护 |
| `internal/winfs` | Windows 安全文件打开（防重解析点/符号链接越界） |
| `internal/version` | 应用版本与构建元数据 |
| `internal/archcheck` | 后端架构分层、安全边界与文档一致性的自动化校验（前端 AST 守卫位于 `frontend/tests/frontendArchGates.test.mjs`） |
| `frontend/src` | 6 个一级页面、统一 UI 原语、领域组件、状态与工具 |
| `frontend/bindings` | Wails 生成的 TypeScript bindings，永不手工编辑 |

## 3. 前后端通信规范

- **Bindings**：Go 服务导出方法经 `wails3 generate bindings` 生成 TypeScript（清单以 `frontend/bindings` 为准）。跨服务内部协作不导出到前端，改由包内非导出方法或包级接线函数（如 `service.WireProxy`）连接，避免前端误调内部接口。
- **事件**：`app:status` 每 10 秒推送一次应用状态（前端也可按需拉取）；后端在状态变更时推送轻量信号 `instances:changed`、`proxy:changed`、`sync:changed`，驱动页面即时刷新，避免高频轮询。
- **operation_id**：变更操作由前端生成唯一 ID 作为首参传入，用于将一次用户操作的全部日志串联；纯只读状态查询不传 `operationID`。
- **稳定状态码**：涉及中文状态展示的视图同时返回稳定的英文状态码（如 `phaseCode`），前端分支判断一律以状态码为准，避免受文案调整影响。
- **原生对话框**：选择浏览器程序、导入代理配置由 `internal/app` 注入，保持服务层与 GUI 解耦，便于在无窗口环境下单测。
- **错误诚实性**：错误文本直接展示给用户，拼接前必须剥离订阅 URL、Cookie、Token 等敏感内容；部分成功必须在错误中写明“已保存/需重启后生效”，绝不伪装为完全成功。
- **生成物**：`frontend/bindings` 永不手工修改；导出方法或类型注释会进入生成结果，修改后必须重新生成并提交。

## 4. 后端设计规范

### 4.1 分层与依赖

依赖方向（`model ← store ← service ← app / main`）、禁止 `service` 引入 SQL、底层包禁止反向依赖 `service`/`app`、便携路径收口于 `internal/paths` 均由 `internal/archcheck` 自动校验。刻意不使用 ORM，也不为“以后可能”预留抽象层，以保持故障排查路径短且直接。

### 4.2 服务职责

| 服务 | 职责 |
| --- | --- |
| `AppService` | 应用状态与主题设置 |
| `InstanceService` | 实例 CRUD、Profile 分配/重命名/换绑、进程启动/关闭/监控、重启对账 |
| `BrowserService` | 浏览器路径登记与实例内核关联解析 |
| `BookmarkService` | 书签资源库、实例真实书签分发、从实例导入（`ImportFromInstance`）、聚合搜索、编辑与删除 |
| `SyncService` | 多开同步会话、窗口排列与镜像 |
| `ProxyService` | Mihomo 核心、代理源/节点、实例绑定与测速 |
| `DataService` | 版本、数据库状态、便携存储占用、受管目录打开与日志容量设置 |

### 4.3 错误与状态

- 外部输入一律校验；无法确认的状态绝不猜测，破坏性操作在状态不明时 fail-closed 拒绝并说明原因。
- 允许“部分成功”，但必须如实向用户交代持久化与运行态差异（例如代理绑定已写库但核心热重载失败）。
- 禁止静默吞掉影响用户判断的错误；后台可降级失败至少写入统一日志。
- 所有后台 goroutine 经 `internal/lifecycle.SafeGo` 启动并捕获 panic（由 `internal/archcheck` 强制）。

### 4.4 并发与生命周期

- **实例锁序**：`fileMu` + 每实例锁串行化启动、删除、重命名/换绑与书签文件读写，门禁判断与文件操作必须处于同一把锁内；实例名大小写不敏感查重由 `nameMu` 串行化；运行态映射、过渡态与“无法确认”集合由 `rtMu` 保护。锁获取严格遵循 `fileLock → nameMu → rtMu`，避免跨路径死锁。
- **代理与同步隔离**：`ProxyService` 互斥锁串行化核心启停、配置生成、绑定写入与热重载；多开同步每个会话独立管理生命周期，跟随实例输入派发彼此隔离，防止单个 follower 故障拖垮主控。
- **演进原则**：新增并发路径优先复用既有锁；若必须引入新锁层级，须在代码与本文明确定义锁序，禁止为同一状态建立第二套锁。
- **取消与排空**：长任务统一传递 `context` 并设超时；后台循环由 `internal/lifecycle` 治理，关闭时先排空循环再释放数据库等共享资源。

### 4.5 记录与可测性

- 用户操作、运行事实、错误统一写入 `internal/logging`；日志写入失败永不导致业务操作失败。
- 可替换的外部依赖（进程启动器、CDP、文件选择器）通过函数字段或接口注入，确保核心逻辑可脱离真实浏览器与 GUI 做确定性测试。

## 5. 前端设计规范

### 5.1 外壳与布局

- 左侧固定侧栏（240px，按 `instances` → `proxyconfig` → `bookmarks` → `sync` → `kernels` → `settings` 固定 6 页顺序）、顶部标题栏（56px）；主窗口默认 1280×800，最小 1024×640。
- 一级页面统一通过 `PageShell` 承载，分为两种变体：`workspace`（撑满视口、内部区域独立滚动，用于表格/分栏工作台）与 `standard`（限制最大宽度，可按 `scrollable` 整页滚动，用于配置/系统设置页）；页面内部不重复一级标题。
- 顶部栏左侧显示当前页面名，右侧承接内联反馈槽与通知台入口，不叠加遮挡内容区的悬浮覆盖层。

### 5.2 主题与排版

- 三套主题（`light` 默认、`warm`、`dark`）通过 `<html data-theme="...">` 切换，颜色由 `frontend/src/index.css` CSS 变量提供；主题选择经 `AppService.SaveTheme` 持久化到 `config/settings.json`，保存失败时自动回滚并提示。
- UI 与等宽字体定义收口于 `frontend/src/index.css`；所有动态变化的数字位（实例数、端口、延迟、容量、运行时长、批量进度、未读角标）统一使用 `font-mono tabular-nums`，避免实时刷新造成横向抖动。

### 5.3 基础 UI 原语与交互规范

全站通用控件收口于 `frontend/src/components/ui/`（原语清单与本文档由 `internal/archcheck` 保持同步）：

- `AlertBanner.tsx`：统一的告警横幅原语（危险/警告语义、图标与可选右侧重试动作）。
- `Button.tsx`：统一按钮尺寸、禁用态与语义变体（常规、柔和高亮、柔和危险、图标按钮及弹窗专用实心主/危按钮）。
- `PageShell.tsx`：双变体（`workspace` / `standard`，含 `scrollable`）一级页面外壳与 `SurfaceCard` 卡片容器。
- `SegmentedControl.tsx`：分段切换控件。
- `StatePanel.tsx`：统一的加载态、空态与错误重试态面板（禁止用空态伪装失败）。
- `StatusBadge.tsx`：统一状态徽章与单点语义文字色表。

交互与反馈约定（禁止原生 `alert`/`confirm`/`prompt`、页面外壳、圆角层级、禁用态透明度、实心红危按钮范围与 `important: true` 弹窗白名单由 `frontend/tests/frontendArchGates.test.mjs` 强制校验）：

- 弹窗与表单统一复用 `frontend/src/components/Modal.tsx`（含 `ConfirmDialog`）、`frontend/src/lib/uiStyles.ts` 与 `frontend/src/lib/seqGuard.ts`。弹窗自动管理焦点循环与归还、多层仅顶层响应 Esc、屏蔽中文输入法组合态误提交，且不让 `<select>`/`<textarea>`/按钮/链接或带 `data-no-submit` 的输入框触发默认提交。
- 破坏性确认统一走 `ConfirmDialog`，不在工具栏原地插入挤压布局的确认条。
- 通知采用「一套数据、两种展示层级」：全部操作结果写入内存通知台（最近 80 条，支持展开批量明细）并计入未读角标；仅显式标记 `important: true` 的重点通知（白名单由 `frontend/tests/frontendArchGates.test.mjs` 校验）同步在 `TopBar` 内联反馈槽短时呈现（最多 3 条、FIFO，关闭仅移出反馈槽，不清除通知台记录与未读计数）。

### 5.4 前端状态边界

- **应用 store**：当前页面、后端状态、主题。
- **通知 store**：通知台历史、未读计数与顶栏内联反馈槽队列。
- **页面本地状态**：选中项、弹窗、筛选、表单草稿。
- **列表刷新**：页面可见时由后端事件推送即时刷新，辅以 15 秒低频兜底轮询；页面隐藏时暂停订阅与轮询，切回时刷新一次。

## 6. 运行机制

### 6.1 启动与关闭

`main.go` 启动顺序固定，确保任一前置失败都能尽早干净退出：

1. `config`/`paths` 从可执行文件目录只读解析便携布局，绝不回退到 `%AppData%`。
2. `singleinstance` 取得 `data/app.lock`（OS 仲裁，崩溃自动释放）；重复启动仅写 `data/activate.request` 唤醒已有窗口后直接退出，不碰日志与数据库。
3. 取得单实例锁后执行 `Layout.Ensure` 校验可写性并创建受管目录，再打开 `logging`，确保后续初始化故障可记录。
4. `database` 打开 SQLite 并应用待执行迁移；升级前先执行经验证的备份。
5. 按依赖顺序构建服务：`AppService` → `InstanceService`（重启对账）→ `BrowserService` → `BookmarkService` → `DataService` → `SyncService` → `ProxyService`（经 `service.WireProxy` 接线代理端口查询钩子）。
6. `app` 组装 Wails 并启动 `lifecycle` 治理的后台循环（状态事件 10 秒、激活监视 500 毫秒）。

关闭按逆序排空：停应用与后台循环 → 清理同步会话（释放 CDP 与窗口钩子）→ 优雅关闭受管运行中浏览器并排空进程监视协程（经四项身份核验先投递 `WM_CLOSE`，超时未退时对已核验进程执行带 Job Object 的 `ForceClose` 兜底，永不按进程名误杀外部浏览器）→ 停止自有 Mihomo 核心 → 释放各服务缓存语句并关闭数据库 → 关闭日志 → 释放实例锁。

### 6.2 浏览器实例与进程

- **纯路径登记与实时解析**：`BrowserService` 仅存用户选择的绝对路径与显示名，不做探测、签名或存在性检查；实例仅存 `kernel_id` 与显示快照，启动前按 ID 实时解析路径；被引用内核禁止移除。
- **启动与四项身份核验**：校验 Profile 位于 `data/profiles/` 内（缺失时补建空目录），以 `--user-data-dir=<绝对路径>` 与仅回环 CDP 端口启动。运行时凭 PID、进程创建时间、可执行路径与命令行 `--user-data-dir` 四项精确核验身份，任一缺失或不一致即失败。
- **优雅关闭与重启恢复**：仅对已核验进程投递 `WM_CLOSE`，永不按进程名强杀；超时未退则如实报告并保持运行中。重启后按 `instance_runtime` 逐项复核：通过则接管，失效则清为已关闭，进程仍在但身份无法确认时冻结一切危险操作（仅保留查看，拒绝前按需复核一次以支持自动恢复）。

### 6.3 Profile 隔离

实例与 `data/profiles/` 下目录一对一绑定，由数据库唯一约束与服务检查共同保证：
- 新建支持顺序编号（`P-1`、`P-2`……只增不复用）、自定新建或复用未绑定目录（不复制内容）；编辑支持重命名（连带数据移动）或换绑（原目录保留）。
- 删除默认仅删记录；显式“删除实例及实例文件”时，先证明真实路径严格位于受管目录内并拒绝符号链接/重解析点 → 移入隔离目录 → 删除数据库记录（失败则重命名回原路径）→ 清理隔离目录（遇只读属性清除后重试）。
- 书签目录由 `chromebookmarks.ResolveProfileDir` 优先按 `Local State` 的 `profile.last_used` 解析（只读场景缺失时仅在 `Default` 存在时回退；首次写入场景由 `chromebookmarks.ResolveOrInitProfileDir` 按需初始化 `Default` 目录），并拒绝越界符号链接或 junction。

### 6.4 代理

- **核心与生命周期**：Mihomo v1.19.34 按需从官方发布下载，经压缩包与可执行文件双重 SHA-256 校验后安装至 `data/mihomo/`；作为子进程挂入 Windows Job Object 随主进程退出，防止孤儿进程。
- **仅回环控制与监听**：控制器仅监听 `127.0.0.1:19097` 并配随机密钥，端口被占用时直接报错不接管外部进程。绑定关系唯一存于 `instance_proxy_bindings`，每绑定分配 21001 起最低空闲回环端口，内置离线国内直连 `.mrs` 分流规则与防泄漏 DNS/WebRTC/QUIC 加固，不引入自定义规则系统或界面模式切换开关。
- **启动门禁与热重载**：无绑定直连；启动已绑定实例时自动拉起核心（重启恢复已运行的绑定实例时同样后台自动拉起），若核心启动失败或监听不可用则明确拒绝启动，绝不静默直连。运行中切换已有节点绑定若被核心显式拒绝（400/422），会自动回滚本地绑定记录与配置文件（若期间发生并发修改则保留最新绑定并明确提示）；其他重载失败则保留已保存记录并提示需重启核心生效。
- **测速**：手动触发、固定目标、单节点超时 5 秒、有限并发（8），结果仅展示不落库。

### 6.5 书签

两套独立数据：SQLite 资源库树与各实例原生 Chromium `Bookmarks` 文件，互不自动回写，仅通过显式分发同步：
- 读写前按运行时生效状态确认所选目标实例已停止，运行中或无法确认一律禁止；同步弹窗仅处理所选目标实例。
- 写盘走「同目录临时文件 → 校验 → 原文件备份为 `Bookmarks.debwbak` → 原子替换」，分发只增不删、同名文件夹复用、同文件夹重复 URL 跳过。
- 支持通过 `BookmarkService.ImportFromInstance` 从已关闭实例的原生 `Bookmarks` 导入有效书签到资源库（同级同名文件夹复用、重复 URL 跳过，不修改源实例文件）。
- 聚合搜索仅返回名称、URL 与不同实例数，不暴露实例明细；精确目标仅暂存后端短期会话，执行前重新核验实例状态与节点路径。

### 6.6 多开同步

一主多从经独立回环 CDP 连接协作：
- 同步主控标签创建、关闭、切换、已提交导航、刷新，以及隔离执行环境捕获的页面操作；仅同步 CDP 可确认效果，不模拟原生浏览器界面行为。
- 窗口排列与主窗口几何镜像由 `internal/winmgr` 完成，排列/恢复与镜像互斥，暂停态零从窗口变更；单 follower 故障不影响主控与其他 follower，恢复同步时若系统暂停原因仍在则如实返回。

### 6.7 日志

`internal/logging` 为唯一记录系统，在 `data/logs/` 维护运行（保留 30 天）、操作（90 天）、错误（90 天）三条 JSONL 流（按日命名、2 MB 分卷），以 `operation_id` 关联单次操作。三条流共用可配置总容量（默认 100 MB），超限时按 `run → operation → error` 类别优先顺序再按日期与分卷由早到晚整文件清理归档（下调容量上限导致当前活动文件超限时可触发轮转切卷）；落盘前剥离凭据并脱敏自由文本，写入失败仅计数不阻断业务。

## 7. 数据目录与安全边界

- **便携边界**：全部状态位于可执行文件同级目录，唯一路径来源为 `internal/paths`（目录树见 [README.md](../README.md)，表结构见 [DATABASE.md](DATABASE.md)）。
- **核心安全红线**：
  - **隔离与删除保护**：不共享或复制活动 Profile；删除实例文件拒绝根目录与任何符号链接/重解析点，并经隔离重命名与 DB 删除回滚保护。
  - **进程与核心控制**：仅操作四项身份核验通过的自启浏览器进程（无运行实例静默退出，有运行实例确认后优雅关闭受管浏览器）；Mihomo 挂入 Windows Job Object 防孤儿。
  - **回环与凭据保护**：CDP、代理监听与控制器仅绑定 `127.0.0.1`；敏感模型字段强制 `json:"-"`，永不进入前端、日志或错误文本（由 `internal/archcheck` 自动校验）。
