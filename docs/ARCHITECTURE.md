# DeBrowser 架构

本文档说明 DeBrowser 的系统框架、前后端设计规范与运行机制。数据库结构见 [DATABASE.md](DATABASE.md)，开发与构建见 [DEVELOPMENT.md](DEVELOPMENT.md)，工程规则见 [AGENTS.md](../AGENTS.md)。

## 1. 系统概览

DeBrowser 是模块化单体：一个 Go 二进制内嵌 React 前端，通过 Wails v3 以原生 Windows 桌面应用交付。没有微服务、没有外部服务器，全部状态保存在用户自己的便携目录。

```text
┌────────────────────────────────────────────────────────┐
│ React 前端 (frontend/)                                 │
│  七个页面 · 布局组件 · Zustand 状态 · 通知             │
└──────────────┬─────────────────────────────────────────┘
               │ 生成的 bindings + 类型化事件 (app:status)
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
│  lifecycle · version                                   │
├────────────────────────────────────────────────────────┤
│ 便携目录                                                │
│  data/debrowser.db · data/profiles/ · data/logs/       │
│  data/mihomo/ · config/settings.json                   │
│  webview2-data/                                        │
└────────────────────────────────────────────────────────┘
```

技术组成：Go 1.26、Wails v3.0.0、React 18、TypeScript 5.9、Vite 8、Tailwind CSS 4、Zustand 5、SQLite（modernc.org/sqlite）、CDP、Mihomo v1.19.34。

职责划分：

- Go 负责浏览器进程管理、实例生命周期、Profile 隔离、浏览器登记、书签文件、多开同步、代理核心、数据库与日志。
- React 只负责渲染、交互、表单、表格、前端状态与通知，不执行任意命令。
- 前端调用后端只通过 Wails bindings；异步状态通知只通过 Wails 事件。

## 2. 目录结构

| 目录 | 职责 |
| --- | --- |
| `main.go` | 程序入口与启动装配 |
| `internal/app` | Wails 应用组装、主窗口、原生对话框、后台循环 |
| `internal/service` | 七个面向前端的服务（业务逻辑与统一记录） |
| `internal/store` | SQLite 仓储层（核心 SQL 都在这里） |
| `internal/model` | 纯数据类型，无行为、无依赖 |
| `internal/database` | 打开数据库、pragma、迁移、迁移前备份 |
| `internal/runner` | 浏览器进程启动、身份探查与优雅关闭 |
| `internal/cdp`、`internal/capture` | CDP 客户端与页面观察脚本 |
| `internal/winmgr` | 原生窗口枚举、几何与镜像 |
| `internal/chromebookmarks` | Chromium 原生书签文件的解析、读写与 Profile 解析 |
| `internal/mihomo` | Mihomo 下载校验、配置生成与子进程管理 |
| `internal/logging` | 统一记录系统 |
| `internal/paths` | 便携数据布局的唯一路径来源 |
| `internal/config`、`internal/settings` | 配置解析与 `config/settings.json` |
| `internal/singleinstance`、`internal/lifecycle` | 单实例锁与后台循环治理 |
| `internal/version` | 应用版本与构建元数据 |
| `internal/archcheck` | 架构分层、安全标签、前端约束与文档一致性的自动化校验测试 |
| `frontend/src` | 页面、组件、状态、工具 |
| `frontend/bindings` | Wails 生成的 TypeScript bindings，永不手工编辑 |

## 3. 前后端通信规范

- **Bindings**：Go 服务导出方法经 `wails3 generate bindings` 生成 TypeScript；当前 7 个服务、52 个方法。内部跨服务协作方法不导出到前端 bindings（通过包内非导出方法或包级接线函数协作，如 `service.WireProxy`）。前端只能调用明确注册的方法。
- **事件**：`app:status` 每 10 秒推送一次应用状态（前端也可调用 `AppService.GetStatus()` 按需获取）；另由后端在状态变更时推送轻量信号 `instances:changed`、`proxy:changed`、`sync:changed`，驱动对应页面即时刷新。
- **operation_id**：用户发起的变更操作由前端生成唯一 ID，作为 bindings 调用的第一个参数传入，贯穿该操作的全部日志记录；只读同步状态查询（`GetSyncCandidates`、`GetSyncState`、`ListSyncMonitors`）不传 `operationID`。
- **状态码**：`SyncStateView` 同时提供中文展示文本 `phase` 与稳定状态码 `phaseCode`（`stopped` / `starting` / `running` / `paused` / `stopping`），前端逻辑以 `phaseCode` 为准。
- **原生对话框**：选择浏览器程序、导入代理配置、日志导出保存位置由 `internal/app` 接线；服务层不依赖 GUI。
- **错误**：服务返回 `error`；错误文本直接展示给用户，因此不得拼接订阅 URL、Cookie、Token 等敏感内容。部分成功必须在错误文本中说明“已保存/需重启后生效”，不能只返回成功。
- **生成物**：`frontend/bindings` 不手工修改；导出方法或类型的注释会进入生成结果，修改后必须重新生成并提交。

