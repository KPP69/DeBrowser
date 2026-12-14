import { useCallback, useEffect, useRef, useState } from "react";
import { AppWindow, FolderOpen, Loader2, Plus, Trash2 } from "lucide-react";
import { BrowserService, type BrowserView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { notifyError, notifyWarning } from "../stores/useNotificationStore";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { PICKER_CANCELLED } from "../lib/constants";
import { btnDanger, btnPrimary, btnRetry, btnSecondary } from "../lib/uiStyles";
import { usePageRefresh } from "../hooks/usePageRefresh";

// 浏览器内核：纯路径登记，不做探测/验证/下载。
export default function KernelsPage() {
  const [browsers, setBrowsers] = useState<BrowserView[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const [confirmRemove, setConfirmRemove] = useState<string | null>(null);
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

  return (
    <div className="mx-auto max-w-5xl px-6 py-6">
      <div className="flex items-center gap-2">
        <button
          type="button"
          onClick={() => void run("add-manual", "browser.add_manual", async (opId) => `已添加浏览器：${(await BrowserService.AddBrowserManually(opId)).name}`)}
          disabled={busy != null}
          className={`${btnPrimary} shrink-0`}
        >
          {busy === "add-manual" ? <Loader2 size={14} className="animate-spin" /> : <Plus size={14} />}
          添加内核
        </button>
      </div>

      {refreshError && browsers.length > 0 && (
        <div className="mt-4 flex items-center gap-2 rounded-lg border border-(--border) bg-(--panel-bg) px-3 py-2 text-sm text-(--text-dim)">
          <span className="flex-1">列表刷新失败：{refreshError}</span>
          <button type="button" onClick={retryLoad} className="shrink-0 font-medium text-(--accent) underline underline-offset-2">重新加载</button>
        </div>
      )}

      <div className="mt-5 overflow-hidden rounded-lg border border-(--border) bg-(--panel-bg)">
        {loading ? (
          <p className="px-4 py-10 text-center text-sm text-(--text-faint)">加载中…</p>
        ) : loadError && browsers.length === 0 ? (
          <div className="flex flex-col items-center px-4 py-12 text-center">
            <p className="text-sm text-(--danger)">内核列表加载失败：{loadError}</p>
            <button type="button" onClick={retryLoad} className={btnRetry}>重新加载</button>
          </div>
        ) : browsers.length === 0 ? (
          <div className="flex flex-col items-center px-4 py-12 text-center">
            <span className="flex h-12 w-12 items-center justify-center rounded-2xl bg-(--hover-bg) text-(--text-faint)">
              <AppWindow size={22} />
            </span>
            <p className="mt-3 text-sm text-(--text-dim)">尚未登记浏览器内核</p>
            <p className="mt-1 text-xs text-(--text-faint)">点击左上角「添加内核」，手动选择电脑中的浏览器程序。</p>
          </div>
        ) : (
          <ul className="divide-y divide-(--border)">
            {browsers.map((b) => (
              <li key={b.id} className="flex flex-col gap-2 px-4 py-3 hover:bg-(--hover-bg)">
                <span className="text-sm font-medium">{b.name}</span>
                <span className="break-all font-mono text-xs text-(--text-faint)" title={b.executablePath}>{b.executablePath}</span>
                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    onClick={() => void run(`reselect-${b.id}`, "browser.update_path", async (opId) => `已更新路径：${(await BrowserService.UpdateBrowserPath(opId, b.id)).name}`)}
                    disabled={busy != null}
                    className={btnSecondary}
                  >
                    {busy === `reselect-${b.id}` ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden /> : <FolderOpen className="h-4 w-4" aria-hidden />}
                    重新选择路径
                  </button>
                  {confirmRemove === b.id ? (
                    <>
                      <button
                        type="button"
                        onClick={() =>
                          void run(`remove-${b.id}`, "browser.remove_registration", async (opId) => {
                            await BrowserService.RemoveBrowserRegistration(opId, b.id);
                            setConfirmRemove(null);
                            return `已移除登记：${b.name}（浏览器本身未被删除或修改）`;
                          })
                        }
                        disabled={busy != null}
                        className={btnDanger}
                      >
                        {busy === `remove-${b.id}` ? <Loader2 className="h-4 w-4 animate-spin" aria-hidden /> : <Trash2 className="h-4 w-4" aria-hidden />}
                        确认移除登记
                      </button>
                      <button type="button" onClick={() => setConfirmRemove(null)} className={btnSecondary}>取消</button>
                      <span className="self-center text-xs text-(--text-faint)">只删除 DeBrowser 中的登记记录，不会删除或修改浏览器本身。</span>
                    </>
                  ) : (
                    <button type="button" onClick={() => setConfirmRemove(b.id)} disabled={busy != null} className={btnSecondary}>
                      <Trash2 className="h-4 w-4" aria-hidden /> 移除登记
                    </button>
                  )}
                </div>
              </li>
            ))}
          </ul>
        )}
      </div>
    </div>
  );
}
