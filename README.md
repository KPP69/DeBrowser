<p align="center">
  <img src="./build/appicon.png" alt="DeBrowser" width="84" height="84" />
</p>

<h1 align="center">DeBrowser</h1>

<p align="center">Windows 11 便携式多开浏览器管理终端</p>

## 界面功能

浅色默认主题（支持暖色、深色切换，仅简体中文），无欢迎页，固定 7 个一级页面（默认进入「浏览器实例」），全部操作结果统一进入内存通知台（最近 80 条，重点结果右上角浮窗 3 秒、最多 3 条）：

- **浏览器实例**：实例 CRUD、一对一独立 Profile 绑定（顺序编号/自定/复用已有）、批量创建/启动/关闭/删除与事件驱动状态同步。
- **代理配置**：原生 Mihomo 核心按需下载与双重 SHA-256 校验、订阅/本地 YAML 导入、节点并发测速与每实例独立回环端口绑定。
- **浏览器内核**：本机已有浏览器程序纯路径登记（仅存绝对路径与显示名，不做探测/签名/下载），实例按 ID 实时解析关联。
- **书签管理**：本地 SQLite 书签资源库（文件夹树）、向已确认停止实例单向分发书签、跨实例聚合搜索与批量编辑/删除真实书签。
- **多开同步**：一主多从回环 CDP 标签页/导航/页面操作同步，支持多显示器窗口排列、还原与主窗口几何镜像。
- **数据管理**：查看应用版本与数据库状态，配置日志总容量上限（默认 100 MB），按类别（运行/操作/错误）与日期范围流式脱敏导出含 SHA-256 清单的 ZIP 日志包。
- **系统设置**：浅色/暖色/深色三套 CSS 变量主题切换。

明确不提供：浏览器指纹隔离、独立 Chromium 下载/安装、代理规则系统/规则组/运行模式、程序内更新、完整备份/恢复、遥测或诊断包。

## 核心机制

全链路围绕「本地便携、进程可证、失败关闭（fail-closed）」设计（完整细节见 [`docs/ARCHITECTURE.md`](./docs/ARCHITECTURE.md)）：

| 模块 | 实现方式 | 核心不变量与安全底线 |
| --- | --- | --- |
| 实例与 Profile | 一对一受管目录 + 四项进程核验 | 核验失败即冻结危险操作；退出不关闭用户浏览器；删除拒绝符号链接/重解析点并经隔离重命名与 DB 回滚保护 |
| 浏览器内核 | `external_browsers` 纯路径登记 | 被实例引用的登记拒绝移除；启动前实时解析路径，不探测或下载浏览器 |
| 多开同步 | 每实例独立 `127.0.0.1` CDP + `winmgr` | 主从标签严格 1 对 1 映射；暂停态零从窗口变更；单 follower 故障与弹窗断连不拖垮主控 |
| 代理核心 | 原生 Mihomo v1.19.34 + 21001+ 回环监听 | Windows Job Object 防孤儿进程；有绑定但核心未运行时拒绝启动绝不静默直连；凭据字段 `json:"-"` |
| 书签管理 | 资源库 DAG + Chromium `Bookmarks` 原子写盘 | 读写前强停机门禁；拒绝 Junction 越界与重复/空节点 ID；写盘前留 `.debwbak` 并剥离过期 `checksum` |
| 统一日志 | `internal/logging` 三流 JSONL（2 MB 分卷） | 落盘前剥离凭据与 URL；按总容量整文件清理最旧归档；日志写入失败永不阻断业务 |

- **身份核验与删除保护**：仅对同时满足 PID、进程创建时间、可执行路径与精确 `--user-data-dir` 四项核验的进程投递 `WM_CLOSE`，永不按进程名全局强杀。
- **并发与锁序**：实例文件操作、大小写不敏感重名校验与运行时状态严格遵守 `fileLock → nameMu → rtMu` 锁序，活动 `lockfile` 持有期间禁止换绑与重命名。
- **凭据与便携平衡**：订阅地址（`proxy_sources.subscription_url`）与节点配置（`proxy_nodes.config_json`）以便携明文存于 `data/debrowser.db` 支持整目录跨机迁移，Go 模型强制 `json:"-"`，绝不进入前端、日志或错误文本。

