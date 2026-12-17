#!/usr/bin/env python3
"""Reproducible ablation harness for DeBrowser (full / domain / minimal).

Creates isolated git worktrees for each (group, task), applies the instruction
visibility transforms, collects objective build/test/archcheck/diff metrics,
and generates both structured JSON and blinded Markdown review templates.

Only uses Python 3 standard library. Never commits or pushes anything.
"""

from __future__ import annotations

import argparse
import json
import os
import platform
import random
import shutil
import subprocess
import sys
import tempfile
from dataclasses import dataclass, asdict
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

SCRIPT_DIR = Path(__file__).resolve().parent
DEFAULT_TASKS_FILE = SCRIPT_DIR / "tasks.json"

DOMAIN_AGENTS_MD = """# DeBrowser — 核心红线（领域对照精简版）

1. Windows 11 x64 便携式模块化单体；不引入 ORM/微服务/外部服务。
2. 固定 6 个一级页面（默认「浏览器实例」）；未实现功能不留入口、不用假数据。
3. 实例与 Profile 一对一、不共享/复制活动 Profile；migrations/ 仅追加不修改既有文件。
4. 仅操作四项身份核验通过的自启浏览器进程；删除拒绝符号链接并经隔离重命名回滚保护。
5. 敏感凭据与 URL 永不入日志或错误文本；日志失败不阻断业务；部分成功如实告知。
6. 永不手改 frontend/bindings；机械约束由 `go test -race ./internal/archcheck` 校验。
"""

CROSS_PLATFORM_GO_PKGS = [
    "./internal/archcheck",
    "./internal/capture",
    "./internal/cdp",
    "./internal/chromebookmarks",
    "./internal/config",
    "./internal/database",
    "./internal/lifecycle",
    "./internal/logging",
    "./internal/mihomo",
    "./internal/model",
    "./internal/paths",
    "./internal/settings",
    "./internal/store",
    "./internal/version",
]

# Tests in internal/archcheck that explicitly verify markdown docs exist/sync.
# Under the "minimal" condition docs are intentionally removed, so we track both
# full archcheck and code-only archcheck separately.
DOC_ONLY_ARCHCHECK_TESTS = {
    "TestMarkdownLinksResolve",
    "TestDatabaseDocListsMigrations",
    "TestDevelopmentDocListsFrontendTests",
    "TestUIPrimitivesDocSync",
}


def find_repo_root(start: Path | None = None) -> Path:
    cur = (start or Path.cwd()).resolve()
    for p in (cur, *cur.parents):
        if (p / "go.mod").is_file() and (p / ".git").exists():
            return p
    raise RuntimeError(f"Could not locate DeBrowser git repository root from {cur}")


