import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Bookmark, ChevronDown, ChevronRight, Folder, Loader2, Search, X } from "lucide-react";
import {
  BookmarkService,
  InstanceService,
  type ApplySearchResult,
  type BookmarkSearchResult,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { BookmarkNode, Instance } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { newOperationId, type OperationOutcome } from "../lib/operations";
import { errText } from "../lib/errors";
import { isImeComposing } from "../lib/ime";
import { createSeqGuard, toggleSet } from "../lib/seqGuard";
import { useExclusiveAction } from "../hooks/useAsyncAction";
import { inputCls } from "../lib/uiStyles";
import { ConfirmDialog, DialogLayer } from "../components/Modal";
import { Button, ErrorState, SegmentedControl, type SegmentedOption } from "../components/ui";
import SyncGateDialog from "../components/bookmarks/SyncGateDialog";
import { notify, notifyError, notifyWarning } from "../stores/useNotificationStore";
import { classifyApplyResult, classifySyncResult } from "../lib/operationResult";
import type { NotificationItem } from "../lib/notifications";
import { buildTree, checkSelectedSyncInstances, visibleRows, type InstanceStatusLike } from "./bookmarksLogic";

type SyncTab = "bookmarks" | "edit" | "delete";
type SearchKind = "bookmark" | "folder";
type RunFn = (action: string, fn: (opId: string) => Promise<OperationOutcome | void>) => Promise<boolean>;

const SYNC_TABS: readonly SegmentedOption<SyncTab>[] = [
  { value: "bookmarks", label: "书签" },
  { value: "edit", label: "编辑" },
  { value: "delete", label: "删除" },
];
const SEARCH_KINDS: readonly SegmentedOption<SearchKind>[] = [
  { value: "bookmark", label: "书签" },
  { value: "folder", label: "文件夹" },
];
const SYNC_SUMMARY: Record<string, string> = {
  success: "书签同步完成",
  warning: "书签同步部分完成",
  error: "书签同步失败",
  info: "书签同步未执行（全部跳过）",
};

// 同步弹窗：书签分发 + 跨实例聚合编辑/删除（只查已确认停止且可读的实例，不暴露实例明细）。
export default function SyncDialog({ nodes, onClose }: { nodes: BookmarkNode[]; onClose: () => void }) {
  const [tab, setTab] = useState<SyncTab>("bookmarks");
  const action = useExclusiveAction();
  const [checking, setChecking] = useState(false);
  const busy = action.busy;
  const effectiveBusy = busy || checking;
  const [instances, setInstances] = useState<Instance[]>([]);
  const [instancesLoading, setInstancesLoading] = useState(true);
  const [instancesError, setInstancesError] = useState<string | null>(null);
  const loadGuard = useRef(createSeqGuard()).current;

  const loadInstances = useCallback(async () => {
    const seq = loadGuard.next();
    setInstancesLoading(true);
    try {
      const list = await InstanceService.ListInstances();
      if (!loadGuard.isCurrent(seq)) return;
      setInstances(list ?? []);
      setInstancesError(null);
    } catch (err) {
      if (!loadGuard.isCurrent(seq)) return;
      setInstancesError(errText(err));
    } finally {
      if (loadGuard.isCurrent(seq)) setInstancesLoading(false);
    }
  }, [loadGuard]);

  useEffect(() => {
    void loadInstances();
    return () => loadGuard.invalidate();
  }, [loadInstances, loadGuard]);

  const run: RunFn = (act, fn) =>
    action.run(act, { module: "书签管理", action: act, recordVoid: true }, fn);

  return (
    <DialogLayer open busy={effectiveBusy} onClose={onClose}>
      <div role="dialog" aria-modal="true" aria-label="同步" className="flex max-h-[88vh] w-full max-w-3xl flex-col rounded-xl border border-(--border) bg-(--panel-bg) p-5 shadow-xl">
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold">同步</h3>
          <SegmentedControl
            className="ml-2"
            options={SYNC_TABS}
            value={tab}
            onChange={setTab}
            disabled={effectiveBusy}
          />
          <Button variant="ghost-icon" size="icon" className="ml-auto" aria-label="关闭同步窗口" disabled={effectiveBusy} onClick={onClose}>
            <X size={16} />
          </Button>
        </div>
        <div className="mt-3 min-h-0 flex-1 overflow-y-auto">
          {tab === "bookmarks" ? (
            <SyncBookmarksTab
              nodes={nodes}
              instances={instances}
              instancesLoading={instancesLoading}
              instancesError={instancesError}
              onReloadInstances={() => void loadInstances()}
              onInstancesUpdated={setInstances}
              busy={busy}
              checking={checking}
              onCheckingChange={setChecking}
              run={run}
            />
          ) : (
            <SearchTab key={tab} mode={tab} busy={busy} run={run} />
          )}
        </div>
      </div>
    </DialogLayer>
  );
}

export function SyncBookmarksTab(props: {
  nodes: BookmarkNode[];
  instances: Instance[];
  instancesLoading: boolean;
  instancesError: string | null;
  onReloadInstances: () => void;
  onInstancesUpdated: (next: Instance[]) => void;
  busy: boolean;
  checking: boolean;
  onCheckingChange: (checking: boolean) => void;
  run: RunFn;
}) {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [instSelected, setInstSelected] = useState<ReadonlySet<string>>(new Set());
  const [instQuery, setInstQuery] = useState("");
  const selectedRef = useRef(selected);
  selectedRef.current = selected;
  const [syncGate, setSyncGate] = useState<{ stage: "confirm" | "closing"; running: InstanceStatusLike[] } | null>(null);
  const gateAction = useExclusiveAction<"check" | "close">();
  const { onCheckingChange } = props;
  useEffect(() => {
    onCheckingChange(gateAction.busy);
    return () => onCheckingChange(false);
  }, [gateAction.busy, onCheckingChange]);

  const tree = useMemo(() => buildTree(props.nodes), [props.nodes]);
  const rows = useMemo(() => visibleRows(tree, collapsed), [tree, collapsed]);
  const rowsRef = useRef(rows);
  rowsRef.current = rows;

  useEffect(() => {
    const visibleIds = new Set(rows.map((r) => r.node.id));
    setSelected((prev) => {
      let changed = false;
      const next = new Set<string>();
      for (const id of prev) {
        if (visibleIds.has(id)) next.add(id);
        else changed = true;
      }
      return changed ? next : prev;
    });
  }, [rows]);

  useEffect(() => {
    const validIds = new Set(props.instances.map((i) => i.id));
    setInstSelected((prev) => {
      const next = [...prev].filter((id) => validIds.has(id));
      return next.length === prev.size ? prev : new Set(next);
    });
  }, [props.instances]);

  const shownInstances = useMemo(() => {
    const q = instQuery.trim().toLowerCase();
    return q ? props.instances.filter((i) => i.name.toLowerCase().includes(q)) : props.instances;
  }, [props.instances, instQuery]);

  const hiddenInstCount = useMemo(() => {
    if (instSelected.size === 0) return 0;
    const shownIds = new Set(shownInstances.map((i) => i.id));
    let count = 0;
    for (const id of instSelected) {
      if (!shownIds.has(id)) count++;
    }
    return count;
  }, [instSelected, shownInstances]);

  const executeSync = (targetInstances: ReadonlySet<string> = instSelected) => {
    const visibleNodeIds = new Set(rowsRef.current.map((r) => r.node.id));
    const liveSelected = [...selectedRef.current].filter((id) => visibleNodeIds.has(id));
    if (liveSelected.length === 0) {
      notifyError("所选书签已不存在，请重新选择后再同步。", { important: true });
      return Promise.resolve(false);
    }
    return props.run("同步书签", async (opId) => {
      const res = await BookmarkService.SyncBookmarks(opId, liveSelected, [...targetInstances]);
      const items: NotificationItem[] = (res.instances ?? []).map((i) => ({
        name: i.instanceName,
        status: i.status === "success" ? "success" : i.status === "skipped" ? "skipped" : "failed",
        reason: i.reason || undefined,
      }));
      const kind = classifySyncResult(res);
      if (kind === null) {
        return { ok: true, message: "书签同步未执行任何项目", notified: true };
      }
      const summary = SYNC_SUMMARY[kind] ?? SYNC_SUMMARY.info;
      const detail =
        `成功 ${res.successInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}；` +
        `新增书签 ${res.addedBookmarks} · 跳过 ${res.skippedBookmarks} · 失败 ${res.failedBookmarks}`;
      notify(kind, summary, { detail, items, operationId: opId, important: true });
      return { ok: res.failedInstances + res.failedBookmarks === 0, message: `${summary}：${detail}`, notified: true };
    });
  };

  const handleStartSync = async () => {
    if (props.busy || props.checking) return;
    await gateAction.runCustom(
      "check",
      async (isCurrent) => {
        try {
          const fresh = (await InstanceService.ListInstances()) ?? [];
          if (!isCurrent()) return;
          props.onInstancesUpdated(fresh);
          const freshIds = new Set(fresh.map((i) => i.id));
          const prunedInstSelected = new Set([...instSelected].filter((id) => freshIds.has(id)));
          if (prunedInstSelected.size !== instSelected.size) {
            setInstSelected(prunedInstSelected);
          }
          if (prunedInstSelected.size === 0) {
            notifyError("所选实例已不存在，请重新选择后再同步。", { important: true });
            return;
          }
          const check = checkSelectedSyncInstances(fresh, prunedInstSelected);
          if (check.kind === "blocked") {
            notifyError(`以下所选实例状态无法确认停止：${check.unknown.map((i) => i.name).join("、")}，请先在「浏览器实例」页面处理后再试。`, { important: true });
            return;
          }
          if (check.kind === "confirm") {
            setSyncGate({ stage: "confirm", running: check.running });
            return;
          }
          await executeSync(prunedInstSelected);
        } catch (err) {
          if (!isCurrent()) return;
          notifyError("检查所选实例状态失败：" + errText(err), { important: true });
        }
      },
      undefined,
    );
  };

  const closeSelectedThenSync = async () => {
    if (!syncGate) return;
    const targets = syncGate.running;
    await gateAction.runCustom(
      "close",
      async (isCurrent) => {
        setSyncGate({ stage: "closing", running: targets });
        try {
          const opId = newOperationId();
          await Promise.allSettled(targets.map((inst) => InstanceService.StopInstance(opId, inst.id)));
          if (!isCurrent()) return;
          const fresh = (await InstanceService.ListInstances()) ?? [];
          if (!isCurrent()) return;
          props.onInstancesUpdated(fresh);
          const freshIds = new Set(fresh.map((i) => i.id));
          const prunedInstSelected = new Set([...instSelected].filter((id) => freshIds.has(id)));
          if (prunedInstSelected.size !== instSelected.size) {
            setInstSelected(prunedInstSelected);
          }
          setSyncGate(null);
          if (prunedInstSelected.size === 0) {
            notifyError("所选实例已不存在，书签同步已取消。", { important: true });
            return;
          }
          const recheck = checkSelectedSyncInstances(fresh, prunedInstSelected);
          if (recheck.kind === "blocked") {
            notifyError(`以下所选实例状态仍无法确认停止：${recheck.unknown.map((i) => i.name).join("、")}，书签同步已取消。`, { important: true });
            return;
          }
          if (recheck.kind === "confirm") {
            notifyError(`以下所选实例未能关闭：${recheck.running.map((i) => i.name).join("、")}，书签同步已取消。`, { important: true });
            return;
          }
          await executeSync(prunedInstSelected);
        } catch (err) {
          if (!isCurrent()) return;
          setSyncGate(null);
          notifyError("关闭所选实例失败：" + errText(err), { important: true });
        }
      },
      undefined,
    );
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
                <div key={row.node.id} className="flex items-center gap-1.5 rounded px-1.5 py-1 text-sm hover:bg-(--hover-bg)" style={{ paddingLeft: 6 + row.depth * 18 }}>
                  {row.node.kind === "folder" ? (
                    <button
                      type="button"
                      aria-expanded={!collapsed.has(row.node.id)}
                      aria-label={collapsed.has(row.node.id) ? `展开文件夹 ${row.node.name}` : `收起文件夹 ${row.node.name}`}
                      className="shrink-0 text-(--text-faint)"
                      onClick={() => setCollapsed((p) => toggleSet(p, row.node.id))}
                    >
                      {collapsed.has(row.node.id) ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
                    </button>
                  ) : (
                    <span className="w-3.5 shrink-0" />
                  )}
                  <input
                    type="checkbox"
                    aria-label={`选择 ${row.node.name}`}
                    checked={selected.has(row.node.id)}
                    disabled={props.busy || props.checking}
                    onChange={() => setSelected((p) => toggleSet(p, row.node.id))}
                  />
                  {row.node.kind === "folder" ? <Folder size={15} className="shrink-0 text-(--accent)" /> : <Bookmark size={15} className="shrink-0 text-(--text-faint)" />}
                  <span className="min-w-0 flex-1 truncate">{row.node.name}</span>
                </div>
              ))
            )}
          </div>
        </div>
        <div className="w-64 shrink-0 rounded-md border border-(--border)">
          <p className="flex items-center gap-1 border-b border-(--border) px-2 py-1.5 text-xs font-semibold">
            选择实例
            <label className="ml-auto flex items-center gap-1 rounded-md border border-(--border) bg-(--input-bg) px-1.5 py-0.5 font-normal">
              <Search size={12} className="shrink-0 text-(--text-faint)" />
              <input className="w-20 bg-transparent text-xs text-(--text-main) outline-none placeholder:text-(--text-faint)" placeholder="搜索" value={instQuery} onChange={(e) => setInstQuery(e.target.value)} />
            </label>
          </p>
          <label className="flex items-center gap-2 border-b border-(--border) px-2 py-1 text-xs text-(--text-faint)">
            <input
              type="checkbox"
              disabled={props.busy || props.checking}
              checked={shownInstances.length > 0 && shownInstances.every((i) => instSelected.has(i.id))}
              onChange={(e) =>
                setInstSelected((prev) => {
                  const next = new Set(prev);
                  for (const i of shownInstances) {
                    if (e.target.checked) next.add(i.id);
                    else next.delete(i.id);
                  }
                  return next;
                })
              }
            />
            全选
          </label>
          <div className="max-h-56 overflow-y-auto p-1">
            {props.instancesLoading && props.instances.length === 0 ? (
              <p className="flex items-center gap-1.5 px-2 py-3 text-xs text-(--text-faint)">
                <Loader2 size={13} className="animate-spin" /> 正在加载实例…
              </p>
            ) : props.instancesError && props.instances.length === 0 ? (
              <ErrorState
                message={`加载失败：${props.instancesError}`}
                onRetry={props.onReloadInstances}
                retryLabel="重试"
                className="px-2 py-3"
              />
            ) : shownInstances.length === 0 ? (
              <p className="px-2 py-3 text-xs text-(--text-faint)">
                {props.instances.length === 0 ? "暂无浏览器实例。" : "没有匹配的实例。"}
              </p>
            ) : (
              shownInstances.map((inst) => (
                <label key={inst.id} className="flex cursor-pointer items-center gap-2 rounded px-2 py-1 text-sm hover:bg-(--hover-bg)">
                  <input type="checkbox" checked={instSelected.has(inst.id)} disabled={props.busy || props.checking} onChange={() => setInstSelected((p) => toggleSet(p, inst.id))} />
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
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="primary"
          size="md"
          loading={props.busy || props.checking}
          disabled={selected.size === 0 || instSelected.size === 0}
          onClick={() => void handleStartSync()}
        >
          {selected.size > 0 || instSelected.size > 0
            ? `开始同步（${selected.size} 项 · ${instSelected.size} 个实例）`
            : "开始同步"}
        </Button>
        {hiddenInstCount > 0 && (
          <span className="text-xs text-(--warn)">含 {hiddenInstCount} 个当前筛选隐藏的已选实例</span>
        )}
      </div>
      {syncGate && (
        <SyncGateDialog
          gate={syncGate.stage}
          instanceNames={syncGate.running.map((i) => i.name)}
          onClose={() => { if (syncGate.stage === "confirm") setSyncGate(null); }}
          onConfirm={() => void closeSelectedThenSync()}
        />
      )}
    </div>
  );
}

function SearchTab({ mode, busy, run }: { mode: "edit" | "delete"; busy: boolean; run: RunFn }) {
  const [kind, setKind] = useState<SearchKind>("bookmark");
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState<BookmarkSearchResult | null>(null);
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const [newName, setNewName] = useState("");
  const [newUrl, setNewUrl] = useState("");
  const [armDelete, setArmDelete] = useState(false);
  const searchGuard = useRef(createSeqGuard()).current;
  const lastQueryRef = useRef("");
  const lastKindRef = useRef<SearchKind>("bookmark");

  useEffect(() => () => searchGuard.invalidate(), [searchGuard]);

  const doSearch = () => {
    if (busy) return;
    const targetQuery = query;
    const targetKind = kind;
    void run("搜索实例书签", async (opId) => {
      const seq = searchGuard.next();
      const res = await BookmarkService.SearchInstanceBookmarks(opId, targetQuery, targetKind);
      if (!searchGuard.isCurrent(seq)) return;
      lastQueryRef.current = targetQuery;
      lastKindRef.current = targetKind;
      setSearch(res);
      setPicked(new Set());
      setArmDelete(false);
    });
  };

  const applyAndRefresh = async (opId: string, apply: () => Promise<ApplySearchResult>): Promise<OperationOutcome | void> => {
    const res = await apply();
    // 后端一次性搜索令牌在 apply() 中已消耗；无论后续结果分类或刷新是否失败，
    // 立即清空旧搜索快照与勾选，杜绝复用已过期令牌。
    setSearch(null);
    setPicked(new Set());
    setArmDelete(false);
    const verb = mode === "delete" ? "删除" : "修改";
    const resultKind = classifyApplyResult(res);
    if (resultKind === null) return { ok: true, message: "未执行任何项目", notified: true };
    const summary =
      resultKind === "error"
        ? `${verb}失败：处理 ${res.updatedInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}`
        : resultKind === "info"
          ? `${verb}未执行（全部跳过）：跳过 ${res.skippedInstances} 个实例`
          : `${verb}完成：处理 ${res.updatedInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}`;
    const detail = `处理 ${res.affectedNodes} 项 · 失败 ${res.failedNodes} 项`;
    notify(resultKind, summary, { detail, operationId: opId, important: true });
    const refreshSeq = searchGuard.next();
    try {
      const fresh = await BookmarkService.SearchInstanceBookmarks(newOperationId(), lastQueryRef.current, lastKindRef.current);
      if (searchGuard.isCurrent(refreshSeq)) setSearch(fresh);
    } catch {
      if (searchGuard.isCurrent(refreshSeq)) {
        notifyWarning(`${verb}已完成，但列表刷新失败，请重新搜索。`);
      }
    }
    return { ok: res.failedInstances + res.failedNodes === 0, message: `${summary}：${detail}`, notified: true };
  };

  const impactedInstances = (search?.groups ?? [])
    .filter((g) => picked.has(g.key))
    .reduce((max, g) => Math.max(max, g.instanceCount), 0);

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <SegmentedControl
          disabled={busy}
          options={SEARCH_KINDS}
          value={kind}
          onChange={(k) => {
            if (busy) return;
            searchGuard.invalidate();
            setKind(k);
            setSearch(null);
            setPicked(new Set());
            setArmDelete(false);
            setNewName("");
            setNewUrl("");
          }}
        />
        <label className="flex flex-1 items-center gap-1.5 rounded-md border border-(--border) bg-(--input-bg) px-2.5 py-1.5">
          <Search size={14} className="shrink-0 text-(--text-faint)" />
          <input
            className="w-full bg-transparent text-sm text-(--text-main) outline-none placeholder:text-(--text-faint)"
            placeholder={kind === "bookmark" ? "输入书签名称或网址" : "输入文件夹名称"}
            disabled={busy}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => { if (e.key === "Enter" && !isImeComposing(e) && !busy) doSearch(); }}
          />
        </label>
        <Button variant="primary" size="md" disabled={busy} onClick={doSearch}>
          搜索
        </Button>
      </div>
      <p className="text-xs text-(--text-faint)">
        搜索范围仅包括已确认停止且书签可读取的实例。
        {search && search.uncheckedInstances > 0
          ? `另有 ${search.uncheckedInstances} 个实例当前无法检查，搜索结果不包含这些实例。`
          : ""}
      </p>
      {search && (
        <div className="rounded-md border border-(--border)">
          {(search.groups ?? []).length === 0 ? (
            <p className="px-3 py-3 text-sm text-(--text-faint)">没有找到匹配的{kind === "bookmark" ? "书签" : "文件夹"}。</p>
          ) : (
            (search.groups ?? []).map((g) => (
              <label key={g.key} className="flex cursor-pointer items-center gap-2 border-b border-(--border) px-3 py-1.5 text-sm last:border-0 hover:bg-(--hover-bg)">
                <input
                  type="checkbox"
                  disabled={busy}
                  checked={picked.has(g.key)}
                  onChange={() => {
                    setPicked((p) => toggleSet(p, g.key));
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
      {search && picked.size > 0 && mode === "edit" && (
        <div className="flex flex-col gap-2">
          <div className="flex gap-2">
            <label className="flex flex-1 flex-col gap-1 text-sm">
              替换为名称
              <input className={inputCls} disabled={busy} value={newName} onChange={(e) => setNewName(e.target.value)} placeholder="留空表示不修改名称" />
            </label>
            {kind === "bookmark" && (
              <label className="flex flex-1 flex-col gap-1 text-sm">
                替换为网址
                <input className={inputCls} disabled={busy} value={newUrl} onChange={(e) => setNewUrl(e.target.value)} placeholder="留空表示不修改网址" />
              </label>
            )}
          </div>
          <div>
            <Button
              variant="primary"
              size="md"
              disabled={busy || (newName.trim() === "" && (kind === "folder" || newUrl.trim() === ""))}
              onClick={() =>
                void run("同步编辑", (opId) =>
                  applyAndRefresh(opId, () =>
                    BookmarkService.ApplySearchEdit(opId, search.token, [...picked], newName, kind === "bookmark" ? newUrl : ""),
                  ),
                )
              }
            >
              确认修改所选 {picked.size} 项
            </Button>
          </div>
        </div>
      )}
      {search && picked.size > 0 && mode === "delete" && (
        <div className="flex items-center gap-2">
          <Button variant="soft-danger" size="md" disabled={busy} onClick={() => setArmDelete(true)}>
            删除所选
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={armDelete && Boolean(search) && picked.size > 0}
        zIndex={20}
        title="确认同步删除"
        impact={`将从最多 ${impactedInstances} 个实例中删除所选${kind === "bookmark" ? "书签" : "文件夹及其全部内容"}。`}
        count={picked.size}
        countLabel="项"
        note="资源库中的书签不受影响。"
        confirmLabel="确认删除"
        danger
        busy={busy}
        onCancel={() => {
          if (!busy) setArmDelete(false);
        }}
        onConfirm={() => {
          if (!search) return;
          void run("同步删除", (opId) =>
            applyAndRefresh(opId, () => BookmarkService.ApplySearchDelete(opId, search.token, [...picked])),
          ).finally(() => setArmDelete(false));
        }}
      />
    </div>
  );
}
