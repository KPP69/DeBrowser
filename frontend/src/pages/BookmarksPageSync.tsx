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
import { createSeqGuard, toggleSet } from "../lib/seqGuard";
import { btnModalDanger, btnModalPrimary, inputCls, segTabCls } from "../lib/uiStyles";
import { DialogLayer } from "../components/Modal";
import SyncGateDialog from "../components/bookmarks/SyncGateDialog";
import { notify, notifyError, notifyWarning } from "../stores/useNotificationStore";
import { classifyApplyResult, classifySyncResult } from "../lib/operationResult";
import type { NotificationItem } from "../lib/notifications";
import { buildTree, checkSelectedSyncInstances, visibleRows, type InstanceStatusLike } from "./bookmarksLogic";

type SyncTab = "bookmarks" | "edit" | "delete";
type RunFn = (action: string, fn: (opId: string) => Promise<OperationOutcome | void>) => Promise<boolean>;

const SYNC_TABS: [SyncTab, string][] = [["bookmarks", "书签"], ["edit", "编辑"], ["delete", "删除"]];
const SEARCH_KINDS: [string, string][] = [["bookmark", "书签"], ["folder", "文件夹"]];
const SYNC_SUMMARY: Record<string, string> = {
  success: "书签同步完成",
  warning: "书签同步部分完成",
  error: "书签同步失败",
  info: "书签同步未执行（全部跳过）",
};

