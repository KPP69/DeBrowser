import { useCallback, useEffect, useRef, useState } from "react";
import { Modal, ModalFooter } from "../components/Modal";
import { Button, ErrorState, PageShell, SurfaceCard } from "../components/ui";
import { Activity, Database, Timer } from "lucide-react";
import { DataService, type DataView, type ExportResult, type LogExportInfo } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { useAppStore } from "../stores/useAppStore";
import { usePageRefresh } from "../hooks/usePageRefresh";
import { notifyError } from "../stores/useNotificationStore";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { inputCls, labelCls } from "../lib/uiStyles";

type RecordCategory = "all" | "operation" | "error" | "runtime";

const MB = 1024 * 1024;
const GB = 1024 * MB;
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
  return `${(bytes / MB).toFixed(2)} MB`;
}

function formatCapacity(bytes: number): string {
  if (bytes % GB === 0) return `${bytes / GB} GB`;
  if (bytes % MB === 0) return `${bytes / MB} MB`;
  return formatBytes(bytes);
}

function formatUptime(totalSeconds: number): string {
  const m = Math.floor(totalSeconds / 60);
  const s = totalSeconds % 60;
  return m <= 0 ? `${s} 秒` : `${m} 分 ${s} 秒`;
}

// 数据管理：数据概览、统一日志导出与总容量管理。
export default function DataManagementPage() {
  const status = useAppStore((state) => state.status);
  const [view, setView] = useState<DataView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [exporting, setExporting] = useState(false);
  const [exportDialog, setExportDialog] = useState<RecordCategory | null>(null);
  const [exportInfo, setExportInfo] = useState<LogExportInfo | null>(null);
  const [exportStart, setExportStart] = useState("");
  const [exportEnd, setExportEnd] = useState("");
  const [dialogError, setDialogError] = useState<string | null>(null);
  const exportGuard = useRef(createSeqGuard()).current;
  const refreshGuard = useRef(createSeqGuard()).current;
  const [capacityDialog, setCapacityDialog] = useState(false);
  const [capChoice, setCapChoice] = useState<number | "custom">(100 * MB);
  const [capCustomMB, setCapCustomMB] = useState("");
  const [capError, setCapError] = useState<string | null>(null);
  const [capSaving, setCapSaving] = useState(false);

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
        notifyError(`无法读取数据管理信息：${message}`);
      });
  }, [refreshGuard]);

  usePageRefresh("datamanagement", refresh);
  useEffect(() => { refresh(); }, [refresh]);

  const openExportDialog = useCallback((category: RecordCategory) => {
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
  }, [exportGuard]);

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
        module: "数据管理",
        action: "logs.export",
        errorPrefix: "导出失败：",
        onStart: () => { setExporting(true); setDialogError(null); },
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
        module: "数据管理",
        action: "logs.set_capacity",
        errorPrefix: "设置失败：",
        onStart: () => { setCapSaving(true); setCapError(null); },
        onSuccess: () => { setCapacityDialog(false); refresh(); },
        onFinally: () => setCapSaving(false),
      },
      async (opId) => {
        await DataService.SetLogCapacity(opId, bytes);
        return `日志容量已设置为 ${formatCapacity(bytes)}。`;
      },
    );
  }, [capChoice, capCustomMB, capSaving, refresh]);

  const cats = view?.categories ?? [];
  const totalLogBytes = cats.reduce((sum, c) => sum + c.bytes, 0);
  const totalLogFiles = cats.reduce((sum, c) => sum + c.files, 0);
  const fileNamesFor = (key: RecordCategory): string[] =>
    key === "all"
      ? cats.flatMap((c) => c.fileNames ?? [])
      : (cats.find((c) => c.category === (key === "runtime" ? "run" : key))?.fileNames ?? []);
  const fileNamesSummary = (key: RecordCategory): string => {
    const names = fileNamesFor(key);
    return names.length === 0 ? "暂无文件" : names.length === 1 ? names[0] : `${names[0]}，另有 ${names.length - 1} 个文件`;
  };

  if (view === null && loadError) {
    return (
      <PageShell variant="standard" scrollable>
        <SurfaceCard>
          <ErrorState message={`无法读取数据管理信息：${loadError}`} onRetry={refresh} />
        </SurfaceCard>
      </PageShell>
    );
  }

  const closeCapacity = () => { if (!capSaving) setCapacityDialog(false); };
  const usedPct = view && view.logCapacityLimitBytes > 0 ? Math.min(100, Math.round((view.logUsedBytes / view.logCapacityLimitBytes) * 100)) : 0;

  return (
    <PageShell variant="standard" scrollable>
      <SurfaceCard>
        <h3 className="text-[15px] font-semibold">数据概览</h3>
        <div className="mt-3 grid grid-cols-2 gap-4">
          <div>
            <div className="flex items-center gap-2 text-xs tracking-wider text-(--text-faint)"><Database size={14} /> 数据库</div>
            <div className="mt-2 text-lg font-semibold">
              {view ? `结构版本 ${view.schemaVersion} · ${view.databaseStatus === "ok" ? "健康" : "异常"}` : "加载中…"}
            </div>
            <div className="mt-0.5 text-xs text-(--text-faint)">
              {view ? <>数据库文件占用 <span className="font-mono tabular-nums">{formatBytes(view.databaseBytes)}</span></> : "正在检查…"}
            </div>
          </div>
          <div>
            <div className="flex items-center gap-2 text-xs tracking-wider text-(--text-faint)"><Activity size={14} /> 应用与实例</div>
            <div className="mt-2 text-lg font-semibold">{view ? `${view.appName} v${view.appVersion}` : "加载中…"}</div>
            <div className="mt-0.5 flex items-center gap-1.5 text-xs text-(--text-faint)">
              <Timer size={12} />
              {view ? (
                <>
                  浏览器实例 <span className="font-mono tabular-nums">{view.instanceCount}</span> 个 · 本次会话已运行{" "}
                  <span className="font-mono tabular-nums">{formatUptime(view.uptimeSeconds)}</span>
                </>
              ) : (
                "正在检查…"
              )}
            </div>
          </div>
        </div>
        <div className="mt-4 space-y-1 text-xs leading-relaxed text-(--text-faint)">
          <div className="truncate" title={view?.dataDir ?? status?.dataDir}>数据目录：{view ? view.dataDir : (status?.dataDir ?? "正在解析…")}</div>
          <div className="truncate" title={view?.logDir}>日志目录：{view ? view.logDir : "正在解析…"}（共 <span className="font-mono tabular-nums">{totalLogFiles}</span> 个文件，占用 <span className="font-mono tabular-nums">{formatBytes(totalLogBytes)}</span>）</div>
        </div>
      </SurfaceCard>

      <SurfaceCard>
        <h3 className="text-[15px] font-semibold">日志</h3>
        <p className="mt-1 text-xs leading-relaxed text-(--text-faint)">包含操作、错误与运行三类记录，超出容量时自动清理最早记录。</p>
        <div className="mt-2 divide-y divide-(--border) text-sm">
          {RECORD_ROWS.map((row) => {
            const names = fileNamesFor(row.key);
            return (
              <div key={row.key} className="flex items-center gap-3 py-2.5">
                <span className="w-20 shrink-0">{row.label}</span>
                <span className="w-56 min-w-0 shrink-0 truncate font-mono text-xs text-(--text-dim)" title={names.length > 0 ? names.join("\n") : "暂无文件"}>
                  {view ? fileNamesSummary(row.key) : "加载中…"}
                </span>
                <span className="min-w-0 flex-1 truncate text-(--text-faint)" title={view?.logDir}>{view ? view.logDir : "加载中…"}</span>
                <Button variant="secondary" size="sm" onClick={() => openExportDialog(row.key)} disabled={!view || exporting}>导出</Button>
              </div>
            );
          })}
          <div className="flex items-center gap-3 py-2.5">
            <span className="w-20 shrink-0">存储容量</span>
            <span className="min-w-0 flex-1">
              {view ? (
                <>
                  上限 <span className="font-mono tabular-nums">{formatCapacity(view.logCapacityLimitBytes)}</span> · 已用{" "}
                  <span className="font-mono tabular-nums">{formatBytes(view.logUsedBytes)}</span>
                </>
              ) : (
                "加载中…"
              )}
            </span>
            <Button variant="secondary" size="sm" onClick={openCapacityDialog} disabled={!view}>修改</Button>
          </div>
        </div>
        {view && view.logWriteErrors > 0 && (
          <div className="mt-2 text-xs text-(--danger)">有 {view.logWriteErrors} 条记录写入失败，日志系统已降级运行，业务操作不受影响。</div>
        )}
        {cats.some((c) => c.cleanupErrors > 0) && (
          <div className="mt-2 text-xs text-(--danger)">部分日志清理曾失败，详情见运行日志。</div>
        )}
      </SurfaceCard>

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
                最早记录：{exportInfo.earliestDate} · 最新记录：{exportInfo.latestDate}（共 {exportInfo.recordCount} 条）
              </p>
              <div className="grid grid-cols-2 gap-3">
                {[
                  ["开始日期", exportStart, setExportStart] as const,
                  ["结束日期", exportEnd, setExportEnd] as const,
                ].map(([label, val, setVal]) => (
                  <div key={label}>
                    <label className={labelCls}>{label}</label>
                    <input type="date" className={inputCls} value={val} min={exportInfo.earliestDate} max={exportInfo.latestDate} onChange={(e) => setVal(e.target.value)} />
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
          footer={<ModalFooter busy={capSaving} submitLabel={capSaving ? "正在保存…" : "保存"} onCancel={closeCapacity} onSubmit={confirmCapacity} />}
        >
          <div className="space-y-1 text-sm text-(--text-dim)">
            <div>容量上限：<span className="font-mono tabular-nums">{formatCapacity(view.logCapacityLimitBytes)}</span></div>
            <div>已使用容量：<span className="font-mono tabular-nums">{formatBytes(view.logUsedBytes)}</span></div>
            <div>剩余容量：<span className="font-mono tabular-nums">{formatBytes(view.logRemainingBytes)}</span></div>
          </div>
          <div className="mt-2 h-2 overflow-hidden rounded-full bg-(--hover-bg)">
            <div className="h-full bg-(--accent)" style={{ width: `${usedPct}%` }} />
          </div>
          <div className="mt-4 space-y-2">
            {CAPACITY_PRESETS.map((preset) => (
              <label key={preset.bytes} className="flex items-center gap-2 text-sm text-(--text-main)">
                <input type="radio" name="log-capacity" checked={capChoice === preset.bytes} onChange={() => setCapChoice(preset.bytes)} />
                {preset.label}
              </label>
            ))}
            <label className="flex items-center gap-2 text-sm text-(--text-main)">
              <input type="radio" name="log-capacity" checked={capChoice === "custom"} onChange={() => setCapChoice("custom")} />
              自定义
              <input
                type="number"
                min={1}
                step={1}
                className={`${inputCls} max-w-24 font-mono tabular-nums`}
                value={capCustomMB}
                onChange={(e) => { setCapCustomMB(e.target.value); setCapChoice("custom"); }}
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
