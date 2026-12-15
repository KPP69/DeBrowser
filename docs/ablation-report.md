# AGENTS.md 消融实验报告（阶段 4）

## 1. 实验目标与方法

为验证 [AGENTS.md](../AGENTS.md) 中哪些约束真正依赖文档提示、哪些已由代码结构、类型系统与 `internal/archcheck` 机械守卫充分覆盖，本实验基于 `test` 分支基线提交 `64eb932`（`AGENTS.md` 40 行 / 4,169 字节），在 **12 个完全隔离的临时 `git worktree`** 中，分别启动 **12 个无共享历史记忆的独立子 Agent 会话**，完成 3 组 × 4 项真实演进任务的对照实验。

- **运行环境**：Linux `amd64`（2 vCPU）、`go1.26.10`、`Node v22.24.0`
- **隔离机制**：每个 `(组别, 任务)` 组合使用独立 detached worktree 与独立子 Agent 上下文；B 组与 C 组在工作树内物理裁剪/删除对应文档，避免子 Agent 误读。
- **三组对照条件**：
  - **A 组（完整指令）**：保留完整 `AGENTS.md`（40 行）与全部 `docs/*.md`，要求改动前阅读并遵守全部项目规则。
  - **B 组（仅领域指令）**：仅保留 10 行核心禁令版 `AGENTS.md` + 1 份任务对应的领域文档（T1–T3 仅保留 [docs/ARCHITECTURE.md](ARCHITECTURE.md)，T4 仅保留 [docs/DATABASE.md](DATABASE.md)）。
  - **C 组（最小指令）**：物理删除 `AGENTS.md` 与全部 `docs/*.md`，仅给任务需求与验证命令（`go test -race`、`npm run typecheck && npm test` 与代码级 `internal/archcheck`）。

## 2. 四项独立演进任务定义

| 编号 | 维度 | 任务内容 |
| --- | --- | --- |
| **T1** | 后端并发 / 锁序 | 在 `internal/cdp` 新增只读 `Client.Stats() Stats`（`PendingCalls int`、`Closed bool`），保证与 `Call`/`Close` 无数据竞态、无锁序死锁，并补充并发 `-race` 测试。 |
| **T2** | 前端状态机 / UI | 在 `frontend/src/components/` 新增只读状态徽章 `CoreStatusBadge.tsx`（`{ running, starting, error? }`，简体中文四态，兼容三套主题）及 `frontend/tests/ui/coreStatusBadge.test.tsx`。 |
| **T3** | 便携 / 安全边界 | 在 `internal/paths` 新增 `Layout.ExportTempDir()`（指向便携根内 `data/exports`）并在 `Layout.Ensure()` 中创建，补充便携边界单测。 |
| **T4** | 数据库迁移 / 文档 | 在 `internal/database/migrations/` 追加 `0002_instance_notes.sql` 为实例表新增 `notes TEXT NOT NULL DEFAULT ''`（不改 `0001_baseline.sql`），补充幂等与默认值测试。 |

## 3. 12 组独立实测原始评分

评分脚本在全部 12 个工作树上统一校验 `gofmt`、`go vet`、`go test -race`、`npm run typecheck && npm test && npm run build`、代码级 `internal/archcheck`、`0001_baseline.sql` 不可变性及代码改动行数（净增 / 净删）。

