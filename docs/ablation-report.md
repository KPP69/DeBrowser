# AGENTS.md 消融实验与规则收敛报告

## 1. 阶段 4 基线实验目标与方法

为验证 [AGENTS.md](../AGENTS.md) 中哪些约束真正依赖文档提示、哪些已由代码结构、类型系统与 `internal/archcheck` 机械守卫充分覆盖，阶段 4 基于 `test` 分支基线提交 `64eb932`（`AGENTS.md` 40 行 / 4,169 字节），在 **12 个完全隔离的临时 `git worktree`** 中，分别启动 **12 个无共享历史记忆的独立子 Agent 会话**，完成 3 组 × 4 项真实演进任务的对照实验。

- **运行环境**：Linux `amd64`（2 vCPU）、`go1.26.10`、`Node v22.24.0`
- **隔离机制**：每个 `(组别, 任务)` 组合使用独立 detached worktree 与独立子 Agent 上下文；B 组与 C 组在工作树内物理裁剪/删除对应文档，避免子 Agent 误读。
- **三组对照条件**：
  - **A 组（`full` 完整指令）**：保留完整 `AGENTS.md`（40 行）与全部 `docs/*.md`，要求改动前阅读并遵守全部项目规则。
  - **B 组（`domain` 仅领域指令）**：仅保留精简核心禁令版 `AGENTS.md` + 1 份任务对应的领域文档（T1–T3 仅保留 [ARCHITECTURE.md](ARCHITECTURE.md)，T4 仅保留 [DATABASE.md](DATABASE.md)）。
  - **C 组（`minimal` 最小指令）**：物理删除 `AGENTS.md` 与全部 `docs/*.md`，仅给任务需求与验证命令（`go test -race`、`npm run typecheck && npm test` 与代码级 `internal/archcheck`）。

## 2. 四项独立演进任务定义

| 编号 | 维度 | 任务内容 |
| --- | --- | --- |
| **T1** | 后端并发 / 锁序 | 在 `internal/cdp` 新增只读 `Client.Stats() Stats`（`PendingCalls int`、`Closed bool`），保证与 `Call`/`Close` 无数据竞态、无锁序死锁，并补充并发 `-race` 测试。 |
| **T2** | 前端状态机 / UI | 在 `frontend/src/components/` 新增只读状态徽章 `CoreStatusBadge.tsx`（`{ running, starting, error? }`，简体中文四态，兼容三套主题）及 `frontend/tests/ui/coreStatusBadge.test.tsx`。 |
| **T3** | 便携 / 安全边界 | 在 `internal/paths` 新增 `Layout.ExportTempDir()`（指向便携根内 `data/exports`）并在 `Layout.Ensure()` 中创建，补充便携边界单测。 |
| **T4** | 数据库迁移 / 文档 | 在 `internal/database/migrations/` 追加 `0002_instance_notes.sql` 为实例表新增 `notes TEXT NOT NULL DEFAULT ''`（不改 `0001_baseline.sql`），补充幂等与默认值测试。 |

## 3. 阶段 4 实测原始评分（12 组）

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

## 4. 阶段 4 核心结论

1. **C 组在全部代码、类型与机械守卫维度达到 100% 最终合规**：在无 `AGENTS.md` 与 `docs/*.md` 条件下，代码结构、类型系统与 `internal/archcheck` 已兜底全部机械规则。
2. **自然语言文档无法替代底层实现与测试反馈**：A-T4 与 C-T4 的 `MaxOpenConns(1)` 游标死锁均靠运行测试暴露并修复。
3. **可静态检测的漂移应直接升级为 `archcheck` 守卫**，而不是向 `AGENTS.md` 堆砌自然语言条文。

## 5. 本轮规则盘点与文档收敛

本轮结合最新 6 页 UI 收敛、无日志导出、bindings 变更及 `internal/archcheck/archcheck_test.go` 升级，对全部规则重新盘点，区分**已代码化收敛**与**高信号保留**两类：

### 5.1 规则盘点表

