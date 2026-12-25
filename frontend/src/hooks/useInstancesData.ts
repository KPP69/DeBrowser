import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  BrowserService,
  InstanceService,
  ProxyService,
  type BindingView,
  type BrowserView,
  type NodeView,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { Instance } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { notifyError } from "../stores/useNotificationStore";
import { useAppStore } from "../stores/useAppStore";
import { AppEvents, subscribeEvent } from "../lib/events";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { usePageRefresh } from "./usePageRefresh";
import { kernelOptionLabels, sortInstancesByName } from "../pages/instancesLogic";

export interface InstancesData {
  instances: Instance[];
  instancesError: string | null;
  displayInstances: Instance[];
  browsers: BrowserView[];
  kernelLabels: Map<string, string>;
  // True only after ListBrowsers succeeds; while false, editing stays disabled
  // so an unloaded/failed list is never mistaken for a missing kernel association.
  browsersLoaded: boolean;
  browsersError: string | null;
  proxyNodes: NodeView[];
  proxyBindings: BindingView[];
  proxyError: string | null;
  loading: boolean;
  pollPaused: boolean;
  load: () => void;
  refresh: () => Promise<void>;
  refreshInstances: () => Promise<void>;
  resumePolling: () => void;
}

export function useInstancesData(): InstancesData {
  const [instances, setInstances] = useState<Instance[]>([]);
  const [instancesError, setInstancesError] = useState<string | null>(null);
  const [browsers, setBrowsers] = useState<BrowserView[]>([]);
  const [browsersLoaded, setBrowsersLoaded] = useState(false);
  const [browsersError, setBrowsersError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [proxyNodes, setProxyNodes] = useState<NodeView[]>([]);
  const [proxyBindings, setProxyBindings] = useState<BindingView[]>([]);
  const [nodesError, setNodesError] = useState<string | null>(null);
  const [bindingsError, setBindingsError] = useState<string | null>(null);
  // Independent per-domain sequence guards: background polling (instances/bindings)
  // must never cancel or starve full-load-only fetches (browsers/proxyNodes), and
  // any latest instances request clearing loading prevents stuck loading state.
  const listGuard = useRef(createSeqGuard()).current;
  const browsersGuard = useRef(createSeqGuard()).current;
  const nodesGuard = useRef(createSeqGuard()).current;
  const bindingsGuard = useRef(createSeqGuard()).current;
  const pollFails = useRef(0);
  // Skip setState when a background poll returns identical JSON to avoid redundant re-renders.
  const lastListJSON = useRef("");
  const lastBindingsJSON = useRef("");
  const [pollPaused, setPollPaused] = useState(false);

  const refreshInstances = useCallback(async () => {
    const seq = listGuard.next();
    let instancesOk = false;
    try {
      const list = (await InstanceService.ListInstances()) ?? [];
      if (!listGuard.isCurrent(seq)) return;
      const nextJSON = JSON.stringify(list);
      if (nextJSON !== lastListJSON.current) {
        lastListJSON.current = nextJSON;
        setInstances(list);
      }
      setInstancesError(null);
      pollFails.current = 0;
      setPollPaused(false);
      instancesOk = true;
    } catch {
      if (!listGuard.isCurrent(seq)) return;
      // Pause background polling after 3 consecutive failures while keeping the last known list.
      pollFails.current += 1;
      if (pollFails.current >= 3) setPollPaused(true);
      return;
    } finally {
      if (listGuard.isCurrent(seq)) setLoading(false);
    }
    if (!instancesOk) return;
    const bdSeq = bindingsGuard.next();
    try {
      const bds = (await ProxyService.ListBindings()) ?? [];
      if (!bindingsGuard.isCurrent(bdSeq)) return;
      const nextJSON = JSON.stringify(bds);
      if (nextJSON !== lastBindingsJSON.current) {
        lastBindingsJSON.current = nextJSON;
        setProxyBindings(bds);
      }
    } catch {
      // 保留上次绑定数据。
    }
  }, [listGuard, bindingsGuard]);

  const loadAll = useCallback(async (initial: boolean) => {
    if (initial) {
      setBrowsersLoaded(false);
      setLoading(true);
    }
    const seq = listGuard.next();
    const bSeq = browsersGuard.next();
    const nSeq = nodesGuard.next();
    const bdSeq = bindingsGuard.next();

    const loadInstances = (async () => {
      try {
        const nextList = (await InstanceService.ListInstances()) ?? [];
        if (listGuard.isCurrent(seq)) {
          lastListJSON.current = JSON.stringify(nextList);
          setInstances(nextList);
          setInstancesError(null);
          pollFails.current = 0;
          setPollPaused(false);
        }
      } catch (err) {
        if (listGuard.isCurrent(seq)) {
          const message = errText(err);
          setInstancesError(message);
          notifyError(`加载实例列表失败：${message}`);
        }
      } finally {
        if (listGuard.isCurrent(seq)) setLoading(false);
      }
    })();

    const loadBrowsers = (async () => {
      try {
        const regs = await BrowserService.ListBrowsers();
        if (!browsersGuard.isCurrent(bSeq)) return;
        setBrowsers(regs ?? []);
        setBrowsersError(null);
        setBrowsersLoaded(true);
      } catch (err) {
        if (!browsersGuard.isCurrent(bSeq)) return;
        setBrowsersLoaded(false);
        setBrowsersError(errText(err));
      }
    })();

    const loadProxy = (async () => {
      const [ndsRes, bdsRes] = await Promise.allSettled([ProxyService.ListNodes(), ProxyService.ListBindings()]);
      if (nodesGuard.isCurrent(nSeq)) {
        if (ndsRes.status === "fulfilled") {
          setProxyNodes(ndsRes.value ?? []);
          setNodesError(null);
        } else {
          setNodesError(`代理节点加载失败：${errText(ndsRes.reason)}`);
        }
      }
      if (bindingsGuard.isCurrent(bdSeq)) {
        if (bdsRes.status === "fulfilled") {
          const nextBindings = bdsRes.value ?? [];
          lastBindingsJSON.current = JSON.stringify(nextBindings);
          setProxyBindings(nextBindings);
          setBindingsError(null);
        } else {
          setBindingsError(`代理绑定加载失败：${errText(bdsRes.reason)}`);
        }
      }
    })();

    await Promise.all([loadInstances, loadBrowsers, loadProxy]);
  }, [listGuard, browsersGuard, nodesGuard, bindingsGuard]);

  const load = useCallback(() => { void loadAll(true); }, [loadAll]);
  const refresh = useCallback(() => loadAll(false), [loadAll]);
  const resumePolling = useCallback(() => {
    pollFails.current = 0;
    setPollPaused(false);
    void refreshInstances();
  }, [refreshInstances]);

  const proxyError = useMemo(() => {
    const errs = [nodesError, bindingsError].filter((e): e is string => e !== null);
    return errs.length > 0 ? errs.join("；") : null;
  }, [nodesError, bindingsError]);
  const displayInstances = useMemo(() => sortInstancesByName(instances), [instances]);
  const kernelLabels = useMemo(() => kernelOptionLabels(browsers), [browsers]);
  const appPage = useAppStore((state) => state.page);
  usePageRefresh("instances", refresh);

  useEffect(() => { void load(); }, [load]);
  useEffect(() => () => {
    listGuard.invalidate();
    browsersGuard.invalidate();
    nodesGuard.invalidate();
    bindingsGuard.invalidate();
  }, [listGuard, browsersGuard, nodesGuard, bindingsGuard]);
  useEffect(() => {
    if (pollPaused || appPage !== "instances") return;
    const unsub = subscribeEvent(AppEvents.InstancesChanged, () => void refreshInstances());
    const timer = setInterval(() => void refreshInstances(), 15000);
    return () => { unsub(); clearInterval(timer); };
  }, [refreshInstances, pollPaused, appPage]);

  return {
    instances,
    instancesError,
    displayInstances,
    browsers,
    kernelLabels,
    browsersLoaded,
    browsersError,
    proxyNodes,
    proxyBindings,
    proxyError,
    loading,
    pollPaused,
    load,
    refresh,
    refreshInstances,
    resumePolling,
  };
}
