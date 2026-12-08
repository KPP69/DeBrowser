# DeBrowser

DeBrowser 是一款面向 Windows x64 的本地优先（Local-First）多配置浏览器管理工具，基于 **Go 1.26 + Wails v3 + React 18 + TypeScript + SQLite** 构建，采用纯绿色便携形态运行。

## 核心功能

- **浏览器实例管理**：为每个实例分配独立的 `data/profiles/<dir>` 用户数据目录、独立内核绑定、独立代理监听端口与独立 CDP 调试端口；支持安全启停、批量并发启停（并发上限 4）、异步隔离删除与启动进程身份对账。
- **浏览器内核登记**：手动登记本地 Chromium/Chrome/Edge 等可执行文件路径（纯路径记录，不修改或删除浏览器本体），支持随时重新选择路径与引用保护删除。
- **代理核心与节点管理**：内置官方固定版本 Mihomo 核心自动下载与 SHA-256 双重校验；支持订阅链接与本地 Clash/Mihomo YAML 导入、协议白名单与 SSRF 防护、单核多监听端口分配、`proxy-providers` 共享节点与零断连热切换、按需节点测速。
- **多开同步**：基于本机回环 CDP 与隔离世界观察脚本，将主控实例的鼠标/滚轮/键盘/IME/标签页/窗口布局实时同步到多个从控实例；支持手动与系统自动暂停、单从控故障隔离与一键排列窗口。
- **书签管理**：维护本地集中书签库（文件夹/书签/拖拽排序/搜索），支持在目标实例确认停止后同步写入 Chromium `Bookmarks` 文件，以及跨停止实例的聚合书签搜索与批量编辑/删除。
- **数据管理与统一日志**：内置 `run` / `operation` / `error` 三类 JSON Lines 滚动日志与全局可配置容量上限（位于「数据管理」页面），支持按分类与日期范围脱敏导出带 SHA-256 清单的 ZIP 压缩包。
- **系统设置**：支持浅色（默认）/ 深色 / 暖色主题即时切换与便携数据目录状态查看。

## 纯绿色便携目录结构

解压或编译得到 `DeBrowser.exe` 后直接运行，所有数据保存在同级 `data/` 目录中（不写入 `%APPDATA%` 或系统注册表）：

```text
DeBrowser.exe
data/
  debrowser.db          # SQLite 主数据库（WAL 模式）
  settings.json         # 用户设置（主题、日志总容量上限）
  debrowser.lock        # 单实例文件锁（LockFileEx 偏移 4096）
  activate.request      # 二开窗口激活信号
  profiles/             # 各浏览器实例独立 --user-data-dir 目录
  mihomo/               # Mihomo 核心二进制、nodes.yaml、config.yaml、core.log
  logs/                 # run / operation / error 三类按日分卷 JSONL 日志
  webview2/             # Wails WebView2 用户数据目录
```

## 本地构建与开发

环境要求：Windows 10/11 x64、Go 1.26.10、Node.js 22、Wails CLI `v3.0.0`。

```powershell
# 安装前端依赖
cd frontend && npm ci && cd ..

# 生成 Wails TypeScript 绑定
wails3 generate bindings -clean=true -ts -i

# 运行前端类型检查、测试与构建
cd frontend && npm run typecheck && npm test && npm run build && cd ..

# 运行后端检查与全量测试（含属性测试）
go vet ./...
go test ./...

# 构建 Windows x64 便携可执行文件（输出至 bin/DeBrowser.exe）
wails3 build
```

## 文档索引

- [工程规范与约束](AGENTS.md)
- [系统架构文档](docs/ARCHITECTURE.md)
- [后端设计文档](docs/BACKEND.md)
- [前端设计文档](docs/FRONTEND.md)
- [数据库设计文档](docs/DATABASE.md)