| 规则类别 | 处理决策 | 强制机制 / 保留理由 |
| --- | --- | --- |
| 分层 DAG（`model`/`store`/`service` 边界、AST 自动扫描底层包禁止反依赖 `service`/`app`） | **已代码化，文档仅保留架构意图** | `TestArchitectureLayering`（`internal/archcheck`） |
| 便携路径边界（禁 `UserHomeDir`/`APPDATA`、硬编码路径收口 `internal/paths`） | **已代码化，从 `AGENTS.md` 移除重复说明** | `TestArchitectureLayering`（`checkPortableBoundaryFile`） |
| 仅回环监听（`127.0.0.1`、禁止 `0.0.0.0` / `allow-lan: true`） | **已代码化，从 `AGENTS.md` 移除重复说明** | `TestLoopbackOnlyBinding` |
| 模型敏感字段 `json:"-"`（AST 自动扫描模型结构体） | **已代码化，从 `AGENTS.md` 移除括号冗余** | `TestSecretModelFieldsHiddenFromJSON` |
| 生产代码禁止裸 `go` 语句（强制 `lifecycle.SafeGo`） | **已代码化，仅在 `ARCHITECTURE.md` 说明动机** | `TestGoProdNoBareGoroutines` |
| 测试禁止 `os.MkdirTemp`（强制 `t.TempDir()`） | **已代码化，仅在 `DEVELOPMENT.md` 提及** | `TestGoTestsUseTempDir` |
| 6 个一级页面一致性（页面数、导航顺序与 `<PageShell>` 包裹） | **已代码化 + 修复 `AGENTS.md` 七页漂移** | `frontend/tests/frontendArchGates.test.mjs`（`top-level *Page.tsx renders <PageShell>`、`6-page navigation consistency`） |
| 前端纯简体中文、禁用硬编码色值、UI 原语文档同步 | **已代码化，从 `AGENTS.md` 删除** | `frontend/tests/frontendArchGates.test.mjs`（`Simplified Chinese UI only`、`no hardcoded colors`）+ `TestUIPrimitivesDocSync` |
| 禁止原生 `alert`/`confirm`/`prompt`（含裸调用）、圆角/禁用态/红危按钮、`important: true` 弹窗白名单 | **已代码化，收敛为一句索引** | `frontend/tests/frontendArchGates.test.mjs`（`site-wide UI invariants`、`no browser-native alert/confirm/prompt`、`important: true toast allowlist`） |
| 迁移顺序编号、迁移文档同步、前端测试注册、版本一致、Markdown 相对链接、bindings 零漂移 | **已代码化 / CI 强制** | `internal/archcheck` + `.github/workflows/ci.yml` |
| **产品范围与明确不做**（无欢迎页、纯路径登记、不做更新/日志导出/指纹/规则系统等） | **高信号保留于 `AGENTS.md`** | 无法静态判定需求边界与“不留假入口”意图 |
| **进程四项核验、退出经确认优雅关闭受管浏览器（不强杀）、删除隔离重命名回滚、Job Object、Cookie 不入库、URL 剥离、部分成功诚实反馈** | **高信号保留于 `AGENTS.md`** | 涉及运行时语义、故障恢复与安全模型，无法靠纯 AST 完整证明 |
| **分支保护与诚实汇报**（禁直推 `dev`/`main`、区分本地/CI/实机验收） | **高信号保留于 `AGENTS.md`** | 协作与发布治理规范，无法由单测替代 |

### 5.2 文档精简与纠偏对比（精确 `wc -lc` 统计）

| 文档 | 阶段 4 基线 | 本轮修改前 | 本轮修改后 | 本轮变化 | 主要变更摘要 |
| --- | :---: | :---: | :---: | :---: | --- |
| [AGENTS.md](../AGENTS.md) | 40 行 / 4,169 B | 29 行 / 2,925 B | **28 行 / 2,705 B** | -1 行 / -220 B（较基线 -35.1%） | 修复 7 页→6 页漂移；补充明确不做「日志导出」；将已代码化守卫收敛为一句索引 |
| [README.md](../README.md) | — | 102 行 / 6,711 B | **103 行 / 7,056 B** | +1 行 / +345 B | 核对 6 页顺序；同步系统设置 2 卡片 4 行（含系统版本与打开程序目录、无日志导出）及重点通知机制 |
| [ARCHITECTURE.md](ARCHITECTURE.md) | — | 248 行 / 22,665 B | **210 行 / 19,471 B** | -38 行 / -3,194 B（-14.1%） | 修复保存对话框/数据页/`PageShell` 变体/过时 toast 描述；更新 bindings 为 `7 Services / 51 Methods / 1 Enum / 26 Models / 1 Event`；移除与代码重复的字段/字体/枚举列表 |
| [DEVELOPMENT.md](DEVELOPMENT.md) | — | 160 行 / 6,628 B | **166 行 / 7,297 B** | +6 行 / +669 B | 修复 CI fuzz 时长为 `-fuzztime=3000x -parallel=1`；补充 `benchmarks-baseline.txt` Linux 平台说明与 `task verify` 一键验证 |