## 技术架构

- **核心技术栈**：Wails v3.0.0 + Go 1.26 + React 18 / TypeScript 5.9 / Vite 8 / Tailwind CSS 4 / Zustand 5 + 纯 Go SQLite（`modernc.org/sqlite`，WAL / `synchronous=FULL` / `foreign_keys=1` / 单连接）+ CDP + Mihomo v1.19.34。
- **安全与一致性**：模块化单体（一个 Go 二进制内嵌 React 前端）；前端仅通过 Wails bindings 与类型化事件通信；全部便携路径唯一来源 `internal/paths`；核心分层、凭据标签、中文界面与文档一致性由 `go test ./internal/archcheck` 自动校验。
- **便携单目录持久化**：所有数据仅读写可执行文件同级目录，永不回退 `%AppData%` / `%LocalAppData%`（退出后整目录复制即可跨电脑迁移，运行中浏览器不随迁移）：

```text
DeBrowser/
  debrowser.exe
  data/
    debrowser.db    # SQLite WAL（8 张业务表 + schema_migrations）
    profiles/       # 各实例一对一受管 Profile 目录（P-1、P-2……）
    logs/           # run / operation / error 三类 JSONL 日志（2 MB 分卷）
    backups/        # 数据库迁移前 VACUUM INTO 一致性快照
    mihomo/         # Mihomo 核心、生成配置、导入源副本与控制器随机密钥
  config/
    settings.json   # 主题与日志总容量设置
  webview2-data/    # 应用主窗口 WebView2 用户数据
```

`debrowser.db` 包含 8 张业务表：`browser_instances`、`external_browsers`、`bookmark_nodes`、`instance_runtime`、`profile_counter`、`proxy_sources`、`proxy_nodes`、`instance_proxy_bindings`。

## 快速开始

目标平台为 **Windows 11 x64**（需预装 WebView2 运行时及至少一个本机已有浏览器；项目尚未发布正式版本，当前从源码构建运行，完整环境说明见 [`docs/DEVELOPMENT.md`](./docs/DEVELOPMENT.md)）：

```powershell
# 安装前端依赖并启动桌面开发模式
cd frontend; npm ci; cd ..
wails3 dev

# 修改导出 Go 服务方法或类型后重新生成 TypeScript bindings
wails3 generate bindings -clean=true -ts -i

# 后端格式化、静态检查与全量测试（含 internal/archcheck 与属性/状态机测试）
gofmt -l .
go vet ./...
go test -race ./...

# 前端类型检查、单测与生产构建
cd frontend; npm run typecheck; npm test; npm run build; cd ..

# 构建 Windows x64 应用
wails3 build
```

推送 `main` / `dev` / `test` 或发起 Pull Request 后，`.github/workflows/ci.yml` 自动在 `windows-latest` 执行全量检查、bindings 零漂移校验与 Windows x64 构建产物上传。

## 文档索引

| 文档 | 说明 |
| --- | --- |
| [`docs/ARCHITECTURE.md`](./docs/ARCHITECTURE.md) | 系统架构、前后端设计规范、七大运行机制、并发锁序与安全边界 |
| [`docs/DATABASE.md`](./docs/DATABASE.md) | 8 张业务表结构、SQLite 配置、只追加迁移机制与迁移前备份 |
| [`docs/DEVELOPMENT.md`](./docs/DEVELOPMENT.md) | 开发环境、常用命令、测试门禁、CI 流程、打包与分支规范 |
| [`AGENTS.md`](./AGENTS.md) | AI Agent 工程入口（不可程序化红线、`archcheck` 校验与文档同步规则） |
| [`CHANGELOG.md`](./CHANGELOG.md) | 面向用户的产品功能、行为与修复变更记录 |
