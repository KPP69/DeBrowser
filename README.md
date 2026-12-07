# DeBrowser

DeBrowser 是轻量、本地优先的 Windows 11 x64 桌面多 Profile 浏览器管理应用，基于 Wails v3（Go + React）与纯 Go SQLite 构建，全部数据保存在可执行文件旁的便携目录中。

## 核心功能

- **浏览器内核登记**：纯路径登记本地 Chromium 系浏览器可执行文件，按 ID 实时关联实例；不自动探测系统浏览器、不提供独立浏览器下载。
- **浏览器实例与 Profile 隔离**：每个实例绑定 `data/profiles/` 下独立目录；支持新建、重命名、换绑、四项进程身份核验（PID + 创建时间 + 可执行路径 + `--user-data-dir`）、句柄锁保护的优雅关闭，以及“真实路径校验 → 隔离重命名 → 删库（失败回滚）→ 清理”的安全删档（默认仅删记录保留目录）。
- **本地代理管理（Mihomo）**：运行时按需从官方下载并两阶段校验（压缩包 + 可执行文件 SHA-256）Mihomo v1.19.34；Windows 下经 Job Object 托管防孤儿；支持订阅与本地 YAML（32 MiB 流式限流读取）导入、实例级回环端口绑定（21001 起）与手动测速。
- **书签管理**：SQLite 书签资源库与各实例 Profile 下的 Chromium 原生 `Bookmarks` 文件完全隔离；支持事务内无环树编辑、跨实例聚合搜索（不暴露实例名）以及只增不删的安全分发。
- **多开同步**：基于仅回环 CDP 连接与孤立世界页面捕获脚本，同步主控到多跟随实例的标签、导航与输入；通过 `internal/winmgr` 完成窗口排列与主窗口镜像。
- **数据管理与统一记录**：运行（30 天）/ 操作（90 天）/ 错误（90 天）三类 JSONL 日志共用统一容量上限（默认 100 MB），落盘前对正文与全部字符串属性执行脱敏，支持按类别与日期范围导出带逐文件 SHA-256 清单的 ZIP。

## 系统要求

- **操作系统**：Windows 11 x64（内置 WebView2 Runtime）
- **浏览器**：用户自行准备任意 Chromium 内核浏览器可执行文件（Chrome / Edge / Brave / Ungoogled Chromium 等）

## 基本使用

1. 将发布包解压到任意可写目录，直接运行 `DeBrowser.exe`（无欢迎页，默认进入「浏览器实例」页）。
2. 在「浏览器内核」页登记本地浏览器可执行文件路径。
3. 在「浏览器实例」页新建实例并启动；如需代理，在「代理配置」页导入来源并绑定节点。
4. 如需批量操作，可在「多开同步」页选择主控与跟随实例，或在「书签管理」页将资源库书签分发到已停止的实例。

## 便携数据目录

全部运行数据位于可执行文件旁的便携目录，**永不回退到 `%AppData%` 或 `%LocalAppData%`**，整个目录可直接复制到其他电脑运行：

| 路径 | 内容 |
| --- | --- |
| `data/debrowser.db` | SQLite 元数据库（实例、内核、书签库、代理来源/节点/绑定） |
| `data/profiles/` | 各实例独立 Profile 目录 |
| `data/logs/` | 运行、操作、错误三类 JSONL 记录 |
| `data/backups/` | 数据库升级前的 `VACUUM INTO` 完整性快照 |
| `data/mihomo/` | Mihomo 核心、生成配置、导入文件副本与控制器密钥 |
| `config/settings.json` | 主题与日志容量设置 |
| `webview2-data/` | 应用窗口的 WebView2 用户数据 |

## 文档导航

本仓库仅维护以下 **6 份** 核心文档，任何代码变更须在同一 PR 内同步更新对应文档：

- [AGENTS.md](AGENTS.md) — AI Agent 开发规则、架构与安全红线、分支流程及文档同步规则
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — 系统架构、目录结构、前后端通信规范、全链路运行机制与安全边界
- [docs/FRONTEND.md](docs/FRONTEND.md) — 前端目录、设计 Token、弹窗与交互规范、数据加载与测试命令
- [docs/BACKEND.md](docs/BACKEND.md) — 后端分层、7 个服务、锁层级与并发所有权、安全不变量及 Go 构建测试命令
- [docs/DATABASE.md](docs/DATABASE.md) — SQLite 配置、8 张业务表结构与索引、迁移机制、迁移前备份与数据安全边界
