import { useMemo, useRef } from "react";
import { AppWindow, Pencil, Play, SearchX, Square, Trash2 } from "lucide-react";
import { ACTIVE_STATUSES, STATUS_LABEL } from "../../pages/instancesLogic";
import { Button, EmptyState, ErrorState, LoadingState, StatusDot, SurfaceCard, TONE_TEXT_CLS, type StatusTone } from "../ui";
import ProxyNodePicker from "../ProxyNodePicker";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";
import type { BindingView, NodeTestResultView, NodeView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";

const TH_CLS = "sticky top-0 z-[1] border-b border-(--border) bg-(--panel-bg) px-4 py-2.5 font-medium";

const STATUS_TONE: Record<string, StatusTone> = {
  stopped: "neutral",
  running: "ok",
  starting: "accent",
  stopping: "accent",
  error: "danger",
  unknown: "danger",
};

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
  actingIds: ReadonlySet<string>;
  proxyBindings: BindingView[];
  proxyNodes?: NodeView[];
  proxyTestResults?: Record<string, NodeTestResultView>;
  hasActiveFilter?: boolean;
  onClearFilter?: () => void;
  onToggleSelected: (id: string, checked: boolean) => void;
  onRangeSelect?: (id: string, checked: boolean) => void;
  onToggleSelectAll: (checked: boolean) => void;
  onChangeProxy?: (inst: Instance, nodeId: string) => void | Promise<void>;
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
  actingIds,
  proxyBindings,
  proxyNodes,
  proxyTestResults,
  hasActiveFilter,
  onClearFilter,
  onToggleSelected,
  onRangeSelect,
  onToggleSelectAll,
  onChangeProxy,
  onRunAction,
  onEdit,
  onDelete,
}: InstanceTableProps) {
  const bindingMap = useMemo(() => new Map(proxyBindings.map((b) => [b.instanceId, b])), [proxyBindings]);
  const shiftKeyRef = useRef(false);
  return (
    <SurfaceCard padding="none" className="min-h-0 flex-1 overflow-auto">
      {loading ? (
        <LoadingState label="加载中…" />
      ) : instancesError && instances.length === 0 ? (
        <ErrorState message={`实例列表加载失败：${instancesError}`} onRetry={onRetryLoad} />
      ) : instances.length === 0 ? (
        <EmptyState
          icon={<AppWindow size={20} />}
          title="暂无浏览器实例"
          description="点击上方「新建实例」创建第一个实例。"
        />
      ) : displayInstances.length === 0 && hasActiveFilter ? (
        <EmptyState
          icon={<SearchX size={20} />}
          title="无匹配实例"
          description="没有符合当前搜索或状态条件的浏览器实例。"
          action={
            onClearFilter ? (
              <Button variant="secondary" size="sm" onClick={onClearFilter}>
                清除筛选
              </Button>
            ) : undefined
          }
        />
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
                  ref={(el) => {
                    if (el) {
                      const visibleSelected = displayInstances.some((i) => selectedIds.has(i.id));
                      el.indeterminate = !allSelected && visibleSelected;
                    }
                  }}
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
              const rowActing = actingIds.has(inst.id);
              const binding = bindingMap.get(inst.id);
              const canHotSwitchProxy = Boolean(binding && binding.listenPort > 0 && binding.nodeId !== "");
              const proxyLocked = active && !canHotSwitchProxy;
              const tone = STATUS_TONE[inst.status] ?? "neutral";
              return (
                <tr key={inst.id} className="border-b border-(--border) last:border-0 hover:bg-(--hover-bg)">
                  <td className="px-2 py-2.5 text-center">
                    <input
                      type="checkbox"
                      aria-label={`选择实例 ${inst.name}`}
                      className="h-4 w-4 accent-(--accent)"
                      checked={selectedIds.has(inst.id)}
                      disabled={batchBusy || rowActing}
                      onClick={(e) => {
                        shiftKeyRef.current = e.shiftKey;
                      }}
                      onChange={(e) => {
                        const shift = shiftKeyRef.current;
                        shiftKeyRef.current = false;
                        if (shift && onRangeSelect) {
                          onRangeSelect(inst.id, e.target.checked);
                        } else {
                          onToggleSelected(inst.id, e.target.checked);
                        }
                      }}
                    />
                  </td>
                  <td className="px-4 py-2.5 font-medium">{inst.name}</td>
                  <td className="px-4 py-2.5 text-center text-(--text-dim)">
                    {onChangeProxy && proxyNodes ? (
                      <div className="mx-auto w-44">
                        <ProxyNodePicker
                          nodes={proxyNodes}
                          value={binding?.nodeId ?? ""}
                          disabled={batchBusy || rowActing || proxyLocked}
                          allowClear={!active}
                          disabledTitle={proxyLocked ? "实例运行中不能新建代理绑定，请先关闭实例" : undefined}
                          testResults={proxyTestResults}
                          onChange={(nodeId) => void onChangeProxy(inst, nodeId)}
                          ariaLabel={`实例 ${inst.name} 的代理节点`}
                        />
                      </div>
                    ) : binding ? (
                      binding.nodeId ? (
                        `${binding.nodeName}（${binding.sourceName}）`
                      ) : (
                        <span className="text-(--warn)">节点已失效</span>
                      )
                    ) : (
                      "未设置"
                    )}
                  </td>
                  <td className="px-4 py-2.5 text-center text-(--text-dim)">
                    <span title={inst.kernelExecutablePath || undefined}>
                      {inst.kernelName ? `${inst.kernelName}${inst.kernelVersion ? ` ${inst.kernelVersion}` : ""}` : "未指定"}
                    </span>
                  </td>
                  <td className="px-4 py-2.5 text-center">
                    <span className={`inline-flex items-center gap-1.5 text-xs ${TONE_TEXT_CLS[tone]}`}>
                      <StatusDot tone={tone} />
                      {STATUS_LABEL[inst.status] ?? inst.status}
                    </span>
                  </td>
                  <td className="whitespace-nowrap px-4 py-2.5">
                    <div className="flex items-center justify-center gap-5">
                      {inst.status === "running" || inst.status === "stopping" ? (
                        <Button
                          variant="soft-danger"
                          size="sm"
                          title="关闭"
                          disabled={batchBusy || transitioning || actingIds.has(inst.id) || inst.status === "stopping"}
                          onClick={() => void onRunAction(inst, "stop")}
                        >
                          <Square size={13} /> 关闭
                        </Button>
                      ) : (
                        <Button
                          variant="soft-accent"
                          size="sm"
                          title="启动"
                          disabled={batchBusy || active || transitioning || actingIds.has(inst.id)}
                          onClick={() => void onRunAction(inst, "start")}
                        >
                          <Play size={13} /> 启动
                        </Button>
                      )}
                      <span aria-hidden="true" className="inline-block h-[15px] w-px shrink-0 bg-(--border)" />
                      <div className="inline-flex items-center gap-3">
                        <Button
                          variant="ghost-icon"
                          size="icon"
                          aria-label={`编辑 ${inst.name}`}
                          title={browsersLoaded ? "编辑" : "内核列表加载完成后可编辑"}
                          disabled={batchBusy || rowActing || !browsersLoaded || transitioning}
                          onClick={() => onEdit(inst)}
                        >
                          <Pencil size={14} />
                        </Button>
                        <Button
                          variant="ghost-icon"
                          size="icon"
                          dangerHover
                          aria-label={`删除 ${inst.name}`}
                          title={active ? "实例运行期间不能删除" : "删除实例"}
                          disabled={batchBusy || rowActing || active}
                          onClick={() => onDelete(inst)}
                        >
                          <Trash2 size={14} />
                        </Button>
                      </div>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </SurfaceCard>
  );
}