// 同步弹窗：书签分发 + 跨实例聚合编辑/删除（只查已确认停止且可读的实例，不暴露实例明细）。
export default function SyncDialog({ nodes, onClose }: { nodes: BookmarkNode[]; onClose: () => void }) {
  const [tab, setTab] = useState<SyncTab>("bookmarks");
  const [busy, setBusy] = useState(false);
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

  const run: RunFn = (action, fn) =>
    runOperation(
      { module: "书签管理", action, recordVoid: true, onStart: () => setBusy(true), onFinally: () => setBusy(false) },
      fn,
    );

  return (
    <DialogLayer open onClose={onClose}>
      <div role="dialog" aria-modal="true" aria-label="同步" className="flex max-h-[88vh] w-full max-w-3xl flex-col rounded-lg bg-(--panel-bg) p-4 shadow-xl">
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold">同步</h3>
          <div className="ml-2 flex rounded-md bg-(--hover-bg) p-0.5">
            {SYNC_TABS.map(([t, label]) => (
              <button key={t} type="button" className={segTabCls(tab === t)} onClick={() => setTab(t)}>
                {label}
              </button>
            ))}
          </div>
          <button type="button" className="ml-auto text-(--text-faint)" onClick={onClose}>
            <X size={17} />
          </button>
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
              run={run}
            />
          ) : (
            <SearchTab mode={tab} busy={busy} run={run} />
          )}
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
  run: RunFn;
}) {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [instSelected, setInstSelected] = useState<ReadonlySet<string>>(new Set());
  const [instQuery, setInstQuery] = useState("");
  const [checking, setChecking] = useState(false);
  const [syncGate, setSyncGate] = useState<{ stage: "confirm" | "closing"; running: InstanceStatusLike[] } | null>(null);
  const closingRef = useRef(false);

  const tree = useMemo(() => buildTree(props.nodes), [props.nodes]);
  const rows = useMemo(() => visibleRows(tree, collapsed), [tree, collapsed]);
  const shownInstances = useMemo(() => {
    const q = instQuery.trim().toLowerCase();
    return q ? props.instances.filter((i) => i.name.toLowerCase().includes(q)) : props.instances;
  }, [props.instances, instQuery]);

  const executeSync = () =>
    props.run("同步书签", async (opId) => {
      const res = await BookmarkService.SyncBookmarks(opId, [...selected], [...instSelected]);
      const items: NotificationItem[] = (res.instances ?? []).map((i) => ({
        name: i.instanceName,
        status: i.status === "success" ? "success" : i.status === "skipped" ? "skipped" : "failed",
        reason: i.reason || undefined,
      }));
      const kind = classifySyncResult(res);
      const summary = SYNC_SUMMARY[kind] ?? SYNC_SUMMARY.info;
      const detail =
        `成功 ${res.successInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}；` +
        `新增书签 ${res.addedBookmarks} · 跳过 ${res.skippedBookmarks} · 失败 ${res.failedBookmarks}`;
      notify(kind, summary, { detail, items, operationId: opId, important: true });
      return { ok: res.failedInstances + res.failedBookmarks === 0, message: `${summary}：${detail}`, notified: true };
    });

  const handleStartSync = async () => {
    if (props.busy || checking) return;
    setChecking(true);
    try {
      const fresh = (await InstanceService.ListInstances()) ?? [];
      props.onInstancesUpdated(fresh);
      const check = checkSelectedSyncInstances(fresh, instSelected);
      if (check.kind === "blocked") {
        notifyError(`以下所选实例状态无法确认停止：${check.unknown.map((i) => i.name).join("、")}，请先在「浏览器实例」页面处理后再试。`, { important: true });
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
      await Promise.allSettled(targets.map((inst) => InstanceService.StopInstance(opId, inst.id)));
      const fresh = (await InstanceService.ListInstances()) ?? [];
      props.onInstancesUpdated(fresh);
      const recheck = checkSelectedSyncInstances(fresh, instSelected);
      setSyncGate(null);
      if (recheck.kind === "blocked") {
        notifyError(`以下所选实例状态仍无法确认停止：${recheck.unknown.map((i) => i.name).join("、")}，书签同步已取消。`, { important: true });
        return;
      }
      if (recheck.kind === "confirm") {
        notifyError(`以下所选实例未能关闭：${recheck.running.map((i) => i.name).join("、")}，书签同步已取消。`, { important: true });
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
                <div key={row.node.id} className="flex items-center gap-1.5 rounded px-1.5 py-1 text-sm hover:bg-(--hover-bg)" style={{ paddingLeft: 6 + row.depth * 18 }}>
                  {row.node.kind === "folder" ? (
                    <button type="button" className="shrink-0 text-(--text-faint)" onClick={() => setCollapsed((p) => toggleSet(p, row.node.id))}>
                      {collapsed.has(row.node.id) ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
                    </button>
                  ) : (
                    <span className="w-3.5 shrink-0" />
                  )}
                  <input type="checkbox" checked={selected.has(row.node.id)} onChange={() => setSelected((p) => toggleSet(p, row.node.id))} />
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
            <label className="ml-auto flex items-center gap-1 rounded bg-(--hover-bg) px-1.5 py-0.5 font-normal">
              <Search size={12} className="text-(--text-faint)" />
              <input className="w-20 bg-transparent text-xs outline-none" placeholder="搜索" value={instQuery} onChange={(e) => setInstQuery(e.target.value)} />
            </label>
          </p>
          <label className="flex items-center gap-2 border-b border-(--border) px-2 py-1 text-xs text-(--text-faint)">
            <input
              type="checkbox"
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
              <div className="px-2 py-3 text-xs">
                <p className="text-(--danger)">加载失败：{props.instancesError}</p>
                <button type="button" className="mt-1.5 rounded border border-(--border-strong) px-2 py-0.5 text-(--text-main) hover:bg-(--hover-bg)" onClick={props.onReloadInstances}>
                  重试
                </button>
              </div>
            ) : shownInstances.length === 0 ? (
              <p className="px-2 py-3 text-xs text-(--text-faint)">
                {props.instances.length === 0 ? "暂无浏览器实例。" : "没有匹配的实例。"}
              </p>
            ) : (
              shownInstances.map((inst) => (
                <label key={inst.id} className="flex cursor-pointer items-center gap-2 rounded px-2 py-1 text-sm hover:bg-(--hover-bg)">
                  <input type="checkbox" checked={instSelected.has(inst.id)} onChange={() => setInstSelected((p) => toggleSet(p, inst.id))} />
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
        <button type="button" className={btnModalPrimary} disabled={props.busy || checking || selected.size === 0 || instSelected.size === 0} onClick={() => void handleStartSync()}>
          {props.busy || checking ? <Loader2 size={14} className="animate-spin" /> : "开始同步"}
        </button>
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
  const [kind, setKind] = useState("bookmark");
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState<BookmarkSearchResult | null>(null);
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const [newName, setNewName] = useState("");
  const [newUrl, setNewUrl] = useState("");
  const [armDelete, setArmDelete] = useState(false);
  const searchGuard = useRef(createSeqGuard()).current;
  const lastQueryRef = useRef("");
  const lastKindRef = useRef("bookmark");

  const doSearch = () => {
    if (busy) return;
    const seq = searchGuard.next();
    const targetQuery = query;
    const targetKind = kind;
    lastQueryRef.current = targetQuery;
    lastKindRef.current = targetKind;
    void run("搜索实例书签", async (opId) => {
      const res = await BookmarkService.SearchInstanceBookmarks(opId, targetQuery, targetKind);
      if (!searchGuard.isCurrent(seq)) return;
      setSearch(res);
      setPicked(new Set());
      setArmDelete(false);
    });
  };

  const applyAndRefresh = async (opId: string, apply: () => Promise<ApplySearchResult>): Promise<OperationOutcome | void> => {
    const res = await apply();
    const verb = mode === "delete" ? "删除" : "修改";
    const resultKind = classifyApplyResult(res);
    if (resultKind === null) return;
    const summary =
      resultKind === "error"
        ? `${verb}失败：处理 ${res.updatedInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}`
        : resultKind === "info"
          ? `${verb}未执行（全部跳过）：跳过 ${res.skippedInstances} 个实例`
          : `${verb}完成：处理 ${res.updatedInstances} 个实例 · 失败 ${res.failedInstances} · 跳过 ${res.skippedInstances}`;
    const detail = `处理 ${res.affectedNodes} 项 · 失败 ${res.failedNodes} 项`;
    notify(resultKind, summary, { detail, operationId: opId, important: true });
    setPicked(new Set());
    setArmDelete(false);
    const refreshSeq = searchGuard.next();
    try {
      const fresh = await BookmarkService.SearchInstanceBookmarks(newOperationId(), lastQueryRef.current, lastKindRef.current);
      if (searchGuard.isCurrent(refreshSeq)) setSearch(fresh);
    } catch {
      notifyWarning(`${verb}已完成，但列表刷新失败，请重新搜索。`);
    }
    return { ok: res.failedInstances + res.failedNodes === 0, message: `${summary}：${detail}`, notified: true };
  };

  const impactedInstances = (search?.groups ?? [])
    .filter((g) => picked.has(g.key))
    .reduce((max, g) => Math.max(max, g.instanceCount), 0);

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <div className="flex rounded-md bg-(--hover-bg) p-0.5">
          {SEARCH_KINDS.map(([k, label]) => (
            <button
              key={k}
              type="button"
              disabled={busy}
              className={segTabCls(kind === k)}
              onClick={() => {
                if (busy) return;
                searchGuard.invalidate();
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
            onKeyDown={(e) => { if (e.key === "Enter" && !e.nativeEvent.isComposing && !busy) doSearch(); }}
          />
        </label>
        <button type="button" className={btnModalPrimary} disabled={busy} onClick={doSearch}>
          搜索
        </button>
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
              <input className={inputCls} value={newName} onChange={(e) => setNewName(e.target.value)} placeholder="留空表示不修改名称" />
            </label>
            {kind === "bookmark" && (
              <label className="flex flex-1 flex-col gap-1 text-sm">
                替换为网址
                <input className={inputCls} value={newUrl} onChange={(e) => setNewUrl(e.target.value)} placeholder="留空表示不修改网址" />
              </label>
            )}
          </div>
          <div>
            <button
              type="button"
              className={btnModalPrimary}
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
            </button>
          </div>
        </div>
      )}
      {search && picked.size > 0 && mode === "delete" && (
        <div className="flex items-center gap-2">
          {!armDelete ? (
            <button type="button" className={btnModalDanger} disabled={busy} onClick={() => setArmDelete(true)}>
              删除所选
            </button>
          ) : (
            <>
              <span className="text-sm text-(--danger)">
                将从最多 {impactedInstances} 个实例中删除所选{kind === "bookmark" ? "书签" : "文件夹及其全部内容"}，资源库不受影响。
              </span>
              <button
                type="button"
                className={btnModalDanger}
                disabled={busy}
                onClick={() =>
                  void run("同步删除", (opId) =>
                    applyAndRefresh(opId, () => BookmarkService.ApplySearchDelete(opId, search.token, [...picked])),
                  )
                }
              >
                确认删除
              </button>
              <button type="button" className="rounded-md bg-(--hover-bg) px-3 py-1.5 text-sm" onClick={() => setArmDelete(false)}>
                取消
              </button>
            </>
          )}
        </div>
      )}
    </div>
  );
}
