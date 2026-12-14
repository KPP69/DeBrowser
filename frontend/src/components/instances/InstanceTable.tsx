/** @jsxRuntime automatic */
import { AppWindow, Pencil, Play, Square, Trash2 } from "lucide-react";
import { ACTIVE_STATUSES, STATUS_LABEL } from "../../pages/instancesLogic";
import { btnRetry } from "../../lib/uiStyles";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";
import type { BindingView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";

const STATUS_DOT: Record<string, { dot: string; text: string }> = {
  stopped: { dot: "bg-(--text-dim)", text: "text-(--text-dim)" },
  running: { dot: "bg-(--ok)", text: "text-(--ok)" },
  unknown: { dot: "bg-(--danger)", text: "text-(--danger)" },
};
const TH_CLS = "sticky top-0 z-[1] border-b border-(--border) bg-(--panel-bg) px-4 py-2.5 font-medium";
const PRIMARY_BTN = "inline-flex shrink-0 items-center gap-[5px] whitespace-nowrap rounded-[6px] border px-3 py-[5px] text-xs font-semibold transition-colors disabled:cursor-not-allowed disabled:opacity-40";
const START_BTN = `${PRIMARY_BTN} border-[color-mix(in_srgb,var(--accent)_30%,transparent)] bg-(--accent-soft) text-(--accent) enabled:hover:border-(--accent) enabled:hover:bg-[color-mix(in_srgb,var(--accent)_16%,var(--accent-soft))]`;
const STOP_BTN = `${PRIMARY_BTN} border-(--danger-border) bg-(--danger-bg) text-(--danger) enabled:hover:border-(--danger) enabled:hover:bg-[color-mix(in_srgb,var(--danger)_14%,var(--danger-bg))]`;
const SEC_BTN = "inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[6px] border border-(--border) bg-(--input-bg) text-(--text-dim) transition-colors disabled:cursor-not-allowed disabled:opacity-40";
const EDIT_BTN = `${SEC_BTN} enabled:hover:border-(--border-strong) enabled:hover:text-(--text-main)`;
const DELETE_BTN = `${SEC_BTN} enabled:hover:border-(--danger-border) enabled:hover:bg-(--danger-bg) enabled:hover:text-(--danger)`;

export interface InstanceTableProps {
  instances: Instance[];
  displayInstances: Instance[];
  loading: boolean;
  instancesError: string | null;
  onRetryLoad: () => void;
  selectedIds: ReadonlySet<string>;
  allSelected: boolean;
  batchBusy: boolean;
  browsersLoaded: boolean;
  actingId: string | null;
  proxyBindings: BindingView[];
  onToggleSelected: (id: string, checked: boolean) => void;
  onToggleSelectAll: (checked: boolean) => void;
  onRunAction: (inst: Instance, kind: "start" | "stop") => void | Promise<void>;
  onEdit: (inst: Instance) => void;
  onDelete: (inst: Instance) => void;
}

export default function InstanceTable({
  instances,
  displayInstances,
  loading,
  instancesError,
  onRetryLoad,
  selectedIds,
  allSelected,
  batchBusy,
  browsersLoaded,
  actingId,
  proxyBindings,
  onToggleSelected,
  onToggleSelectAll,
  onRunAction,
  onEdit,
  onDelete,
}: InstanceTableProps) {
  const bindingMap = new Map(proxyBindings.map((b) => [b.instanceId, b]));
  return (
    <div className="mt-5 min-h-0 flex-1 overflow-auto rounded-lg border border-(--border) bg-(--panel-bg)">
      {loading ? (
        <p className="px-4 py-10 text-center text-sm text-(--text-faint)">加载中…</p>
      ) : instancesError && instances.length === 0 ? (
        <div className="flex flex-col items-center px-4 py-12 text-center">
          <p className="text-sm text-(--danger)">实例列表加载失败：{instancesError}</p>
          <button type="button" onClick={onRetryLoad} className={btnRetry}>重新加载</button>
        </div>
      ) : instances.length === 0 ? (
        <div className="flex flex-col items-center px-4 py-12 text-center">
          <span className="flex h-12 w-12 items-center justify-center rounded-2xl bg-(--hover-bg) text-(--text-faint)">
            <AppWindow size={22} />
          </span>
          <p className="mt-3 text-sm text-(--text-dim)">暂无浏览器实例</p>
          <p className="mt-1 text-xs text-(--text-faint)">点击上方「新建实例」创建第一个实例。</p>
        </div>
      ) : (
        <table className="w-full text-sm">
          <thead>
            <tr className="text-left text-xs text-(--text-faint)">
              <th className="sticky top-0 z-[1] w-10 border-b border-(--border) bg-(--panel-bg) px-2 py-2.5 text-center">
                <input
                  type="checkbox"
                  aria-label="全选"
                  className="h-4 w-4 accent-(--accent)"
                  checked={allSelected}
                  disabled={batchBusy}
                  ref={(el) => { if (el) el.indeterminate = !allSelected && selectedIds.size > 0; }}
                  onChange={(e) => onToggleSelectAll(e.target.checked)}
                />
              </th>
              <th className={TH_CLS}>实例名称</th>
              <th className={`${TH_CLS} text-center`}>代理节点</th>
              <th className={`${TH_CLS} text-center`}>实例内核</th>
              <th className={`${TH_CLS} text-center`}>状态</th>
              <th className={`${TH_CLS} whitespace-nowrap text-center`}>操作</th>
            </tr>
          </thead>
          <tbody>
            {displayInstances.map((inst) => {
              const active = ACTIVE_STATUSES.has(inst.status);
              const transitioning = inst.status === "starting" || inst.status === "stopping";
              const binding = bindingMap.get(inst.id);
              const dot = STATUS_DOT[inst.status];
              return (
                <tr key={inst.id} className="border-b border-(--border) last:border-0 hover:bg-(--hover-bg)">
                  <td className="px-2 py-2.5 text-center">
                    <input
                      type="checkbox"
                      aria-label={`选择实例 ${inst.name}`}
                      className="h-4 w-4 accent-(--accent)"
                      checked={selectedIds.has(inst.id)}
                      disabled={batchBusy}
                      onChange={(e) => onToggleSelected(inst.id, e.target.checked)}
                    />
                  </td>
                  <td className="px-4 py-2.5 font-medium">{inst.name}</td>
                  <td className="px-4 py-2.5 text-center text-(--text-dim)">
                    {binding ? `${binding.nodeName}（${binding.sourceName}）` : "未设置"}
                  </td>
                  <td className="px-4 py-2.5 text-center text-(--text-dim)">
                    <span title={inst.kernelExecutablePath || undefined}>
                      {inst.kernelName ? `${inst.kernelName}${inst.kernelVersion ? ` ${inst.kernelVersion}` : ""}` : "未指定"}
                    </span>
                  </td>
                  <td className="px-4 py-2.5 text-center">
                    {dot ? (
                      <span className={`inline-flex items-center gap-1.5 text-xs ${dot.text}`}>
                        <span className={`h-[7px] w-[7px] shrink-0 rounded-full ${dot.dot}`} />
                        {STATUS_LABEL[inst.status]}
                      </span>
                    ) : (
                      <span className="rounded-full bg-(--badge-bg) px-2 py-0.5 text-xs text-(--text-dim)">
                        {STATUS_LABEL[inst.status] ?? inst.status}
                      </span>
                    )}
                  </td>
                  <td className="whitespace-nowrap px-4 py-2.5">
                    <div className="flex items-center justify-center gap-5">
                      {inst.status === "running" || inst.status === "stopping" ? (
                        <button
                          type="button"
                          title="关闭"
                          disabled={batchBusy || transitioning || actingId === inst.id || inst.status === "stopping"}
                          onClick={() => void onRunAction(inst, "stop")}
                          className={STOP_BTN}
                        >
                          <Square size={13} /> 关闭
                        </button>
                      ) : (
                        <button
                          type="button"
                          title="启动"
                          disabled={batchBusy || active || transitioning || actingId === inst.id}
                          onClick={() => void onRunAction(inst, "start")}
                          className={START_BTN}
                        >
                          <Play size={13} /> 启动
                        </button>
                      )}
                      <span aria-hidden="true" className="inline-block h-[15px] w-px shrink-0 bg-(--border)" />
                      <div className="inline-flex items-center gap-3">
                        <button type="button" title={browsersLoaded ? "编辑" : "内核列表加载完成后可编辑"} disabled={batchBusy || !browsersLoaded || transitioning} className={EDIT_BTN} onClick={() => onEdit(inst)}>
                          <Pencil size={14} />
                        </button>
                        <button type="button" title={active ? "实例运行期间不能删除" : "删除实例"} disabled={batchBusy || active} onClick={() => onDelete(inst)} className={DELETE_BTN}>
                          <Trash2 size={14} />
                        </button>
                      </div>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </div>
  );
}
