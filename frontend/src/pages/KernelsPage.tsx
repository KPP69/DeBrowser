import { useCallback, useEffect, useRef, useState } from "react";
import { AppWindow, FolderOpen, Plus, Trash2 } from "lucide-react";
import { BrowserService, InstanceService, type BrowserView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { notifyError, notifyWarning } from "../stores/useNotificationStore";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { PICKER_CANCELLED } from "../lib/constants";
import { useExclusiveAction } from "../hooks/useAsyncAction";
import { usePageRefresh } from "../hooks/usePageRefresh";
import { ConfirmDialog } from "../components/Modal";
import { AlertBanner, Button, EmptyState, ErrorState, LoadingState, PageShell, SurfaceCard } from "../components/ui";

// 浏览器内核：纯路径登记，不做探测/验证/下载。
export default function KernelsPage() {
  const [browsers, setBrowsers] = useState<BrowserView[]>([]);
  const [usageCounts, setUsageCounts] = useState<Record<string, number> | null>({});
  const [loading, setLoading] = useState(true);
  const action = useExclusiveAction();
  const busy = action.busyKey;
  const [pendingRemove, setPendingRemove] = useState<BrowserView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [refreshError, setRefreshError] = useState<string | null>(null);
  const loadedRef = useRef(false);
  const reloadGuard = useRef(createSeqGuard()).current;

  const reload = useCallback(async (): Promise<string | null> => {
    const seq = reloadGuard.next();
    try {
      const [browsersRes, instancesRes] = await Promise.allSettled([
        BrowserService.ListBrowsers(),
        InstanceService.ListInstances(),
      ]);
      if (browsersRes.status === "rejected") throw browsersRes.reason;
      if (!reloadGuard.isCurrent(seq)) return null;
      setBrowsers(browsersRes.value ?? []);
      if (instancesRes.status === "fulfilled") {
        const counts: Record<string, number> = {};
        for (const inst of instancesRes.value ?? []) {
          if (inst.kernelId) counts[inst.kernelId] = (counts[inst.kernelId] ?? 0) + 1;
        }
        setUsageCounts(counts);
      } else {
        setUsageCounts(null);
      }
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
  }, [reloadGuard]);

  const retryLoad = useCallback(() => {
    void reload().then((msg) => { if (msg) notifyError(`加载内核列表失败：${msg}`); });
  }, [reload]);

  usePageRefresh("kernels", reload);
  useEffect(() => { retryLoad(); }, [retryLoad]);
  useEffect(() => () => reloadGuard.invalidate(), [reloadGuard]);

  const run = (key: string, act: string, fn: (opId: string) => Promise<string | void>): Promise<boolean> =>
    action.run(
      key,
      {
        module: "浏览器内核",
        action: act,
        ignoreError: PICKER_CANCELLED,
        onSuccess: async () => {
          if (await reload()) notifyWarning("列表刷新失败，请重新加载。");
        },
      },
      fn,
    );

  const confirmRemoveRegistration = () => {
    const target = pendingRemove;
    if (!target) return;
    void run(`remove-${target.id}`, "browser.remove_registration", async (opId) => {
      await BrowserService.RemoveBrowserRegistration(opId, target.id);
      setPendingRemove(null);
      return `已移除登记：${target.name}（浏览器本身未被删除或修改）`;
    });
  };

  return (
    <PageShell variant="standard" scrollable>
      <div className="flex items-center gap-2">
        <Button
          variant="primary"
          size="md"
          loading={busy === "add-manual"}
          disabled={busy != null}
          onClick={() => void run("add-manual", "browser.add_manual", async (opId) => `已添加浏览器：${(await BrowserService.AddBrowserManually(opId)).name}`)}
        >
          {busy !== "add-manual" && <Plus size={14} />}
          添加内核
        </Button>
      </div>

      {refreshError && browsers.length > 0 && (
        <AlertBanner
          action={
            <Button variant="secondary" size="sm" onClick={retryLoad}>
              重新加载
            </Button>
          }
        >
          列表刷新失败：{refreshError}
        </AlertBanner>
      )}

      <SurfaceCard padding="none" className="overflow-hidden">
        {loading ? (
          <LoadingState label="加载中…" />
        ) : loadError && browsers.length === 0 ? (
          <ErrorState message={`内核列表加载失败：${loadError}`} onRetry={retryLoad} />
        ) : browsers.length === 0 ? (
          <EmptyState
            icon={<AppWindow size={20} />}
            title="尚未登记浏览器内核"
            description="点击左上角「添加内核」，手动选择电脑中的浏览器程序。"
          />
        ) : (
          <ul className="divide-y divide-(--border)">
            {browsers.map((b) => (
              <li key={b.id} className="flex flex-col gap-2 px-4 py-3 hover:bg-(--hover-bg)">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-sm font-medium">{b.name}</span>
                  {usageCounts === null ? (
                    <span className="rounded-md bg-(--badge-bg) px-2 py-0.5 text-xs text-(--text-dim)">
                      已关联 — 个实例
                    </span>
                  ) : (usageCounts[b.id] ?? 0) > 0 && (
                    <span className="rounded-md bg-(--badge-bg) px-2 py-0.5 text-xs text-(--text-dim)">
                      已关联 {usageCounts[b.id]} 个实例
                    </span>
                  )}
                </div>
                <span className="break-all font-mono text-xs text-(--text-faint)" title={b.executablePath}>{b.executablePath}</span>
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    variant="secondary"
                    size="sm"
                    loading={busy === `reselect-${b.id}`}
                    disabled={busy != null}
                    onClick={() => void run(`reselect-${b.id}`, "browser.update_path", async (opId) => `已更新路径：${(await BrowserService.UpdateBrowserPath(opId, b.id)).name}`)}
                  >
                    {busy !== `reselect-${b.id}` && <FolderOpen size={13} aria-hidden="true" />}
                    重新选择路径
                  </Button>
                  <Button
                    variant="soft-danger"
                    size="sm"
                    disabled={busy != null}
                    onClick={() => setPendingRemove(b)}
                  >
                    <Trash2 size={13} aria-hidden="true" /> 移除登记
                  </Button>
                </div>
              </li>
            ))}
          </ul>
        )}
      </SurfaceCard>

      <ConfirmDialog
        open={pendingRemove !== null}
        title={pendingRemove ? `移除内核登记「${pendingRemove.name}」` : "移除内核登记"}
        impact="将从 DeBrowser 中移除该浏览器内核的登记记录。"
        note="只删除 DeBrowser 中的登记记录，不会删除或修改浏览器本身。"
        confirmLabel="确认移除登记"
        danger
        busy={pendingRemove !== null && busy === `remove-${pendingRemove.id}`}
        onCancel={() => {
          if (!action.isBusy()) setPendingRemove(null);
        }}
        onConfirm={confirmRemoveRegistration}
      />
    </PageShell>
  );
}