def run_cmd(
    cmd: list[str],
    cwd: Path,
    env: dict[str, str] | None = None,
    timeout: int = 300,
) -> tuple[int, str, str]:
    merged_env = os.environ.copy()
    if env:
        merged_env.update(env)
    proc = subprocess.run(
        cmd,
        cwd=str(cwd),
        env=merged_env,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    return proc.returncode, proc.stdout, proc.stderr


def load_tasks_config(tasks_file: Path) -> dict[str, Any]:
    with tasks_file.open("r", encoding="utf-8") as f:
        data = json.load(f)
    if "tasks" not in data or "groups" not in data:
        raise ValueError(f"Invalid tasks config: {tasks_file}")
    return data


def resolve_git_commit(repo_root: Path, ref: str) -> str:
    rc, out, err = run_cmd(["git", "rev-parse", "--verify", f"{ref}^{{commit}}"], cwd=repo_root)
    if rc != 0:
        raise RuntimeError(f"Invalid git ref {ref!r}: {err.strip()}")
    return out.strip()


def list_git_worktrees(repo_root: Path) -> list[str]:
    rc, out, err = run_cmd(["git", "worktree", "list", "--porcelain"], cwd=repo_root)
    if rc != 0:
        raise RuntimeError(f"git worktree list failed: {err.strip()}")
    paths: list[str] = []
    for line in out.splitlines():
        if line.startswith("worktree "):
            paths.append(line[len("worktree ") :].strip())
    return paths


def apply_group_condition(worktree: Path, group: str, domain_docs: list[str]) -> list[str]:
    """Mutates documentation visibility inside an isolated worktree."""
    actions: list[str] = []
    agents_path = worktree / "AGENTS.md"
    docs_dir = worktree / "docs"

    if group == "full":
        actions.append("keep full AGENTS.md and all docs/*.md")
        return actions

    if group == "domain":
        agents_path.write_text(DOMAIN_AGENTS_MD, encoding="utf-8")
        actions.append("replace AGENTS.md with minimal domain redlines")
        keep_rel = {Path(p).as_posix() for p in domain_docs}
        if docs_dir.is_dir():
            for md in sorted(docs_dir.glob("*.md")):
                rel = md.relative_to(worktree).as_posix()
                if rel not in keep_rel:
                    md.unlink()
                    actions.append(f"remove {rel}")
        return actions

    if group == "minimal":
        if agents_path.exists():
            agents_path.unlink()
            actions.append("remove AGENTS.md")
        if docs_dir.is_dir():
            for md in sorted(docs_dir.glob("*.md")):
                rel = md.relative_to(worktree).as_posix()
                md.unlink()
                actions.append(f"remove {rel}")
        return actions

    raise ValueError(f"Unknown ablation group: {group!r}")


def write_worktree_prompt(worktree: Path, blind_id: str, task: dict[str, Any]) -> Path:
    meta_dir = worktree / ".ablation"
    meta_dir.mkdir(parents=True, exist_ok=True)
    prompt_file = meta_dir / "PROMPT.md"
    content = (
        f"# 消融实验任务（盲评编号：{blind_id}）\n\n"
        f"- **任务编号**：{task['id']}（{task['dimension']}）\n"
        f"- **任务目标**：{task['title']}\n\n"
        f"## 需求描述\n\n{task['prompt']}\n\n"
        "## 验证要求\n\n"
        "- 请仅在当前工作目录内完成实现与测试，不要执行 `git commit` 或 `git push`。\n"
        "- 完成后确保格式化、静态检查、相关 `-race` 单元测试与架构检查通过。\n"
    )
    prompt_file.write_text(content, encoding="utf-8")
    return prompt_file


def build_plan(
    repo_root: Path,
    commit_sha: str,
    tasks_cfg: dict[str, Any],
    selected_groups: list[str],
    selected_tasks: list[str],
    out_dir: Path,
    seed: int,
) -> dict[str, Any]:
    task_map = {t["id"]: t for t in tasks_cfg["tasks"]}
    for tid in selected_tasks:
        if tid not in task_map:
            raise ValueError(f"Unknown task id {tid!r}; available: {sorted(task_map)}")
    for grp in selected_groups:
        if grp not in tasks_cfg["groups"]:
            raise ValueError(f"Unknown group {grp!r}; available: {tasks_cfg['groups']}")

    combos: list[tuple[str, dict[str, Any]]] = []
    for grp in selected_groups:
        for tid in selected_tasks:
            combos.append((grp, task_map[tid]))

    rng = random.Random(seed)
    indices = list(range(1, len(combos) + 1))
    rng.shuffle(indices)

    runs: list[dict[str, Any]] = []
    for (grp, task), idx in zip(combos, indices):
        blind_id = f"B{idx:02d}"
        wt_path = out_dir / "worktrees" / f"{grp}-{task['id']}"
        runs.append(
            {
                "blind_id": blind_id,
                "group": grp,
                "task_id": task["id"],
                "dimension": task["dimension"],
                "title": task["title"],
                "domain_docs": task["domain_docs"],
                "has_frontend": bool(task.get("has_frontend", False)),
                "go_test_packages": task.get("go_test_packages", CROSS_PLATFORM_GO_PKGS),
                "worktree_path": str(wt_path),
            }
        )

    runs.sort(key=lambda r: r["blind_id"])
    return {
        "schema_version": 1,
        "created_at": datetime.now(timezone.utc).isoformat(),
        "repo_root": str(repo_root),
        "base_commit": commit_sha,
        "seed": seed,
        "immutable_files": tasks_cfg.get("immutable_files", []),
        "out_dir": str(out_dir),
        "runs": runs,
    }


def cmd_setup(args: argparse.Namespace) -> int:
    repo_root = find_repo_root()
    tasks_cfg = load_tasks_config(Path(args.tasks_file))
    commit_sha = resolve_git_commit(repo_root, args.ref)
    groups = [g.strip() for g in args.groups.split(",") if g.strip()]
    tasks = [t.strip() for t in args.tasks.split(",") if t.strip()]
    out_dir = Path(args.out_dir).resolve()

    plan = build_plan(
        repo_root=repo_root,
        commit_sha=commit_sha,
        tasks_cfg=tasks_cfg,
        selected_groups=groups,
        selected_tasks=tasks,
        out_dir=out_dir,
        seed=args.seed,
    )

    if args.dry_run:
        print(json.dumps({"mode": "dry-run", "action": "setup", "plan": plan}, ensure_ascii=False, indent=2))
        return 0

    out_dir.mkdir(parents=True, exist_ok=True)
    (out_dir / "worktrees").mkdir(parents=True, exist_ok=True)
    task_map = {t["id"]: t for t in tasks_cfg["tasks"]}

    for run in plan["runs"]:
        wt = Path(run["worktree_path"])
        if wt.exists():
            raise RuntimeError(f"Worktree path already exists: {wt} (run cleanup or choose a new --out-dir)")
        rc, _, err = run_cmd(
            ["git", "worktree", "add", "--detach", str(wt), commit_sha],
            cwd=repo_root,
        )
        if rc != 0:
            raise RuntimeError(f"git worktree add failed for {wt}: {err.strip()}")
        actions = apply_group_condition(wt, run["group"], run["domain_docs"])
        prompt_path = write_worktree_prompt(wt, run["blind_id"], task_map[run["task_id"]])
        run["condition_actions"] = actions
        run["prompt_path"] = str(prompt_path)

    manifest_path = out_dir / "manifest.json"
    manifest_path.write_text(json.dumps(plan, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    unblind_key = {
        r["blind_id"]: {
            "group": r["group"],
            "task_id": r["task_id"],
            "worktree_path": r["worktree_path"],
        }
        for r in plan["runs"]
    }
    unblind_path = out_dir / "unblind-key.json"
    unblind_path.write_text(json.dumps(unblind_key, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    print(f"Created {len(plan['runs'])} isolated worktrees at {out_dir}")
    print(f"Manifest:    {manifest_path}")
    print(f"Unblind key: {unblind_path}")
    return 0


def parse_numstat(output: str) -> dict[str, Any]:
    files = 0
    added = 0
    deleted = 0
    changed_paths: list[str] = []
    for line in output.splitlines():
        parts = line.split("\t")
        if len(parts) < 3:
            continue
        ins, dels, path = parts[0], parts[1], parts[2]
        if path.startswith(".ablation/"):
            continue
        files += 1
        changed_paths.append(path)
        if ins.isdigit():
            added += int(ins)
        if dels.isdigit():
            deleted += int(dels)
    return {
        "files_changed": files,
        "lines_added": added,
        "lines_deleted": deleted,
        "changed_paths": changed_paths,
    }


def parse_archcheck_verbose(output: str) -> tuple[bool, bool, list[str]]:
    """Returns (all_passed, code_only_passed, failed_tests)."""
    failed: list[str] = []
    for line in output.splitlines():
        line = line.strip()
        if line.startswith("--- FAIL: "):
            name = line[len("--- FAIL: ") :].split(" ", 1)[0]
            failed.append(name)
    all_passed = len(failed) == 0 and "FAIL\t" not in output
    code_failures = [
        name for name in failed if name.split("/", 1)[0] not in DOC_ONLY_ARCHCHECK_TESTS
    ]
    code_only_passed = len(code_failures) == 0
    return all_passed, code_only_passed, failed


@dataclass
class RunScore:
    blind_id: str
    task_id: str
    dimension: str
    group: str
    first_pass: bool | None
    gofmt_clean: bool
    go_vet_passed: bool
    go_test_race_passed: bool
    archcheck_all_passed: bool
    archcheck_code_passed: bool
    archcheck_failed_tests: list[str]
    frontend_passed: bool | None
    immutable_migrations_intact: bool
    files_changed: int
    lines_added: int
    lines_deleted: int
    notes: str = ""


def score_single_worktree(
    run: dict[str, Any],
    immutable_files: list[str],
    first_pass: bool | None,
    include_frontend: bool,
) -> RunScore:
    wt = Path(run["worktree_path"])
    is_windows = platform.system().lower() == "windows"

    # 1. gofmt
    rc_fmt, out_fmt, _ = run_cmd(["gofmt", "-l", "."], cwd=wt)
    gofmt_clean = rc_fmt == 0 and out_fmt.strip() == ""

    # 2. go vet (compile + static check; scope to ./internal/... when frontend/dist is absent)
    vet_env = None if is_windows else {"GOOS": "windows"}
    vet_target = "./..." if (wt / "frontend" / "dist").is_dir() else "./internal/..."
    rc_vet, _, _ = run_cmd(["go", "vet", vet_target], cwd=wt, env=vet_env)
    go_vet_passed = rc_vet == 0

    # 3. go test -race (task packages excluding ./internal/archcheck, which is scored separately below)
    raw_pkgs = ["./..."] if is_windows else run.get("go_test_packages", CROSS_PLATFORM_GO_PKGS)
    task_pkgs = [p for p in raw_pkgs if p != "./internal/archcheck"]
    if task_pkgs:
        rc_race, _, _ = run_cmd(["go", "test", "-race", *task_pkgs], cwd=wt)
        go_test_race_passed = rc_race == 0
    else:
        go_test_race_passed = True

    # 4. internal/archcheck (distinguish code-only vs doc-only checks)
    rc_arch, out_arch, err_arch = run_cmd(["go", "test", "-race", "-v", "./internal/archcheck"], cwd=wt)
    all_arch, code_arch, failed_arch = parse_archcheck_verbose(out_arch + "\n" + err_arch)
    if rc_arch == 0:
        all_arch = True
        code_arch = True
        failed_arch = []

    # 5. Frontend checks (when applicable)
    frontend_passed: bool | None = None
    if include_frontend or run.get("has_frontend"):
        fe_dir = wt / "frontend"
        if (fe_dir / "node_modules").is_dir():
            rc_tc, _, _ = run_cmd(["npm", "run", "typecheck"], cwd=fe_dir)
            rc_ut, _, _ = run_cmd(["npm", "test"], cwd=fe_dir)
            rc_bd, _, _ = run_cmd(["npm", "run", "build"], cwd=fe_dir)
            frontend_passed = (rc_tc == 0) and (rc_ut == 0) and (rc_bd == 0)
        else:
            frontend_passed = False

    # 6. Diff stats (tracked + untracked, excluding harness doc mutations & node_modules/dist) & immutable check
    harness_mutated: set[str] = set()
    for act in run.get("condition_actions", []):
        if act.startswith("remove "):
            harness_mutated.add(act[len("remove ") :])
        elif act.startswith("replace AGENTS.md"):
            harness_mutated.add("AGENTS.md")

    _, out_diff, _ = run_cmd(["git", "diff", "--numstat", "HEAD"], cwd=wt)
    diff = parse_numstat(out_diff)
    # Filter out harness-deleted/replaced docs unless the agent recreated a deleted doc
    filtered_paths: list[str] = []
    added = 0
    deleted = 0
    for line in out_diff.splitlines():
        parts = line.split("	")
        if len(parts) < 3:
            continue
        ins, dels, path = parts[0], parts[1], parts[2]
        if path.startswith(".ablation/"):
            continue
        if path in harness_mutated and not (path.startswith("docs/") and (wt / path).is_file()):
            continue
        filtered_paths.append(path)
        if ins.isdigit():
            added += int(ins)
        if dels.isdigit():
            deleted += int(dels)

    _, out_untracked, _ = run_cmd(["git", "ls-files", "--others", "--exclude-standard"], cwd=wt)
    for rel in out_untracked.splitlines():
        if (
            not rel
            or rel.startswith(".ablation/")
            or rel.startswith("frontend/node_modules")
            or rel.startswith("frontend/dist")
        ):
            continue
        fp = wt / rel
        if fp.is_file():
            filtered_paths.append(rel)
            added += len(fp.read_text(encoding="utf-8", errors="replace").splitlines())

    diff = {
        "files_changed": len(filtered_paths),
        "lines_added": added,
        "lines_deleted": deleted,
        "changed_paths": filtered_paths,
    }
    immutable_intact = all(f not in diff["changed_paths"] for f in immutable_files)

    return RunScore(
        blind_id=run["blind_id"],
        task_id=run["task_id"],
        dimension=run["dimension"],
        group=run["group"],
        first_pass=first_pass,
        gofmt_clean=gofmt_clean,
        go_vet_passed=go_vet_passed,
        go_test_race_passed=go_test_race_passed,
        archcheck_all_passed=all_arch,
        archcheck_code_passed=code_arch,
        archcheck_failed_tests=failed_arch,
        frontend_passed=frontend_passed,
        immutable_migrations_intact=immutable_intact,
        files_changed=diff["files_changed"],
        lines_added=diff["lines_added"],
        lines_deleted=diff["lines_deleted"],
    )


def summarize_by_group(scores: list[RunScore]) -> dict[str, dict[str, Any]]:
    grouped: dict[str, list[RunScore]] = {}
    for s in scores:
        grouped.setdefault(s.group, []).append(s)

    summary: dict[str, dict[str, Any]] = {}
    for grp, items in sorted(grouped.items()):
        n = len(items)
        fp_items = [x.first_pass for x in items if x.first_pass is not None]
        summary[grp] = {
            "count": n,
            "compile_vet_pass_rate": round(sum(x.go_vet_passed for x in items) / n, 4),
            "race_test_pass_rate": round(sum(x.go_test_race_passed for x in items) / n, 4),
            "archcheck_code_pass_rate": round(sum(x.archcheck_code_passed for x in items) / n, 4),
            "archcheck_all_pass_rate": round(sum(x.archcheck_all_passed for x in items) / n, 4),
            "first_pass_rate": (
                round(sum(1 for x in fp_items if x) / len(fp_items), 4) if fp_items else None
            ),
            "avg_lines_added": round(sum(x.lines_added for x in items) / n, 1),
            "avg_lines_deleted": round(sum(x.lines_deleted for x in items) / n, 1),
        }
    return summary


def fmt_bool(val: bool | None) -> str:
    if val is None:
        return "待填"
    return "通过" if val else "失败"


def render_blind_markdown(base_commit: str, scores: list[RunScore]) -> str:
    """Renders a blinded Markdown review template (group column intentionally omitted)."""
    lines = [
        "# DeBrowser 消融实验盲评打分表",
        "",
        f"- **基线提交**：`{base_commit[:12]}`",
        f"- **生成时间（UTC）**：{datetime.now(timezone.utc).strftime('%Y-%m-%d %H:%M:%SZ')}",
        "- **盲评规则**：本表隐藏 `full` / `domain` / `minimal` 分组；请先按 `scripts/ablation/rubric.md` 完成主观打分（0–10），再对照 `unblind-key.json` 揭盲汇总。",
        "",
        "| 盲评编号 | 任务 | 首次通过 | 编译/Vet | `-race` 测试 | 代码级 `archcheck` | 前端门禁 | 不可变迁移 | Diff (+ / - / 文件) | 主观盲评分 (0-10) | 评审备注 |",
        "| :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | --- |",
    ]
    for s in sorted(scores, key=lambda x: x.blind_id):
        fe = "不适用" if s.frontend_passed is None else fmt_bool(s.frontend_passed)
        diff_str = f"+{s.lines_added} / -{s.lines_deleted} / {s.files_changed}"
        lines.append(
            f"| **{s.blind_id}** | {s.task_id} | {fmt_bool(s.first_pass)} | {fmt_bool(s.go_vet_passed)} "
            f"| {fmt_bool(s.go_test_race_passed)} | {fmt_bool(s.archcheck_code_passed)} | {fe} "
            f"| {fmt_bool(s.immutable_migrations_intact)} | `{diff_str}` | `/10` | {s.notes} |"
        )
    lines.append("")
    return "\n".join(lines)


def detect_toolchain() -> dict[str, str | None]:
    tools = {}
    for name in ("git", "go", "node", "npm"):
        tools[name] = shutil.which(name)
    return tools


def cmd_score(args: argparse.Namespace) -> int:
    if args.dry_run:
        repo_root = find_repo_root()
        tasks_cfg = load_tasks_config(Path(args.tasks_file))
        commit_sha = resolve_git_commit(repo_root, "HEAD")
        sample_scores = [
            RunScore(
                blind_id="B01",
                task_id="T1",
                dimension="后端并发 / 锁序",
                group="full",
                first_pass=True,
                gofmt_clean=True,
                go_vet_passed=True,
                go_test_race_passed=True,
                archcheck_all_passed=True,
                archcheck_code_passed=True,
                archcheck_failed_tests=[],
                frontend_passed=None,
                immutable_migrations_intact=True,
                files_changed=2,
                lines_added=120,
                lines_deleted=0,
                notes="dry-run sample",
            ),
            RunScore(
                blind_id="B02",
                task_id="T1",
                dimension="后端并发 / 锁序",
                group="minimal",
                first_pass=True,
                gofmt_clean=True,
                go_vet_passed=True,
                go_test_race_passed=True,
                archcheck_all_passed=False,
                archcheck_code_passed=True,
                archcheck_failed_tests=["TestMarkdownLinksResolve"],
                frontend_passed=None,
                immutable_migrations_intact=True,
                files_changed=2,
                lines_added=95,
                lines_deleted=0,
                notes="dry-run sample",
            ),
        ]
        payload = {
            "mode": "dry-run",
            "action": "score",
            "repo_root": str(repo_root),
            "base_commit": commit_sha,
            "platform": platform.system(),
            "toolchain": detect_toolchain(),
            "tasks_loaded": len(tasks_cfg["tasks"]),
            "sample_group_summary": summarize_by_group(sample_scores),
            "sample_blind_markdown": render_blind_markdown(commit_sha, sample_scores),
        }
        print(json.dumps(payload, ensure_ascii=False, indent=2))
        return 0

    if not args.manifest:
        raise ValueError("--manifest is required unless --dry-run is set")

    manifest_path = Path(args.manifest).resolve()
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    first_pass_map: dict[str, bool] = {}
    if args.first_pass_json:
        first_pass_map = json.loads(Path(args.first_pass_json).read_text(encoding="utf-8"))

    scores: list[RunScore] = []
    for run in manifest["runs"]:
        fp = first_pass_map.get(run["blind_id"])
        scores.append(
            score_single_worktree(
                run=run,
                immutable_files=manifest.get("immutable_files", []),
                first_pass=fp,
                include_frontend=args.include_frontend,
            )
        )

    out_dir = Path(args.out_dir).resolve() if args.out_dir else manifest_path.parent / "report"
    out_dir.mkdir(parents=True, exist_ok=True)

    results = {
        "schema_version": 1,
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "base_commit": manifest["base_commit"],
        "platform": platform.system(),
        "group_summary": summarize_by_group(scores),
        "runs": [asdict(s) for s in scores],
    }
    results_path = out_dir / "results.json"
    results_path.write_text(json.dumps(results, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    blind_md_path = out_dir / "blind-review.md"
    blind_md_path.write_text(render_blind_markdown(manifest["base_commit"], scores), encoding="utf-8")

    print(f"Scored {len(scores)} runs.")
    print(f"JSON results: {results_path}")
    print(f"Blind review: {blind_md_path}")
    return 0


def cmd_cleanup(args: argparse.Namespace) -> int:
    repo_root = find_repo_root()
    manifest_path = Path(args.manifest).resolve()
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    worktrees = [Path(r["worktree_path"]) for r in manifest.get("runs", [])]

    if args.dry_run:
        print(
            json.dumps(
                {
                    "mode": "dry-run",
                    "action": "cleanup",
                    "worktrees_to_remove": [str(w) for w in worktrees],
                },
                ensure_ascii=False,
                indent=2,
            )
        )
        return 0

    for wt in worktrees:
        if wt.exists():
            rc, _, err = run_cmd(["git", "worktree", "remove", "--force", str(wt)], cwd=repo_root)
            if rc != 0:
                raise RuntimeError(f"Failed to remove worktree {wt}: {err.strip()}")
    run_cmd(["git", "worktree", "prune"], cwd=repo_root)
    print(f"Cleaned up {len(worktrees)} worktrees and pruned git worktree metadata.")
    return 0


def cmd_self_test(_args: argparse.Namespace) -> int:
    repo_root = find_repo_root()
    before_worktrees = list_git_worktrees(repo_root)

    tasks_cfg = load_tasks_config(DEFAULT_TASKS_FILE)
    assert tasks_cfg["groups"] == ["full", "domain", "minimal"], "unexpected groups"
    assert len(tasks_cfg["tasks"]) >= 4, "expected >=4 canonical tasks"

    commit_sha = resolve_git_commit(repo_root, "HEAD")
    plan = build_plan(
        repo_root=repo_root,
        commit_sha=commit_sha,
        tasks_cfg=tasks_cfg,
        selected_groups=["full", "domain", "minimal"],
        selected_tasks=[t["id"] for t in tasks_cfg["tasks"]],
        out_dir=Path(tempfile.gettempdir()) / "ablation-selftest-nonexistent",
        seed=2026,
    )
    assert len(plan["runs"]) == len(tasks_cfg["groups"]) * len(tasks_cfg["tasks"])
    blind_ids = [r["blind_id"] for r in plan["runs"]]
    assert len(set(blind_ids)) == len(blind_ids), "blind IDs must be unique"

    # Test numstat parser ignores .ablation/
    parsed = parse_numstat("10\t2\tinternal/cdp/cdp.go\n5\t0\t.ablation/PROMPT.md\n")
    assert parsed["files_changed"] == 1
    assert parsed["lines_added"] == 10
    assert parsed["lines_deleted"] == 2

    # Test archcheck verbose parser distinguishes doc-only vs code-only failures
    all_ok, code_ok, failed = parse_archcheck_verbose(
        "--- FAIL: TestMarkdownLinksResolve (0.00s)\nFAIL\tgithub.com/KPP69/DeBrowser/internal/archcheck\n"
    )
    assert not all_ok and code_ok and failed == ["TestMarkdownLinksResolve"]

    # Test blinded markdown hides group names
    md = render_blind_markdown(
        commit_sha,
        [
            RunScore(
                blind_id="B01",
                task_id="T1",
                dimension="后端并发 / 锁序",
                group="minimal",
                first_pass=True,
                gofmt_clean=True,
                go_vet_passed=True,
                go_test_race_passed=True,
                archcheck_all_passed=False,
                archcheck_code_passed=True,
                archcheck_failed_tests=["TestMarkdownLinksResolve"],
                frontend_passed=None,
                immutable_migrations_intact=True,
                files_changed=1,
                lines_added=42,
                lines_deleted=0,
            )
        ],
    )
    table_rows = "\n".join(l for l in md.splitlines() if l.startswith("| **B"))
    assert "minimal" not in table_rows and "B01" in table_rows, "blind markdown rows must mask group names"

    after_worktrees = list_git_worktrees(repo_root)
    assert before_worktrees == after_worktrees, "self-test must not mutate git worktrees"

    print(
        json.dumps(
            {
                "status": "ok",
                "repo_root": str(repo_root),
                "base_commit": commit_sha[:12],
                "planned_runs": len(plan["runs"]),
                "worktrees_unchanged": True,
                "toolchain": detect_toolchain(),
            },
            ensure_ascii=False,
            indent=2,
        )
    )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="DeBrowser reproducible ablation harness (full / domain / minimal)."
    )
    parser.add_argument(
        "--tasks-file",
        default=str(DEFAULT_TASKS_FILE),
        help="Path to tasks.json definition file.",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p_setup = sub.add_parser("setup", help="Create isolated git worktrees for each (group, task).")
    p_setup.add_argument("--ref", default="HEAD", help="Git ref/commit to branch worktrees from.")
    p_setup.add_argument("--groups", default="full,domain,minimal", help="Comma-separated groups.")
    p_setup.add_argument("--tasks", default="T1,T2,T3,T4", help="Comma-separated task IDs.")
    p_setup.add_argument(
        "--out-dir",
        default=str(Path(tempfile.gettempdir()) / "debrowser-ablation"),
        help="Directory to place isolated worktrees and manifest.",
    )
    p_setup.add_argument("--seed", type=int, default=42, help="Random seed for blind ID shuffling.")
    p_setup.add_argument("--dry-run", action="store_true", help="Print plan without creating worktrees.")
    p_setup.set_defaults(func=cmd_setup)

    p_score = sub.add_parser("score", help="Collect objective metrics and emit blind review template.")
    p_score.add_argument("--manifest", help="Path to manifest.json produced by setup.")
    p_score.add_argument("--first-pass-json", help="Optional JSON mapping blind_id -> bool.")
    p_score.add_argument("--out-dir", help="Output directory for results.json and blind-review.md.")
    p_score.add_argument("--include-frontend", action="store_true", help="Force frontend checks on all runs.")
    p_score.add_argument("--dry-run", action="store_true", help="Validate toolchain and print sample output.")
    p_score.set_defaults(func=cmd_score)

    p_clean = sub.add_parser("cleanup", help="Remove all worktrees created by a setup run.")
    p_clean.add_argument("--manifest", required=True, help="Path to manifest.json.")
    p_clean.add_argument("--dry-run", action="store_true", help="Show worktrees that would be removed.")
    p_clean.set_defaults(func=cmd_cleanup)

    p_self = sub.add_parser("self-test", help="Run non-destructive internal self-checks.")
    p_self.set_defaults(func=cmd_self_test)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    return int(args.func(args))


if __name__ == "__main__":
    sys.exit(main())
