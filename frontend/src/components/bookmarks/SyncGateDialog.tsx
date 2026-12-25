// 同步前确认弹窗：检测到所选目标实例仍在运行时先确认关闭，关闭中显示等待态。
/** @jsxRuntime automatic */
import { Loader2 } from "lucide-react";
import { Modal, ModalFooter } from "../Modal";

export type SyncGateState = "confirm" | "closing";

export interface SyncGateDialogProps {
  gate: SyncGateState;
  instanceNames: string[];
  onClose: () => void;
  onConfirm: () => void;
}

export default function SyncGateDialog({
  gate,
  instanceNames,
  onClose,
  onConfirm,
}: SyncGateDialogProps) {
  return (
    <Modal
      open
      busy={gate === "closing"}
      zIndex={20}
      title="同步前关闭所选实例"
      onClose={onClose}
      footer={
        gate === "confirm" ? (
          <ModalFooter
            submitLabel="关闭所选实例并同步"
            cancelLabel="取消"
            autoFocusCancel
            onCancel={onClose}
            onSubmit={onConfirm}
          />
        ) : undefined
      }
    >
      {gate === "closing" ? (
        <p className="flex items-center gap-2 text-sm text-(--text-dim)">
          <Loader2 size={15} className="animate-spin" /> 正在关闭所选浏览器实例，请稍候……
        </p>
      ) : (
        <p className="text-sm text-(--text-dim)">
          以下所选目标实例正在运行，书签同步前需要先关闭它们：
          {instanceNames.join("、")}。
        </p>
      )}
    </Modal>
  );
}