## 4. 后端设计规范

### 4.1 分层与依赖

```text
model ← store ← service ← app / main
```

- `model` 只放数据类型，不依赖其他内部包。
- 所有核心 SQL 属于 `internal/store`，业务层不写裸 SQL。
- `internal/paths` 是路径唯一来源，业务代码不自行拼接应用目录。
- 服务之间通过共享字段或函数字段钩子协作（例如 `InstanceService.ProxyPortFor`），不把内部协作方法暴露成前端可调用方法。
- 不使用 ORM，不为“以后可能”预留抽象层。

### 4.2 服务职责

| 服务 | 职责 |
| --- | --- |
| `AppService` | 应用状态与主题设置 |
| `InstanceService` | 实例 CRUD、Profile 分配/重命名/换绑、进程启动/关闭/监控、重启对账 |
| `BrowserService` | 浏览器路径登记与实例内核关联解析 |
| `BookmarkService` | 书签资源库、实例真实书签分发、聚合搜索、编辑与删除 |
| `SyncService` | 多开同步会话、窗口排列与镜像 |
| `ProxyService` | Mihomo 核心、代理源/节点、实例绑定与测速 |
| `DataService` | 版本、数据库状态、日志查看、日志容量设置与导出 |

### 4.3 错误与状态

- 所有外部输入必须校验；无法确认的状态不得猜测。
- 破坏性操作（删除实例文件、关闭/启动实例、更换 Profile）在状态不明时一律拒绝并说明原因。
- 允许“部分成功”，但必须让用户看到真实结果：例如代理绑定已写库、核心热重载失败时，错误必须写明“修改已保存，重启核心后生效”。
- 禁止静默吞掉会影响用户判断的错误；后台可降级的失败至少写入统一日志。
- 后台 goroutine 的 panic 必须被捕获并记录，不能拖垮整个应用。

### 4.4 并发与生命周期

- **实例文件锁**：`fileMu` + 每实例锁串行化启动、删除、重命名/换绑和书签文件读写；门禁判断与实际文件操作必须处于同一把实例锁内；实例名大小写不敏感查重由 `nameMu` 串行化，锁获取严格遵循 `fileLock → nameMu → rtMu` 顺序。
- **运行时锁**：`rtMu` 保护运行进程映射、过渡状态和“无法确认”集合；进程监控协程退出时更新状态。
- **代理锁**：`ProxyService` 的互斥锁串行化核心启动/停止、配置生成、绑定写入与热重载。
- **同步**：每个会话有自己的状态与关闭流程；跟随实例的输入派发相互隔离，单个 follower 故障不影响主控和其他 follower。
- **规则**：新增并发路径必须复用既有锁或明确引入新的锁层级并说明顺序；不要为同一状态再造第二套锁。
- **取消**：长任务使用 `context`；进程等待、网络请求、CDP 调用都有超时。
- **后台循环**：由 `internal/lifecycle` 在应用 context 下统一治理；关闭时先排空循环，再关闭数据库等共享资源。

### 4.5 记录与测试

- 用户操作、运行事实、错误统一写入 `internal/logging`；日志写入失败不得使业务操作失败。
- 测试使用 `t.TempDir()` 的数据库和目录，永不指向真实用户数据。
- 可替换的外部依赖（进程启动器、CDP、文件选择器、保存对话框）通过函数字段或接口注入，便于确定性测试。

## 5. 前端设计规范

### 5.1 外壳与布局

- 左侧固定侧栏，宽 240px；顶部标题栏高 56px；页面内容区使用 24px 内边距。
- 侧栏只放品牌、七个一级页面入口；顶部栏只显示当前页面名和全局通知入口。
- 页面内部不再重复一级标题；操作按钮放在页面自己的工具栏，列表滚动时标题与工具栏保持可见。
- 实例页等表单/表格页限制内容最大宽度；宽表格允许横向滚动，不挤压列。
- 主窗口默认 1280×800，最小 1024×640；布局需在该范围保持可用。

