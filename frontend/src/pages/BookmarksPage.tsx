import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Loader2, Search } from "lucide-react";
import { BookmarkService } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { BookmarkNode } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { notifyError, notifyWarning } from "../stores/useNotificationStore";
import {
  buildTree,
  descendantIds,
  folderOptions,
  searchVisibleIds,
  selectionScope,
  siblingIds,
  visibleRows,
} from "./bookmarksLogic";
import SyncDialog from "./BookmarksPageSync";
import BookmarkTree from "../components/bookmarks/BookmarkTree";
import { CreateBookmarkDialog, EditBookmarkDialog } from "../components/bookmarks/BookmarkDialogs";
import BookmarksToolbar from "../components/bookmarks/BookmarksToolbar";
import { usePageRefresh } from "../hooks/usePageRefresh";

// 书签管理：维护 DeBrowser 自己的书签资源库（数据库）。资源库与
// 各实例 Profile 中的真实书签完全独立：编辑/删除资源库不影响实例，
// 同步弹窗中对实例书签的编辑/删除也不回写资源库。实例书签只通过
// 同步弹窗操作，且仅对所选目标实例检查与同步，详见后端 BookmarkService。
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
  const reloadSeqRef = useRef(0);

  // reload 仅刷新资源库，不触碰各实例的 Chromium 书签文件。
  const reload = useCallback(async (onFail?: (message: string) => void): Promise<boolean> => {
    const seq = ++reloadSeqRef.current;
    try {
      const lib = await BookmarkService.ListLibrary();
      if (seq !== reloadSeqRef.current) return false;
      const nextLib = lib ?? [];
      setNodes(nextLib);
      const validNodeIds = new Set(nextLib.map((n) => n.id));
      setSelected((prev) => {
        let changed = false;
        for (const id of prev) {
          if (!validNodeIds.has(id)) {
            changed = true;
            break;
          }
        }
        if (!changed) return prev;
        return new Set([...prev].filter((id) => validNodeIds.has(id)));
      });
      loadedRef.current = true;
      setLoadError(null);
      return true;
    } catch (e) {
      if (seq !== reloadSeqRef.current) return false;
      const message = errText(e);
      if (!loadedRef.current) setLoadError(message);
      if (onFail) onFail(message);
      else notifyWarning("列表刷新失败，请重新加载。");
      return false;
    } finally {
      if (seq === reloadSeqRef.current) setLoading(false);
    }
  }, []);

  // 已访问页面保持挂载，其他页面刚改过的数据不会自己刷新：
  // 每次回到本页时静默重载一次（首次挂载由原有加载逻辑负责）。
  usePageRefresh("bookmarks", reload);

  useEffect(() => {
    setDeleteArmed(false);
  }, [selected]);

  useEffect(() => {
    void reload((message) => notifyError("加载书签失败：" + message));
  }, [reload]);

  const run = (key: string, action: string, fn: (opId: string) => Promise<string | void>) =>
    runOperation(
      {
        module: "书签管理",
        action,
        onStart: () => setBusy(key),
        onFinally: () => setBusy(null),
      },
      fn,
    );

  const tree = useMemo(() => buildTree(nodes), [nodes]);
  const searchSet = useMemo(() => searchVisibleIds(nodes, libQuery), [nodes, libQuery]);
  const rows = useMemo(() => {
    const all = visibleRows(tree, searchSet ? new Set<string>() : collapsed);
    return searchSet ? all.filter((r) => searchSet.has(r.node.id)) : all;
  }, [tree, collapsed, searchSet]);
  const scope = useMemo(() => selectionScope(nodes, selected), [nodes, selected]);
  const folders = useMemo(() => folderOptions(nodes), [nodes]);
  const editExcludedFolderIds = useMemo(
    () => (editNode ? descendantIds(nodes, editNode.id) : null),
    [nodes, editNode],
  );

  const toggleSelect = (id: string) => {
    // 选择变化后退出删除确认状态，避免确认的集合与实际
    // 执行删除的集合不一致。
    setDeleteArmed(false);
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const toggleCollapse = (id: string) => {
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  // ---- drag & drop: reorder within a level, or move into a folder ----
  const onDropRow = async (
    target: { id: string; kind: string; name: string; parentId?: string | null },
    position: "before" | "into" | "after",
  ) => {
    const dragged = nodes.find((n) => n.id === dragId);
    setDragId(null);
    if (!dragged || dragged.id === target.id) return;
    await run("drag", "拖动调整", async (opId) => {
      if (position === "into" && target.kind === "folder") {
        await BookmarkService.UpdateLibraryNode(opId, {
          id: dragged.id,
          name: dragged.name,
          url: dragged.url,
          parentId: target.id,
        });
        await reload();
        return "已移动到文件夹「" + target.name + "」";
      }
      const parentId = target.parentId ?? null;
      const ids = siblingIds(nodes, parentId).filter((id) => id !== dragged.id);
      const at = ids.indexOf(target.id);
      if (at === -1) return;
      ids.splice(position === "after" ? at + 1 : at, 0, dragged.id);
      if ((dragged.parentId ?? null) !== parentId) {
        await BookmarkService.UpdateLibraryNode(opId, {
          id: dragged.id,
          name: dragged.name,
          url: dragged.url,
          parentId,
        });
      }
      await BookmarkService.ReorderLibrary(opId, parentId, ids);
      await reload();
      return "顺序已更新";
    });
  };

  const doDelete = async () => {
    await run("delete", "删除书签资源", async (opId) => {
      const count = await BookmarkService.DeleteLibraryNodes(opId, [...selected]);
      // 删除成功即为最终结果：清空选择、退出确认状态，
      // 随后保留原搜索条件重新查询。刷新失败只单独提示
      // （仅通知台），不影响删除成功的通知与日志记录。
      setSelected(new Set());
      setDeleteArmed(false);
      await reload(() => notifyWarning("删除已完成，但列表刷新失败，请重新加载。"));
      return "已删除 " + count + " 项";
    });
  };

  return (
    <div className="flex h-full min-h-0 flex-col gap-3 p-4">
      {/* 顶部工具栏 */}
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

      {/* 主体：书签资源库全宽展示 */}
      <div className="flex min-h-0 flex-1">
        <section className="flex min-w-0 flex-1 flex-col rounded-lg border border-(--border) bg-(--panel-bg)">
          <header className="flex items-center gap-2 border-b border-(--border) px-3 py-2">
            <h3 className="text-sm font-semibold">书签列表</h3>
            <label className="ml-auto flex items-center gap-1 rounded-md bg-(--hover-bg) px-2 py-1">
              <Search size={13} className="text-(--text-faint)" />
              <input
                className="w-36 bg-transparent text-xs outline-none"
                placeholder="搜索书签"
                value={libQuery}
                onChange={(e) => setLibQuery(e.target.value)}
              />
            </label>
          </header>
          <div className="min-h-0 flex-1 overflow-y-auto p-1">
            {loading ? (
              <p className="flex items-center gap-2 px-3 py-4 text-sm text-(--text-faint)">
                <Loader2 size={14} className="animate-spin" /> 正在加载…
              </p>
            ) : loadError && nodes.length === 0 ? (
              <div className="px-3 py-4">
                <p className="text-sm text-(--danger)">书签加载失败：{loadError}</p>
                <button
                  type="button"
                  className="mt-2 rounded-md border border-(--border-strong) bg-(--input-bg) px-3 py-1.5 text-sm text-(--text-main) hover:bg-(--hover-bg)"
                  onClick={() => void reload((message) => notifyError("加载书签失败：" + message))}
                >
                  重新加载
                </button>
              </div>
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
                onToggleSelect={toggleSelect}
                onToggleCollapse={toggleCollapse}
                onEdit={(id) => {
                  const full = nodes.find((n) => n.id === id);
                  if (full) setEditNode(full);
                }}
                onDragStart={setDragId}
                onDrop={(target, pos) => void onDropRow(target, pos)}
              />
            )}
          </div>
        </section>
      </div>

      {createOpen && (
        <CreateBookmarkDialog
          folders={folders}
          busy={busy !== null}
          onClose={() => setCreateOpen(false)}
          onSubmit={async (input) => {
            await run("create", "新建书签资源", async (opId) => {
              await BookmarkService.CreateLibraryNode(opId, input);
              setCreateOpen(false);
              await reload();
              return input.kind === "folder" ? "文件夹已创建" : "书签已创建";
            });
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
            await run("edit", "编辑书签资源", async (opId) => {
              await BookmarkService.UpdateLibraryNode(opId, input);
              setEditNode(null);
              await reload();
              return "已保存";
            });
          }}
        />
      )}

      {syncOpen && (
        <SyncDialog
          nodes={nodes}
          onClose={() => {
            setSyncOpen(false);
            void reload();
          }}
        />
      )}
    </div>
  );
}
