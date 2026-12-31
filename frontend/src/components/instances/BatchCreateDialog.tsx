// Batch-create dialog for the instances page. Props only — the
// page keeps the batch state and the submit orchestration; this
// component only renders the form (prefix, count, kernel) with
// its live name preview.
import { useRef } from "react";
import { FolderOpen } from "lucide-react";
import type { BrowserView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { Modal, ModalFooter } from "../Modal";
import { Button } from "../ui";
import { inputCls, labelCls } from "../../lib/uiStyles";

export interface BatchCreateState {
  prefix: string;
  count: string;
  browserId: string;
}

export interface BatchCreateDialogProps {
  batchCreate: BatchCreateState | null;
  onChange: (next: BatchCreateState) => void;
  kernelOptions: { id: string; label: string }[];
  browsersLoaded: boolean;
  busy: boolean;
  quickAddBusy?: boolean;
  onQuickAddKernel?: () => Promise<BrowserView | null>;
  onNavigate?: (page: "kernels") => void;
  error: string | null;
  maxCount: number;
  onClose: () => void;
  // onCancel is the footer 取消 button (disabled while busy via ModalFooter).
  onCancel: () => void;
  onSubmit: () => void;
}

export default function BatchCreateDialog({
  batchCreate,
  onChange,
  kernelOptions,
  browsersLoaded,
  busy,
  quickAddBusy = false,
  onQuickAddKernel,
  onNavigate,
  error,
  maxCount,
  onClose,
  onCancel,
  onSubmit,
}: BatchCreateDialogProps) {
  const latestRef = useRef(batchCreate);
  latestRef.current = batchCreate;
  if (!batchCreate) return null;
  const locked = busy || quickAddBusy;
  const handleQuickAdd = async () => {
    if (!onQuickAddKernel || locked) return;
    const added = await onQuickAddKernel();
    if (added && latestRef.current) {
      onChange({ ...latestRef.current, browserId: added.id });
    }
  };
  return (
    <Modal
      open
      busy={locked}
      title="批量创建实例"
      onClose={onClose}
      onSubmit={onSubmit}
      footer={<ModalFooter busy={busy} cancelDisabled={locked} submitDisabled={locked} submitLabel="创建" onCancel={onCancel} onSubmit={onSubmit} />}
    >
      <div className="space-y-3">
        <div>
          <label className={labelCls}>实例名称前缀（必填）</label>
          <input
            className={inputCls}
            disabled={locked}
            value={batchCreate.prefix}
            onChange={(e) => onChange({ ...batchCreate, prefix: e.target.value })}
            placeholder="例如：测试浏览器"
          />
        </div>
        <div>
          <label className={labelCls}>创建数量（必填，一次最多 {maxCount} 个）</label>
          <input
            className={`${inputCls} font-mono tabular-nums`}
            type="text"
            inputMode="numeric"
            disabled={locked}
            value={batchCreate.count}
            onChange={(e) => onChange({ ...batchCreate, count: e.target.value })}
          />
          {batchCreate.prefix.trim() !== "" &&
            Number.isInteger(Number(batchCreate.count)) &&
            Number(batchCreate.count) >= 1 &&
            Number(batchCreate.count) <= maxCount && (
              <p className="mt-1 text-xs text-(--text-faint)">
                将创建：{batchCreate.prefix.trim()}1
                {Number(batchCreate.count) >= 2 && `、${batchCreate.prefix.trim()}2`}
                {Number(batchCreate.count) > 2 && ` …… ${batchCreate.prefix.trim()}${Number(batchCreate.count)}`}
                （共 {Number(batchCreate.count)} 个），每个实例自动分配独立的实例文件。
              </p>
            )}
        </div>
        <div>
          <label className={labelCls}>实例内核（必选）</label>
          <div className="flex items-center gap-2">
            <select
              className={inputCls}
              value={batchCreate.browserId}
              disabled={locked || !browsersLoaded}
              onChange={(e) => onChange({ ...batchCreate, browserId: e.target.value })}
            >
              <option value="">请选择内核</option>
              {kernelOptions.map((b) => (
                <option key={b.id} value={b.id}>
                  {b.label}
                </option>
              ))}
            </select>
            {onQuickAddKernel && (
              <Button
                type="button"
                variant="secondary"
                size="md"
                className="shrink-0"
                loading={quickAddBusy}
                disabled={locked || !browsersLoaded}
                onClick={() => void handleQuickAdd()}
              >
                {!quickAddBusy && <FolderOpen size={14} />}
                选择浏览器文件
              </Button>
            )}
          </div>
          {!browsersLoaded && <p className="mt-1 text-xs text-(--text-faint)">内核列表加载中…</p>}
          {browsersLoaded && kernelOptions.length === 0 && (
            <p className="mt-1 text-xs text-(--text-faint)">
              {onQuickAddKernel ? "尚未登记任何浏览器内核，可直接点击右侧「选择浏览器文件」，" : "尚未登记任何浏览器内核，"}
              {onNavigate ? (
                <>
                  {onQuickAddKernel ? "或" : "请先"}
                  <button
                    type="button"
                    disabled={locked}
                    className="text-(--accent) underline underline-offset-2 disabled:cursor-not-allowed disabled:opacity-40"
                    onClick={() => onNavigate("kernels")}
                  >
                    前往「浏览器内核」页面添加
                  </button>
                </>
              ) : (
                "请先在「浏览器内核」页面添加。"
              )}
            </p>
          )}
        </div>
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
    </Modal>
  );
}