### 5.2 主题与颜色

三套主题：`light`（默认）、`warm`、`dark`。主题由 `<html data-theme="...">` 切换，全部颜色来自 `frontend/src/index.css` 的 CSS 变量；组件不得写死十六进制颜色。

主要 token 分组：

- 背景：`--app-bg`、`--sidebar-bg`、`--topbar-bg`、`--panel-bg`、`--input-bg`
- 边框：`--border`、`--border-strong`
- 文字：`--text-main`、`--text-dim`、`--text-faint`、`--text-disabled`
- 主色：`--accent`、`--accent-contrast`、`--accent-soft`
- 状态：`--ok`、`--warn`、`--warn-bg`、`--danger`、`--danger-bg`、`--danger-border`、`--danger-contrast`
- 其他：`--badge-bg`、`--hover-bg`、`--overlay`、`--scrollbar`

主题选择由 `AppService.SaveTheme` 持久化到 `config/settings.json`；保存失败时前端回滚到上一个主题并提示。首次启动默认浅色。

### 5.3 字体与数字

- UI 字体：`"Segoe UI", system-ui, -apple-system, "Helvetica Neue", Arial, sans-serif`。
- 数字/路径字体：`"Cascadia Code", Consolas, "SF Mono", monospace`。
- 正文以 `text-sm`（14px）为主，辅助信息 `text-xs`（12px），页面标题 `text-xl`（20px）。
- 金额、价格、数量、端口、百分比使用等宽字体与 `tabular-nums`，避免实时刷新时横向抖动。

### 5.4 组件与交互

- 所有页面复用 `frontend/src/components/ui` 的按钮、弹窗、表格、空态、页头等组件；不在页面内另造一套样式。
- 弹窗：打开时焦点进入第一个可聚焦元素（或 `data-autofocus`），关闭后焦点回到触发元素；Tab 在弹窗内循环。
- Esc：只有最上层弹窗响应；一次 Esc 只关一层。
- Enter：输入框内提交；`<select>`、`<textarea>`、按钮、链接不触发提交；带 `data-no-submit` 的输入框（如节点搜索框）由组件自己处理 Enter。
- 通知：一套数据、两种展示。所有操作结果进入通知台（最近 80 条，仅内存）；显式标记的重点结果同时浮窗（最多 3 条，每条 3 秒）。
- 加载/空态/错误态必须分开：加载中显示加载，空数据显示空态，加载失败显示错误与重试，不能用空态伪装失败。
- 表格行内操作使用轻量按钮；删除类操作使用行内两步确认或确认弹窗。

### 5.5 前端状态边界

- 应用 store：当前页面、后端状态、主题。
- 通知 store：通知台与浮窗。
- 页面本地状态：选中项、弹窗、筛选、表单草稿。
- 列表刷新：页面可见时通过后端事件推送（`instances:changed`、`proxy:changed`、`sync:changed`）即时刷新，并保留 15 秒低频兜底轮询；页面隐藏时停止订阅与轮询，回到页面时刷新一次。

## 6. 运行机制

### 6.1 启动与关闭

`main.go` 启动顺序固定：

1. `config`/`paths` 从可执行文件目录解析便携布局，创建目录并探测可写性；不可写时明确报错中止，不回退到 `%AppData%`。
2. `singleinstance` 取得按安装划分的 `data/app.lock`。锁由操作系统仲裁，持有者退出自动释放；第二次启动写 `data/activate.request` 请已运行实例聚焦窗口，然后不碰日志与数据库直接退出。
3. `logging` 打开日志系统（在单实例锁之后、数据库与服务之前；关闭时在数据库之后、实例锁之前或同阶段安全关闭）。
4. `database` 打开 SQLite 并应用待执行迁移；升级前先做经验证的备份。
5. 构建服务：AppService（加载设置并应用日志容量）→ InstanceService（对账运行身份记录）→ BrowserService → BookmarkService → DataService → SyncService → ProxyService（经 `service.WireProxy` 接线实例启动的代理端口查询钩子）。
6. `app` 组装 Wails 并运行。后台循环：状态事件每 10 秒、激活信号监视每 500 毫秒，由 `lifecycle` 治理。

关闭顺序：应用停止并排空后台循环 → 同步服务清理活动会话（释放 CDP 连接与窗口钩子）→ 实例服务排空进程监视协程（不触碰已运行的浏览器）→ 代理服务停掉自有 Mihomo 核心 → 数据库 → 实例锁 → 日志。DeBrowser 退出不关闭用户浏览器。

