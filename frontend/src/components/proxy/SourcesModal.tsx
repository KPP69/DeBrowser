import { Plus, RefreshCw, Trash2 } from "lucide-react";
import type { SourceView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { Modal } from "../Modal";
import { Button } from "../ui";

export interface SourcesModalProps {
  open: boolean;
  sources: SourceView[];
  disabled: boolean;
  refreshingSourceIds?: ReadonlySet<string>;
  onClose: () => void;
  onAdd: () => void;
  onRefresh: (source: SourceView) => void;
  onRequestDelete: (source: SourceView) => void;
}

export default function SourcesModal({
  open,
  sources,
  disabled,
  refreshingSourceIds,
  onClose,
  onAdd,
  onRefresh,
  onRequestDelete,
}: SourcesModalProps) {
  return (
    <Modal
      open={open}
      busy={disabled}
      title="代理源管理"
      maxWidth="max-w-2xl"
      onClose={() => { if (!disabled) onClose(); }}
      footer={
        <>
          <Button variant="primary" size="md" disabled={disabled} onClick={onAdd}>
            <Plus size={14} /> 添加代理源
          </Button>
          <Button variant="secondary" size="md" disabled={disabled} onClick={onClose}>
            关闭
          </Button>
        </>
      }
    >
      {sources.length === 0 ? (
        <p className="py-4 text-center text-sm text-(--text-faint)">
          尚未添加任何代理配置。点击下方「添加代理源」导入订阅或本地配置文件。
        </p>
      ) : (
        <div className="overflow-hidden rounded-lg border border-(--border)">
          <div className="max-h-72 overflow-y-auto">
            <div className="sticky top-0 z-[1] grid grid-cols-[minmax(0,1fr)_4.5rem_5rem_4.5rem_9.5rem] items-center gap-2 border-b border-(--border) bg-(--hover-bg) px-3 py-2 text-center text-xs text-(--text-faint)">
              <span className="text-left">名称</span>
              <span>节点数</span>
              <span>来源</span>
              <span>状态</span>
              <span>操作</span>
            </div>
            {sources.map((src) => {
              const refreshing = refreshingSourceIds?.has(src.id) ?? false;
              const rowDisabled = disabled || refreshing;
              return (
                <div
                  key={src.id}
                  className="grid grid-cols-[minmax(0,1fr)_4.5rem_5rem_4.5rem_9.5rem] items-center gap-2 border-b border-(--border) px-3 py-2 text-center last:border-b-0"
                >
                  <span className="truncate text-left text-sm font-medium" title={src.name}>
                    {src.name}
                  </span>
                  <span className="text-sm tabular-nums">{src.nodeCount} 个</span>
                  <span className="text-sm">{src.kind === "subscription" ? "订阅" : "本地文件"}</span>
                  <span className={`text-sm ${src.nodeCount > 0 ? "text-(--ok)" : "text-(--danger)"}`}>
                    {src.nodeCount > 0 ? "正常" : "无节点"}
                  </span>
                  <span className="flex items-center justify-center gap-1.5">
                    <Button variant="secondary" size="sm" loading={refreshing} disabled={rowDisabled} onClick={() => onRefresh(src)}>
                      {!refreshing && <RefreshCw size={13} />}
                      更新
                    </Button>
                    <Button variant="soft-danger" size="sm" disabled={rowDisabled} onClick={() => onRequestDelete(src)}>
                      <Trash2 size={13} />
                      删除
                    </Button>
                  </span>
                </div>
              );
            })}
          </div>
        </div>
      )}
    </Modal>
  );
}
