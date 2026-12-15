# DeBrowser — AI Agent 开发规则

仅保留不可程序化的产品、安全与协作底线；机械规则由 `go test -race ./internal/archcheck` 自动校验。改动前按需查阅：

| 场景 | 按需查阅 |
| --- | --- |
| 产品定位、功能与目录 | [README.md](README.md) |
| 系统架构、前后端规范、并发、运行机制、安全边界 | [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) |
| 表结构、约束、迁移规则与迁移前备份 | [docs/DATABASE.md](docs/DATABASE.md) |
| 环境、命令、测试、CI、构建与分支流程 | [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) |
| 面向用户的变化记录 | [CHANGELOG.md](CHANGELOG.md) |

## 1. 产品范围与技术边界

- **定位与克制**：Windows 11 x64 便携式多 Profile 浏览器管理器（模块化单体）；优先成熟简单方案，不擅自扩大需求、升级大版本或引入 ORM/Electron/Docker/Redis/MongoDB/微服务/GraphQL。
- **产品底线**：无欢迎页，固定七个一级页面（默认「浏览器实例」）；浏览器登记仅路径登记（不做探测/签名/下载）；未实现功能不留入口、不用假数据。
- **明确不做**：程序内更新、完整备份/恢复、遥测、诊断包、指纹隔离、代理规则系统/规则组/运行模式。

## 2. 安全与数据红线

- **隔离与迁移**：实例与 Profile 一对一、不共享/复制活动 Profile；`internal/database/migrations/` 仅追加新迁移，禁止修改或删除既有迁移文件。
- **进程与删除保护**：四项身份核验（PID + 创建时间 + 可执行路径 + 精确 `--user-data-dir`），无法确认即冻结危险操作；仅优雅关闭已核验进程，DeBrowser 退出不关闭用户浏览器；删除实例文件须证明严格位于受管根内（拒绝符号链接/重解析点）并经隔离重命名与 DB 删除回滚保护；Mihomo 子进程用 Windows Job Object 防孤儿。
- **凭据与诚实反馈**：Cookie 与 Profile 内容永不入库；敏感凭据永不写入日志或错误文本，拼接外部错误前先剥离 URL；日志写入失败不得导致业务失败；部分成功如实告知，加载/空态/错误三态分离，锁内避免长 IO。

## 3. 分支、文档同步与汇报纪律

- **分支与生成物**：日常在 `test` 或从 `test` 拉分支，`dev`/`main` 不得直接提交；未经批准不合并、强推、改写历史或删分支；永不手改 `frontend/bindings`（改动导出 Go 方法/类型后按 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) 重新生成并提交）。
- **文档与执行**：行为或结构变更必须在同一提交同步受影响文档；阻塞或涉及数据安全/迁移风险时停下请示；不未经询问创建 LICENSE。
- **诚实汇报**：区分本地检查、CI 结果与 Windows 11 实机验收，不以 CI 全绿冒充实机验收；每轮以变更清单、实测命令结果与限制收尾。
