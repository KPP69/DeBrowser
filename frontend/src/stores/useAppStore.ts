import { create } from "zustand";
import type { Status } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { Theme } from "../lib/theme";

export type { Theme };

export type PageKey =
  | "instances"
  | "sync"
  | "bookmarks"
  | "proxyconfig"
  | "kernels"
  | "settings";

interface AppState {
  page: PageKey;
  status: Status | null;
  theme: Theme;
  /** 主题变更版本号，用于防止启动期异步 GetSettings 迟到覆盖用户手动切换。 */
  themeVersion: number;
  setPage: (page: PageKey) => void;
  setStatus: (status: Status) => void;
  setTheme: (theme: Theme) => void;
}

/** Apply a theme immediately by switching the design-token set. */
export function applyTheme(theme: Theme) {
  document.documentElement.dataset.theme = theme;
}

export const useAppStore = create<AppState>((set) => ({
  page: "instances",
  status: null,
  // First launch defaults to the light theme; a saved user
  // choice is loaded from the backend settings right after start
  // and replaces this fallback.
  theme: "light",
  themeVersion: 0,
  setPage: (page) => set({ page }),
  setStatus: (status) => set({ status }),
  setTheme: (theme) => {
    applyTheme(theme);
    set((state) => ({ theme, themeVersion: state.themeVersion + 1 }));
  },
}));
