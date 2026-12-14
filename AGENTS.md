# DeBrowser — AI Agent 开发规则

本文档只保留不可程序化的核心工程与产品约束。机械规则由 `go test ./internal/archcheck` 自动校验；改动前请按需查阅对应文档：

| 场景 | 按需查阅 |
| --- | --- |
| 产品定位、功能与目录 | [README.md](README.md) |
| 系统架构、前后端规范、并发、运行机制、安全边界 | [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) |
| 表结构、约束、迁移规则与迁移前备份 | [docs/DATABASE.md](docs/DATABASE.md) |
| 环境、命令、测试、CI、构建与分支流程 | [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) |
| 面向用户的变化记录 | [CHANGELOG.md](CHANGELOG.md) |

## 1. 核心原则与范围边界

- **定位**：轻量、本地优先、便携式的 Windows 11 x64 多 Profile 浏览器管理应用（Go 1.26 + Wails v3 + React 18 + SQLite，模块化单体）。
- **简单可靠**：优先成熟方案，不堆叠技术机制，不做过度设计；不擅自扩大需求或推翻已定方案，先查代码与文档再修改。
- **锁定技术栈**：使用 `go.mod` 与 `frontend/package.json` 锁定版本；未经批准不升级大版本，不引入 ORM、Electron、Docker、Redis、MongoDB、微服务或 GraphQL。
- **产品底线**：无欢迎页，固定七个一级页面（默认「浏览器实例」）；仅简体中文；浅色（默认）/暖色/深色三套主题（全部用 `index.css` CSS 变量）；浏览器登记为纯路径登记（不做探测/签名/下载）；未实现功能不留入口、不用假数据。
- **明确不做**：程序内更新、完整备份/恢复、遥测、诊断包、指纹隔离、代理规则系统/规则组/运行模式。

## 2. 安全与数据红线

- **便携隔离**：全部数据位于可执行文件旁便携目录（路径唯一来源 `internal/paths`），永不回退 `%AppData%`/`%LocalAppData%`；实例与 Profile 一对一，不共享/复制活动 Profile。
- **进程与删除保护**：四项身份核验（PID + 创建时间 + 可执行路径 + 精确 `--user-data-dir`），无法确认即冻结危险操作；仅对已核验进程优雅关闭，DeBrowser 退出不关闭用户浏览器；删除实例文件须证明严格位于受管根内（拒绝符号链接/重解析点）并经隔离重命名与 DB 删除回滚保护；Mihomo 子进程用 Windows Job Object 防孤儿。
- **凭据与日志**：Cookie 与 Profile 内容永不入库；`proxy_sources.subscription_url` 与 `proxy_nodes.config_json` 以便携明文存于本地 SQLite，Go 模型保持 `json:"-"`，永不暴露给前端、日志或错误文本；拼接外部错误前先剥离 URL 等敏感信息；日志写入失败不得导致业务失败。
- **数据库迁移**：`internal/database/migrations/` 只追加不改不删；正式基线 `0001_baseline.sql`（8 张表）。
- **诚实反馈**：部分成功必须如实说明（如“已保存，重启核心后生效”）；加载/空态/错误三态分离；复用既有锁与状态所有者，锁内避免长 IO。

## 3. 机械校验与提交前检查

提交前运行与改动相称的检查（详见 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)）：
- 后端：`gofmt -l .`、`go vet ./...`、`go test -race ./...`（含 `internal/archcheck` 自动校验分层、`json:"-"`、便携路径、迁移编号、前端 token/中文/测试清单、文档链接与 CI 一致性）、`go build ./...`。Go 测试必须使用 `t.TempDir()`。
- 前端（`frontend/`）：`npm run typecheck`、`npm test`、`npm run build`。修改导出 Go 服务方法或类型后执行 `wails3 generate bindings -clean=true -ts -i` 并提交，永不手改 `frontend/bindings`。
- 汇报时区分本地检查、CI 结果与 Windows 11 实机验收，不以 CI 全绿冒充实机验收。

## 4. 分支、文档同步与执行规范

- **分支**：日常在 `test` 或从 `test` 拉分支；`dev`/`main` 不得直接提交；未经批准不合并、强推、改写历史或删分支；开工前核对基线。
- **文档同步**：代码变更必须在同一提交更新受影响的文档；发现文档与代码冲突视为缺陷，当场修正。
- **执行**：按项目负责人范围执行，阻塞或涉及数据安全/迁移风险时停下请示；不未经询问创建 LICENSE；每轮以变更清单、实测命令结果与限制收尾。
