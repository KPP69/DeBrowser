import { create } from "zustand";
import type { NodeTestResultView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";

interface ProxyLatencyState {
  results: Record<string, NodeTestResultView>;
  mergeResults: (items: NodeTestResultView[], liveIds?: ReadonlySet<string>) => void;
  pruneStale: (liveIds: ReadonlySet<string>) => void;
  clear: () => void;
}

/** 代理节点测速结果共享状态（仅内存缓存，跨代理配置页与浏览器实例页共享）。 */
export const useProxyLatencyStore = create<ProxyLatencyState>((set) => ({
  results: {},
  mergeResults: (items, liveIds) =>
    set((state) => {
      const next = { ...state.results };
      for (const r of items) {
        if (!liveIds || liveIds.has(r.nodeId)) {
          next[r.nodeId] = r;
        }
      }
      return { results: next };
    }),
  pruneStale: (liveIds) =>
    set((state) => {
      let changed = false;
      const filtered: Record<string, NodeTestResultView> = {};
      for (const [id, r] of Object.entries(state.results)) {
        if (liveIds.has(id)) filtered[id] = r;
        else changed = true;
      }
      return changed ? { results: filtered } : state;
    }),
  clear: () => set({ results: {} }),
}));
