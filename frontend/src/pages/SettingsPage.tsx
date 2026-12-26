import { useCallback, useEffect, useRef, useState } from "react";
import { AlertCircle, FolderOpen } from "lucide-react";
import {
  AppService,
  DataService,
  type DataView,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { Modal, ModalFooter } from "../components/Modal";
import { Button, ErrorState, PageShell, SegmentedControl, SurfaceCard } from "../components/ui";
import { useAppStore } from "../stores/useAppStore";
import { usePageRefresh } from "../hooks/usePageRefresh";
import { notifyError, notifySuccess } from "../stores/useNotificationStore";
import { newOperationId, recordOperationFeedback, runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { THEMES, type Theme } from "../lib/theme";
import { inputCls } from "../lib/uiStyles";

type DirectoryTarget = "root" | "data" | "profiles" | "logs";

const MB = 1024 * 1024;
const GB = 1024 * MB;
const MAX_CUSTOM_CAPACITY_MB = 1024 * 1024; // 1 TB

const CAPACITY_PRESETS = [
  { label: "30 MB", bytes: 30 * MB },
  { label: "50 MB", bytes: 50 * MB },
  { label: "100 MB", bytes: 100 * MB },
  { label: "200 MB", bytes: 200 * MB },
  { label: "500 MB", bytes: 500 * MB },
  { label: "1 GB", bytes: GB },
];

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < MB) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < GB) return `${(bytes / MB).toFixed(2)} MB`;
  return `${(bytes / GB).toFixed(2)} GB`;
}

function formatCapacity(bytes: number): string {
  if (bytes % GB === 0) return `${bytes / GB} GB`;
  if (bytes % MB === 0) return `${bytes / MB} MB`;
  return formatBytes(bytes);
}

/**
 * 系统设置：外观主题与本地存储。
 */
