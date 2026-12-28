import {
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useRef,
  useState,
  type ComponentType,
} from "react";
import { AppService } from "../bindings/github.com/KPP69/DeBrowser/internal/service";
import { AppStatus } from "../bindings/events";
import Sidebar from "./components/layout/Sidebar";
import TopBar from "./components/layout/TopBar";
import NotificationCenter from "./components/notifications/NotificationCenter";
import { ConfirmDialog } from "./components/Modal";
import InstancesPage from "./pages/InstancesPage";
import { LoadingState } from "./components/ui";
import { useAppStore, type PageKey } from "./stores/useAppStore";
import { notifyError } from "./stores/useNotificationStore";
import { AppEvents, emitEvent, subscribeEvent, subscribeTypedEvent } from "./lib/events";
import { recordPageNavigation } from "./lib/operations";
import { isTheme } from "./lib/theme";

const SyncPage = lazy(() => import("./pages/SyncPage"));
const BookmarksPage = lazy(() => import("./pages/BookmarksPage"));
const ProxyConfigPage = lazy(() => import("./pages/ProxyConfigPage"));
const KernelsPage = lazy(() => import("./pages/KernelsPage"));
const SettingsPage = lazy(() => import("./pages/SettingsPage"));

const PAGE_COMPONENTS: Record<PageKey, ComponentType> = {
  instances: InstancesPage,
  sync: SyncPage,
  bookmarks: BookmarksPage,
  proxyconfig: ProxyConfigPage,
  kernels: KernelsPage,
  settings: SettingsPage,
};

const PAGE_KEYS = Object.keys(PAGE_COMPONENTS) as PageKey[];
const CLOSE_CONFIRM_TIMEOUT_MS = 3000;

