import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Play, Plus, Square } from "lucide-react";
import {
  InstanceService,
  ProxyService,
  type BindingView,
  type CoreStatusView,
  type NodeTestResultView,
  type NodeView,
  type SourceView,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { Instance } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { notifyError, notifySuccess } from "../stores/useNotificationStore";
import { newOperationId, recordOperationFeedback, runOperation } from "../lib/operations";
import { useAppStore } from "../stores/useAppStore";
import { AppEvents, subscribeEvent } from "../lib/events";
import { usePageRefresh } from "../hooks/usePageRefresh";
import AddSourceDialog, { type AddSourceTab } from "../components/proxy/AddSourceDialog";
import SourceCard from "../components/proxy/SourceCard";
import BindingCard from "../components/proxy/BindingCard";
import DeleteSourceDialog from "../components/proxy/DeleteSourceDialog";
import { PICKER_CANCELLED } from "../lib/constants";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { coreStatusTone, coreToggleMeta, describeCoreStatus, isCoreStarting, isCoreToggleDisabled } from "./proxyLogic";
import { Button, ErrorState, LoadingState, PageShell, StatusBadge } from "../components/ui";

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
  const [busy, setBusy] = useState<string | null>(null);
  const [coreStarting, setCoreStarting] = useState(false);
  const [coreStopping, setCoreStopping] = useState(false);
  const coreInFlightRef = useRef(0);
  const coreStartingRef = useRef(false);
  const coreStoppingRef = useRef(false);
  const runBusyRef = useRef(false);
  const testingRef = useRef(false);
  const addBusyRef = useRef(false);
  const [addOpen, setAddOpen] = useState(false);
  const [confirmDeleteSource, setConfirmDeleteSource] = useState<SourceView | null>(null);
  const [testing, setTesting] = useState(false);
  const [testResults, setTestResults] = useState<Record<string, NodeTestResultView>>({});
  const loadedRef = useRef(false);
  const lastStatusRef = useRef("");
  const reloadGuard = useRef(createSeqGuard()).current;
  const statusGuard = useRef(createSeqGuard()).current;
  const testGuard = useRef(createSeqGuard()).current;
  const nodesRef = useRef<NodeView[]>([]);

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
        lastStatusRef.current = JSON.stringify(st);
        setStatus(st);
      }
      const nextNodes = nds ?? [];
      const liveIds = new Set(nextNodes.map((n) => n.id));
      nodesRef.current = nextNodes;
      setSources(srcs ?? []);
      setNodes(nextNodes);
      setTestResults((prev) => {
        const filtered: Record<string, NodeTestResultView> = {};
        let changed = false;
        for (const [id, r] of Object.entries(prev)) {
          if (liveIds.has(id)) filtered[id] = r;
          else changed = true;
        }
        return changed ? filtered : prev;
      });
      setBindings(bds ?? []);
      setInstances(insts ?? []);
      loadedRef.current = true;
      setLoadError(null);
      return null;
    } catch (e) {
      if (!reloadGuard.isCurrent(seq)) return null;
      const message = errText(e);
      if (!loadedRef.current) setLoadError(message);
      return message;
    } finally {
      if (reloadGuard.isCurrent(seq)) setLoading(false);
    }
  }, [reloadGuard, statusGuard]);

  const reloadWithNotify = useCallback(() => {
    void reload().then((msg) => { if (msg) notifyError(`加载代理配置失败：${msg}`); });
  }, [reload]);

  usePageRefresh("proxyconfig", reload);
  useEffect(() => { reloadWithNotify(); }, [reloadWithNotify]);
  useEffect(() => () => { reloadGuard.invalidate(); statusGuard.invalidate(); testGuard.invalidate(); }, [reloadGuard, statusGuard, testGuard]);

  const reloadStatus = useCallback(async () => {
    const seq = statusGuard.next();
    try {
      const next = await ProxyService.GetCoreStatus();
      if (!statusGuard.isCurrent(seq)) return;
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
  const hasAnyBusyRef = () => runBusyRef.current || addBusyRef.current || testingRef.current || hasCoreBusy();

  const run = async (key: string, action: string, label: string, fn: (opId: string) => Promise<void>, errorPrefix?: string, ignoreError?: string, important?: boolean) => {
    if (hasAnyBusyRef() || busy) return;
    runBusyRef.current = true;
    try {
      await runOperation(
        {
          module: "代理",
          action,
          successMessage: label,
          errorPrefix: errorPrefix ?? `${label}失败：`,
          ignoreError,
          important,
          onStart: () => setBusy(key),
          onFinally: async () => {
            await reload();
            if (!addBusyRef.current && !hasCoreBusy()) setBusy(null);
          },
        },
        fn,
      );
    } finally {
      runBusyRef.current = false;
    }
  };

  const runTest = async () => {
    const nodeIds = nodes.map((n) => n.id);
    if (hasAnyBusyRef() || busy || testing || nodeIds.length === 0) return;
    testingRef.current = true;
    const seq = testGuard.next();
    try {
      await runOperation(
        { module: "代理", action: "proxy.node_test", errorPrefix: "测速失败：", important: true, onStart: () => setTesting(true), onFinally: () => setTesting(false) },
        async (opId) => {
          const results = (await ProxyService.TestNodes(opId, nodeIds)) ?? [];
          if (!testGuard.isCurrent(seq)) return;
          const liveIds = new Set(nodesRef.current.map((n) => n.id));
          const validEntries = results.filter((r) => liveIds.has(r.nodeId)).map((r) => [r.nodeId, r] as const);
          setTestResults((prev) => ({ ...prev, ...Object.fromEntries(validEntries) }));
          return `测速完成：${results.filter((r) => r.ok).length}/${nodeIds.length} 个节点可用`;
        },
      );
    } finally {
      testingRef.current = false;
    }
  };

  const updateSource = (src: SourceView) => {
    if (src.kind === "subscription") {
      void run(`refresh-${src.id}`, "proxy.source_refresh", `订阅「${src.name}」已更新`, async (opId) => { await ProxyService.RefreshSource(opId, src.id); }, `更新订阅「${src.name}」失败：`, undefined, true);
    } else {
      void run(`refresh-${src.id}`, "proxy.source_reimport", `本地配置「${src.name}」已更新`, async (opId) => { await ProxyService.ReimportFileSource(opId, src.id); }, `更新本地配置「${src.name}」失败：`, PICKER_CANCELLED, true);
    }
  };

  const toggleCore = () => {
    if (runBusyRef.current || addBusyRef.current || testingRef.current) return;
    const isStarting = coreStarting || coreStartingRef.current;
    const isStopping = coreStopping || coreStoppingRef.current;
    if (isCoreToggleDisabled(busy, status, isStarting, isStopping)) return;
    const meta = coreToggleMeta(status, isStarting);
    if (meta.isStop) {
      if (coreStoppingRef.current) return;
      coreStoppingRef.current = true;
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
        onStart: () => {
          coreInFlightRef.current += 1;
          setBusy("core");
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
          if (coreInFlightRef.current === 0 && !runBusyRef.current && !addBusyRef.current) setBusy(null);
        },
      },
      async (opId) => {
        if (meta.isStop) await ProxyService.StopCore(opId);
        else await ProxyService.StartCore(opId);
      },
    );
  };

  const submitAdd = async (tab: AddSourceTab, name: string, url: string) => {
    if (hasAnyBusyRef() || busy) return;
    addBusyRef.current = true;
    setBusy("add");
    const opId = newOperationId();
    try {
      const kind = tab === "subscription" ? "订阅" : "配置文件";
      const view = tab === "subscription" ? await ProxyService.AddSubscriptionSource(opId, name, url) : await ProxyService.AddFileSource(opId, name);
      notifySuccess(`${kind}已添加：${view.name}（${view.nodeCount} 个节点）`, { operationId: opId, important: true });
      recordOperationFeedback(opId, true, `${kind}已添加：${view.name}`, "代理", tab === "subscription" ? "proxy.source_add_subscription" : "proxy.source_add_file");
      setAddOpen(false);
    } catch (e) {
      const message = errText(e);
      if (message !== PICKER_CANCELLED) {
        recordOperationFeedback(opId, false, `添加配置失败：${message}`, "代理", "proxy.source_add");
        throw new Error(message);
      }
    } finally {
      try {
        await reload();
      } finally {
        addBusyRef.current = false;
        if (!runBusyRef.current && !hasCoreBusy()) setBusy(null);
      }
    }
  };

  const changeBinding = (instance: Instance, nodeID: string) => {
    const clear = nodeID === "";
    void run(
      `bind-${instance.id}`,
      "proxy.binding_set",
      clear ? `实例「${instance.name}」已取消代理` : `实例「${instance.name}」的代理已更新`,
      async (opId) => {
        if (clear) await ProxyService.ClearBinding(opId, instance.id);
        else await ProxyService.SetBinding(opId, instance.id, nodeID);
      },
      clear ? `取消实例「${instance.name}」代理失败：` : `更新实例「${instance.name}」代理失败：`,
    );
  };

  const startingNow = isCoreStarting(status, coreStarting);
  const coreMeta = coreToggleMeta(status, coreStarting);
  const coreToggleDisabled = isCoreToggleDisabled(busy, status, coreStarting, coreStopping) || testing;
  const coreLoading = busy === "core" && (!startingNow || coreStopping);
  const statusDisplay = describeCoreStatus(status, coreStarting);

  return (
    <PageShell variant="workspace">
      <div className="flex shrink-0 flex-wrap items-center gap-2">
        <Button
          variant={coreMeta.isStop ? "soft-danger" : "primary"}
          size="md"
          loading={coreLoading}
          disabled={coreToggleDisabled}
          onClick={toggleCore}
        >
          {!coreLoading && (coreMeta.isStop ? <Square size={14} /> : <Play size={14} />)}
          {coreMeta.buttonLabel}
        </Button>
        <Button variant="secondary" size="md" disabled={busy !== null || testing} onClick={() => setAddOpen(true)}>
          <Plus size={14} /> 添加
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
          <SourceCard sources={sources} disabled={busy !== null || testing} onRefresh={updateSource} onRequestDelete={setConfirmDeleteSource} />
          <BindingCard
            nodes={nodes}
            testResults={testResults}
            testing={testing}
            disabled={busy !== null || testing}
            onTest={() => void runTest()}
            instances={instances}
            bindingByInstance={bindingByInstance}
            onChangeBinding={changeBinding}
          />
        </>
      )}

      {addOpen && (
        <AddSourceDialog open busy={busy !== null || testing} submitting={busy === "add"} onClose={() => setAddOpen(false)} onSubmit={submitAdd} />
      )}

      <DeleteSourceDialog
        source={confirmDeleteSource}
        busy={busy !== null || testing}
        onCancel={() => setConfirmDeleteSource(null)}
        onConfirm={(src) => {
          setConfirmDeleteSource(null);
          void run(
            `delete-${src.id}`,
            "proxy.source_delete",
            `代理配置「${src.name}」已删除`,
            async (opId) => { await ProxyService.DeleteSource(opId, src.id); },
            `删除代理配置「${src.name}」失败：`,
          );
        }}
      />
    </PageShell>
  );
}
