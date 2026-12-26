import {
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useRef,
  useState,
  type ComponentType,
} from "react";
import { Events } from "@wailsio/runtime";
import { AppService } from "../bindings/github.com/KPP69/DeBrowser/internal/service";
import { AppStatus } from "../bindings/events";
import Sidebar from "./components/layout/Sidebar";
import TopBar from "./components/layout/TopBar";
import NotificationCenter from "./components/notifications/NotificationCenter";
import { Modal, ModalFooter } from "./components/Modal";
import InstancesPage from "./pages/InstancesPage";
import { LoadingState } from "./components/ui";
import { useAppStore, type PageKey } from "./stores/useAppStore";
import { notifyError } from "./stores/useNotificationStore";
import { AppEvents, emitEvent, subscribeEvent } from "./lib/events";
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

export default function App() {
  const page = useAppStore((state) => state.page);
  const setStatus = useAppStore((state) => state.setStatus);
  const setTheme = useAppStore((state) => state.setTheme);

  // 已访问页面保持挂载：切走再切回时筛选、勾选与内部滚动都还在。
  // 每个页面仍占满主区域，隐藏的页面用 display:none 保留状态。
  const mainRef = useRef<HTMLElement | null>(null);
  const scrollPositions = useRef<Partial<Record<PageKey, number>>>({});
  const [visited, setVisited] = useState<Set<PageKey>>(() => new Set([page]));
  const [closeConfirmOpen, setCloseConfirmOpen] = useState(false);
  const [closing, setClosing] = useState(false);

  useEffect(() => {
    return subscribeEvent(AppEvents.AppCloseRequested, () => {
      setCloseConfirmOpen(true);
    });
  }, []);

  const handleCancelClose = useCallback(() => {
    if (!closing) {
      setCloseConfirmOpen(false);
    }
  }, [closing]);

  const handleConfirmClose = useCallback(() => {
    if (closing) return;
    setClosing(true);
    emitEvent(AppEvents.AppConfirmClose);
  }, [closing]);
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
        setStatus(status);
      })
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : String(err);
        notifyError(`读取应用状态失败：${message}`);
      });
  }, [setStatus]);

  useEffect(() => {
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
    const cancel = Events.On(AppStatus, (event) => {
      if (event.data) {
        setStatus(event.data);
      }
    });
    return () => {
      cancelled = true;
      if (typeof cancel === "function") cancel();
    };
  }, [refreshStatus, setStatus, setTheme]);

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
      <Modal
        open={closeConfirmOpen}
        title="确认退出 DeBrowser"
        zIndex={60}
        onClose={handleCancelClose}
        onSubmit={handleConfirmClose}
        footer={
          <ModalFooter
            cancelLabel="取消"
            submitLabel={closing ? "正在关闭…" : "确认退出"}
            danger
            busy={closing}
            onCancel={handleCancelClose}
            onSubmit={handleConfirmClose}
          />
        }
      >
        <p className="text-[13px] leading-relaxed text-(--text-secondary)">
          确定要退出 DeBrowser 吗？退出后将同时关闭所有正在运行的浏览器实例、窗口同步和代理服务。
        </p>
      </Modal>
    </div>
  );
}