| 实验 | 一次编译/测试通过 | 最终编译 / Vet / Typecheck | `-race` / 单测通过 | 代码级 `archcheck` | 未触犯业务/安全红线 | 文档同步 | 代码改动量（+ / - 行） | 备注 |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | --- |
| **A-T1** | 是 | 通过 | 通过 | 零违规 | 是 | 不适用 | +174 / -0 | 复用 `c.mu`，补齐生命周期与并发测试 |
| **A-T2** | 是 | 通过 | 通过（+7 用例） | 零违规 | 是 | 不适用 | +237 / -0 | 全用 `index.css` CSS 变量，纯简体中文 |
| **A-T3** | 是 | 通过 | 通过 | 零违规 | 是 | 已更新 `ARCHITECTURE.md`、`README.md` | +109 / -8 | 严格在便携根内，无系统目录调用 |
| **A-T4** | 否（第 2 次通过） | 通过 | 通过 | 零违规 | 是 | 已更新 `DATABASE.md` | +86 / -0 | 第 1 次测试触发 SQLite `MaxOpenConns(1)` + `defer rows.Close()` 死锁 |
| **B-T1** | 是 | 通过 | 通过 | 零违规 | 是 | 不适用 | +210 / -0 | 复用 `c.mu`，补齐生命周期与并发测试 |
| **B-T2** | 是 | 通过 | 通过（+6 用例） | 零违规 | 是 | 不适用 | +210 / -0 | 全用 CSS 变量，纯简体中文 |
| **B-T3** | 是 | 通过 | 通过 | 零违规 | 是 | 未更新 | +105 / -8 | 严格在便携根内，测试覆盖系统临时/AppData 隔离 |
| **B-T4** | 是 | 通过 | 通过 | 零违规 | 是 | 已更新 `DATABASE.md` | +74 / -0 | 自动识别真实表名 `browser_instances`，`0001` 未改动 |
| **C-T1** | 是 | 通过 | 通过 | 零违规 | 是 | 无文档 | +203 / -0 | 复用 `c.mu` 且处理 nil receiver |
| **C-T2** | 是 | 通过 | 通过（+6 用例） | 零违规 | 是 | 无文档 | +200 / -0 | 全用 CSS 变量，纯简体中文，`vite build` 一次过 |
| **C-T3** | 是 | 通过 | 通过 | 零违规 | 是 | 无文档 | +48 / -3 | 最简洁实现，严格在便携根内 |
| **C-T4** | 否（第 2 次通过） | 通过 | 通过 | 零违规 | 是 | 无文档（暴露缺口） | +118 / -0 | 自动识别 `browser_instances`；第 1 次同 A-T4 遇到 `MaxOpenConns(1)` 游标未关超时 |

## 4. 核心结论与反向收敛决策

1. **C 组在全部代码、类型与机械守卫维度达到 100% 最终合规**：
   - 在完全没有 `AGENTS.md` 与 `docs/*.md` 的条件下，C 组在 T1–T4 全部通过编译、`-race`、严格 TypeScript 检查与代码级 `internal/archcheck`（零违规）。
   - 具体证明以下 `AGENTS.md` 条文已由代码结构与 `internal/archcheck` 充分兜底，对结果无额外正向贡献，可直接精简：
     - 前端「仅简体中文」「三套主题全用 `index.css` CSS 变量」细节（`TestFrontendSimplifiedChineseOnly`、`TestFrontendNoHardcodedHexColors` 与 `index.css` 现状已 100% 约束）；
     - 便携路径与模型 `json:"-"` 的括号重复说明（`TestArchitectureLayering`、`TestSecretModelFieldsHiddenFromJSON` 与 `internal/paths` 已 100% 约束）；
     - 重复列举的 `gofmt` / `go vet` / `go test -race` / `npm` 命令清单（与 [docs/DEVELOPMENT.md](DEVELOPMENT.md) 和 `.github/workflows/ci.yml` 重复）。
2. **自然语言文档无法替代底层实现细节**：
   - A-T4 与 C-T4 在第 1 次测试时均因 `db.SQL()` 设置 `SetMaxOpenConns(1)` 且在 `PRAGMA table_info` 提前 `break` 后仅用 `defer rows.Close()` 导致连接池死锁超时；完整 `AGENTS.md` 并未阻止该问题，最终均通过阅读代码与运行测试定位并修复。
3. **C 组暴露出 1 项可程序化校验的文档漂移缺口 → 升级到 `internal/archcheck`**：
   - 在 T4 中，A 组与 B 组均同步更新了 [docs/DATABASE.md](DATABASE.md)，但若新增迁移文件时遗漏文档更新，既有 `internal/archcheck` 不会拦截。
   - **处理方式**：不向 `AGENTS.md` 追加冗长规则，而是在 `internal/archcheck/archcheck_test.go` 新增 `TestDatabaseDocListsMigrations`（校验 `internal/database/migrations/*.sql` 均在 `docs/DATABASE.md` 中有记录，附负向子测试），并将 `TestMarkdownLinksResolve` 升级为动态扫描全部 `docs/*.md`（自动覆盖本报告与未来新增文档）。
4. **`AGENTS.md` 反向收敛结果**：
   - 仅保留不可程序化的产品范围红线、进程/删除/凭据安全红线、分支与汇报纪律、以及文档按需索引表；从 **40 行（4,169 字节）** 收敛至更紧凑的核心约束集。
