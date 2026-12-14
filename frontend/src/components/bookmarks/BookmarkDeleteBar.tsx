/** @jsxRuntime automatic */
import { Trash2 } from "lucide-react";

export interface BookmarkDeleteBarProps {
  selectedCount: number;
  folderCount: number;
  busy: boolean;
  armed: boolean;
  onArm: () => void;
  onConfirm: () => void;
  onCancel: () => void;
}

const BTN = "flex items-center gap-1 rounded-md px-3 py-1.5 text-sm disabled:opacity-50 ";

export default function BookmarkDeleteBar({
  selectedCount,
  folderCount,
  busy,
  armed,
  onArm,
  onConfirm,
  onCancel,
}: BookmarkDeleteBarProps) {
  if (!armed) {
    return (
      <button type="button" className={`${BTN}bg-(--hover-bg) text-(--text-main)`} disabled={busy || selectedCount === 0} onClick={onArm}>
        <Trash2 size={15} /> 删除所选
      </button>
    );
  }
  return (
    <>
      {folderCount > 0 && <span className="text-xs text-(--danger)">所选包含文件夹，其内容将一并删除</span>}
      <button type="button" className={`${BTN}bg-(--danger) text-(--danger-contrast)`} disabled={busy} onClick={onConfirm}>确定删除</button>
      <button type="button" className={`${BTN}bg-(--hover-bg) text-(--text-main)`} disabled={busy} onClick={onCancel}>取消</button>
    </>
  );
}