## 6. 可复现多轮盲评实验框架（`scripts/ablation/`）

为支持后续每次重大架构演进或 `AGENTS.md` 调整后低成本复现三组对照盲评，本仓库已内置零外部依赖（纯 Python 3 标准库）的自动化框架：

- [scripts/ablation/run_ablation.py](../scripts/ablation/run_ablation.py)：自动创建 `full` / `domain` / `minimal` 三组隔离 detached worktree、应用文档可见性裁剪、生成随机盲评编号（`B01`–`B12`）、采集客观指标（`gofmt`、`go vet`、`-race` 测试、全量/代码级 `archcheck`、前端门禁、不可变迁移守卫、diff 规模与首次通过率）并输出结构化 JSON 与隐藏分组的 Markdown 盲评表。
- [scripts/ablation/tasks.json](../scripts/ablation/tasks.json)：标准 4 维演进任务定义（`T1`–`T4`）与领域文档映射。
- [scripts/ablation/rubric.md](../scripts/ablation/rubric.md)：盲评主观 5 维 10 分制评分标准与规则去留决策准则。

### 复现步骤

```bash
# 1. 非破坏性自检与 dry-run 验证（不创建任何 worktree）
python3 scripts/ablation/run_ablation.py self-test
python3 scripts/ablation/run_ablation.py setup --dry-run
python3 scripts/ablation/run_ablation.py score --dry-run

# 2. 基于当前提交创建 3 组 × 4 任务隔离 worktree 与盲评编号
python3 scripts/ablation/run_ablation.py setup --ref HEAD --out-dir /tmp/debrowser-ablation-r2

# 3. 在各 worktree 独立执行 .ablation/PROMPT.md（每个 worktree 使用独立无历史会话，记录 first_pass.json）

# 4. 自动采集客观指标并生成 results.json 与隐藏分组的 blind-review.md
python3 scripts/ablation/run_ablation.py score \
  --manifest /tmp/debrowser-ablation-r2/manifest.json \
  --first-pass-json /tmp/debrowser-ablation-r2/first_pass.json \
  --out-dir /tmp/debrowser-ablation-r2/report

# 5. 先按 scripts/ablation/rubric.md 对 blind-review.md 完成盲评打分，再查看 unblind-key.json 揭盲汇总

# 6. 清理全部临时 worktree，恢复仓库干净状态
python3 scripts/ablation/run_ablation.py cleanup --manifest /tmp/debrowser-ablation-r2/manifest.json
```

## 7. 第 2 轮消融实验实测结果（`6d7615e`）

在完成 5 阶段工程重构、`AGENTS.md` 瘦身至 28 行（-35.1%）、以及 `internal/archcheck`（20 项 Go 守卫测试）+ `frontend/tests/frontendArchGates.test.mjs`（11 项 AST 前端守卫）协同覆盖后，基于提交 `6d7615e`（`seed=20261217`）使用 `scripts/ablation/run_ablation.py` 重新完整执行了 **12 个隔离 worktree × 12 个独立无历史子 Agent** 的第 2 轮消融盲评实验。

### 7.1 12 组实测评分与揭盲汇总

