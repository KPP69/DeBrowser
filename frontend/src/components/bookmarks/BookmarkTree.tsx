// 书签资源库树：行渲染、行内按钮（折叠/编辑）、勾选与带位置提示的拖拽。
// 只收 props，不调用任何 Service；行数据与折叠/选择状态由页面持有。
import { useEffect, useState } from "react";
import { Bookmark, ChevronDown, ChevronRight, Folder } from "lucide-react";
import type { VisibleRow } from "../../pages/bookmarksLogic";

export type BookmarkDropPosition = "before" | "into" | "after";

export interface BookmarkDropTarget {
  id: string;
  kind: string;
  name: string;
  parentId?: string | null;
}

export interface BookmarkTreeProps {
  rows: VisibleRow[];
  selected: ReadonlySet<string>;
  collapsed: ReadonlySet<string>;
  invalidDropIds?: ReadonlySet<string>;
  busy: boolean;
  onToggleSelect: (id: string) => void;
  onToggleCollapse: (id: string) => void;
  onEdit: (id: string) => void;
  onDragStart: (id: string) => void;
  onDragEnd?: () => void;
  onDrop: (target: BookmarkDropTarget, position: BookmarkDropPosition) => void;
}

export default function BookmarkTree({
  rows,
  selected,
  collapsed,
  invalidDropIds,
  busy,
  onToggleSelect,
  onToggleCollapse,
  onEdit,
  onDragStart,
  onDragEnd,
  onDrop,
}: BookmarkTreeProps) {
  const [draggingId, setDraggingId] = useState<string | null>(null);
  const [dropIndicator, setDropIndicator] = useState<{ id: string; position: BookmarkDropPosition } | null>(null);

  useEffect(() => {
    if (busy && (draggingId !== null || dropIndicator !== null)) {
      setDraggingId(null);
      setDropIndicator(null);
      onDragEnd?.();
    }
  }, [busy, draggingId, dropIndicator, onDragEnd]);

  return (
    <>
      {rows.map((row) => (
        <LibraryRow
          key={row.node.id}
          row={row}
          checked={selected.has(row.node.id)}
          collapsed={collapsed.has(row.node.id)}
          busy={busy}
          internalDragging={draggingId !== null}
          dropDisabled={draggingId === row.node.id || Boolean(invalidDropIds?.has(row.node.id))}
          dropPosition={dropIndicator?.id === row.node.id ? dropIndicator.position : null}
          onToggleSelect={() => onToggleSelect(row.node.id)}
          onToggleCollapse={() => onToggleCollapse(row.node.id)}
          onEdit={() => onEdit(row.node.id)}
          onDragStart={() => {
            setDraggingId(row.node.id);
            onDragStart(row.node.id);
          }}
          onDragEnd={() => {
            setDraggingId(null);
            setDropIndicator(null);
            onDragEnd?.();
          }}
          onDragHover={(pos) => {
            if (!pos || !draggingId || draggingId === row.node.id || invalidDropIds?.has(row.node.id)) {
              setDropIndicator(null);
              return;
            }
            setDropIndicator((cur) => (cur?.id === row.node.id && cur.position === pos ? cur : { id: row.node.id, position: pos }));
          }}
          onDragLeaveRow={() => {
            setDropIndicator((cur) => (cur?.id === row.node.id ? null : cur));
          }}
          onDrop={(pos) => {
            const wasInternal = draggingId !== null;
            setDraggingId(null);
            setDropIndicator(null);
            if (!wasInternal) return;
            onDrop(row.node, pos);
          }}
        />
      ))}
    </>
  );
}

function resolveDropPosition(isFolder: boolean, clientY: number, rect: DOMRect): BookmarkDropPosition {
  const height = rect.height || 1;
  const ratio = (clientY - rect.top) / height;
  if (isFolder && ratio > 0.3 && ratio < 0.7) return "into";
  return ratio <= 0.5 ? "before" : "after";
}

function LibraryRow(props: {
  row: VisibleRow;
  checked: boolean;
  collapsed: boolean;
  busy: boolean;
  internalDragging: boolean;
  dropDisabled: boolean;
  dropPosition: BookmarkDropPosition | null;
  onToggleSelect: () => void;
  onToggleCollapse: () => void;
  onEdit: () => void;
  onDragStart: () => void;
  onDragEnd?: () => void;
  onDragHover: (pos: BookmarkDropPosition | null) => void;
  onDragLeaveRow: () => void;
  onDrop: (pos: BookmarkDropPosition) => void;
}) {
  const { row, dropPosition } = props;
  const node = row.node;
  const isFolder = node.kind === "folder";
  const dropCls =
    dropPosition === "into"
      ? "bg-(--accent-soft) ring-1 ring-(--accent)"
      : dropPosition === "before"
        ? "shadow-[inset_0_2px_0_0_var(--accent)]"
        : dropPosition === "after"
          ? "shadow-[inset_0_-2px_0_0_var(--accent)]"
          : "";

  return (
    <div
      className={`group flex items-center gap-1.5 rounded-md px-1.5 py-1 text-sm hover:bg-(--hover-bg) ${dropCls}`}
      style={{ paddingLeft: 6 + row.depth * 18 }}
      draggable={!props.busy}
      onDoubleClick={(e) => {
        if (!isFolder) return;
        if ((e.target as HTMLElement | null)?.closest("button, input")) return;
        props.onToggleCollapse();
      }}
      onDragStart={props.onDragStart}
      onDragEnd={props.onDragEnd}
      onDragOver={(e) => {
        if (props.busy || !props.internalDragging) return;
        if (props.dropDisabled) {
          props.onDragHover(null);
          return;
        }
        e.preventDefault();
        const pos = resolveDropPosition(isFolder, e.clientY, (e.currentTarget as HTMLDivElement).getBoundingClientRect());
        props.onDragHover(pos);
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
          props.onDragLeaveRow();
        }
      }}
      onDrop={(e) => {
        if (props.busy || !props.internalDragging || props.dropDisabled) return;
        e.preventDefault();
        const pos = resolveDropPosition(isFolder, e.clientY, (e.currentTarget as HTMLDivElement).getBoundingClientRect());
        props.onDrop(pos);
      }}
    >
      {isFolder ? (
        <button
          type="button"
          aria-expanded={!props.collapsed}
          aria-label={props.collapsed ? `展开文件夹 ${node.name}` : `收起文件夹 ${node.name}`}
          className="shrink-0 text-(--text-faint)"
          onClick={props.onToggleCollapse}
        >
          {props.collapsed ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
        </button>
      ) : (
        <span className="w-3.5 shrink-0" />
      )}
      <input
        type="checkbox"
        aria-label={`选择 ${node.name}`}
        checked={props.checked}
        disabled={props.busy}
        onChange={props.onToggleSelect}
      />
      {isFolder ? (
        <Folder size={15} className="shrink-0 text-(--accent)" />
      ) : (
        <Bookmark size={15} className="shrink-0 text-(--text-faint)" />
      )}
      <span className="min-w-0 flex-1 truncate">
        {node.name}
        {!isFolder && <span className="ml-2 truncate text-xs text-(--text-faint)">{node.url}</span>}
      </span>
      <button
        type="button"
        className="shrink-0 rounded px-1.5 py-0.5 text-xs text-(--accent) opacity-70 transition group-hover:opacity-100 focus:opacity-100 enabled:hover:bg-(--panel-bg) disabled:cursor-not-allowed disabled:opacity-40"
        disabled={props.busy}
        onClick={props.onEdit}
      >
        编辑
      </button>
    </div>
  );
}
