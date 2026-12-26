// 书签资源库树：行渲染、行内按钮（折叠/编辑）、勾选与拖拽。
// 只收 props，不调用任何 Service；行数据与折叠/选择状态由页面持有。
/** @jsxRuntime automatic */
import { useState } from "react";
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
  editMode: boolean;
  busy: boolean;
  dragId?: string | null;
  blockedDropIds?: ReadonlySet<string> | null;
  onToggleSelect: (id: string) => void;
  onToggleCollapse: (id: string) => void;
  onEdit: (id: string) => void;
  onDragStart: (id: string) => void;
  onDragEnd?: () => void;
  onDrop: (target: BookmarkDropTarget, position: BookmarkDropPosition) => void;
}

function resolveDropPosition(isFolder: boolean, clientY: number, rect: DOMRect): BookmarkDropPosition {
  const ratio = rect.height > 0 ? (clientY - rect.top) / rect.height : 0.5;
  return isFolder && ratio > 0.3 && ratio < 0.7 ? "into" : ratio <= 0.5 ? "before" : "after";
}

export default function BookmarkTree({
  rows,
  selected,
  collapsed,
  editMode,
  busy,
  dragId = null,
  blockedDropIds = null,
  onToggleSelect,
  onToggleCollapse,
  onEdit,
  onDragStart,
  onDragEnd,
  onDrop,
}: BookmarkTreeProps) {
  const [dropIndicator, setDropIndicator] = useState<{ id: string; position: BookmarkDropPosition } | null>(null);

  const clearDrop = () => setDropIndicator(null);

  return (
    <div onDragLeave={(e) => {
      if (!e.currentTarget.contains(e.relatedTarget as Node | null)) clearDrop();
    }}>
      {rows.map((row) => {
        const indicator = dropIndicator?.id === row.node.id ? dropIndicator.position : null;
        const dropBlocked = Boolean(blockedDropIds?.has(row.node.id));
        return (
          <LibraryRow
            key={row.node.id}
            row={row}
            checked={selected.has(row.node.id)}
            collapsed={collapsed.has(row.node.id)}
            editMode={editMode}
            busy={busy}
            dragging={dragId === row.node.id}
            dropBlocked={dropBlocked}
            dropIndicator={indicator}
            onToggleSelect={() => onToggleSelect(row.node.id)}
            onToggleCollapse={() => onToggleCollapse(row.node.id)}
            onEdit={() => onEdit(row.node.id)}
            onDragStart={() => onDragStart(row.node.id)}
            onDragEnd={() => { clearDrop(); onDragEnd?.(); }}
            onClearDrop={clearDrop}
            onDragOverPos={(pos) => {
              setDropIndicator((prev) => (prev?.id === row.node.id && prev.position === pos ? prev : { id: row.node.id, position: pos }));
            }}
            onDrop={(pos) => {
              clearDrop();
              onDrop(row.node, pos);
            }}
          />
        );
      })}
    </div>
  );
}

function LibraryRow(props: {
  row: VisibleRow;
  checked: boolean;
  collapsed: boolean;
  editMode: boolean;
  busy: boolean;
  dragging: boolean;
  dropBlocked: boolean;
  dropIndicator: BookmarkDropPosition | null;
  onToggleSelect: () => void;
  onToggleCollapse: () => void;
  onEdit: () => void;
  onDragStart: () => void;
  onDragEnd: () => void;
  onClearDrop: () => void;
  onDragOverPos: (pos: BookmarkDropPosition) => void;
  onDrop: (pos: BookmarkDropPosition) => void;
}) {
  const { row } = props;
  const node = row.node;
  const isFolder = node.kind === "folder";
  const indicatorCls =
    props.dropIndicator === "before"
      ? "border-t-2 border-t-(--accent)"
      : props.dropIndicator === "after"
        ? "border-b-2 border-b-(--accent)"
        : props.dropIndicator === "into"
          ? "ring-2 ring-inset ring-(--accent) bg-(--accent)/10"
          : "";

  return (
    <div
      className={`flex items-center gap-1.5 rounded-md px-1.5 py-1 text-sm hover:bg-(--hover-bg) ${props.dragging ? "opacity-40" : ""} ${indicatorCls}`}
      style={{ paddingLeft: 6 + row.depth * 18 }}
      draggable={!props.busy}
      onDragStart={() => { if (!props.busy) props.onDragStart(); }}
      onDragEnd={props.onDragEnd}
      onDragOver={(e) => {
        if (props.busy || props.dropBlocked) {
          props.onClearDrop();
          e.dataTransfer.dropEffect = "none";
          return;
        }
        e.preventDefault();
        e.dataTransfer.dropEffect = "move";
        const rect = (e.currentTarget as HTMLDivElement).getBoundingClientRect();
        props.onDragOverPos(resolveDropPosition(isFolder, e.clientY, rect));
      }}
      onDrop={(e) => {
        e.preventDefault();
        if (props.busy || props.dropBlocked) return;
        const rect = (e.currentTarget as HTMLDivElement).getBoundingClientRect();
        props.onDrop(resolveDropPosition(isFolder, e.clientY, rect));
      }}
    >
      {isFolder ? (
        <button type="button" className="shrink-0 text-(--text-faint)" onClick={props.onToggleCollapse}>
          {props.collapsed ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
        </button>
      ) : (
        <span className="w-3.5 shrink-0" />
      )}
      <input type="checkbox" checked={props.checked} onChange={props.onToggleSelect} />
      {isFolder ? (
        <Folder size={15} className="shrink-0 text-(--accent)" />
      ) : (
        <Bookmark size={15} className="shrink-0 text-(--text-faint)" />
      )}
      <span className="min-w-0 flex-1 truncate">
        {node.name}
        {!isFolder && <span className="ml-2 truncate text-xs text-(--text-faint)">{node.url}</span>}
      </span>
      {props.editMode && (
        <button
          type="button"
          className="shrink-0 rounded px-1.5 py-0.5 text-xs text-(--accent) enabled:hover:bg-(--panel-bg) disabled:opacity-40 disabled:cursor-not-allowed"
          disabled={props.busy}
          onClick={props.onEdit}
        >
          编辑
        </button>
      )}
    </div>
  );
}
