import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Loader2, Play, Square } from "lucide-react";
import {
  InstanceService,
  ProxyService,
  type BindingView,
  type CoreStatusView,
  type NodeView,
  type SourceView,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { Instance } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { notifyError, notifyWarning } from "../stores/useNotificationStore";
import { runOperation } from "../lib/operations";
import { useAppStore } from "../stores/useAppStore";
import { useProxyLatencyStore } from "../stores/useProxyLatencyStore";
import { AppEvents, subscribeEvent } from "../lib/events";
import { useExclusiveAction } from "../hooks/useAsyncAction";
import { usePageRefresh } from "../hooks/usePageRefresh";
import AddSourceDialog, { type AddSourceTab } from "../components/proxy/AddSourceDialog";
import SourcesModal from "../components/proxy/SourcesModal";
import BindingCard from "../components/proxy/BindingCard";
import DeleteSourceDialog from "../components/proxy/DeleteSourceDialog";
import { CORE_START_CANCELLED, PICKER_CANCELLED } from "../lib/constants";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { coreStatusTone, coreToggleMeta, describeCoreStatus, isCoreStarting, isCoreToggleDisabled, sourceHealthTone } from "./proxyLogic";
import { AlertBanner, Button, ErrorState, LoadingState, PageShell, StatusBadge } from "../components/ui";

// 代理配置：核心启停、代理源管理、节点测速与实例绑定（与实例页共用 ProxyService 绑定关系）。
export default function ProxyConfigPage() {
  const appPage = useAppStore((state) => state.page);
  const [status, setStatus] = useState<CoreStatusView | null>(null);
  const [sources, setSources] = useState<SourceView[]>([]);
  const [nodes, setNodes] = useState<NodeView[]>([]);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [instances, setInstances] = useState<Instance[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [refreshError, setRefreshError] = useState<string | null>(null);
  const action = useExclusiveAction();
  const [coreStarting, setCoreStarting] = useState(false);
  const [coreStopping, setCoreStopping] = useState(false);
  const coreInFlightRef = useRef(0);
  const coreStartingRef = useRef(false);
  const coreStoppingRef = useRef(false);
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const [addOpen, setAddOpen] = useState(false);
  const [confirmDeleteSource, setConfirmDeleteSource] = useState<SourceView | null>(null);
  const testResults = useProxyLatencyStore((state) => state.results);
  const mergeTestResults = useProxyLatencyStore((state) => state.mergeResults);
  const pruneTestResults = useProxyLatencyStore((state) => state.pruneStale);
  const [refreshingSourceIds, setRefreshingSourceIds] = useState<Set<string>>(() => new Set());
  const refreshingIdsRef = useRef<Set<string>>(new Set());
  const loadedRef = useRef(false);
  const statusRef = useRef<CoreStatusView | null>(null);
  const lastStatusRef = useRef("");
  const reloadGuard = useRef(createSeqGuard()).current;
  const statusGuard = useRef(createSeqGuard()).current;
  const testGuard = useRef(createSeqGuard()).current;
  const nodesRef = useRef<NodeView[]>([]);
  const testing = action.busyKey === "test";
  const refreshingSources = refreshingSourceIds.size > 0;
  const busy: string | null = coreStarting || coreStopping ? "core" : action.busyKey;

  const reload = useCallback(async (): Promise<string | null> => {
    const seq = reloadGuard.next();
    const stSeq = statusGuard.next();
    try {
      const [st, srcs, nds, bds, insts] = await Promise.all([
        ProxyService.GetCoreStatus(),
        ProxyService.ListSources(),
        ProxyService.ListNodes(),
        ProxyService.ListBindings(),
        InstanceService.ListInstances(),
      ]);
      if (!reloadGuard.isCurrent(seq)) return null;
      if (statusGuard.isCurrent(stSeq)) {
        statusRef.current = st;
        lastStatusRef.current = JSON.stringify(st);
        setStatus(st);
      }
      const nextNodes = nds ?? [];
      const liveIds = new Set(nextNodes.map((n) => n.id));
      nodesRef.current = nextNodes;
      setSources(srcs ?? []);
      setNodes(nextNodes);
      pruneTestResults(liveIds);
      setBindings(bds ?? []);
      setInstances(insts ?? []);
      loadedRef.current = true;
      setLoadError(null);
      setRefreshError(null);
      return null;
    } catch (e) {
      if (!reloadGuard.isCurrent(seq)) return null;
      const message = errText(e);
      if (!loadedRef.current) setLoadError(message);
      else setRefreshError(message);
      return message;
    } finally {
      if (reloadGuard.isCurrent(seq)) setLoading(false);
    }
  }, [reloadGuard, statusGuard, pruneTestResults]);

  const reloadWithNotify = useCallback(() => {
    void reload().then((msg) => { if (msg) notifyError(`加载代理配置失败：${msg}`); });
  }, [reload]);

  usePageRefresh("proxyconfig", reloadWithNotify);
  useEffect(() => { reloadWithNotify(); }, [reloadWithNotify]);
  useEffect(() => () => { reloadGuard.invalidate(); statusGuard.invalidate(); testGuard.invalidate(); }, [reloadGuard, statusGuard, testGuard]);

  const reloadStatus = useCallback(async () => {
    const seq = statusGuard.next();
    try {
      const next = await ProxyService.GetCoreStatus();
      if (!statusGuard.isCurrent(seq)) return;
      statusRef.current = next;
      const json = JSON.stringify(next);
      if (json !== lastStatusRef.current) {
        lastStatusRef.current = json;
        setStatus(next);
      }
    } catch {
      // 轮询失败保持上次状态。
    }
  }, [statusGuard]);

  useEffect(() => {
    if (appPage !== "proxyconfig") return;
    const unsub = subscribeEvent(AppEvents.ProxyChanged, () => void reload());
    const timer = setInterval(() => void reloadStatus(), 15000);
    return () => { unsub(); clearInterval(timer); };
  }, [reload, reloadStatus, appPage]);

  const bindingByInstance = useMemo(() => new Map(bindings.map((b) => [b.instanceId, b])), [bindings]);

  const hasCoreBusy = () => coreStartingRef.current || coreStoppingRef.current || coreInFlightRef.current > 0;
  const isAnyBusy = () => action.isBusy() || hasCoreBusy();

  const run = async (key: string, act: string, label: string, fn: (opId: string) => Promise<void>, errorPrefix?: string, ignoreError?: string, important?: boolean): Promise<boolean> => {
    if (hasCoreBusy()) {
      notifyWarning("代理核心正在切换状态，请稍后再试", { important: true });
      return false;
    }
    return await action.run(
      key,
      {
        module: "代理",
        action: act,
        successMessage: label,
        errorPrefix: errorPrefix ?? `${label}失败：`,
        ignoreError,
        important,
        onFinally: async () => {
          await reload();
        },
      },
      fn,
    );
  };

  const runTest = async () => {
    const nodeIds = nodesRef.current.map((n) => n.id);
    if (action.isBusy() || hasCoreBusy() || refreshingIdsRef.current.size > 0 || nodeIds.length === 0) return;
    await action.run(
      "test",
      {
        module: "代理",
        action: "proxy.node_test",
        errorPrefix: "测速失败：",
        ignoreError: CORE_START_CANCELLED,
        important: true,
        onFinally: async () => {
          await reloadStatus();
        },
      },
      async (opId) => {
        const seq = testGuard.next();
        if (!statusRef.current?.running) {
          coreInFlightRef.current += 1;
          coreStartingRef.current = true;
          setCoreStarting(true);
          try {
            await ProxyService.StartCore(opId);
          } finally {
            coreInFlightRef.current = Math.max(0, coreInFlightRef.current - 1);
            coreStartingRef.current = false;
            setCoreStarting(false);
          }
        }
        if (!testGuard.isCurrent(seq)) return;
        const results = (await ProxyService.TestNodes(opId, nodeIds)) ?? [];
        if (!testGuard.isCurrent(seq)) return;
        const liveIds = new Set(nodesRef.current.map((n) => n.id));
        mergeTestResults(results, liveIds);
        return `测速完成：${results.filter((r) => r.ok).length}/${nodeIds.length} 个节点可用`;
      },
    );
  };

  const updateSource = (src: SourceView) => {
    if (hasCoreBusy()) {
      notifyWarning("代理核心正在切换状态，请稍后再试", { important: true });
      return;
    }
    if (refreshingIdsRef.current.has(src.id)) return;
    refreshingIdsRef.current.add(src.id);
    setRefreshingSourceIds(new Set(refreshingIdsRef.current));
    const isSub = src.kind === "subscription";
    void runOperation(
      {
        module: "代理",
        action: isSub ? "proxy.source_refresh" : "proxy.source_reimport",
        successMessage: isSub ? `订阅「${src.name}」已更新` : `本地配置「${src.name}」已更新`,
        errorPrefix: isSub ? `更新订阅「${src.name}」失败：` : `更新本地配置「${src.name}」失败：`,
        ignoreError: isSub ? undefined : PICKER_CANCELLED,
        important: true,
        onFinally: async () => {
          refreshingIdsRef.current.delete(src.id);
          setRefreshingSourceIds(new Set(refreshingIdsRef.current));
          await reload();
        },
      },
      async (opId) => {
        if (isSub) await ProxyService.RefreshSource(opId, src.id);
        else await ProxyService.ReimportFileSource(opId, src.id);
      },
    );
  };

  const toggleCore = () => {
    const isStarting = coreStarting || coreStartingRef.current;
    const isStopping = coreStopping || coreStoppingRef.current;
    const canCancelTestCoreStart = isStarting && action.busyKey === "test";
    if ((!canCancelTestCoreStart && action.isBusy()) || refreshingIdsRef.current.size > 0) return;
    if (isCoreToggleDisabled(busy, status, isStarting, isStopping)) return;
    const meta = coreToggleMeta(status, isStarting);
    if (meta.isStop) {
      if (coreStoppingRef.current) return;
      coreStoppingRef.current = true;
      testGuard.next();
    } else {
      if (coreStartingRef.current || coreInFlightRef.current > 0) return;
      coreStartingRef.current = true;
    }
    void runOperation(
      {
        module: "代理",
        action: meta.action,
        successMessage: meta.successMessage,
        errorPrefix: meta.errorPrefix,
        ignoreError: meta.isStop ? undefined : CORE_START_CANCELLED,
        onStart: () => {
          coreInFlightRef.current += 1;
          if (meta.isStop) setCoreStopping(true);
          else setCoreStarting(true);
        },
        onFinally: async () => {
          coreInFlightRef.current = Math.max(0, coreInFlightRef.current - 1);
          if (meta.isStop) {
            coreStoppingRef.current = false;
            setCoreStopping(false);
          } else {
            coreStartingRef.current = false;
            setCoreStarting(false);
          }
          await reload();
        },
      },
      async (opId) => {
        if (meta.isStop) await ProxyService.StopCore(opId);
        else await ProxyService.StartCore(opId);
      },
    );
  };

  const submitAdd = async (tab: AddSourceTab, name: string, url: string) => {
    if (hasCoreBusy()) return;
    const kind = tab === "subscription" ? "订阅" : "配置文件";
    await action.runModal(
      "add",
      {
        module: "代理",
        action: tab === "subscription" ? "proxy.source_add_subscription" : "proxy.source_add_file",
        errorPrefix: "添加配置失败：",
        ignoreError: PICKER_CANCELLED,
        important: true,
        onFinally: async () => {
          await reload();
        },
      },
      async (opId) => {
        const view = tab === "subscription"
          ? await ProxyService.AddSubscriptionSource(opId, name, url)
          : await ProxyService.AddFileSource(opId, name);
        setAddOpen(false);
        return `${kind}已添加：${view.name}（${view.nodeCount} 个节点）`;
      },
    );
  };

  const changeBinding = (instance: Instance, nodeID: string) => {
    const clear = nodeID === "";
    void run(
      `bind-${instance.id}`,
      "proxy.binding_set",
      clear ? `实例「${instance.name}」已取消代理` : instance.status === "running" ? `实例「${instance.name}」的代理已更新（对新连接生效）` : `实例「${instance.name}」的代理已更新`,
      async (opId) => {
        if (clear) await ProxyService.ClearBinding(opId, instance.id);
        else await ProxyService.SetBinding(opId, instance.id, nodeID);
      },
      clear ? `取消实例「${instance.name}」代理失败：` : `更新实例「${instance.name}」代理失败：`,
    );
  };

  const startingNow = isCoreStarting(status, coreStarting);
  const coreMeta = coreToggleMeta(status, coreStarting);
  const coreToggleDisabled = isCoreToggleDisabled(busy, status, coreStarting, coreStopping);
  const coreLoading = busy === "core" && (!startingNow || coreStopping);
  const statusDisplay = describeCoreStatus(status, coreStarting);
  const srcTone = sourceHealthTone(sources);
  const srcDotClass = srcTone === "ok" ? "bg-(--ok)" : srcTone === "danger" ? "bg-(--danger)" : "bg-(--text-faint)";

  return (
    <PageShell variant="workspace">
      <div className="flex shrink-0 flex-wrap items-center gap-2">
        <Button
          variant={coreMeta.isStop ? "soft-danger" : "primary"}
          size="md"
          loading={coreLoading}
          disabled={coreToggleDisabled || refreshingSources}
          onClick={toggleCore}
        >
          {!coreLoading && (coreMeta.isStop ? <Square size={14} /> : <Play size={14} />)}
          {coreMeta.buttonLabel}
        </Button>
        <Button variant="secondary" size="md" disabled={busy !== null} onClick={() => setSourcesOpen(true)}>
          {refreshingSources && <Loader2 size={14} className="animate-spin" aria-hidden="true" />}
          代理源
          <span aria-hidden="true" className={`inline-block h-2 w-2 rounded-full ${srcDotClass}`} />
        </Button>
        <StatusBadge
          live
          tone={coreStatusTone(status, coreStarting)}
          label={statusDisplay.summary}
          className="ml-1"
        />
        {statusDisplay.errorMessage && (
          <StatusBadge
            tone="danger"
            label={statusDisplay.errorMessage}
            showDot={false}
            title={statusDisplay.errorMessage}
            className="max-w-md truncate"
          />
        )}
      </div>

      {loading && !loadedRef.current ? (
        <LoadingState label="正在加载…" className="flex-1" />
      ) : loadError ? (
        <ErrorState
          message={`加载代理配置失败：${loadError}`}
          onRetry={reloadWithNotify}
          retryLabel="重试"
          className="flex-1 px-8"
        />
      ) : (
        <>
          {refreshError && (
            <AlertBanner
              action={
                <Button variant="secondary" size="sm" onClick={reloadWithNotify}>
                  重新加载
                </Button>
              }
            >
              列表刷新失败：{refreshError}
            </AlertBanner>
          )}
          <BindingCard
            nodes={nodes}
            testResults={testResults}
            testing={testing}
            disabled={busy !== null || refreshingSources}
            onTest={() => void runTest()}
            instances={instances}
            bindingByInstance={bindingByInstance}
            onChangeBinding={changeBinding}
          />
        </>
      )}

      <SourcesModal
        open={sourcesOpen}
        sources={sources}
        disabled={busy !== null}
        refreshingSourceIds={refreshingSourceIds}
        onClose={() => { if (!isAnyBusy()) setSourcesOpen(false); }}
        onAdd={() => setAddOpen(true)}
        onRefresh={updateSource}
        onRequestDelete={setConfirmDeleteSource}
      />

      {addOpen && (
        <AddSourceDialog open busy={busy !== null} submitting={busy === "add"} onClose={() => { if (!isAnyBusy()) setAddOpen(false); }} onSubmit={submitAdd} />
      )}

      <DeleteSourceDialog
        source={confirmDeleteSource}
        busy={busy !== null}
        onCancel={() => { if (!isAnyBusy()) setConfirmDeleteSource(null); }}
        onConfirm={(src) => {
          void run(
            `delete-${src.id}`,
            "proxy.source_delete",
            `代理配置「${src.name}」已删除`,
            async (opId) => { await ProxyService.DeleteSource(opId, src.id); },
            `删除代理配置「${src.name}」失败：`,
          ).then((ok) => { if (ok) setConfirmDeleteSource(null); });
        }}
      />
    </PageShell>
  );
}
