import { useCallback, useEffect, useRef, useState } from "react";
import { AppWindow, FolderOpen, Plus, Trash2, TriangleAlert } from "lucide-react";
import { BrowserService, type BrowserView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { notifyError, notifyWarning } from "../stores/useNotificationStore";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { PICKER_CANCELLED } from "../lib/constants";
import { usePageRefresh } from "../hooks/usePageRefresh";
import { ConfirmDialog } from "../components/Modal";
import { Button, EmptyState, ErrorState, LoadingState, PageShell, SurfaceCard } from "../components/ui";

// 浏览器内核：纯路径登记，不做探测/验证/下载。
export default function KernelsPage() {
  const [browsers, setBrowsers] = useState<BrowserView[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const [pendingRemove, setPendingRemove] = useState<BrowserView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [refreshError, setRefreshError] = useState<string | null>(null);
  const loadedRef = useRef(false);
  const reloadGuard = useRef(createSeqGuard()).current;

  const reload = useCallback(async (): Promise<string | null> => {
    const seq = reloadGuard.next();
    try {
      const list = await BrowserService.ListBrowsers();
      if (!reloadGuard.isCurrent(seq)) return null;
      setBrowsers(list ?? []);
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

  const run = (key: string, action: string, fn: (opId: string) => Promise<string | void>) =>
    runOperation(
      {
        module: "浏览器内核",
        action,
        ignoreError: PICKER_CANCELLED,
        onStart: () => setBusy(key),
        onSuccess: async () => {
          if (await reload()) notifyWarning("列表刷新失败，请重新加载。");
        },
        onFinally: () => setBusy(null),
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
          onClick={() =>
            void run("add-manual", "browser.add_manual", async (opId) => {
              const existingIds = new Set(browsers.map((b) => b.id));
              const added = await BrowserService.AddBrowserManually(opId);
              return existingIds.has(added.id)
                ? `该内核已存在，无需重复添加：${added.name}`
                : `已添加浏览器：${added.name}`;
            })
          }
        >
          {busy !== "add-manual" && <Plus size={14} />}
          添加内核
        </Button>
      </div>

      {refreshError && browsers.length > 0 && (
        <div role="alert" className="flex shrink-0 items-center gap-2 rounded-lg border border-(--danger-border) bg-(--danger-bg) px-3 py-2 text-sm text-(--danger)">
          <TriangleAlert size={16} className="shrink-0" aria-hidden="true" />
          <span className="min-w-0 flex-1">列表刷新失败：{refreshError}</span>
          <Button variant="secondary" size="sm" onClick={retryLoad}>
            重新加载
          </Button>
        </div>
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
                  {(b.instanceCount ?? 0) > 0 && (
                    <span className="rounded bg-(--muted-bg) px-1.5 py-0.5 text-xs text-(--text-dim)">
                      正被 {b.instanceCount} 个实例使用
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
                    disabled={busy != null || (b.instanceCount ?? 0) > 0}
                    title={(b.instanceCount ?? 0) > 0 ? `正被 ${b.instanceCount} 个实例使用，请先修改对应实例的内核关联` : "移除登记"}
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
          if (busy == null) setPendingRemove(null);
        }}
        onConfirm={confirmRemoveRegistration}
      />
    </PageShell>
  );
}
