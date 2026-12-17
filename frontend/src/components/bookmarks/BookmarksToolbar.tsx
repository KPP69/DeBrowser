/** @jsxRuntime automatic */
import { Pencil, Plus, Send } from "lucide-react";
import type { SelectionScope } from "../../pages/bookmarksLogic";
import { Button } from "../ui";
import BookmarkDeleteBar from "./BookmarkDeleteBar";

export interface BookmarksToolbarProps {
  editMode: boolean;
  busy: boolean;
  selectedCount: number;
  scope: SelectionScope;
  deleteArmed: boolean;
  onNew: () => void;
  onToggleEditMode: () => void;
  onArmDelete: () => void;
  onConfirmDelete: () => void;
  onCancelDelete: () => void;
  onSyncClick: () => void;
}

export default function BookmarksToolbar({
  editMode,
  busy,
  selectedCount,
  scope,
  deleteArmed,
  onNew,
  onToggleEditMode,
  onArmDelete,
  onConfirmDelete,
  onCancelDelete,
  onSyncClick,
}: BookmarksToolbarProps) {
  return (
    <div className="flex items-center gap-2">
      <Button variant="primary" size="md" disabled={busy} onClick={onNew}>
        <Plus size={14} /> 新建
      </Button>
      <Button
        variant={editMode ? "soft-accent" : "secondary"}
        size="md"
        aria-pressed={editMode}
        disabled={busy}
        onClick={onToggleEditMode}
      >
        <Pencil size={14} /> 编辑
      </Button>
      <BookmarkDeleteBar
        selectedCount={selectedCount}
        folderCount={scope.folders}
        busy={busy}
        armed={deleteArmed}
        onArm={onArmDelete}
        onConfirm={onConfirmDelete}
        onCancel={onCancelDelete}
      />
      <Button variant="secondary" size="md" disabled={busy} onClick={onSyncClick}>
        <Send size={14} /> 同步
      </Button>
      <span className="ml-auto text-xs text-(--text-faint)">资源库与实例书签相互独立，互不自动覆盖</span>
    </div>
  );
}
