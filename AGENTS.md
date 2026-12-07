# DeBrowser——AI Agent 开发规则

本文档是 DeBrowser 项目的工程规则，供 AI Agent 与自动化执行者遵循。人类开发者先读 [README.md](README.md)，前后端与数据库细则分别见 [docs/FRONTEND.md](docs/FRONTEND.md)、[docs/BACKEND.md](docs/BACKEND.md) 与 [docs/DATABASE.md](docs/DATABASE.md)。

## 1. 项目定位与核心原则

- DeBrowser 是轻量、本地优先的 Windows 11 x64 桌面多 Profile 浏览器管理应用。
- 核心原则：稳定、简单、可靠、容易维护；优先成熟方案；不为简单功能堆叠技术机制，不做过度设计。
- 便携优先：全部数据位于可执行文件旁的便携目录，永不回退到 `%AppData%`/`%LocalAppData%`，不扫描、不检测、不自动迁移外部数据。
- 界面只使用简体中文；不保留英文语言包、语言切换或相关架构。
- 不擅自扩大需求，不重新设计已经确定的方案；先查代码和文档，再开始修改。

## 2. 技术栈

- **后端与外壳**：Wails v3.0.0、Go 1.26、SQLite（`modernc.org/sqlite` 1.62.0，纯 Go 驱动）、CDP、Mihomo v1.19.34（运行时官方下载双阶段 SHA-256 校验，不随应用打包）
- **前端**：React 18.3.1、TypeScript 5.9.3、Vite 8.3.7、Tailwind CSS 4.3.5、Zustand 5.1.0、lucide-react 0.469.0

使用已锁定版本的依赖。未经项目负责人批准，不升级主要依赖大版本、不更换技术栈、不引入 Electron/Docker/Redis/MongoDB/微服务/GraphQL。

## 3. 架构约束

- 模块化单体：一个 Go 二进制内嵌 React 前端；Go 负责全部核心业务逻辑，React 只负责渲染、交互、表单和前端状态。
- 前端调用后端只通过 Wails Bindings；后端服务共 7 个：`AppService`、`InstanceService`、`BrowserService`、`BookmarkService`、`SyncService`、`ProxyService`、`DataService`。
- 凡持有后台协程或子进程的服务必须实现 `ServiceShutdown() error`（当前：`AppService`、`InstanceService`、`SyncService`、`ProxyService`），确保退出时先排空再关闭数据库与日志。
- 跨服务协作用包内非导出方法或函数字段钩子（如 `InstanceService.ProxyPortFor`），不把内部协作方法暴露到前端 bindings。
- 分层：`internal/model`（纯类型）→ `internal/store`（全部核心 SQL）→ `internal/service`（业务逻辑）；不使用 ORM，不把裸 SQL 散落到各包；`internal/version` 保持独立包避免循环依赖；`internal/paths` 是唯一路径来源。

## 4. 产品规则

- 应用直接启动：无欢迎页、无首次启动选择页，默认进入「浏览器实例」。
- 侧边栏固定 7 页：浏览器实例、代理配置、浏览器内核、书签管理、多开同步、数据管理、系统设置。
- 浏览器登记是纯路径登记：只保存用户所选程序的绝对路径与显示名，不自动检测或下载浏览器。
- 主题三套：浅色（默认）、暖色、深色；颜色只使用 `frontend/src/index.css` 中在用的 CSS 变量，不硬编码。
- 通知：一套数据、两种展示（通知台最近 80 条内存保存；显式标记的重点结果同时浮窗，最多 3 条、每条 3 秒）。
- 明确不做：程序内更新、完整备份/恢复、遥测、诊断包、指纹隔离、代理规则系统。

## 5. 浏览器实例与 Profile

- 每个实例有唯一 ID、独立 Profile 文件夹和独立管理的浏览器进程；实例与文件夹一对一。
- 运行中永不共享或复制活动 Profile；进程身份四项核验（PID + 创建时间 + 可执行路径 + 命令行 `--user-data-dir` 精确相等）任一失配即失败。
- 身份无法确认时进入 `unknown` 冻结态；进程退出后 `detachWatch` 必须确保清理，绝不永久锁死 `unknown`。
- 优雅关闭通过 `winProcess.handleMu` 保护 `p.exited` 与 `PostMessageW(WM_CLOSE)`，防止 Windows PID 复用误杀；DeBrowser 退出不关闭用户浏览器。
- 显式删档流程：`verifiedProfileTarget`（Windows 大小写不敏感 `isStrictSubpath` + 拒绝符号链接/重解析点）→ 隔离重命名 → 删库（失败回滚）→ `RemoveAll`；无法证明严格位于受管根内时拒绝并保留数据。