### 6.2 浏览器实例与进程

- **登记**：`BrowserService` 只保存用户选择的绝对路径与显示名；不做身份、版本、签名或存在性检查，不自动检测浏览器。同一路径重复登记返回既有记录；被实例引用的登记不能移除。
- **关联**：实例存 `kernel_id`，可执行路径不落库、按 ID 实时解析；`kernel_name` 是关联时的显示快照。
- **启动**：校验 Profile 位于 `data/profiles/` 内（缺失时补建空目录），以 `--user-data-dir=<绝对路径>` 启动，并分配仅回环的 CDP 端口（`--remote-debugging-address=127.0.0.1`）。
- **身份核验**：PID + 进程创建时间 + 可执行路径 + 命令行中的 `--user-data-dir` 精确相等；任一信号缺失或不一致即失败，不猜测。
- **关闭**：只对已核验的被跟踪进程投递 `WM_CLOSE`（等同用户点关闭）；从不按进程名全局结束，从不强制结束进程树。超时未退出则如实报告“关闭未完成”，实例保持运行中。
- **退出感知**：每个被跟踪进程有监控协程；用户关窗或崩溃都会更新状态并删除身份记录。
- **重启恢复**：按 `instance_runtime` 逐项重新核验；通过则重新接管（并从命令行恢复回环 CDP 端口）；证明失效则清除并置为已关闭；进程仍在但身份无法确认时进入“无法确认”保护状态，冻结启动、关闭、删除、重命名/换绑，只保留无风险查看（在拒绝启动/关闭前会按需再尝试一次核验以自动恢复）。

### 6.3 Profile 隔离

每个实例绑定 `data/profiles/` 下的一个文件夹，浏览器以它为 `--user-data-dir`。实例与文件夹一对一由数据库唯一约束与服务检查共同保证。

- 新建：默认顺序编号（P-1、P-2……，只增不减、永不复用）、自定新建、绑定已有未绑定文件夹（不复制内容）。
- 编辑：重命名当前文件夹（数据随文件夹移动）或更换绑定（原文件夹保留在磁盘）。
- 删除：默认只删记录、保留文件夹；显式“删除实例及实例文件”才删除，流程为：路径与符号链接/重解析点校验（`verifiedProfileTarget` 证明真实路径严格位于受管 `profiles` 目录内）→ 重命名移入隔离目录 → 删除数据库记录（失败时自动重命名回原路径）→ 清理隔离目录（`os.RemoveAll`，遇只读属性时清除后重试）。
- 书签解析：实际 Profile 目录由 `chromebookmarks.ResolveProfileDir` 解析，优先 `Local State` 的 `profile.last_used`，缺失/无有效记录时仅在 `Default` 存在时回退；不扫描其他 Profile，并通过 `os.Lstat` 与真实路径解析拒绝指向 `userDataDir` 之外的符号链接或重解析点（junction）。

### 6.4 代理

- **核心**：Mihomo v1.19.34 不随应用打包；首次启动从官方发布下载，先校验压缩包 SHA-256、再校验可执行文件 SHA-256，通过后安装到 `data/mihomo/`。核心以 DeBrowser 子进程运行；Windows 下加入 Job Object，应用退出时一并结束，不留孤儿。
- **控制器**：只监听 `127.0.0.1:19097`，随机密钥保存在 `data/mihomo/`；端口被占用时明确报错，不接管其他程序。
- **来源**：订阅下载解析，或本地 Clash/Mihomo YAML 导入（副本保存在 `data/mihomo/sources/`）。订阅地址（`proxy_sources.subscription_url`）与节点完整定义（`proxy_nodes.config_json`）均以便携明文存于 `data/debrowser.db`，支持整个应用文件夹跨电脑直接迁移；Go 模型字段标记 `json:"-"`，不向前端序列化，也不写入日志。
- **绑定**：绑定关系只有一份（`instance_proxy_bindings`），代理页和实例页共用。每个绑定从 21001 起分配最低空闲本地端口，生命周期内保持不变。核心配置由数据库生成：全部节点 + 每绑定一条 loopback 监听，通过 Mihomo 的 `proxy:` 字段直达节点，不引入规则、规则组或运行模式。
- **启动门禁**：无绑定直连；有绑定且核心运行、监听可用时追加 `--proxy-server=http://127.0.0.1:<port>`；有绑定但核心未运行或监听不可用则明确拒绝启动，绝不静默直连。
- **热重载**：核心运行期间修改绑定或删除已绑定实例会重新生成配置并热重载，及时释放旧监听端口；失败时错误写明“修改已保存，重启核心后生效”，不回滚数据。
- **测速**：手动触发，固定测试目标，单节点超时 5 秒，有限并发（8）；结果只显示，不落库。

