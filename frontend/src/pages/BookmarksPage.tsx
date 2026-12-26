import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Search, X } from "lucide-react";
import { BookmarkService } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { BookmarkNode } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { newOperationId, recordOperationFeedback, runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard, toggleSet } from "../lib/seqGuard";
import { notifyError, notifySuccess, notifyWarning } from "../stores/useNotificationStore";
import { buildTree, descendantIds, folderOptions, libraryCounts, searchVisibleIds, selectionScope, siblingIds, visibleRows } from "./bookmarksLogic";
import SyncDialog from "./BookmarksPageSync";
import BookmarkTree from "../components/bookmarks/BookmarkTree";
import { CreateBookmarkDialog, EditBookmarkDialog } from "../components/bookmarks/BookmarkDialogs";
import BookmarksToolbar from "../components/bookmarks/BookmarksToolbar";
import { usePageRefresh } from "../hooks/usePageRefresh";
import { ErrorState, LoadingState, PageShell, SurfaceCard } from "../components/ui";

// 书签管理：独立维护资源库，通过同步弹窗向目标实例分发/搜索编辑删除。
export default function BookmarksPage() {
  const [nodes, setNodes] = useState<BookmarkNode[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [libQuery, setLibQuery] = useState("");
  const [editMode, setEditMode] = useState(false);
  const [createOpen, setCreateOpen] = useState(false);
  const [editNode, setEditNode] = useState<BookmarkNode | null>(null);
  const [deleteArmed, setDeleteArmed] = useState(false);
  const [syncOpen, setSyncOpen] = useState(false);
  const [dragId, setDragId] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const loadedRef = useRef(false);
  const reloadGuard = useRef(createSeqGuard()).current;

  const reload = useCallback(async (onFail?: (message: string) => void): Promise<boolean> => {
    const seq = reloadGuard.next();
    try {
      const nextLib = (await BookmarkService.ListLibrary()) ?? [];
      if (!reloadGuard.isCurrent(seq)) return false;
      setNodes(nextLib);
      const validIds = new Set(nextLib.map((n) => n.id));
      setSelected((prev) => {
        const filtered = [...prev].filter((id) => validIds.has(id));
        return filtered.length === prev.size ? prev : new Set(filtered);
      });
      loadedRef.current = true;
      setLoadError(null);
      return true;
    } catch (e) {
      if (!reloadGuard.isCurrent(seq)) return false;
      const message = errText(e);
      if (!loadedRef.current) setLoadError(message);
      if (onFail) onFail(message);
      else notifyWarning("列表刷新失败，请重新加载。");
      return false;
    } finally {
      if (reloadGuard.isCurrent(seq)) setLoading(false);
    }
  }, [reloadGuard]);

  usePageRefresh("bookmarks", reload);
  useEffect(() => { setDeleteArmed(false); }, [selected]);
  useEffect(() => { void reload((msg) => notifyError("加载书签失败：" + msg)); }, [reload]);

  const run = (key: string, action: string, fn: (opId: string) => Promise<string | void>) =>
    runOperation({ module: "书签管理", action, onStart: () => setBusy(key), onFinally: () => setBusy(null) }, fn);

  const tree = useMemo(() => buildTree(nodes), [nodes]);
  const searchSet = useMemo(() => searchVisibleIds(nodes, libQuery), [nodes, libQuery]);
  const rows = useMemo(() => {
    const all = visibleRows(tree, searchSet ? new Set<string>() : collapsed);
    return searchSet ? all.filter((r) => searchSet.has(r.node.id)) : all;
  }, [tree, collapsed, searchSet]);
  const counts = useMemo(() => libraryCounts(nodes), [nodes]);
  const scope = useMemo(() => selectionScope(nodes, selected), [nodes, selected]);
  const folders = useMemo(() => folderOptions(nodes), [nodes]);
  const editExcludedFolderIds = useMemo(() => (editNode ? descendantIds(nodes, editNode.id) : null), [nodes, editNode]);
  const blockedDropIds = useMemo(() => (dragId ? descendantIds(nodes, dragId) : null), [nodes, dragId]);

  const onDropRow = async (target: { id: string; kind: string; name: string; parentId?: string | null }, position: "before" | "into" | "after") => {
    const dragged = nodes.find((n) => n.id === dragId);
    const blocked = dragId ? descendantIds(nodes, dragId) : null;
    setDragId(null);
    if (!dragged || dragged.id === target.id || blocked?.has(target.id)) return;
    await run("drag", "拖动调整", async (opId) => {
      if (position === "into" && target.kind === "folder") {
        await BookmarkService.UpdateLibraryNode(opId, { id: dragged.id, name: dragged.name, url: dragged.url, parentId: target.id });
        await reload();
        return "已移动到文件夹「" + target.name + "」";
      }
      const parentId = target.parentId ?? null;
      const ids = siblingIds(nodes, parentId).filter((id) => id !== dragged.id);
      const at = ids.indexOf(target.id);
      if (at === -1) return;
      ids.splice(position === "after" ? at + 1 : at, 0, dragged.id);
      if ((dragged.parentId ?? null) !== parentId) {
        await BookmarkService.UpdateLibraryNode(opId, { id: dragged.id, name: dragged.name, url: dragged.url, parentId });
      }
      await BookmarkService.ReorderLibrary(opId, parentId, ids);
      await reload();
      return "顺序已更新";
    });
  };

  const doDelete = () =>
    run("delete", "删除书签资源", async (opId) => {
      const count = await BookmarkService.DeleteLibraryNodes(opId, [...selected]);
      setSelected(new Set());
      setDeleteArmed(false);
      await reload(() => notifyWarning("删除已完成，但列表刷新失败，请重新加载。"));
      return "已删除 " + count + " 项";
    });

  return (
    <PageShell variant="workspace">
      <BookmarksToolbar
        editMode={editMode}
        busy={busy !== null}
        selectedCount={selected.size}
        scope={scope}
        deleteArmed={deleteArmed}
        onNew={() => setCreateOpen(true)}
        onToggleEditMode={() => setEditMode((v) => !v)}
        onArmDelete={() => setDeleteArmed(true)}
        onConfirmDelete={() => void doDelete()}
        onCancelDelete={() => setDeleteArmed(false)}
        onSyncClick={() => setSyncOpen(true)}
      />

      <div className="flex min-h-0 flex-1">
        <SurfaceCard padding="none" className="flex min-w-0 flex-1 flex-col">
          <header className="flex items-center gap-2 border-b border-(--border) px-3 py-2">
            <h3 className="text-sm font-semibold">书签列表</h3>
            {nodes.length > 0 && (
              <span className="text-xs tabular-nums text-(--text-faint)">
                书签 {counts.bookmarks} · 文件夹 {counts.folders}
              </span>
            )}
            <label className="ml-auto flex items-center gap-1.5 rounded-md border border-(--border) bg-(--input-bg) px-2 py-1">
              <Search size={13} className="shrink-0 text-(--text-faint)" />
              <input
                className="w-36 bg-transparent text-xs text-(--text-main) outline-none placeholder:text-(--text-faint)"
                placeholder="搜索书签"
                value={libQuery}
                onChange={(e) => setLibQuery(e.target.value)}
              />
              {libQuery && (
                <button
                  type="button"
                  aria-label="清空搜索"
                  className="shrink-0 text-(--text-faint) hover:text-(--text-main)"
                  onClick={() => setLibQuery("")}
                >
                  <X size={12} />
                </button>
              )}
            </label>
          </header>
          <div className="min-h-0 flex-1 overflow-y-auto p-1">
            {loading ? (
              <LoadingState label="正在加载…" />
            ) : loadError && nodes.length === 0 ? (
              <ErrorState
                message={`书签加载失败：${loadError}`}
                onRetry={() => void reload((msg) => notifyError("加载书签失败：" + msg))}
              />
            ) : rows.length === 0 ? (
              <p className="px-3 py-4 text-sm text-(--text-faint)">
                {nodes.length === 0 ? "资源库为空，点击「新建」添加书签或文件夹。" : "没有匹配的书签。"}
              </p>
            ) : (
              <BookmarkTree
                rows={rows}
                selected={selected}
                collapsed={collapsed}
                editMode={editMode}
                busy={busy !== null}
                dragId={dragId}
                blockedDropIds={blockedDropIds}
                onToggleSelect={(id) => { setDeleteArmed(false); setSelected((p) => toggleSet(p, id)); }}
                onToggleCollapse={(id) => setCollapsed((p) => toggleSet(p, id))}
                onEdit={(id) => { const full = nodes.find((n) => n.id === id); if (full) setEditNode(full); }}
                onDragStart={setDragId}
                onDragEnd={() => setDragId(null)}
                onDrop={(target, pos) => void onDropRow(target, pos)}
              />
            )}
          </div>
        </SurfaceCard>
      </div>

      {createOpen && (
        <CreateBookmarkDialog
          folders={folders}
          busy={busy !== null}
          onClose={() => setCreateOpen(false)}
          onSubmit={async (input) => {
            setBusy("create");
            const opId = newOperationId();
            try {
              await BookmarkService.CreateLibraryNode(opId, input);
              const msg = input.kind === "folder" ? "文件夹已创建" : "书签已创建";
              notifySuccess(msg, { operationId: opId });
              recordOperationFeedback(opId, true, msg, "书签管理", "新建书签资源");
              setCreateOpen(false);
              await reload();
            } catch (e) {
              const message = errText(e);
              recordOperationFeedback(opId, false, `新建书签资源失败：${message}`, "书签管理", "新建书签资源");
              throw new Error(message);
            } finally {
              setBusy(null);
            }
          }}
        />
      )}

      {editNode && (
        <EditBookmarkDialog
          node={editNode}
          folders={editExcludedFolderIds ? folders.filter((f) => !editExcludedFolderIds.has(f.id)) : folders}
          busy={busy !== null}
          onClose={() => setEditNode(null)}
          onSubmit={async (input) => {
            setBusy("edit");
            const opId = newOperationId();
            try {
              await BookmarkService.UpdateLibraryNode(opId, input);
              notifySuccess("已保存", { operationId: opId });
              recordOperationFeedback(opId, true, "已保存", "书签管理", "编辑书签资源");
              setEditNode(null);
              await reload();
            } catch (e) {
              const message = errText(e);
              recordOperationFeedback(opId, false, `编辑书签资源失败：${message}`, "书签管理", "编辑书签资源");
              throw new Error(message);
            } finally {
              setBusy(null);
            }
          }}
        />
      )}

      {syncOpen && (
        <SyncDialog nodes={nodes} onClose={() => { setSyncOpen(false); void reload(); }} />
      )}
    </PageShell>
  );
}
