/** @jsxRuntime automatic */
import { Trash2 } from "lucide-react";
import { ConfirmDialog } from "../Modal";
import { Button } from "../ui";

export interface BookmarkDeleteBarProps {
  selectedCount: number;
  folderCount: number;
  busy: boolean;
  armed: boolean;
  onArm: () => void;
  onConfirm: () => void;
  onCancel: () => void;
}

export default function BookmarkDeleteBar({
  selectedCount,
  folderCount,
  busy,
  armed,
  onArm,
  onConfirm,
  onCancel,
}: BookmarkDeleteBarProps) {
  return (
    <>
      <Button
        variant="soft-danger"
        size="md"
        disabled={busy || selectedCount === 0}
        onClick={onArm}
      >
        <Trash2 size={14} /> 删除所选
      </Button>
      <ConfirmDialog
        open={armed}
        title="删除所选书签"
        impact={
          folderCount > 0
            ? "所选包含文件夹，其内容将一并删除。"
            : "将从书签资源库中删除所选项目，此操作不可撤销。"
        }
        count={selectedCount}
        countLabel="项"
        note="资源库删除不会自动修改浏览器实例中已有的书签。"
        confirmLabel="确定删除"
        cancelLabel="取消"
        danger
        busy={busy}
        onConfirm={onConfirm}
        onCancel={onCancel}
      />
    </>
  );
}
