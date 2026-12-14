/** @jsxRuntime automatic */
import { Layers, Plus } from "lucide-react";
import type { BatchAction } from "../../pages/instancesLogic";

export interface BatchProgress { verb: string; done: number; total: number; current: string }

export interface InstancesToolbarProps {
  batchBusy: boolean;
  hasSelection: boolean;
  batchProgress: BatchProgress | null;
  pollPaused: boolean;
  onCreate: () => void;
  onOpenBatchCreate: () => void;
  onRunBatch: (action: BatchAction) => void;
  onClearSelection: () => void;
  onRetryPoll: () => void;
}

const BTN_BASE = "flex h-9 shrink-0 items-center gap-1.5 rounded-md px-3 text-sm disabled:cursor-not-allowed disabled:opacity-40";
const BTN_SEC = `${BTN_BASE} border border-(--border-strong) text-(--text-main) hover:bg-(--hover-bg)`;

export default function InstancesToolbar({
  batchBusy,
  hasSelection,
  batchProgress,
  pollPaused,
  onCreate,
  onOpenBatchCreate,
  onRunBatch,
  onClearSelection,
  onRetryPoll,
}: InstancesToolbarProps) {
  const batchDisabled = batchBusy || !hasSelection;
  return (
    <>
      <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2">
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          <button type="button" onClick={onCreate} disabled={batchBusy} className={`${BTN_BASE} bg-(--accent) font-medium text-(--accent-contrast) hover:opacity-90`}>
            <Plus size={14} /> 新建实例
          </button>
          <button type="button" onClick={onOpenBatchCreate} disabled={batchBusy} className={BTN_SEC}>
            <Layers size={14} /> 批量创建
          </button>
        </div>
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          <button type="button" disabled={batchDisabled} onClick={() => onRunBatch("start")} className={BTN_SEC}>批量启动</button>
          <button type="button" disabled={batchDisabled} onClick={() => onRunBatch("stop")} className={BTN_SEC}>批量关闭</button>
          <button type="button" disabled={batchDisabled} onClick={() => onRunBatch("delete")} className={`${BTN_BASE} border border-(--border-strong) text-(--danger) hover:bg-(--hover-bg)`}>批量删除</button>
          <button type="button" disabled={batchDisabled} onClick={onClearSelection} className={BTN_SEC}>取消选择</button>
        </div>
      </div>

      {batchProgress && (
        <p className="mt-3 shrink-0 text-xs text-(--text-dim)" role="status">
          正在批量{batchProgress.verb}：{batchProgress.done}/{batchProgress.total} · 当前 {batchProgress.current}
        </p>
      )}

      {pollPaused && (
        <p className="mt-3 shrink-0 text-xs text-(--warn)" role="status">
          自动刷新已暂停
          <button type="button" className="ml-2 underline underline-offset-2" onClick={onRetryPoll}>重试</button>
        </p>
      )}
    </>
  );
}
