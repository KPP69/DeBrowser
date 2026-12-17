/** @jsxRuntime automatic */
import { Layers, Plus } from "lucide-react";
import type { BatchAction, BatchSelectionSummary } from "../../pages/instancesLogic";
import { Button, StatusBadge } from "../ui";

export interface BatchProgress { verb: string; done: number; total: number; current: string }

export interface InstancesToolbarProps {
  batchBusy: boolean;
  selectionSummary: BatchSelectionSummary;
  batchProgress: BatchProgress | null;
  pollPaused: boolean;
  onCreate: () => void;
  onOpenBatchCreate: () => void;
  onRunBatch: (action: BatchAction) => void;
  onClearSelection: () => void;
  onRetryPoll: () => void;
}

export default function InstancesToolbar({
  batchBusy,
  selectionSummary,
  batchProgress,
  pollPaused,
  onCreate,
  onOpenBatchCreate,
  onRunBatch,
  onClearSelection,
  onRetryPoll,
}: InstancesToolbarProps) {
  const { selectedCount, canStartCount, canStopCount, canDeleteCount } = selectionSummary;
  const startEnabled = !batchBusy && canStartCount > 0;
  const stopEnabled = !batchBusy && canStopCount > 0;
  const deleteEnabled = !batchBusy && canDeleteCount > 0;

  return (
    <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2">
      <div className="flex shrink-0 flex-nowrap items-center gap-2">
        <Button variant="primary" size="md" onClick={onCreate} disabled={batchBusy}>
          <Plus size={14} /> 新建实例
        </Button>
        <Button variant="secondary" size="md" onClick={onOpenBatchCreate} disabled={batchBusy}>
          <Layers size={14} /> 批量创建
        </Button>
      </div>
      <div className="flex shrink-0 flex-nowrap items-center gap-2">
        <Button
          variant={startEnabled ? "soft-accent" : "secondary"}
          size="md"
          disabled={!startEnabled}
          onClick={() => onRunBatch("start")}
        >
          批量启动
        </Button>
        <Button
          variant={stopEnabled ? "soft-danger" : "secondary"}
          size="md"
          disabled={!stopEnabled}
          onClick={() => onRunBatch("stop")}
        >
          批量关闭
        </Button>
        <Button
          variant={deleteEnabled ? "soft-danger" : "secondary"}
          size="md"
          disabled={!deleteEnabled}
          onClick={() => onRunBatch("delete")}
        >
          批量删除
        </Button>
        <Button
          variant="secondary"
          size="md"
          disabled={batchBusy || selectedCount === 0}
          onClick={onClearSelection}
        >
          取消选择
        </Button>
      </div>
      <div className="ml-auto flex items-center gap-2">
        {batchProgress ? (
          <StatusBadge
            live
            tone="accent"
            className="font-mono tabular-nums"
            label={`正在批量${batchProgress.verb}：${batchProgress.done}/${batchProgress.total} · ${batchProgress.current}`}
          />
        ) : pollPaused ? (
          <>
            <StatusBadge live tone="warn" label="自动刷新已暂停" />
            <Button variant="secondary" size="sm" onClick={onRetryPoll}>
              重试
            </Button>
          </>
        ) : selectedCount > 0 ? (
          <span className="text-xs text-(--text-dim)">
            已选 <span className="font-mono tabular-nums">{selectedCount}</span> 项
          </span>
        ) : null}
      </div>
    </div>
  );
}
