import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Bookmark, ChevronDown, ChevronRight, Folder, Loader2, Search, X } from "lucide-react";
import {
  BookmarkService,
  InstanceService,
  type ApplySearchResult,
  type BookmarkSearchResult,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { BookmarkNode, Instance } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { newOperationId, runOperation, type OperationOutcome } from "../lib/operations";
import { errText } from "../lib/errors";
import { DialogLayer } from "../components/Modal";
import SyncGateDialog from "../components/bookmarks/SyncGateDialog";
import { notify, notifyError, notifyWarning } from "../stores/useNotificationStore";
import { classifyApplyResult, classifySyncResult } from "../lib/operationResult";
import type { NotificationItem } from "../lib/notifications";
import {
  buildTree,
  checkSelectedSyncInstances,
  visibleRows,
  type InstanceStatusLike,
} from "./bookmarksLogic";

type SyncTab = "bookmarks" | "edit" | "delete";

// 同步弹窗：三个页签。
// - 书签：按需加载轻量实例列表，把资源库所选节点分发到所选实例的书签栏；
//   点击「开始同步」时仅检查所选目标实例，避免因无关运行中实例阻塞操作。
// - 编辑/删除：跨实例聚合搜索真实书签（只查已确认停止且可读的
//   实例），结果只显示名称、网址和实例数量，绝不显示实例明细；
//   执行时后端会重新核对实例状态并按节点 ID 精确定位。
export default function SyncDialog(props: {
  nodes: BookmarkNode[];
  onClose: () => void;
}) {
  const [tab, setTab] = useState<SyncTab>("bookmarks");
  const [busy, setBusy] = useState(false);
  const [instances, setInstances] = useState<Instance[]>([]);
  const [instancesLoading, setInstancesLoading] = useState(true);
  const [instancesError, setInstancesError] = useState<string | null>(null);
  const loadSeqRef = useRef(0);

  const loadInstances = useCallback(async () => {
    const seq = ++loadSeqRef.current;
    setInstancesLoading(true);
    try {
      const list = await InstanceService.ListInstances();
      if (seq !== loadSeqRef.current) return;
      setInstances(list ?? []);
      setInstancesError(null);
    } catch (err) {
      if (seq !== loadSeqRef.current) return;
      setInstancesError(errText(err));
    } finally {
      if (seq === loadSeqRef.current) setInstancesLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadInstances();
    return () => {
      loadSeqRef.current += 1;
    };
  }, [loadInstances]);

  const run = (
    action: string,
    fn: (opId: string) => Promise<OperationOutcome | void>,
  ) =>
    runOperation(
      {
        module: "书签管理",
        action,
        recordVoid: true,
        onStart: () => setBusy(true),
        onFinally: () => setBusy(false),
      },
      fn,
    );

  return (
    <DialogLayer open onClose={props.onClose}>
      <div
        role="dialog"
        aria-modal="true"
        aria-label="同步"
        className="flex max-h-[88vh] w-full max-w-3xl flex-col rounded-lg bg-(--panel-bg) p-4 shadow-xl"
      >
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold">同步</h3>
          <div className="ml-2 flex rounded-md bg-(--hover-bg) p-0.5">
            {(
              [
                ["bookmarks", "书签"],
                ["edit", "编辑"],
                ["delete", "删除"],
              ] as [SyncTab, string][]
            ).map(([t, label]) => (
              <button
                key={t}
                type="button"
                className={
                  "rounded px-3 py-1 text-sm " + (tab === t ? "bg-(--accent) text-(--accent-contrast)" : "text-(--text-main)")
                }
                onClick={() => setTab(t)}
              >
                {label}
              </button>
            ))}
          </div>
          <button type="button" className="ml-auto text-(--text-faint)" onClick={props.onClose}>
            <X size={17} />
          </button>
        </div>
        <div className="mt-3 min-h-0 flex-1 overflow-y-auto">
          {tab === "bookmarks" && (
            <SyncBookmarksTab
              nodes={props.nodes}
              instances={instances}
              instancesLoading={instancesLoading}
              instancesError={instancesError}
              onReloadInstances={() => void loadInstances()}
              onInstancesUpdated={setInstances}
              busy={busy}
              run={run}
            />
          )}
          {tab === "edit" && <SearchTab mode="edit" busy={busy} run={run} />}
          {tab === "delete" && <SearchTab mode="delete" busy={busy} run={run} />}
        </div>
      </div>
    </DialogLayer>
  );
}

function SyncBookmarksTab(props: {
  nodes: BookmarkNode[];
  instances: Instance[];
  instancesLoading: boolean;
  instancesError: string | null;
  onReloadInstances: () => void;
  onInstancesUpdated: (next: Instance[]) => void;
  busy: boolean;
  run: (
    action: string,
    fn: (opId: string) => Promise<OperationOutcome | void>,
  ) => Promise<boolean>;
}) {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [instSelected, setInstSelected] = useState<ReadonlySet<string>>(new Set());
  const [instQuery, setInstQuery] = useState("");
  const [checking, setChecking] = useState(false);
  const [syncGate, setSyncGate] = useState<{
    stage: "confirm" | "closing";
    running: InstanceStatusLike[];
  } | null>(null);
  const closingRef = useRef(false);

  const tree = useMemo(() => buildTree(props.nodes), [props.nodes]);
  const rows = useMemo(() => visibleRows(tree, collapsed), [tree, collapsed]);
  const shownInstances = useMemo(() => {
    const q = instQuery.trim().toLowerCase();
    return q ? props.instances.filter((i) => i.name.toLowerCase().includes(q)) : props.instances;
  }, [props.instances, instQuery]);

  const toggle = (set: ReadonlySet<string>, id: string, apply: (s: Set<string>) => void) => {
    const next = new Set(set);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    apply(next);
  };

  const executeSync = () =>
    props.run("同步书签", async (opId) => {
      const res = await BookmarkService.SyncBookmarks(opId, [...selected], [...instSelected]);
      const items: NotificationItem[] = (res.instances ?? []).map((i) => ({
        name: i.instanceName,
        status:
          i.status === "success" ? "success" : i.status === "skipped" ? "skipped" : "failed",
        reason: i.reason || undefined,
      }));
      const kind = classifySyncResult(res);
      const summary =
        kind === "success"
          ? "书签同步完成"
          : kind === "warning"
            ? "书签同步部分完成"
            : kind === "error"
              ? "书签同步失败"
              : "书签同步未执行（全部跳过）";
      const detail =
        `成功 ${res.successInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}；` +
        `新增书签 ${res.addedBookmarks} · 跳过 ${res.skippedBookmarks} · 失败 ${res.failedBookmarks}`;
      notify(kind, summary, {
        detail,
        items,
        operationId: opId,
        important: true,
      });
      // 日志与通知一致：存在失败时不记为整体成功，
      // 记与用户看到的相同的汇总文字。
      return {
        ok: res.failedInstances + res.failedBookmarks === 0,
        message: `${summary}：${detail}`,
        notified: true,
      };
    });

  // 仅检查所选目标实例的最新状态：
  // - 存在 unknown：直接阻止并点名提示；
  // - 存在 running/starting/stopping：弹确认框，仅关闭所选运行中实例；
  // - 全部 stopped/error：直接执行同步。
  const handleStartSync = async () => {
    if (props.busy || checking) return;
    setChecking(true);
    try {
      const fresh = (await InstanceService.ListInstances()) ?? [];
      props.onInstancesUpdated(fresh);
      const check = checkSelectedSyncInstances(fresh, instSelected);
      if (check.kind === "blocked") {
        notifyError(
          `以下所选实例状态无法确认停止：${check.unknown.map((i) => i.name).join("、")}，请先在「浏览器实例」页面处理后再试。`,
          { important: true },
        );
        return;
      }
      if (check.kind === "confirm") {
        setSyncGate({ stage: "confirm", running: check.running });
        return;
      }
      await executeSync();
    } catch (err) {
      notifyError("检查所选实例状态失败：" + errText(err), { important: true });
    } finally {
      setChecking(false);
    }
  };

  const closeSelectedThenSync = async () => {
    if (!syncGate || closingRef.current) return;
    closingRef.current = true;
    const targets = syncGate.running;
    setSyncGate({ stage: "closing", running: targets });
    try {
      const opId = newOperationId();
      await Promise.allSettled(
        targets.map((inst) => InstanceService.StopInstance(opId, inst.id)),
      );
      const fresh = (await InstanceService.ListInstances()) ?? [];
      props.onInstancesUpdated(fresh);
      const recheck = checkSelectedSyncInstances(fresh, instSelected);
      setSyncGate(null);
      if (recheck.kind === "blocked") {
        notifyError(
          `以下所选实例状态仍无法确认停止：${recheck.unknown.map((i) => i.name).join("、")}，书签同步已取消。`,
          { important: true },
        );
        return;
      }
      if (recheck.kind === "confirm") {
        notifyError(
          `以下所选实例未能关闭：${recheck.running.map((i) => i.name).join("、")}，书签同步已取消。`,
          { important: true },
        );
        return;
      }
      await executeSync();
    } catch (err) {
      setSyncGate(null);
      notifyError("关闭所选实例失败：" + errText(err), { important: true });
    } finally {
      closingRef.current = false;
    }
  };

  return (
    <div className="flex flex-col gap-3">
      <div className="flex gap-3">
        <div className="min-w-0 flex-1 rounded-md border border-(--border)">
          <p className="border-b border-(--border) px-2 py-1.5 text-xs font-semibold">选择书签</p>
          <div className="max-h-64 overflow-y-auto p-1">
            {rows.length === 0 ? (
              <p className="px-2 py-3 text-sm text-(--text-faint)">资源库为空。</p>
            ) : (
              rows.map((row) => (
                <div
                  key={row.node.id}
                  className="flex items-center gap-1.5 rounded px-1.5 py-1 text-sm hover:bg-(--hover-bg)"
                  style={{ paddingLeft: 6 + row.depth * 18 }}
                >
                  {row.node.kind === "folder" ? (
                    <button
                      type="button"
                      className="shrink-0 text-(--text-faint)"
                      onClick={() =>
                        setCollapsed((prev) => {
                          const next = new Set(prev);
                          if (next.has(row.node.id)) next.delete(row.node.id);
                          else next.add(row.node.id);
                          return next;
                        })
                      }
                    >
                      {collapsed.has(row.node.id) ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
                    </button>
                  ) : (
                    <span className="w-3.5 shrink-0" />
                  )}
                  <input
                    type="checkbox"
                    checked={selected.has(row.node.id)}
                    onChange={() => toggle(selected, row.node.id, setSelected)}
                  />
                  {row.node.kind === "folder" ? (
                    <Folder size={15} className="shrink-0 text-(--accent)" />
                  ) : (
                    <Bookmark size={15} className="shrink-0 text-(--text-faint)" />
                  )}
                  <span className="min-w-0 flex-1 truncate">{row.node.name}</span>
                </div>
              ))
            )}
          </div>
        </div>
        <div className="w-64 shrink-0 rounded-md border border-(--border)">
          <p className="flex items-center gap-1 border-b border-(--border) px-2 py-1.5 text-xs font-semibold">
            选择实例
            <label className="ml-auto flex items-center gap-1 rounded bg-(--hover-bg) px-1.5 py-0.5 font-normal">
              <Search size={12} className="text-(--text-faint)" />
              <input
                className="w-20 bg-transparent text-xs outline-none"
                placeholder="搜索"
                value={instQuery}
                onChange={(e) => setInstQuery(e.target.value)}
              />
            </label>
          </p>
          <label className="flex items-center gap-2 border-b border-(--border) px-2 py-1 text-xs text-(--text-faint)">
            <input
              type="checkbox"
              checked={shownInstances.length > 0 && shownInstances.every((i) => instSelected.has(i.id))}
              onChange={(e) => {
                setInstSelected((prev) => {
                  const next = new Set(prev);
                  for (const i of shownInstances) {
                    if (e.target.checked) next.add(i.id);
                    else next.delete(i.id);
                  }
                  return next;
                });
              }}
            />
            全选
          </label>
          <div className="max-h-56 overflow-y-auto p-1">
            {props.instancesLoading && props.instances.length === 0 ? (
              <p className="flex items-center gap-1.5 px-2 py-3 text-xs text-(--text-faint)">
                <Loader2 size={13} className="animate-spin" /> 正在加载实例…
              </p>
            ) : props.instancesError && props.instances.length === 0 ? (
              <div className="px-2 py-3 text-xs">
                <p className="text-(--danger)">加载失败：{props.instancesError}</p>
                <button
                  type="button"
                  className="mt-1.5 rounded border border-(--border-strong) px-2 py-0.5 text-(--text-main) hover:bg-(--hover-bg)"
                  onClick={props.onReloadInstances}
                >
                  重试
                </button>
              </div>
            ) : shownInstances.length === 0 ? (
              <p className="px-2 py-3 text-xs text-(--text-faint)">
                {props.instances.length === 0 ? "暂无浏览器实例。" : "没有匹配的实例。"}
              </p>
            ) : (
              shownInstances.map((inst) => (
                <label
                  key={inst.id}
                  className="flex cursor-pointer items-center gap-2 rounded px-2 py-1 text-sm hover:bg-(--hover-bg)"
                >
                  <input
                    type="checkbox"
                    checked={instSelected.has(inst.id)}
                    onChange={() => toggle(instSelected, inst.id, setInstSelected)}
                  />
                  <span className="min-w-0 flex-1 truncate">{inst.name}</span>
                </label>
              ))
            )}
          </div>
        </div>
      </div>
      <p className="text-xs text-(--text-faint)">
        同步到所选实例的书签栏；同文件夹内网址相同的书签会跳过，同名文件夹会复用。开始同步时仅检查所选目标实例的运行状态。
      </p>
      <div className="flex items-center gap-2">
        <button
          type="button"
          className="rounded-md bg-(--accent) px-3 py-1.5 text-sm text-(--accent-contrast) disabled:opacity-50"
          disabled={props.busy || checking || selected.size === 0 || instSelected.size === 0}
          onClick={() => void handleStartSync()}
        >
          {props.busy || checking ? <Loader2 size={14} className="animate-spin" /> : "开始同步"}
        </button>
      </div>

      {syncGate && (
        <SyncGateDialog
          gate={syncGate.stage}
          instanceNames={syncGate.running.map((i) => i.name)}
          onClose={() => {
            if (syncGate.stage === "confirm") setSyncGate(null);
          }}
          onConfirm={() => void closeSelectedThenSync()}
        />
      )}
    </div>
  );
}

function SearchTab(props: {
  mode: "edit" | "delete";
  busy: boolean;
  run: (
    action: string,
    fn: (opId: string) => Promise<OperationOutcome | void>,
  ) => Promise<boolean>;
}) {
  const [kind, setKind] = useState<string>("bookmark");
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState<BookmarkSearchResult | null>(null);
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const [newName, setNewName] = useState("");
  const [newUrl, setNewUrl] = useState("");
  const [armDelete, setArmDelete] = useState(false);
  const searchSeqRef = useRef(0);
  const lastQueryRef = useRef("");

  const doSearch = () => {
    if (props.busy) return;
    const seq = ++searchSeqRef.current;
    const targetQuery = query;
    const targetKind = kind;
    lastQueryRef.current = targetQuery;
    void props.run("搜索实例书签", async (opId) => {
      const res = await BookmarkService.SearchInstanceBookmarks(opId, targetQuery, targetKind);
      if (seq !== searchSeqRef.current) return;
      setSearch(res);
      setPicked(new Set());
      setArmDelete(false);
    });
  };

  // 编辑/删除执行后：用原搜索条件重新查询，结果列表立即
  // 反映最新状态（已删除项消失、改名项显示新名称），并清
  // 空选择。刷新失败与操作结果分开提示，不误报操作失败。
  // 汇总数字全部来自后端返回，不展示实例名称（聚合规则）。
  const applyAndRefresh = async (
    opId: string,
    apply: () => Promise<ApplySearchResult>,
  ): Promise<OperationOutcome | void> => {
    const res = await apply();
    const verb = props.mode === "delete" ? "删除" : "修改";
    // 注意：局部变量不用 kind，避免遮蔽外层 state kind（搜索
    // 类型 "bookmark"|"folder"）；下方刷新必须用外层 kind。
    const resultKind = classifyApplyResult(res);
    if (resultKind === null) return; // 没有执行任何项目：不通知
    const summary =
      resultKind === "error"
        ? `${verb}失败：处理 ${res.updatedInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}`
        : resultKind === "info"
          ? `${verb}未执行（全部跳过）：跳过 ${res.skippedInstances} 个实例`
          : `${verb}完成：处理 ${res.updatedInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}`;
    const detail = `处理 ${res.affectedNodes} 项 · 失败 ${res.failedNodes} 项`;
    notify(resultKind, summary, {
      detail,
      operationId: opId,
      important: true,
    });
    setPicked(new Set());
    setArmDelete(false);
    const refreshSeq = ++searchSeqRef.current;
    try {
      const fresh = await BookmarkService.SearchInstanceBookmarks(newOperationId(), lastQueryRef.current, kind);
      if (refreshSeq === searchSeqRef.current) setSearch(fresh);
    } catch {
      // 操作结果已按上方通知为准；刷新失败单独提示（仅通知台）。
      notifyWarning(`${verb}已完成，但列表刷新失败，请重新搜索。`);
    }
    return {
      ok: res.failedInstances + res.failedNodes === 0,
      message: `${summary}：${detail}`,
      notified: true,
    };
  };

  const pickedGroups = (search?.groups ?? []).filter((g) => picked.has(g.key));
  const impactedInstances = pickedGroups.reduce((max, g) => Math.max(max, g.instanceCount), 0);

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <div className="flex rounded-md bg-(--hover-bg) p-0.5">
          {(
            [
              ["bookmark", "书签"],
              ["folder", "文件夹"],
            ] as [string, string][]
          ).map(([k, label]) => (
            <button
              key={k}
              type="button"
              className={"rounded px-3 py-1 text-sm " + (kind === k ? "bg-(--accent) text-(--accent-contrast)" : "text-(--text-main)")}
              onClick={() => {
                searchSeqRef.current += 1;
                setKind(k);
                setSearch(null);
                setPicked(new Set());
                setArmDelete(false);
              }}
            >
              {label}
            </button>
          ))}
        </div>
        <label className="flex flex-1 items-center gap-1 rounded-md bg-(--hover-bg) px-2 py-1.5">
          <Search size={14} className="text-(--text-faint)" />
          <input
            className="w-full bg-transparent text-sm outline-none"
            placeholder={kind === "bookmark" ? "输入书签名称或网址" : "输入文件夹名称"}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.nativeEvent.isComposing && !props.busy) doSearch();
            }}
          />
        </label>
        <button
          type="button"
          className="rounded-md bg-(--accent) px-3 py-1.5 text-sm text-(--accent-contrast) disabled:opacity-50"
          disabled={props.busy}
          onClick={doSearch}
        >
          搜索
        </button>
      </div>
      <p className="text-xs text-(--text-faint)">
        搜索范围仅包括已确认停止且书签可读取的实例。
        {search && search.uncheckedInstances > 0
          ? "另有 " + search.uncheckedInstances + " 个实例当前无法检查，搜索结果不包含这些实例。"
          : ""}
      </p>
      {search && (
        <div className="rounded-md border border-(--border)">
          {(search.groups ?? []).length === 0 ? (
            <p className="px-3 py-3 text-sm text-(--text-faint)">没有找到匹配的{kind === "bookmark" ? "书签" : "文件夹"}。</p>
          ) : (
            (search.groups ?? []).map((g) => (
              <label
                key={g.key}
                className="flex cursor-pointer items-center gap-2 border-b border-(--border) px-3 py-1.5 text-sm last:border-0 hover:bg-(--hover-bg)"
              >
                <input
                  type="checkbox"
                  checked={picked.has(g.key)}
                  onChange={() => {
                    setPicked((prev) => {
                      const next = new Set(prev);
                      if (next.has(g.key)) next.delete(g.key);
                      else next.add(g.key);
                      return next;
                    });
                    setArmDelete(false);
                  }}
                />
                <span className="min-w-0 flex-1 truncate">
                  {g.name}
                  {kind === "bookmark" && <span className="ml-2 text-xs text-(--text-faint)">{g.url}</span>}
                </span>
                <span className="text-xs text-(--text-faint)">{g.instanceCount} 个实例</span>
              </label>
            ))
          )}
        </div>
      )}
      {search && picked.size > 0 && props.mode === "edit" && (
        <div className="flex flex-col gap-2">
          <div className="flex gap-2">
            <label className="flex flex-1 flex-col gap-1 text-sm">
              替换为名称
              <input
                className="rounded-md border border-(--border) bg-(--input-bg) px-2 py-1.5"
                value={newName}
                onChange={(e) => setNewName(e.target.value)}
                placeholder="留空表示不修改名称"
              />
            </label>
            {kind === "bookmark" && (
              <label className="flex flex-1 flex-col gap-1 text-sm">
                替换为网址
                <input
                  className="rounded-md border border-(--border) bg-(--input-bg) px-2 py-1.5"
                  value={newUrl}
                  onChange={(e) => setNewUrl(e.target.value)}
                  placeholder="留空表示不修改网址"
                />
              </label>
            )}
          </div>
          <div>
            <button
              type="button"
              className="rounded-md bg-(--accent) px-3 py-1.5 text-sm text-(--accent-contrast) disabled:opacity-50"
              disabled={props.busy || (newName.trim() === "" && (kind === "folder" || newUrl.trim() === ""))}
              onClick={() =>
                void props.run("同步编辑", async (opId) => {
                  return applyAndRefresh(opId, () =>
                    BookmarkService.ApplySearchEdit(
                      opId,
                      search.token,
                      [...picked],
                      newName,
                      kind === "bookmark" ? newUrl : "",
                    ),
                  );
                })
              }
            >
              确认修改所选 {picked.size} 项
            </button>
          </div>
        </div>
      )}
      {search && picked.size > 0 && props.mode === "delete" && (
        <div className="flex items-center gap-2">
          {!armDelete ? (
            <button
              type="button"
              className="rounded-md bg-(--danger) px-3 py-1.5 text-sm text-(--danger-contrast) disabled:opacity-50"
              disabled={props.busy}
              onClick={() => setArmDelete(true)}
            >
              删除所选
            </button>
          ) : (
            <>
              <span className="text-sm text-(--danger)">
                将从最多 {impactedInstances} 个实例中删除所选{kind === "bookmark" ? "书签" : "文件夹及其全部内容"}，资源库不受影响。
              </span>
              <button
                type="button"
                className="rounded-md bg-(--danger) px-3 py-1.5 text-sm text-(--danger-contrast) disabled:opacity-50"
                disabled={props.busy}
                onClick={() =>
                  void props.run("同步删除", async (opId) => {
                    return applyAndRefresh(opId, () =>
                      BookmarkService.ApplySearchDelete(opId, search.token, [...picked]),
                    );
                  })
                }
              >
                确认删除
              </button>
              <button
                type="button"
                className="rounded-md bg-(--hover-bg) px-3 py-1.5 text-sm"
                onClick={() => setArmDelete(false)}
              >
                取消
              </button>
            </>
          )}
        </div>
      )}
    </div>
  );
}
