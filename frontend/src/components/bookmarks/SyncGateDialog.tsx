// 同步前确认弹窗：检测到所选目标实例仍在运行时先确认关闭，关闭中显示等待态。
/** @jsxRuntime automatic */
import { Loader2 } from "lucide-react";
import { DialogLayer } from "../Modal";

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
    <DialogLayer open onClose={onClose}>
      <div className="w-full max-w-md rounded-lg bg-(--panel-bg) p-4 shadow-xl">
        <h3 className="text-base font-semibold">同步前关闭所选实例</h3>
        {gate === "closing" ? (
          <p className="mt-2 flex items-center gap-2 text-sm text-(--text-dim)">
            <Loader2 size={15} className="animate-spin" /> 正在关闭所选浏览器实例，请稍候……
          </p>
        ) : (
          <>
            <p className="mt-2 text-sm text-(--text-dim)">
              以下所选目标实例正在运行，书签同步前需要先关闭它们：
              {instanceNames.join("、")}。
            </p>
            <div className="mt-4 flex flex-col gap-2">
              <button
                type="button"
                className="rounded-md bg-(--accent) px-3 py-1.5 text-sm text-(--accent-contrast)"
                onClick={onConfirm}
              >
                关闭所选实例并同步
              </button>
              <button
                type="button"
                className="rounded-md bg-(--hover-bg) px-3 py-1.5 text-sm"
                onClick={onClose}
              >
                取消
              </button>
            </div>
          </>
        )}
      </div>
    </DialogLayer>
  );
}
