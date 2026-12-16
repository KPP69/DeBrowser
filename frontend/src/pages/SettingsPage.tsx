import { useCallback, useEffect, useRef, useState } from "react";
import { AlertCircle, FolderOpen } from "lucide-react";
import {
  AppService,
  DataService,
  type DataView,
  type ExportResult,
  type LogExportInfo,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { Modal, ModalFooter } from "../components/Modal";
import { Button, ErrorState, PageShell, SegmentedControl, SurfaceCard } from "../components/ui";
import { useAppStore, type Theme } from "../stores/useAppStore";
import { usePageRefresh } from "../hooks/usePageRefresh";
import { notifyError } from "../stores/useNotificationStore";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { inputCls, labelCls } from "../lib/uiStyles";

type RecordCategory = "all" | "operation" | "error" | "runtime";
type DirectoryTarget = "root" | "data" | "profiles" | "logs";

const MB = 1024 * 1024;
const GB = 1024 * MB;

const THEME_OPTIONS: { value: Theme; label: string }[] = [
  { value: "light", label: "浅色" },
  { value: "warm", label: "暖色" },
  { value: "dark", label: "深色" },
];

const RECORD_ROWS: { key: RecordCategory; label: string }[] = [
  { key: "all", label: "全部记录" },
  { key: "operation", label: "操作记录" },
  { key: "error", label: "错误记录" },
  { key: "runtime", label: "运行记录" },
];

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
 * 系统设置：外观主题、本地存储（便携模式）、日志导出与系统版本。
 */
export default function SettingsPage() {
  const status = useAppStore((state) => state.status);
  const theme = useAppStore((state) => state.theme);
  const setTheme = useAppStore((state) => state.setTheme);
  const [savingTheme, setSavingTheme] = useState(false);

  const [view, setView] = useState<DataView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [openingDir, setOpeningDir] = useState<DirectoryTarget | null>(null);

  const [exporting, setExporting] = useState(false);
  const [exportDialog, setExportDialog] = useState<RecordCategory | null>(null);
  const [exportInfo, setExportInfo] = useState<LogExportInfo | null>(null);
  const [exportStart, setExportStart] = useState("");
  const [exportEnd, setExportEnd] = useState("");
  const [dialogError, setDialogError] = useState<string | null>(null);

  const [capacityDialog, setCapacityDialog] = useState(false);
  const [capChoice, setCapChoice] = useState<number | "custom">(100 * MB);
  const [capCustomMB, setCapCustomMB] = useState("");
  const [capError, setCapError] = useState<string | null>(null);
  const [capSaving, setCapSaving] = useState(false);

  const exportGuard = useRef(createSeqGuard()).current;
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
    const label = THEME_OPTIONS.find((o) => o.value === next)?.label ?? next;
    const ok = await runOperation(
      {
        module: "设置",
        action: "settings.update_theme",
        errorPrefix: "保存主题失败：",
        onStart: () => {
          setSavingTheme(true);
          setTheme(next);
        },
        onFinally: () => setSavingTheme(false),
      },
      async (opId) => {
        await AppService.SaveTheme(opId, next);
        return `主题已保存：${label}`;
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

  const openExportDialog = useCallback(
    (category: RecordCategory) => {
      const seq = exportGuard.next();
      setExportDialog(category);
      setExportInfo(null);
      setExportStart("");
      setExportEnd("");
      setDialogError(null);
      DataService.GetLogExportInfo(category)
        .then((info) => {
          if (!exportGuard.isCurrent(seq)) return;
          setExportInfo(info);
          if (info.hasRecords) {
            setExportStart(info.earliestDate);
            setExportEnd(info.latestDate);
          }
        })
        .catch((err: unknown) => {
          if (exportGuard.isCurrent(seq)) setDialogError(errText(err));
        });
    },
    [exportGuard],
  );

  const closeExportDialog = useCallback(() => {
    if (exporting) return;
    exportGuard.invalidate();
    setExportDialog(null);
  }, [exporting, exportGuard]);

  const confirmRecordsExport = useCallback(() => {
    if (!exportDialog || exporting || !exportInfo?.hasRecords) return;
    const category = exportDialog;
    const label = RECORD_ROWS.find((r) => r.key === category)?.label ?? category;
    void runOperation(
      {
        module: "系统设置",
        action: "logs.export",
        errorPrefix: "导出失败：",
        onStart: () => {
          setExporting(true);
          setDialogError(null);
        },
        onSuccess: refresh,
        onFinally: () => setExporting(false),
      },
      async (opId) => {
        const res: ExportResult = await DataService.ExportRecords(opId, category, exportStart, exportEnd);
        setExportDialog(null);
        if (!res.cancelled) return `${label}导出完成：${res.path}`;
      },
    );
  }, [exportDialog, exporting, exportInfo, exportStart, exportEnd, refresh]);

  const openCapacityDialog = useCallback(() => {
    setCapError(null);
    const limit = view?.logCapacityLimitBytes ?? 100 * MB;
    const preset = CAPACITY_PRESETS.find((p) => p.bytes === limit);
    setCapChoice(preset ? preset.bytes : "custom");
    setCapCustomMB(preset ? "" : String(Math.round((limit / MB) * 10) / 10));
    setCapacityDialog(true);
  }, [view]);

  const confirmCapacity = useCallback(() => {
    if (capSaving) return;
    let bytes: number;
    if (capChoice === "custom") {
      const mb = Number(capCustomMB);
      if (!Number.isFinite(mb) || mb < 1) {
        setCapError("自定义容量至少为 1 MB。");
        return;
      }
      bytes = Math.round(mb * MB);
    } else {
      bytes = capChoice;
    }
    void runOperation(
      {
        module: "系统设置",
        action: "logs.set_capacity",
        errorPrefix: "设置失败：",
        onStart: () => {
          setCapSaving(true);
          setCapError(null);
        },
        onSuccess: () => {
          setCapacityDialog(false);
          refresh();
        },
        onFinally: () => setCapSaving(false),
      },
      async (opId) => {
        await DataService.SetLogCapacity(opId, bytes);
        return `日志容量已设置为 ${formatCapacity(bytes)}。`;
      },
    );
  }, [capChoice, capCustomMB, capSaving, refresh]);

  const cats = view?.categories ?? [];
  const categoryStats = (key: RecordCategory): { files: number; bytes: number } => {
    if (key === "all") {
      return cats.reduce(
        (acc, c) => ({ files: acc.files + c.files, bytes: acc.bytes + c.bytes }),
        { files: 0, bytes: 0 },
      );
    }
    const target = key === "runtime" ? "run" : key;
    const match = cats.find((c) => c.category === target);
    return { files: match?.files ?? 0, bytes: match?.bytes ?? 0 };
  };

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
        <div className="mt-4 flex flex-wrap items-center gap-4">
          <SegmentedControl
            options={THEME_OPTIONS}
            value={theme}
            onChange={(next) => void changeTheme(next)}
            disabled={savingTheme}
            ariaLabel="外观主题"
          />
          <span className="text-xs text-(--text-faint)">切换后即时生效并自动保存，重启后保持</span>
        </div>
      </SurfaceCard>

      <SurfaceCard>
        <h3 className="text-[15px] font-semibold">本地存储（便携模式）</h3>
        <p className="mt-1 text-xs leading-relaxed text-(--text-faint)">
          全部数据保存在程序同级目录，移动整个文件夹即可迁移。
        </p>
        <div className="mt-2 divide-y divide-(--border) text-sm">
          <div className="flex items-center gap-3 py-2.5">
            <span className="w-40 shrink-0 text-(--text-main)">实例文件（Profiles）</span>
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
              onClick={() => void openDirectory("profiles")}
              disabled={openingDir !== null}
            >
              <FolderOpen size={14} />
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
              onClick={() => void openDirectory("data")}
              disabled={openingDir !== null}
            >
              <FolderOpen size={14} />
              打开目录
            </Button>
          </div>

          <div className="flex items-center gap-3 py-2.5">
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
                onClick={() => void openDirectory("logs")}
                disabled={openingDir !== null}
              >
                <FolderOpen size={14} />
                打开目录
              </Button>
              <Button variant="secondary" size="sm" onClick={openCapacityDialog} disabled={!view}>
                修改上限
              </Button>
            </div>
          </div>
        </div>
      </SurfaceCard>

      <SurfaceCard>
        <h3 className="text-[15px] font-semibold">日志导出</h3>
        <p className="mt-1 text-xs leading-relaxed text-(--text-faint)">
          包含操作、错误与运行三类记录，超出容量上限时自动清理最早归档。
        </p>
        <div className="mt-2 divide-y divide-(--border) text-sm">
          {RECORD_ROWS.map((row) => {
            const st = categoryStats(row.key);
            return (
              <div key={row.key} className="flex items-center gap-3 py-2.5">
                <span className="w-24 shrink-0 text-(--text-main)">{row.label}</span>
                <span className="min-w-0 flex-1 text-(--text-dim)">
                  {view ? (
                    <>
                      <span className="font-mono tabular-nums">{st.files}</span> 个文件 ·{" "}
                      <span className="font-mono tabular-nums">{formatBytes(st.bytes)}</span>
                    </>
                  ) : (
                    "加载中…"
                  )}
                </span>
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() => openExportDialog(row.key)}
                  disabled={!view || exporting}
                >
                  导出
                </Button>
              </div>
            );
          })}
        </div>
        {view && view.logWriteErrors > 0 && (
          <div className="mt-2 text-xs text-(--danger)">
            有 <span className="font-mono tabular-nums">{view.logWriteErrors}</span> 条记录写入失败，日志系统已降级运行，业务操作不受影响。
          </div>
        )}
        {cats.some((c) => c.cleanupErrors > 0) && (
          <div className="mt-2 text-xs text-(--danger)">部分日志清理曾失败，详情见运行日志。</div>
        )}
      </SurfaceCard>

      <div className="flex items-center justify-between gap-4 px-1 pt-1 text-xs text-(--text-faint)">
        <span>
          {appName}{" "}
          {appVersion ? <span className="font-mono tabular-nums">v{appVersion}</span> : "加载中…"} · 便携模式
        </span>
        <Button
          variant="secondary"
          size="sm"
          onClick={() => void openDirectory("root")}
          disabled={openingDir !== null}
        >
          <FolderOpen size={14} />
          打开程序目录
        </Button>
      </div>

      {exportDialog && (
        <Modal
          open
          title={`导出${RECORD_ROWS.find((r) => r.key === exportDialog)?.label ?? ""}`}
          onClose={closeExportDialog}
          onSubmit={confirmRecordsExport}
          footer={
            <ModalFooter
              busy={exporting}
              submitDisabled={exporting || !exportInfo?.hasRecords}
              submitLabel={exporting ? "正在导出…" : "导出"}
              onCancel={closeExportDialog}
              onSubmit={confirmRecordsExport}
            />
          }
        >
          {exportInfo === null && !dialogError && <p className="text-sm text-(--text-dim)">正在读取当前记录范围…</p>}
          {exportInfo && !exportInfo.hasRecords && <p className="text-sm text-(--text-dim)">暂无记录。</p>}
          {exportInfo && exportInfo.hasRecords && (
            <div className="space-y-3">
              <p className="text-sm text-(--text-dim)">
                最早记录：<span className="font-mono tabular-nums">{exportInfo.earliestDate}</span> · 最新记录：
                <span className="font-mono tabular-nums">{exportInfo.latestDate}</span>（共{" "}
                <span className="font-mono tabular-nums">{exportInfo.recordCount}</span> 条）
              </p>
              <div className="grid grid-cols-2 gap-3">
                {[
                  ["开始日期", exportStart, setExportStart] as const,
                  ["结束日期", exportEnd, setExportEnd] as const,
                ].map(([label, val, setVal]) => (
                  <div key={label}>
                    <label className={labelCls}>{label}</label>
                    <input
                      type="date"
                      className={inputCls}
                      value={val}
                      min={exportInfo.earliestDate}
                      max={exportInfo.latestDate}
                      onChange={(e) => setVal(e.target.value)}
                    />
                  </div>
                ))}
              </div>
              <p className="text-xs leading-relaxed text-(--text-faint)">
                导出为 ZIP，包含所选日期范围内的记录、清单（含 SHA-256）与说明文件；错误记录导出时会附带其所属操作的关联上下文。
              </p>
            </div>
          )}
          {dialogError && <div className="mt-3 text-sm text-(--danger)">{dialogError}</div>}
        </Modal>
      )}

      {capacityDialog && view && (
        <Modal
          open
          title="日志存储容量"
          onClose={closeCapacity}
          onSubmit={confirmCapacity}
          footer={
            <ModalFooter
              busy={capSaving}
              submitLabel={capSaving ? "正在保存…" : "保存"}
              onCancel={closeCapacity}
              onSubmit={confirmCapacity}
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
              <label key={preset.bytes} className="flex items-center gap-2 text-sm text-(--text-main)">
                <input
                  type="radio"
                  name="log-capacity"
                  checked={capChoice === preset.bytes}
                  onChange={() => setCapChoice(preset.bytes)}
                />
                {preset.label}
              </label>
            ))}
            <label className="flex items-center gap-2 text-sm text-(--text-main)">
              <input
                type="radio"
                name="log-capacity"
                checked={capChoice === "custom"}
                onChange={() => setCapChoice("custom")}
              />
              自定义
              <input
                type="number"
                min={1}
                step={1}
                className={`${inputCls} max-w-24 font-mono tabular-nums`}
                value={capCustomMB}
                onChange={(e) => {
                  setCapCustomMB(e.target.value);
                  setCapChoice("custom");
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
