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
  // Sequence guard: when background polling and post-action refreshes overlap,
  // only the latest in-flight request may commit its response to state.
  const listGuard = useRef(createSeqGuard()).current;
  const pollFails = useRef(0);
  // Skip setState when a background poll returns identical JSON to avoid redundant re-renders.
  const lastListJSON = useRef("");
  const lastBindingsJSON = useRef("");
  const [pollPaused, setPollPaused] = useState(false);

  const refreshInstances = useCallback(async () => {
    const seq = listGuard.next();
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
    } catch {
      if (!listGuard.isCurrent(seq)) return;
      // Pause background polling after 3 consecutive failures while keeping the last known list.
      pollFails.current += 1;
      if (pollFails.current >= 3) setPollPaused(true);
    }
    try {
      const bds = (await ProxyService.ListBindings()) ?? [];
      if (!listGuard.isCurrent(seq)) return;
      const nextJSON = JSON.stringify(bds);
      if (nextJSON !== lastBindingsJSON.current) {
        lastBindingsJSON.current = nextJSON;
        setProxyBindings(bds);
      }
    } catch {
      // 保留上次绑定数据。
    }
  }, [listGuard]);

  const loadAll = useCallback(async (initial: boolean) => {
    if (initial) {
      setBrowsersLoaded(false);
      setLoading(true);
    }
    const seq = listGuard.next();
    try {
      const nextList = (await InstanceService.ListInstances()) ?? [];
      if (listGuard.isCurrent(seq)) {
        lastListJSON.current = JSON.stringify(nextList);
        setInstances(nextList);
        setInstancesError(null);
      }
    } catch (err) {
      if (listGuard.isCurrent(seq)) {
        const message = errText(err);
        setInstancesError(message);
        notifyError(`加载实例列表失败：${message}`);
      }
    } finally {
      if (initial && listGuard.isCurrent(seq)) setLoading(false);
    }
    try {
      const regs = await BrowserService.ListBrowsers();
      if (!listGuard.isCurrent(seq)) return;
      setBrowsers(regs ?? []);
      setBrowsersError(null);
      setBrowsersLoaded(true);
    } catch (err) {
      if (!listGuard.isCurrent(seq)) return;
      setBrowsersError(errText(err));
    }
    try {
      const [nds, bds] = await Promise.all([ProxyService.ListNodes(), ProxyService.ListBindings()]);
      if (!listGuard.isCurrent(seq)) return;
      setProxyNodes(nds ?? []);
      const nextBindings = bds ?? [];
      lastBindingsJSON.current = JSON.stringify(nextBindings);
      setProxyBindings(nextBindings);
    } catch {
      // 保留上次代理数据。
    }
  }, [listGuard]);

  const load = useCallback(() => { void loadAll(true); }, [loadAll]);
  const refresh = useCallback(() => loadAll(false), [loadAll]);
  const resumePolling = useCallback(() => {
    pollFails.current = 0;
    setPollPaused(false);
    void refreshInstances();
  }, [refreshInstances]);

  const displayInstances = useMemo(() => sortInstancesByName(instances), [instances]);
  const kernelLabels = useMemo(() => kernelOptionLabels(browsers), [browsers]);
  const appPage = useAppStore((state) => state.page);
  usePageRefresh("instances", refresh);

  useEffect(() => { void load(); }, [load]);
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
    loading,
    pollPaused,
    load,
    refresh,
    refreshInstances,
    resumePolling,
  };
}
