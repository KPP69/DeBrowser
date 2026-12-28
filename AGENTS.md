# DeBrowser — AI Agent 开发规则

仅保留不可代码化的产品、安全与协作底线；机械守卫由 `go test -race ./internal/archcheck` 与 `go vet` 自动强制（规则盘点见 [docs/ablation-report.md](docs/ablation-report.md)）。

| 场景 | 按需查阅 |
| --- | --- |
| 产品定位、功能与目录 | [README.md](README.md) |
| 系统架构、前后端规范、并发与运行机制 | [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) |
| 表结构、约束与迁移规则 | [docs/DATABASE.md](docs/DATABASE.md) |
| 环境、命令、测试、CI 与分支流程 | [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) |
| 面向用户的变更记录 | [CHANGELOG.md](CHANGELOG.md) |

## 1. 产品范围与技术边界

- **定位与克制**：Windows 11 x64 便携式多 Profile 浏览器管理器（模块化单体）；优先简单成熟方案，不擅自扩需求、升大版本或引入 ORM/Electron/Docker/Redis/MongoDB/微服务/GraphQL。
- **产品底线**：无欢迎页，固定 6 个一级页面（默认「浏览器实例」）；浏览器登记仅存路径（不探测/签名/下载）；未实现功能不留入口、不用假数据。
- **明确不做**：程序内更新、日志导出、完整备份/恢复、遥测、诊断包、指纹隔离、自定义代理规则系统/规则组/运行模式切换开关（仅保留内置离线国内直连分流规则）。

## 2. 安全与数据红线

- **隔离与迁移**：实例与 Profile 一对一、不共享或复制活动 Profile；`internal/database/migrations/` 仅追加，禁改/删既有迁移。
- **进程与删除**：四项身份核验（PID + 创建时间 + 可执行路径 + 精确 `--user-data-dir`），不明即冻结危险操作；仅关闭已核验进程（无运行实例时静默退出，有运行实例时经确认后优雅关闭受管浏览器）；删文件须证严格位于受管根内（拒符号链接/重解析点）并经隔离重命名与 DB 回滚保护；Mihomo 子进程挂入 Windows Job Object 防孤儿。
- **凭据与诚实反馈**：Cookie 与 Profile 内容不入库；敏感凭据不入日志或错误文本，拼外部错误前先剥离 URL；日志失败不阻断业务；部分成功如实告知，加载/空态/错误三态分离，锁内避长 IO。

## 3. 分支、文档与汇报纪律

- **分支与生成物**：日常在 `test` 或其子分支，禁直推 `dev`/`main`；未经批准不合并、强推、改历史或删分支；永不手改 `frontend/bindings`（改导出 Go 接口后按 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) 重新生成并提交）。
- **同步与汇报**：行为或结构变更同提交同步受影响文档；遇阻塞或数据安全/迁移风险先请示；不私建 LICENSE；区分本地检查、CI 与 Windows 11 实机验收，收尾列变更清单、实测结果与限制。