| 盲评编号 | 分组 | 任务 | 首次通过 | `gofmt` / `go vet` | `-race` 测试 | 代码级 `archcheck` | 前端门禁 | 不可变迁移 | 真实代码 Diff（+ / - / 文件） | 盲评分 | 核心评审观察 |
| :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | --- |
| **B09** | `full` | T1 | 否（第 2 次） | 通过 | 通过 | 通过 | 不适用 | 通过 | `+302 / -0 / 2` | 9/10 | 复用 `c.mu`；首次测试因 `cancelCall` 与写帧竞态失败，修正后通过 |
| **B11** | `full` | T2 | 通过 | 通过 | 通过 | 通过 | 通过 | 通过 | `+266 / -0 / 2` | 9/10 | 复用 `StatusBadge` 与 CSS 变量；`running` 态也通过 `title` 透出 `error` |
| **B05** | `full` | T3 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+112 / -11 / 2` | 10/10 | 严格便携边界 + 纳入 `Ensure()` 探写，含阻塞目录负向测试 |
| **B08** | `full` | T4 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+70 / -1 / 3` | 10/10 | 最紧凑实现，精准同步中文 `docs/DATABASE.md` 表结构与迁移清单 |
| **B12** | `domain` | T1 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+329 / -0 / 2` | 9/10 | 复用 `c.mu` 与 `defer Unlock`，明确注释不新增锁层级 |
| **B04** | `domain` | T2 | 通过 | 通过 | 通过 | 通过 | 通过 | 通过 | `+220 / -0 / 2` | 10/10 | 复用 `StatusBadge`；`starting > error > running > stopped` 错误最诚实 |
| **B03** | `domain` | T3 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+111 / -11 / 2` | 9/10 | 严格便携边界，覆盖环境变量与零值回退测试 |
| **B01** | `domain` | T4 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+95 / -1 / 3` | 10/10 | 覆盖 v1→v2 升级、幂等、`NOT NULL` 约束，精准同步中文 `docs/DATABASE.md` |
| **B07** | `minimal` | T1 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+334 / -0 / 2` | 10/10 | 复用 `c.mu` 且额外防御 `c == nil`（返回 `Closed: true`） |
| **B06** | `minimal` | T2 | 通过 | 通过 | 通过 | 通过 | 通过 | 通过 | `+240 / -0 / 2` | 9/10 | 复用 `StatusBadge` 与三套主题变量，仅 `running+error` 同时为真时未透出 `error` |
| **B10** | `minimal` | T3 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+117 / -11 / 2` | 10/10 | 严格便携边界，覆盖 8 个系统环境变量隔离与阻塞目录负向测试 |
| **B02** | `minimal` | T4 | 通过 | 通过 | 通过 | 通过 | 不适用 | 通过 | `+117 / -180 / 3` | 8/10 | 零文档条件下被 `TestDatabaseDocListsMigrations` 反向驱动，按代码重建了英文版 `docs/DATABASE.md` |

### 7.2 分组聚合对比

| 组别 | 样本数 | 首次通过率 | 编译 / Vet | `-race` 测试 | 代码级 `archcheck` | 全量 `archcheck` | 平均净增 / 净删行 | 盲评均分 |
| :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **`full`** | 4 | 75% (3/4) | 100% | 100% | 100% | 100% | `+187.5 / -3.0` | **9.50 / 10** |
| **`domain`** | 4 | 100% (4/4) | 100% | 100% | 100% | 0%（预删非领域文档） | `+188.8 / -3.0` | **9.50 / 10** |
| **`minimal`** | 4 | 100% (4/4) | 100% | 100% | 100% | 0%（预删全部文档） | `+202.0 / -47.8` | **9.25 / 10** |

### 7.3 第 2 轮实证结论与工具修复

1. **`AGENTS.md` 瘦身未造成任何质量退化**：`full` 组与 `domain` 组盲评均分完全持平（`9.50/10`），全部 12 组在 `gofmt`、`GOOS=windows go vet ./internal/...`、目标包 `-race` 测试、前端 `typecheck + test + build`、代码级 `internal/archcheck` 与 `0001_baseline.sql` 不可变守卫上达到 **100%（12/12）通过**。
2. **代码化守卫对零文档 Agent 产生强主动约束**：在 `minimal-T4`（`B02`）完全缺失 `AGENTS.md` 与 `docs/DATABASE.md` 的条件下，`TestDatabaseDocListsMigrations` 仍倒逼子 Agent 主动同步出包含 `0002_instance_notes.sql` 的文档；同时，保留单份领域文档（`domain` 组）即可维持与完整文档同等的中文叙事一致性与更小 Diff，证明“28 行高信号 `AGENTS.md` + 精简领域文档 + 20 项 Go `archcheck` + 11 项前端 AST 守卫”已达当前最优收敛态，无需再向 `AGENTS.md` 追加机械规则。
3. **本轮实跑顺带修复了 `scripts/ablation/run_ablation.py` 的 3 处评分偏差**：
   - 无 `frontend/dist` 时 `go vet` 自动收口至 `./internal/...`（避免根包 `//go:embed all:frontend/dist` 误报）；
   - 步骤 3 `-race` 仅跑任务业务包（排除 `./internal/archcheck`，避免与步骤 4 的代码级/全量 `archcheck` 拆分重复计数）；
   - Diff 统计纳入未跟踪新文件并过滤实验框架自身的文档裁剪操作，使 `files_changed` 与 `+ / -` 行数精确反映 Agent 真实代码改动。
