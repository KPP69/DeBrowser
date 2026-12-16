import { Suspense, lazy, useCallback, useEffect, useRef, useState } from "react";
import { Events } from "@wailsio/runtime";
import { AppService } from "../bindings/github.com/KPP69/DeBrowser/internal/service";
import { AppStatus } from "../bindings/events";
import Sidebar from "./components/layout/Sidebar";
import TopBar from "./components/layout/TopBar";
import NotificationCenter from "./components/notifications/NotificationCenter";
import InstancesPage from "./pages/InstancesPage";
import { LoadingState } from "./components/ui";
import { useAppStore, type Theme } from "./stores/useAppStore";
import { notifyError } from "./stores/useNotificationStore";
import { recordPageNavigation } from "./lib/operations";

const ProxyConfigPage = lazy(() => import("./pages/ProxyConfigPage"));
const KernelsPage = lazy(() => import("./pages/KernelsPage"));
const BookmarksPage = lazy(() => import("./pages/BookmarksPage"));
const SyncPage = lazy(() => import("./pages/SyncPage"));
const DataManagementPage = lazy(() => import("./pages/DataManagementPage"));
const SettingsPage = lazy(() => import("./pages/SettingsPage"));

const VALID_THEMES: ReadonlySet<string> = new Set<Theme>(["dark", "light", "warm"]);

export default function App() {
  const page = useAppStore((state) => state.page);
  const setStatus = useAppStore((state) => state.setStatus);
  const setTheme = useAppStore((state) => state.setTheme);

  // 已访问页面保持挂载：切走再切回时筛选、勾选与内部滚动都还在。
  // 每个页面仍占满主区域，隐藏的页面用 display:none 保留状态。
  const mainRef = useRef<HTMLElement | null>(null);
  const scrollPositions = useRef<Record<string, number>>({});
  const [visited, setVisited] = useState<Set<string>>(() => new Set([page]));
  useEffect(() => {
    setVisited((prev) => (prev.has(page) ? prev : new Set(prev).add(page)));
  }, [page]);
  useEffect(() => {
    const el = mainRef.current;
    if (!el) return;
    el.scrollTop = scrollPositions.current[page] ?? 0;
    return () => {
      scrollPositions.current[page] = el.scrollTop;
    };
  }, [page]);

  // 加载一次后端状态（供系统设置与数据管理页面显示）。
  // 只在挂载时调用一次；读取失败通过全局通知显示真实原因，
  // 不会重复弹出（后续状态更新走 app:status 事件推送）。
  const refreshStatus = useCallback(() => {
    AppService.GetStatus()
      .then((status) => {
        setStatus(status);
      })
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : String(err);
        notifyError(`读取应用状态失败：${message}`);
      });
  }, [setStatus]);

  useEffect(() => {
    refreshStatus();
    // 加载已保存的设置（主题），启动后立即应用。
    AppService.GetSettings()
      .then((settings) => {
        if (VALID_THEMES.has(settings.theme)) {
          setTheme(settings.theme as Theme);
        }
      })
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : String(err);
        notifyError(`加载设置失败：${message}`);
      });
    // 后端通过类型化事件 app:status 推送的实时更新。
    const cancel = Events.On(AppStatus, (event) => {
      if (event.data) {
        setStatus(event.data);
      }
    });
    return () => {
      if (typeof cancel === "function") cancel();
    };
  }, [refreshStatus, setStatus, setTheme]);

  // 页面访问记录（统一记录系统）：打开/离开页面写入运行记录。
  const prevPage = useRef<string | null>(null);
  useEffect(() => {
    if (prevPage.current && prevPage.current !== page) {
      recordPageNavigation("离开页面", prevPage.current);
    }
    recordPageNavigation("打开页面", page);
    prevPage.current = page;
  }, [page]);

  return (
    <div className="flex h-full">
      <Sidebar />
      <div className="flex min-w-0 flex-1 flex-col">
        <TopBar />
        <main ref={mainRef} className="min-h-0 flex-1 overflow-y-auto bg-(--app-bg)">
          {(
            ["instances", "proxyconfig", "kernels", "bookmarks", "sync", "datamanagement", "settings"] as const
          )
            .filter((p) => visited.has(p))
            .map((p) => (
              <div key={p} className={p === page ? "h-full" : "hidden"}>
                {p === "instances" ? (
                  <InstancesPage />
                ) : (
                  <Suspense fallback={<LoadingState />}>
                    {p === "proxyconfig" ? (
                      <ProxyConfigPage />
                    ) : p === "kernels" ? (
                      <KernelsPage />
                    ) : p === "bookmarks" ? (
                      <BookmarksPage />
                    ) : p === "sync" ? (
                      <SyncPage />
                    ) : p === "datamanagement" ? (
                      <DataManagementPage />
                    ) : (
                      <SettingsPage />
                    )}
                  </Suspense>
                )}
              </div>
            ))}
        </main>
      </div>
      <NotificationCenter />
    </div>
  );
}
