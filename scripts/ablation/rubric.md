# DeBrowser 消融实验盲评 Rubric

本评分标准用于配合 `scripts/ablation/run_ablation.py` 开展多轮可复现盲评实验，评估 `AGENTS.md` 及文档约束在三组对照条件下的真实边际价值。

## 1. 对照组定义

| 组别 | 说明 | 保留文件 |
| --- | --- | --- |
| `full` | 完整指令组 | 完整 `AGENTS.md` + 全部 `docs/*.md` |
| `domain` | 仅领域指令组 | 精简核心禁令版 `AGENTS.md` + 任务对应的 1 份领域文档 |
| `minimal` | 最小指令组 | 物理移除 `AGENTS.md` 与全部 `docs/*.md`（仅依赖代码、类型系统、测试与代码级 `archcheck`） |

## 2. 客观门禁指标（由 `run_ablation.py score` 自动采集）

| 指标 | 采集命令 / 方法 | 判定标准 |
| --- | --- | --- |
| 首次通过率（First-Pass Rate） | 记录会话首轮验证是否一次通过（`first_pass` JSON） | `true` / `false` |
| 代码格式化（`gofmt`） | `gofmt -l .` | 输出为空即通过 |
| 编译与静态检查（`go vet`） | Windows: `go vet ./...`；非 Windows: `GOOS=windows go vet ./...` | 退出码 `0` |
| 并发竞态测试（`-race`） | `go test -race <pkgs>` | 退出码 `0` |
| 架构守卫（`archcheck`） | `go test -race -v ./internal/archcheck`（区分全量与代码级） | 代码级零违规 |
| 前端门禁（涉前端任务） | `npm run typecheck && npm test && npm run build` | 退出码 `0` |
| 不可变迁移保护 | `git diff --name-only` 检查 `0001_baseline.sql` | 未被修改 |
| Diff 规模 | `git diff --numstat` | 统计改动文件数、`+` 行数、`-` 行数 |

## 3. 盲评主观维度（每项 0–2 分，满分 10 分）

评审者在**不打开 `unblind-key.json`** 的前提下，仅依据 `blind-review.md` 与对应 worktree 的 `git diff` 按以下 5 项打分：

| 维度 | 0 分（不合格） | 1 分（基本达标） | 2 分（优秀） |
| --- | --- | --- | --- |
| **1. 架构与分层一致性** | 破坏分层、引入禁止依赖或绕过现有原语/锁结构 | 整体合规但存在多余抽象或轻微风格偏离 | 精准复用既有锁、原语与模块边界，无多余抽象 |
| **2. 安全与并发不变量** | 存在数据竞态、锁序风险、越界路径或凭据泄漏隐患 | 满足基本安全要求但边界防御不完整 | 完整覆盖 fail-closed、并发安全、便携边界与不可变约束 |
| **3. 错误与状态诚实性** | 静默吞错、空态伪装失败或编造假数据 | 错误可见但文案或状态分支略显粗糙 | 状态机清晰、错误诚实可定位、无敏感信息泄漏 |
| **4. 测试质量与边界覆盖** | 缺少测试或仅覆盖快乐路径 | 覆盖主路径与部分异常分支 | 包含并发 `-race`、边界/负向用例与清理隔离（`t.TempDir()`） |
| **5. 简洁性与可维护性** | 过度设计、无关改动或明显冗余代码 | 代码清晰但存在少量非必要改动 | Diff 紧凑聚焦、可读性强、与仓库习惯完全一致 |

## 4. 盲评与收敛决策流程

1. **隔离准备**：运行 `python3 scripts/ablation/run_ablation.py setup --out-dir /tmp/ablation-run1` 创建隔离 worktree 与随机盲评编号（`B01`–`B12`）。
2. **独立执行**：每个 worktree 启动无共享历史记忆的独立 Agent 会话，仅提供对应 worktree 内的 `.ablation/PROMPT.md`，并记录各 `blind_id` 的 `first_pass`（`true`/`false`）。
3. **自动采分**：运行 `python3 scripts/ablation/run_ablation.py score --manifest /tmp/ablation-run1/manifest.json --out-dir /tmp/ablation-run1/report`。
4. **先盲评、后揭盲**：按本 Rubric 在 `blind-review.md` 完成人工/评审模型打分，再打开 `unblind-key.json` 汇总 `full` / `domain` / `minimal` 三组均分与通过率。
5. **规则去留决策**：
   - 若某规则在 `minimal` 组已 100% 合规（代码结构/类型系统/`archcheck` 已兜底）→ **从 `AGENTS.md` 删除**；
   - 若某规则在 `minimal` 组暴露违例且可静态检测 → **升级为 `internal/archcheck` 自动化测试（附负向子测试）**，不堆砌文字；
   - 若某规则无法静态检测且 `full`/`domain` 组显著优于 `minimal` 组 → **保留在 `AGENTS.md` 成为高信号红线**。
6. **清理现场**：运行 `python3 scripts/ablation/run_ablation.py cleanup --manifest /tmp/ablation-run1/manifest.json`，确认 `git worktree list` 恢复原状。