export default function App() {
  const page = useAppStore((state) => state.page);
  const setStatus = useAppStore((state) => state.setStatus);
  const setTheme = useAppStore((state) => state.setTheme);

  // 主窗口关闭二次确认弹窗状态（拦截右上角关闭按钮，防止误关）。
  const [closeConfirmOpen, setCloseConfirmOpen] = useState(false);
  const [closeRunningCount, setCloseRunningCount] = useState<number | null>(null);
  const [closing, setClosing] = useState(false);
  const [slowShutdown, setSlowShutdown] = useState(false);
  const closingRef = useRef(false);
  const confirmAcceptedRef = useRef(false);
  const mountedRef = useRef(true);
  const closeFallbackTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearCloseFallbackTimer = useCallback(() => {
    if (closeFallbackTimerRef.current !== null) {
      clearTimeout(closeFallbackTimerRef.current);
      closeFallbackTimerRef.current = null;
    }
  }, []);

  const resetClosingState = useCallback(
    (showError: boolean) => {
      clearCloseFallbackTimer();
      closingRef.current = false;
      confirmAcceptedRef.current = false;
      if (!mountedRef.current) return;
      setClosing(false);
      setSlowShutdown(false);
      if (showError) {
        notifyError("退出请求发送失败，请重试。");
      }
    },
    [clearCloseFallbackTimer],
  );

  const handleCancelClose = useCallback(() => {
    if (closingRef.current) return;
    setCloseConfirmOpen(false);
  }, []);

  const handleConfirmClose = useCallback(() => {
    if (closingRef.current) return;
    closingRef.current = true;
    confirmAcceptedRef.current = false;
    setClosing(true);
    setSlowShutdown(false);
    clearCloseFallbackTimer();
    closeFallbackTimerRef.current = setTimeout(() => {
      if (!closingRef.current || !mountedRef.current) return;
      if (confirmAcceptedRef.current) {
        // 后端已受理退出请求但仍在收尾，保持锁定并提示等待，不误报发送失败。
        setSlowShutdown(true);
      } else {
        resetClosingState(true);
      }
    }, CLOSE_CONFIRM_TIMEOUT_MS);
    void emitEvent(AppEvents.ConfirmClose).then((ok) => {
      if (!closingRef.current) return;
      if (ok) {
        confirmAcceptedRef.current = true;
        return;
      }
      resetClosingState(true);
    });
  }, [clearCloseFallbackTimer, resetClosingState]);

  // 已访问页面保持挂载：切走再切回时筛选、勾选与内部滚动都还在。
  // 每个页面仍占满主区域，隐藏的页面用 display:none 保留状态。
  const mainRef = useRef<HTMLElement | null>(null);
  const scrollPositions = useRef<Partial<Record<PageKey, number>>>({});
  const [visited, setVisited] = useState<Set<PageKey>>(() => new Set([page]));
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

  // 加载一次后端状态（供系统设置页面显示）。
  // 只在挂载时调用一次；读取失败通过全局通知显示真实原因，
  // 不会重复弹出（后续状态更新走 app:status 事件推送）。
  const refreshStatus = useCallback(() => {
    AppService.GetStatus()
      .then((status) => {
        if (!mountedRef.current) return;
        setStatus(status);
      })
      .catch((err: unknown) => {
        if (!mountedRef.current) return;
        const message = err instanceof Error ? err.message : String(err);
        notifyError(`读取应用状态失败：${message}`);
      });
  }, [setStatus]);

  useEffect(() => {
    mountedRef.current = true;
    let cancelled = false;
    refreshStatus();
    // 加载已保存的设置（主题），启动后立即应用；若期间用户已手动切换主题则忽略迟到回写。
    const initialThemeVersion = useAppStore.getState().themeVersion;
    AppService.GetSettings()
      .then((settings) => {
        if (cancelled) return;
        if (
          useAppStore.getState().themeVersion === initialThemeVersion &&
          isTheme(settings.theme)
        ) {
          setTheme(settings.theme);
        }
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        const message = err instanceof Error ? err.message : String(err);
        notifyError(`加载设置失败：${message}`);
      });
    // 后端通过类型化事件 app:status 推送的实时更新。
    const cancelStatus = subscribeTypedEvent(AppStatus, (data) => {
      if (!cancelled && data) {
        setStatus(data);
      }
    });
    // 订阅后端主窗口关闭请求，兼容数字序号或 { seq, runningCount } 载荷，携带数字序号回执弹窗已打开。
    const cancelCloseRequest = subscribeEvent(AppEvents.CloseRequested, (payload) => {
      let seq = 0;
      let runningCount: number | null = null;
      if (typeof payload === "number") {
        seq = payload;
      } else if (payload && typeof payload === "object") {
        const obj = payload as { seq?: unknown; runningCount?: unknown };
        if (typeof obj.seq === "number") seq = obj.seq;
        if (typeof obj.runningCount === "number") runningCount = obj.runningCount;
      }
      setCloseRunningCount(runningCount);
      setCloseConfirmOpen(true);
      void emitEvent(AppEvents.ClosePromptAck, seq);
    });
    void emitEvent(AppEvents.FrontendReady);
    return () => {
      mountedRef.current = false;
      cancelled = true;
      clearCloseFallbackTimer();
      cancelStatus();
      cancelCloseRequest();
    };
  }, [clearCloseFallbackTimer, refreshStatus, setStatus, setTheme]);

  // 页面访问记录（统一记录系统）：打开/离开页面写入运行记录。
  const prevPage = useRef<PageKey | null>(null);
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
          {PAGE_KEYS.filter((p) => visited.has(p)).map((p) => {
            const PageComponent = PAGE_COMPONENTS[p];
            return (
              <div key={p} className={p === page ? "h-full" : "hidden"}>
                {p === "instances" ? (
                  <PageComponent />
                ) : (
                  <Suspense fallback={<LoadingState />}>
                    <PageComponent />
                  </Suspense>
                )}
              </div>
            );
          })}
        </main>
      </div>
      <NotificationCenter />
      <ConfirmDialog
        open={closeConfirmOpen}
        title="确认退出"
        impact="确认退出 DeBrowser 吗？"
        note={
          slowShutdown
            ? "正在等待后台服务安全退出…"
            : closeRunningCount && closeRunningCount > 0
              ? `当前有 ${closeRunningCount} 个浏览器实例正在运行，退出后将关闭主程序、所有运行中的浏览器实例、窗口同步和代理服务。`
              : "退出后将关闭主程序、所有运行中的浏览器实例、窗口同步和代理服务。"
        }
        confirmLabel={closing ? "正在退出..." : "确认退出"}
        cancelLabel="取消"
        danger
        busy={closing}
        zIndex={60}
        onConfirm={handleConfirmClose}
        onCancel={handleCancelClose}
      />
    </div>
  );
}