### 6.5 书签

两套完全独立的数据：SQLite `bookmark_nodes` 树，与各实例 Profile 下的 Chromium 原生 `Bookmarks` 文件。

- 资源库编辑/删除不影响实例；实例书签修改不回写资源库；分发只通过显式同步。
- 文件读写前必须确认所选目标实例已停止（按运行时生效状态，不只看数据库）；运行中或无法确认一律禁止。前端同步弹窗只检查并关闭所选目标实例，不强行要求未选中的运行中实例关闭。
- 写入流程：同目录临时文件 → 校验 → 原文件保存为 `Bookmarks.debwbak` → 原子替换。
- 分发：把资源库所选节点写入目标实例书签栏；同一文件夹内 URL 相同跳过，同名文件夹复用，只增不删。
- 聚合搜索只返回名称、URL 和不同实例数量，不暴露实例名或明细；精确目标只在后端短期会话中保存，执行前重新核对实例状态与节点路径。

### 6.6 多开同步

一个主控实例、多个跟随实例。经每个实例独立的回环 CDP 连接：

- 同步主控的标签创建、关闭、切换、已提交导航和刷新；页面事件由隔离执行环境中的观察脚本捕获，再以 CDP 输入在跟随实例执行。
- 只有 CDP 能确认的效果才同步；浏览器原生界面无法确认的效果不模拟。
- 窗口排列与主窗口镜像经 `internal/winmgr` 完成；开始同步先建立主窗口几何基线，排列/恢复与镜像互斥，暂停期间不执行镜像。
- 单个 follower 故障不影响其他实例和主控；恢复同步时如果系统暂停原因仍在，如实返回原因，不虚假成功。

### 6.7 日志

`internal/logging` 是唯一记录系统，三条 JSONL 流存放在 `data/logs/`（按日期命名、2 MB 分卷）：

- 运行记录：保留 30 天。
- 操作记录：保留 90 天。
- 错误记录：保留 90 天。

统一事件模型，以 `operation_id` 关联一次操作。三条流共用一个用户可配置总容量（默认 100 MB）；超出时按时间从早到晚整文件删除最旧的已轮转归档文件，当前正在写入的活动文件永不删除或原地重写。落盘前清洗：凭据类字段整体丢弃，自由文本脱敏；写入失败只累计计数，不使业务失败。

数据管理页可按类别与日期范围导出 ZIP，包含逐文件 SHA-256 清单；导出前做敏感性扫描，命中即中止，路径脱敏。

## 7. 数据目录

| 路径 | 内容 |
| --- | --- |
| `data/debrowser.db` | SQLite 数据库 |
| `data/profiles/` | 各实例的 Profile |
| `data/logs/` | 三类 JSONL 记录 |
| `data/backups/` | 迁移前数据库快照 |
| `data/mihomo/` | Mihomo 核心、生成配置、导入文件副本、控制器密钥 |
| `config/settings.json` | 用户设置（主题、日志容量） |
| `webview2-data/` | 应用窗口的 WebView2 用户数据 |

## 8. 安全边界

- **Profile 隔离**：实例文件互不共享；运行中的实例之间不共享用户数据目录；不在浏览器使用期间复制活动 Profile；不宣称指纹隔离。
- **删除保护**：拒绝删除运行中实例、拒绝 `profiles` 根目录本身、拒绝无法证明严格位于受管根内的目标（含符号链接、重解析点与每个路径组件）；先重命名移入隔离目录，数据库记录删除成功后才执行 `RemoveAll` 清理（数据库删除失败则自动还原）；无法保证时失败关闭。
- **进程操作**：只操作 DeBrowser 自己启动并核验过的浏览器进程和自己启动的 Mihomo 核心；身份不明时冻结，不误关、误删。
- **凭据与便携性**：订阅地址（`proxy_sources.subscription_url`）与节点完整定义（`proxy_nodes.config_json`）以便携明文保存在本地 `data/debrowser.db` 中以支持跨电脑直接迁移；Go 模型标记 `json:"-"`，不向前端序列化，且不写入日志或错误文本。
- **记录**：永不记录 Cookie、密码、Token、订阅地址、代理节点明文配置、浏览器历史或网页内容；CDP、代理监听和控制器都只绑定回环地址。