export default function SettingsPage() {
  const status = useAppStore((state) => state.status);
  const theme = useAppStore((state) => state.theme);
  const setTheme = useAppStore((state) => state.setTheme);
  const [savingTheme, setSavingTheme] = useState(false);

  const [view, setView] = useState<DataView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [openingDir, setOpeningDir] = useState<DirectoryTarget | null>(null);

  const [capacityDialog, setCapacityDialog] = useState(false);
  const [capChoice, setCapChoice] = useState<number | "custom">(100 * MB);
  const [capCustomMB, setCapCustomMB] = useState("");
  const [capError, setCapError] = useState<string | null>(null);
  const [capSaving, setCapSaving] = useState(false);

  const customInputRef = useRef<HTMLInputElement | null>(null);
  const refreshGuard = useRef(createSeqGuard()).current;

  const refresh = useCallback(() => {
    const seq = refreshGuard.next();
    DataService.GetDataView()
      .then((v) => {
        if (!refreshGuard.isCurrent(seq)) return;
        setView(v);
        setLoadError(null);
      })
      .catch((err: unknown) => {
        if (!refreshGuard.isCurrent(seq)) return;
        const message = errText(err);
        setLoadError(message);
        notifyError(`无法读取本地存储与日志信息：${message}`);
      });
  }, [refreshGuard]);

  usePageRefresh("settings", refresh);
  useEffect(() => {
    refresh();
  }, [refresh]);

  const changeTheme = async (next: Theme) => {
    if (next === theme || savingTheme) return;
    const prev = theme;
    const ok = await runOperation(
      {
        module: "系统设置",
        action: "settings.update_theme",
        errorPrefix: "保存主题失败：",
        recordVoid: true,
        onStart: () => {
          setSavingTheme(true);
          setTheme(next);
        },
        onFinally: () => setSavingTheme(false),
      },
      async (opId) => {
        await AppService.SaveTheme(opId, next);
      },
    );
    if (!ok) setTheme(prev);
  };

  const openDirectory = useCallback(
    async (target: DirectoryTarget) => {
      if (openingDir) return;
      setOpeningDir(target);
      try {
        await DataService.OpenDirectory(target);
      } catch (err: unknown) {
        notifyError(`打开目录失败：${errText(err)}`);
      } finally {
        setOpeningDir(null);
      }
    },
    [openingDir],
  );

  const openCapacityDialog = useCallback(() => {
    setCapError(null);
    const limit = view?.logCapacityLimitBytes ?? 100 * MB;
    const preset = CAPACITY_PRESETS.find((p) => p.bytes === limit);
    setCapChoice(preset ? preset.bytes : "custom");
    setCapCustomMB(preset ? "" : String(Math.round((limit / MB) * 10) / 10));
    setCapacityDialog(true);
  }, [view]);

  const confirmCapacity = useCallback(async () => {
    if (capSaving) return;
    let bytes: number;
    if (capChoice === "custom") {
      const mb = Number(capCustomMB);
      if (!Number.isFinite(mb) || mb < 1) {
        setCapError("自定义容量至少为 1 MB。");
        return;
      }
      if (mb > MAX_CUSTOM_CAPACITY_MB) {
        setCapError("自定义容量不能超过 1 TB（1048576 MB）。");
        return;
      }
      bytes = Math.round(mb * MB);
    } else {
      bytes = capChoice;
    }
    setCapSaving(true);
    setCapError(null);
    const opId = newOperationId();
    try {
      await DataService.SetLogCapacity(opId, bytes);
      const msg = `日志容量已设置为 ${formatCapacity(bytes)}。`;
      notifySuccess(msg, { operationId: opId });
      recordOperationFeedback(opId, true, msg, "系统设置", "logs.set_capacity");
      setCapacityDialog(false);
      refresh();
    } catch (err: unknown) {
      const message = `设置失败：${errText(err)}`;
      setCapError(message);
      recordOperationFeedback(opId, false, message, "系统设置", "logs.set_capacity");
    } finally {
      setCapSaving(false);
    }
  }, [capChoice, capCustomMB, capSaving, refresh]);

  const hasCleanupErrors = view?.logHasCleanupErrors ?? false;
  const closeCapacity = () => {
    if (!capSaving) setCapacityDialog(false);
  };
  const usedPct =
    view && view.logCapacityLimitBytes > 0
      ? Math.min(100, Math.round((view.logUsedBytes / view.logCapacityLimitBytes) * 100))
      : 0;
  const appName = view?.appName ?? status?.name ?? "DeBrowser";
  const appVersion = view?.appVersion ?? status?.version;

  return (
    <PageShell variant="standard" scrollable>
      {view && view.databaseStatus !== "ok" && (
        <div
          role="alert"
          className="flex items-center gap-2.5 rounded-lg border border-(--danger)/30 bg-(--danger)/10 px-4 py-3 text-sm text-(--danger)"
        >
          <AlertCircle size={16} className="shrink-0" />
          <span>本地数据库状态异常（{view.databaseStatus}），请先检查数据目录读写权限或重启应用。</span>
        </div>
      )}

      {view === null && loadError && (
        <SurfaceCard>
          <ErrorState message={`无法读取本地存储与日志信息：${loadError}`} onRetry={refresh} />
        </SurfaceCard>
      )}

      <SurfaceCard>
        <h3 className="text-[15px] font-semibold">外观主题</h3>
        <div className="mt-4">
          <SegmentedControl
            options={THEMES}
            value={theme}
            onChange={(next) => void changeTheme(next)}
            disabled={savingTheme}
            ariaLabel="外观主题"
          />
        </div>
      </SurfaceCard>

      <SurfaceCard>
        <h3 className="text-[15px] font-semibold">本地存储</h3>
        <p className="mt-1 text-xs leading-relaxed text-(--text-faint)">
          全部数据保存在程序同级目录，移动整个文件夹即可迁移。
        </p>
        <div className="mt-2 divide-y divide-(--border) text-sm">
          <div className="flex items-center gap-3 py-2.5">
            <span className="w-40 shrink-0 text-(--text-main)">实例文件</span>
            <span className="min-w-0 flex-1 text-(--text-dim)">
              {view ? (
                <>
                  共 <span className="font-mono tabular-nums">{view.instanceCount}</span> 个实例 ·{" "}
                  <span className="font-mono tabular-nums">{formatBytes(view.profilesBytes)}</span>
                </>
              ) : (
                "加载中…"
              )}
            </span>
            <Button
              variant="secondary"
              size="sm"
              loading={openingDir === "profiles"}
              onClick={() => void openDirectory("profiles")}
              disabled={openingDir !== null}
            >
              {openingDir !== "profiles" && <FolderOpen size={14} />}
              打开目录
            </Button>
          </div>

          <div className="flex items-center gap-3 py-2.5">
            <span className="w-40 shrink-0 text-(--text-main)">应用数据</span>
            <span className="min-w-0 flex-1 text-(--text-dim)">
              {view ? (
                <>
                  数据库 <span className="font-mono tabular-nums">{formatBytes(view.databaseBytes)}</span>
                </>
              ) : (
                "加载中…"
              )}
            </span>
            <Button
              variant="secondary"
              size="sm"
              loading={openingDir === "data"}
              onClick={() => void openDirectory("data")}
              disabled={openingDir !== null}
            >
              {openingDir !== "data" && <FolderOpen size={14} />}
              打开目录
            </Button>
          </div>

          <div className="py-2.5">
            <div className="flex items-center gap-3">
              <span className="w-40 shrink-0 text-(--text-main)">运行日志</span>
              <span className="min-w-0 flex-1 text-(--text-dim)">
                {view ? (
                  <>
                    <span className="font-mono tabular-nums">{formatBytes(view.logUsedBytes)}</span> /{" "}
                    <span className="font-mono tabular-nums">{formatCapacity(view.logCapacityLimitBytes)}</span>
                  </>
                ) : (
                  "加载中…"
                )}
              </span>
              <div className="flex shrink-0 items-center gap-2">
                <Button
                  variant="secondary"
                  size="sm"
                  loading={openingDir === "logs"}
                  onClick={() => void openDirectory("logs")}
                  disabled={openingDir !== null}
                >
                  {openingDir !== "logs" && <FolderOpen size={14} />}
                  打开目录
                </Button>
                <Button variant="secondary" size="sm" onClick={openCapacityDialog} disabled={!view}>
                  修改上限
                </Button>
              </div>
            </div>
            {view && view.logWriteErrors > 0 && (
              <div className="mt-2 text-xs text-(--danger)">
                有 <span className="font-mono tabular-nums">{view.logWriteErrors}</span> 条记录写入失败，日志系统已降级运行，业务操作不受影响。
              </div>
            )}
            {hasCleanupErrors && (
              <div className="mt-1.5 text-xs text-(--danger)">部分日志清理曾失败，详情见运行日志。</div>
            )}
          </div>

          <div className="flex items-center gap-3 py-2.5">
            <span className="w-40 shrink-0 text-(--text-main)">程序目录</span>
            <span className="min-w-0 flex-1 text-(--text-dim)">
              {appName}{" "}
              {appVersion ? <span className="font-mono tabular-nums">v{appVersion}</span> : "加载中…"} · 便携模式
            </span>
            <Button
              variant="secondary"
              size="sm"
              loading={openingDir === "root"}
              onClick={() => void openDirectory("root")}
              disabled={openingDir !== null}
            >
              {openingDir !== "root" && <FolderOpen size={14} />}
              打开程序目录
            </Button>
          </div>
        </div>
      </SurfaceCard>

      {capacityDialog && view && (
        <Modal
          open
          title="日志存储容量"
          onClose={closeCapacity}
          onSubmit={() => void confirmCapacity()}
          footer={
            <ModalFooter
              busy={capSaving}
              submitLabel={capSaving ? "正在保存…" : "保存"}
              onCancel={closeCapacity}
              onSubmit={() => void confirmCapacity()}
            />
          }
        >
          <div className="space-y-1 text-sm text-(--text-dim)">
            <div>
              容量上限：<span className="font-mono tabular-nums">{formatCapacity(view.logCapacityLimitBytes)}</span>
            </div>
            <div>
              已使用容量：<span className="font-mono tabular-nums">{formatBytes(view.logUsedBytes)}</span>
            </div>
            <div>
              剩余容量：<span className="font-mono tabular-nums">{formatBytes(view.logRemainingBytes)}</span>
            </div>
          </div>
          <div className="mt-2 h-2 overflow-hidden rounded-full bg-(--hover-bg)">
            <div className="h-full bg-(--accent)" style={{ width: `${usedPct}%` }} />
          </div>
          <div className="mt-4 space-y-2">
            {CAPACITY_PRESETS.map((preset) => (
              <label key={preset.bytes} className="flex cursor-pointer items-center gap-2 text-sm text-(--text-main)">
                <input
                  type="radio"
                  name="log-capacity"
                  disabled={capSaving}
                  checked={capChoice === preset.bytes}
                  onChange={() => {
                    setCapChoice(preset.bytes);
                    setCapError(null);
                  }}
                />
                {preset.label}
              </label>
            ))}
            <label className="flex cursor-pointer items-center gap-2 text-sm text-(--text-main)">
              <input
                type="radio"
                name="log-capacity"
                disabled={capSaving}
                checked={capChoice === "custom"}
                onChange={() => {
                  setCapChoice("custom");
                  setCapError(null);
                  requestAnimationFrame(() => customInputRef.current?.focus());
                }}
              />
              自定义
              <input
                ref={customInputRef}
                type="text"
                inputMode="numeric"
                disabled={capSaving}
                className={`${inputCls} max-w-24 font-mono tabular-nums`}
                value={capCustomMB}
                onChange={(e) => {
                  setCapCustomMB(e.target.value);
                  setCapChoice("custom");
                  setCapError(null);
                }}
                placeholder="容量"
              />
              MB
            </label>
          </div>
          <p className="mt-3 text-xs leading-relaxed text-(--text-faint)">
            容量针对全部日志的总占用。修改后立即生效：若当前占用超过新上限，系统会自动清理最早的记录。
          </p>
          {capError && <div className="mt-3 text-sm text-(--danger)">{capError}</div>}
        </Modal>
      )}
    </PageShell>
  );
}
