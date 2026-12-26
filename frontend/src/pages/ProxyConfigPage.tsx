import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Layers, Play, RotateCw, Square } from "lucide-react";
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
import SourcesModal from "../components/proxy/SourcesModal";
import BindingCard from "../components/proxy/BindingCard";
import DeleteSourceDialog from "../components/proxy/DeleteSourceDialog";
import { PICKER_CANCELLED } from "../lib/constants";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import {
  coreStatusTone,
  coreToggleMeta,
  describeCoreStatus,
  isCoreStarting,
  isCoreToggleDisabled,
  proxySourcesDotTone,
} from "./proxyLogic";
import { Button, ErrorState, LoadingState, PageShell, StatusBadge } from "../components/ui";

// 代理配置：核心启停、代理源管理弹窗、节点测速与实例绑定（与实例页共用 ProxyService 绑定关系）。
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
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const [addOpen, setAddOpen] = useState(false);
  const [confirmDeleteSource, setConfirmDeleteSource] = useState<SourceView | null>(null);
  const [failedSourceIds, setFailedSourceIds] = useState<Set<string>>(() => new Set());
  const [testing, setTesting] = useState(false);
  const [testResults, setTestResults] = useState<Record<string, NodeTestResultView>>({});
  const loadedRef = useRef(false);
  const lastStatusRef = useRef("");
  const reloadGuard = useRef(createSeqGuard()).current;
  const statusGuard = useRef(createSeqGuard()).current;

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
      const nextSources = srcs ?? [];
      setSources(nextSources);
      setFailedSourceIds((prev) => {
        if (prev.size === 0) return prev;
        const valid = new Set(nextSources.map((s) => s.id));
        let changed = false;
        const next = new Set<string>();
        for (const id of prev) {
          if (valid.has(id)) next.add(id);
          else changed = true;
        }
        return changed ? next : prev;
      });
      setNodes(nds ?? []);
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

  usePageRefresh("proxyconfig", reloadWithNotify);
  useEffect(() => { reloadWithNotify(); }, [reloadWithNotify]);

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
    const unsub = subscribeEvent(AppEvents.ProxyChanged, () => void reloadStatus());
    const timer = setInterval(() => void reloadStatus(), 15000);
    return () => { unsub(); clearInterval(timer); };
  }, [reloadStatus, appPage]);

  const bindingByInstance = useMemo(() => new Map(bindings.map((b) => [b.instanceId, b])), [bindings]);

  const markSourceFailed = (id: string, failed: boolean) => {
    setFailedSourceIds((prev) => {
      if (failed === prev.has(id)) return prev;
      const next = new Set(prev);
      if (failed) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  const run = async (key: string, action: string, label: string, fn: (opId: string) => Promise<void>, errorPrefix?: string, ignoreError?: string, important?: boolean) => {
    if (busy) return;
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
          const msg = await reload();
          if (msg) notifyError(`刷新代理配置失败：${msg}`);
          setBusy(null);
        },
      },
      fn,
    );
  };

  const runTest = async () => {
    const nodeIds = nodes.map((n) => n.id);
    if (testing || !status?.running || nodeIds.length === 0) return;
    await runOperation(
      { module: "代理", action: "proxy.node_test", errorPrefix: "测速失败：", important: true, onStart: () => setTesting(true), onFinally: () => setTesting(false) },
      async (opId) => {
        const results = (await ProxyService.TestNodes(opId, nodeIds)) ?? [];
        setTestResults((prev) => ({ ...prev, ...Object.fromEntries(results.map((r) => [r.nodeId, r])) }));
        return `测速完成：${results.filter((r) => r.ok).length}/${nodeIds.length} 个节点可用`;
      },
    );
  };

  const updateSource = (src: SourceView) => {
    if (src.kind === "subscription") {
      void run(
        `refresh-${src.id}`,
        "proxy.source_refresh",
        `订阅「${src.name}」已更新`,
        async (opId) => {
          try {
            await ProxyService.RefreshSource(opId, src.id);
            markSourceFailed(src.id, false);
          } catch (e) {
            markSourceFailed(src.id, true);
            throw e;
          }
        },
        `更新订阅「${src.name}」失败：`,
        undefined,
        true,
      );
    } else {
      void run(
        `refresh-${src.id}`,
        "proxy.source_reimport",
        `本地配置「${src.name}」已更新`,
        async (opId) => {
          try {
            await ProxyService.ReimportFileSource(opId, src.id);
            markSourceFailed(src.id, false);
          } catch (e) {
            if (errText(e) !== PICKER_CANCELLED) markSourceFailed(src.id, true);
            throw e;
          }
        },
        `更新本地配置「${src.name}」失败：`,
        PICKER_CANCELLED,
        true,
      );
    }
  };

  const toggleCore = () => {
    if (isCoreToggleDisabled(busy, status, coreStarting, coreStopping)) return;
    const meta = coreToggleMeta(status, coreStarting);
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
          if (meta.isStop) setCoreStopping(false);
          else setCoreStarting(false);
          const msg = await reload();
          if (msg) notifyError(`刷新代理配置失败：${msg}`);
          if (coreInFlightRef.current === 0) setBusy(null);
        },
      },
      async (opId) => {
        if (meta.isStop) await ProxyService.StopCore(opId);
        else await ProxyService.StartCore(opId);
      },
    );
  };

  const restartCore = () => {
    if (busy !== null) return;
    void run(
      "restart",
      "proxy.core_restart",
      "代理核心已重启",
      async (opId) => {
        await ProxyService.StopCore(opId);
        await ProxyService.StartCore(opId);
      },
      "重启代理核心失败：",
      undefined,
      true,
    );
  };

  const submitAdd = async (tab: AddSourceTab, name: string, url: string) => {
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
        if (message.includes("修改已保存") || message.includes("核心重载配置失败")) {
          notifyError(`添加配置失败：${message}`, { operationId: opId });
          setAddOpen(false);
          return;
        }
        throw new Error(message);
      }
    } finally {
      const msg = await reload();
      if (msg) notifyError(`刷新代理配置失败：${msg}`);
      setBusy(null);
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

  const restarting = busy === "restart";
  const startingNow = isCoreStarting(status, coreStarting);
  const coreMeta = coreToggleMeta(status, coreStarting);
  const coreToggleDisabled = isCoreToggleDisabled(busy, status, coreStarting, coreStopping);
  const coreLoading = busy === "core" && (!startingNow || coreStopping);
  const statusDisplay = describeCoreStatus(status, coreStarting, restarting);
  const sourcesDot = proxySourcesDotTone(sources, failedSourceIds);
  const sourcesDotCls =
    sourcesDot === "ok"
      ? "bg-(--ok)"
      : sourcesDot === "danger"
        ? "bg-(--danger)"
        : "bg-(--text-disabled)";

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
        <Button variant="secondary" size="md" disabled={busy !== null} onClick={() => setSourcesOpen(true)}>
          <Layers size={14} />
          <span>代理源</span>
          <span
            aria-hidden="true"
            data-sources-dot={sourcesDot}
            className={`inline-block h-2 w-2 rounded-full ${sourcesDotCls}`}
          />
        </Button>
        <StatusBadge
          live
          tone={coreStatusTone(status, coreStarting, restarting)}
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
        {(restarting || (statusDisplay.errorMessage && status?.running)) && (
          <Button
            variant="soft-danger"
            size="sm"
            loading={restarting}
            disabled={busy !== null}
            onClick={restartCore}
          >
            {!restarting && <RotateCw size={13} />}
            {restarting ? "重启中…" : "重启核心"}
          </Button>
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
        <BindingCard
          nodes={nodes}
          testResults={testResults}
          testing={testing}
          coreRunning={Boolean(status?.running)}
          disabled={busy !== null}
          onTest={() => void runTest()}
          instances={instances}
          bindingByInstance={bindingByInstance}
          onChangeBinding={changeBinding}
        />
      )}

      <SourcesModal
        open={sourcesOpen}
        sources={sources}
        failedSourceIds={failedSourceIds}
        disabled={busy !== null}
        zIndex={10}
        onClose={() => setSourcesOpen(false)}
        onAdd={() => setAddOpen(true)}
        onRefresh={updateSource}
        onRequestDelete={setConfirmDeleteSource}
      />

      {addOpen && (
        <AddSourceDialog
          open
          busy={busy !== null}
          submitting={busy === "add"}
          zIndex={20}
          onClose={() => setAddOpen(false)}
          onSubmit={submitAdd}
        />
      )}

      <DeleteSourceDialog
        source={confirmDeleteSource}
        busy={busy !== null}
        zIndex={30}
        onCancel={() => { if (busy === null) setConfirmDeleteSource(null); }}
        onConfirm={(src) => {
          void run(
            `delete-${src.id}`,
            "proxy.source_delete",
            `代理配置「${src.name}」已删除`,
            async (opId) => {
              try {
                await ProxyService.DeleteSource(opId, src.id);
                markSourceFailed(src.id, false);
                setConfirmDeleteSource(null);
              } catch (err) {
                const msg = errText(err);
                if (msg.includes("修改已保存") || msg.includes("核心重载配置失败")) {
                  markSourceFailed(src.id, false);
                  setConfirmDeleteSource(null);
                }
                throw err;
              }
            },
            `删除代理配置「${src.name}」失败：`,
          );
        }}
      />
    </PageShell>
  );
}
