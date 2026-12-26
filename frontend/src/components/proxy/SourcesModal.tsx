// 代理源管理弹窗：替代原页面中部占满整行的代理源表格，
// 提供紧凑的代理源列表，支持添加、更新与删除（删除确认在更上层弹窗）。
/** @jsxRuntime automatic */
import { Plus, RefreshCw, Trash2 } from "lucide-react";
import type { SourceView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { DialogLayer } from "../Modal";
import { Button } from "../ui";

export interface SourcesModalProps {
  open: boolean;
  sources: SourceView[];
  failedSourceIds: ReadonlySet<string>;
  disabled: boolean;
  zIndex?: number;
  onClose: () => void;
  onAdd: () => void;
  onRefresh: (source: SourceView) => void;
  onRequestDelete: (source: SourceView) => void;
}

export default function SourcesModal({
  open,
  sources,
  failedSourceIds,
  disabled,
  zIndex = 10,
  onClose,
  onAdd,
  onRefresh,
  onRequestDelete,
}: SourcesModalProps) {
  return (
    <DialogLayer open={open} onClose={() => { if (!disabled) onClose(); }} zIndex={zIndex}>
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="sources-modal-title"
        className="w-full max-w-xl rounded-lg border border-(--border) bg-(--panel-bg) p-5 shadow-xl"
      >
        <div className="flex items-center justify-between gap-3">
          <h3 id="sources-modal-title" className="text-base font-semibold">
            代理源
          </h3>
          <Button variant="primary" size="sm" disabled={disabled} onClick={onAdd}>
            <Plus size={13} />
            添加代理源
          </Button>
        </div>

        <div className="mt-4">
          {sources.length === 0 ? (
            <p className="rounded-lg border border-(--border) bg-(--app-bg) px-4 py-6 text-center text-sm text-(--text-faint)">
              尚未添加任何代理源。点击右上角「添加代理源」导入订阅或本地配置文件。
            </p>
          ) : (
            <div className="max-h-72 overflow-y-auto rounded-lg border border-(--border)">
              {sources.map((src) => {
                const failed = failedSourceIds.has(src.id);
                const empty = src.nodeCount === 0;
                const statusLabel = failed ? "更新失败" : empty ? "无节点" : "正常";
                const statusCls = failed || empty ? "text-(--danger)" : "text-(--ok)";
                return (
                  <div
                    key={src.id}
                    className="flex items-center gap-3 border-b border-(--border) px-3.5 py-2.5 last:border-b-0"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2">
                        <span className="truncate text-sm font-medium text-(--text-main)" title={src.name}>
                          {src.name}
                        </span>
                        <span className={`shrink-0 text-xs font-medium ${statusCls}`}>{statusLabel}</span>
                      </div>
                      <p className="mt-0.5 text-xs text-(--text-faint)">
                        {src.nodeCount} 个节点 · {src.kind === "subscription" ? "订阅" : "本地文件"}
                      </p>
                    </div>
                    <div className="flex shrink-0 items-center gap-1.5">
                      <Button variant="secondary" size="sm" disabled={disabled} onClick={() => onRefresh(src)}>
                        <RefreshCw size={13} />
                        更新
                      </Button>
                      <Button variant="soft-danger" size="sm" disabled={disabled} onClick={() => onRequestDelete(src)}>
                        <Trash2 size={13} />
                        删除
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>

        <div className="mt-5 flex justify-end">
          <Button variant="secondary" size="md" disabled={disabled} onClick={onClose}>
            关闭
          </Button>
        </div>
      </div>
    </DialogLayer>
  );
}