## 6. 数据库与数据安全

- SQLite 启用 WAL、`synchronous=FULL`、`foreign_keys=1`、`busy_timeout=5000`；当前为单连接（`SetMaxOpenConns(1)`）。`store.UpdateInstance` 严禁写入 `status` 列；内核移除与书签树变更须包入 `Store.WithTx`。
- Migration 只追加（`internal/database/migrations/NNNN_description.sql`），已合并迁移永不修改或删除；升级前通过 `VACUUM INTO` + `PRAGMA integrity_check` 生成快照备份。
- 浏览器 Cookie、Profile 内容永不进库；`subscription_url` 与 `config_json` 以便携明文存于 `data/debrowser.db`，Go 模型保持 `json:"-"`。
- 日志落盘前 `guardHandler` 必须同时清洗 `slog.Record.Message` 与全部 `slog.KindString` 属性（含 URL 凭据、键值密码/Token、`Bearer` Token 与长令牌）；本地代理文件导入须经 `io.LimitReader` 严格限制 32 MiB。

## 7. 前后端与测试质量规范

- 修改导出的 Go 服务方法或类型（含注释）后，须在仓库根目录重跑 `wails3 generate bindings -clean=true -ts -i` 并提交；`frontend/bindings` 永不手工编辑。
- 新增前端测试文件须同步加入 `frontend/package.json` 的 `test` 脚本；跨模块导入保持 `.ts` 后缀以兼容 `node --test`。
- 并发路径必须复用既有锁层级（引用计数 `fileLock[id]` → `rtMu`、`startStopMu` → `SyncService.mu` → `sess.mu` → `winMu`、`ProxyService.mu`），不新造第二套锁，锁内避免长 I/O。
- 修改后运行与改动相称的检查：`gofmt`、`go test ./...`、`GOOS=windows go vet ./...`、前端 `npm run typecheck` / `npm test` / `npm run build` 与 CI 全绿；Go 测试统一使用 `t.TempDir()`。CI 全绿不等于 Windows 11 实机验收通过。

## 8. 分支与 PR 流程

- `test`：日常测试分支。日常改动或重构从 `test` 拉取独立分支（如 `refactor/*`、`feature/*`、`fix/*`）。
- `dev`：集成分支（`test → dev` 需项目负责人批准）。
- `main`：稳定/发布分支（`dev → main` 需项目负责人决定）。
- 不得直接向 `main` 或 `dev` 提交；未经批准不得合并、强推、改写历史或删除分支。

## 9. 文档同步规则（全仓仅维护 6 份文档）

**代码变更必须在同一个 PR/提交中更新对应文档。** 本仓库只保留以下 6 份文档：

| 文档 | 负责内容 |
| --- | --- |
| `README.md` | 产品定位、功能列表、系统要求、基本使用、便携数据目录与文档导航 |
| `AGENTS.md` | 工程规则、锁定技术栈、架构与安全红线、分支流程与文档同步规则 |
| `docs/ARCHITECTURE.md` | 系统概览、目录结构、前后端通信规范、全链路运行机制与安全边界 |
| `docs/FRONTEND.md` | 前端目录、设计 Token、交互规范、数据流与前端命令/测试 |
| `docs/BACKEND.md` | 后端分层、7 服务职责、锁层级与并发不变量、Go 测试与 Windows 构建命令 |
| `docs/DATABASE.md` | SQLite 配置、表结构/索引、迁移规则与迁移前备份、数据安全边界 |

## 10. Agent 执行规则

- 范围与任务由项目负责人决定；指令缺失、矛盾或环境受限时，先报告具体阻塞点。
- 涉及数据安全、便携架构或迁移兼容性的设计变更，先说明风险并等待决定。
- 每轮以可核查证据收尾：变更文件清单、实际运行的检查及结果、未完成事项与限制；完成一轮后停下等待审查。
