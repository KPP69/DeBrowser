import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AppWindow, CheckSquare, Pause, Play, RotateCcw, Square } from "lucide-react";
import { SyncService, type SyncCandidate, type SyncMonitor, type SyncStateView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { notifyError, notifyWarning } from "../stores/useNotificationStore";
import { useAppStore } from "../stores/useAppStore";
import { AppEvents, subscribeEvent } from "../lib/events";
import { usePageRefresh } from "../hooks/usePageRefresh";
import {
  canRunSyncAction,
  canStart,
  isSyncStopDisabled,
  phaseControls,
  refreshSelection,
  syncParticipantTone,
  syncPhaseTone,
  syncPrimaryToggleMeta,
  type SyncSelection,
} from "./syncLogic";
import {
  AlertBanner,
  Button,
  ErrorState,
  LoadingState,
  PageShell,
  StatusBadge,
  StatusDot,
  SurfaceCard,
  TONE_TEXT_CLS,
} from "../components/ui";

// 多开同步：主控/跟随实例选择、窗口排列/恢复与同步会话控制。
export default function SyncPage() {
  const appPage = useAppStore((state) => state.page);
  const [candidates, setCandidates] = useState<SyncCandidate[]>([]);
  const [state, setState] = useState<SyncStateView | null>(null);
  const [monitors, setMonitors] = useState<SyncMonitor[]>([]);
  const [monitorId, setMonitorId] = useState(0);
  const [autoArrange, setAutoArrange] = useState(true);
  const [busy, setBusy] = useState(false);
  const [starting, setStarting] = useState(false);
  const [stopping, setStopping] = useState(false);
  const inFlightRef = useRef(0);
  const startingRef = useRef(false);
  const stoppingRef = useRef(false);
  const refreshFailedRef = useRef(false);
  const refreshGuard = useRef(createSeqGuard()).current;
  const monitorsGuard = useRef(createSeqGuard()).current;
  const lastCandsRef = useRef("");
  const lastStateRef = useRef("");
  const hasStateRef = useRef(false);
  const [statusError, setStatusError] = useState<string | null>(null);
  const [monitorsError, setMonitorsError] = useState<string | null>(null);
  const [autoArrangeWarning, setAutoArrangeWarning] = useState<string | null>(null);
  const selectionRef = useRef<SyncSelection>({ masterId: "", followerIds: [] });
  const [selection, setSelectionState] = useState<SyncSelection>(selectionRef.current);
  const setSelection = (next: SyncSelection) => {
    selectionRef.current = next;
    setSelectionState(next);
  };

  const phaseCode = state?.phaseCode ?? "stopped";
  const sessionActive = state !== null && phaseCode !== "stopped";
  const controls = phaseControls(phaseCode);
  const primaryMeta = syncPrimaryToggleMeta(phaseCode, starting);

  const sortedCandidates = useMemo(() => {
    const rank = (c: SyncCandidate) => (c.cdpAvailable ? 0 : c.running ? 1 : 2);
    return [...candidates].sort((a, b) => rank(a) - rank(b));
  }, [candidates]);

  const refresh = useCallback(async () => {
    const seq = refreshGuard.next();
    try {
      const [cands, st] = await Promise.all([SyncService.GetSyncCandidates(), SyncService.GetSyncState()]);
      if (!refreshGuard.isCurrent(seq)) return;
      const list = cands ?? [];
      const nextCands = JSON.stringify(list);
      if (nextCands !== lastCandsRef.current) {
        lastCandsRef.current = nextCands;
        setCandidates(list);
      }
      const nextSt = JSON.stringify(st);
      if (nextSt !== lastStateRef.current) {
        lastStateRef.current = nextSt;
        setState(st);
      }
      hasStateRef.current = true;
      setStatusError(null);
      refreshFailedRef.current = false;
      const nextSel = refreshSelection(
        selectionRef.current,
        list.map((c) => ({ instanceId: c.instanceId, cdpAvailable: c.cdpAvailable })),
        st.phaseCode !== "stopped",
        st.masterId,
      );
      if (
        nextSel.masterId !== selectionRef.current.masterId ||
        nextSel.followerIds.length !== selectionRef.current.followerIds.length ||
        nextSel.followerIds.some((id, idx) => id !== selectionRef.current.followerIds[idx])
      ) {
        setSelection(nextSel);
      }
    } catch (err) {
      if (!refreshGuard.isCurrent(seq)) return;
      const message = errText(err);
      if (!hasStateRef.current) setStatusError(message);
      if (!refreshFailedRef.current) {
        refreshFailedRef.current = true;
        notifyError(`同步状态读取失败：${message}`);
      }
    }
  }, [refreshGuard]);

  const loadMonitors = useCallback(() => {
    const seq = monitorsGuard.next();
    SyncService.ListSyncMonitors()
      .then((ms) => {
        if (!monitorsGuard.isCurrent(seq)) return;
        const list = ms ?? [];
        setMonitors(list);
        setMonitorsError(null);
        setMonitorId((cur) => (list.some((m) => m.id === cur) ? cur : (list.find((m) => m.primary)?.id ?? list[0]?.id ?? 0)));
      })
      .catch((err: unknown) => {
        if (!monitorsGuard.isCurrent(seq)) return;
        const message = errText(err);
        setMonitorsError(message);
        notifyError(`加载显示器列表失败：${message}`);
      });
  }, [monitorsGuard]);

  useEffect(() => { loadMonitors(); }, [loadMonitors]);
  useEffect(() => () => { refreshGuard.invalidate(); monitorsGuard.invalidate(); }, [refreshGuard, monitorsGuard]);
  usePageRefresh("sync", loadMonitors);

  useEffect(() => {
    if (appPage !== "sync") return;
    void refresh();
    const unsub = subscribeEvent(AppEvents.SyncChanged, () => void refresh());
    const t = setInterval(() => void refresh(), 15000);
    return () => { unsub(); clearInterval(t); };
  }, [refresh, appPage]);

  const run = async (action: string, fn: (op: string) => Promise<unknown>, okMessage: string) => {
    if (!canRunSyncAction(action, inFlightRef.current > 0, startingRef.current, stoppingRef.current)) return;
    inFlightRef.current += 1;
    if (action === "start") {
      startingRef.current = true;
      setAutoArrangeWarning(null);
    }
    if (action === "stop") {
      stoppingRef.current = true;
      setAutoArrangeWarning(null);
    }
    await runOperation(
      {
        module: "sync",
        action,
        successMessage: okMessage,
        onStart: () => {
          setBusy(true);
          if (action === "start") setStarting(true);
          if (action === "stop") setStopping(true);
        },
        onSuccess: () => {
          // 窗口排列状态由后端 SyncStateView.hasSavedPlacements 驱动。
          if (action === "arrange") setAutoArrangeWarning(null);
        },
        onFinally: () => {
          inFlightRef.current = Math.max(0, inFlightRef.current - 1);
          if (action === "start") {
            startingRef.current = false;
            setStarting(false);
          }
          if (action === "stop") {
            stoppingRef.current = false;
            setStopping(false);
          }
          setBusy(inFlightRef.current > 0);
          void refresh();
        },
      },
      async (op) => { await fn(op); },
    );
  };

  const toggleFollower = (id: string, checked: boolean) => {
    const cur = selectionRef.current;
    setSelection({ ...cur, followerIds: checked ? [...cur.followerIds, id] : cur.followerIds.filter((f) => f !== id) });
  };

  const eligibleFollowerIds = useMemo(
    () => sortedCandidates.filter((c) => c.cdpAvailable && c.instanceId !== selection.masterId).map((c) => c.instanceId),
    [sortedCandidates, selection.masterId],
  );
  const allFollowersSelected =
    eligibleFollowerIds.length > 0 && eligibleFollowerIds.every((id) => selection.followerIds.includes(id));

  const toggleAllFollowers = () => {
    const cur = selectionRef.current;
    if (allFollowersSelected) {
      setSelection({ ...cur, followerIds: [] });
    } else {
      setSelection({ ...cur, followerIds: [...eligibleFollowerIds] });
    }
  };

  const arrangeIds = [...(selection.masterId ? [selection.masterId] : []), ...selection.followerIds];
  const hasValidMonitor = monitors.length > 0 && monitors.some((m) => m.id === monitorId);
  const hasSavedPlacements = Boolean(state?.hasSavedPlacements);

  const handleStartSync = () => {
    void run(
      "start",
      async (op) => {
        if (autoArrange && hasValidMonitor && arrangeIds.length > 0) {
          try {
            await SyncService.ArrangeSyncWindows(op, arrangeIds, monitorId);
          } catch (err) {
            const msg = `自动排列窗口失败，将继续开始同步：${errText(err)}`;
            setAutoArrangeWarning(msg);
            notifyWarning(msg);
          }
        }
        const cur = selectionRef.current;
        await SyncService.StartSync(op, cur.masterId, cur.followerIds);
      },
      "同步已开始",
    );
  };

  return (
    <PageShell variant="standard">
      <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2">
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          {!primaryMeta.isStop ? (
            <Button
              variant="primary"
              size="md"
              disabled={busy || !controls.start || !canStart(selection)}
              onClick={handleStartSync}
            >
              <Play size={14} /> {primaryMeta.label}
            </Button>
          ) : (
            <Button
              variant="soft-danger"
              size="md"
              disabled={isSyncStopDisabled(busy, starting, stopping, controls.stop)}
              onClick={() => void run("stop", (op) => SyncService.StopSync(op), "同步已停止")}
            >
              <Square size={14} /> {primaryMeta.label}
            </Button>
          )}
          {phaseCode === "running" && (
            <Button
              variant="secondary"
              size="md"
              disabled={busy || !controls.pause}
              onClick={() => void run("pause", (op) => SyncService.PauseSync(op), "同步已暂停")}
            >
              <Pause size={14} /> 暂停
            </Button>
          )}
          {phaseCode === "paused" && (
            <Button
              variant="soft-accent"
              size="md"
              disabled={busy || !controls.resume}
              onClick={() => void run("resume", (op) => SyncService.ResumeSync(op), "同步已恢复")}
            >
              <Play size={14} /> 恢复
            </Button>
          )}
        </div>
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          <Button
            variant="secondary"
            size="md"
            disabled={busy || arrangeIds.length === 0 || !hasValidMonitor}
            onClick={() => void run("arrange", (op) => SyncService.ArrangeSyncWindows(op, arrangeIds, monitorId), "窗口已排列")}
          >
            <AppWindow size={14} /> 排列窗口
          </Button>
          <Button
            variant="secondary"
            size="md"
            disabled={busy || !hasSavedPlacements}
            onClick={() => void run("restore", (op) => SyncService.RestoreSyncWindows(op), "窗口已恢复")}
          >
            <RotateCcw size={14} /> 恢复窗口
          </Button>
          <button
            type="button"
            role="switch"
            aria-checked={autoArrange}
            disabled={sessionActive || starting || busy}
            onClick={() => setAutoArrange((v) => !v)}
            className="inline-flex h-9 items-center gap-2 rounded-md border border-(--border) bg-(--panel-bg) px-2.5 text-xs text-(--text-main) transition enabled:hover:bg-(--hover-bg) disabled:cursor-not-allowed disabled:opacity-40"
          >
            <span
              aria-hidden="true"
              className={`relative inline-flex h-4 w-7 shrink-0 items-center rounded-full transition-colors ${
                autoArrange ? "bg-(--accent)" : "bg-(--border-strong)"
              }`}
            >
              <span
                className={`inline-block h-3 w-3 rounded-full bg-(--panel-bg) transition-transform ${
                  autoArrange ? "translate-x-3.5" : "translate-x-0.5"
                }`}
              />
            </span>
            <span>开始时自动排列窗口</span>
          </button>
        </div>
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          <select
            aria-label="选择目标显示器"
            className="h-9 rounded-md border border-(--border-strong) bg-(--panel-bg) px-2 text-sm text-(--text-main)"
            disabled={busy || monitors.length === 0}
            value={monitorId}
            onChange={(e) => setMonitorId(Number(e.target.value))}
          >
            {monitors.length === 0 ? (
              <option value={0} disabled>暂无可用显示器</option>
            ) : (
              monitors.map((m) => <option key={m.id} value={m.id}>{m.label}</option>)
            )}
          </select>
          {monitorsError && monitors.length === 0 && (
            <>
              <span className="text-sm text-(--danger)">显示器列表读取失败：{monitorsError}</span>
              <Button variant="secondary" size="md" onClick={loadMonitors}>重新加载</Button>
            </>
          )}
        </div>
      </div>

      <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto">
        {state === null && statusError && (
          <SurfaceCard>
            <ErrorState message={`同步状态读取失败：${statusError}`} onRetry={() => void refresh()} />
          </SurfaceCard>
        )}
        {state === null && !statusError && <LoadingState label="正在加载同步状态…" />}

        {state !== null && phaseCode === "paused" && state.pauseReason && (
          <AlertBanner tone="warn">同步已暂停：{state.pauseReason}</AlertBanner>
        )}
        {state !== null && phaseCode === "stopped" && state.lastStopReason && (
          <AlertBanner tone="danger">上次同步已中断：{state.lastStopReason}</AlertBanner>
        )}
        {state !== null && sessionActive && state.mirrorWarning && (
          <AlertBanner tone="warn">{state.mirrorWarning}</AlertBanner>
        )}
        {autoArrangeWarning && (
          <AlertBanner tone="warn">{autoArrangeWarning}</AlertBanner>
        )}

        {state !== null && (
        <SurfaceCard>
          <div className="mb-3 flex items-center justify-between gap-2">
            <h2 className="text-sm font-medium text-(--text-main)">同步控制</h2>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                size="sm"
                disabled={sessionActive || starting || busy || eligibleFollowerIds.length === 0}
                onClick={toggleAllFollowers}
              >
                <CheckSquare size={13} />
                {allFollowersSelected ? "取消全选跟随" : "全选跟随"}
              </Button>
              <StatusBadge live tone={syncPhaseTone(phaseCode, starting)} label={starting ? "启动中" : (state?.phase ?? "已停止")} />
            </div>
          </div>
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left text-(--text-faint)">
                <th className="py-1 pr-2 font-normal">实例</th>
                <th className="py-1 pr-2 font-normal">内核</th>
                <th className="py-1 pr-2 font-normal">主控</th>
                <th className="py-1 pr-2 font-normal">跟随</th>
                <th className="py-1 font-normal">同步状态</th>
              </tr>
            </thead>
            <tbody>
              {sortedCandidates.map((c) => {
                const participant = state?.participants?.find((p) => p.instanceId === c.instanceId);
                const statusText = participant
                  ? participant.status + (participant.reason ? `（${participant.reason}）` : "")
                  : c.cdpAvailable ? "可同步" : c.reason;
                const tone = syncParticipantTone(participant?.status ?? null, c.cdpAvailable);
                return (
                  <tr key={c.instanceId} className="border-t border-(--border)">
                    <td className="py-1.5 pr-2 text-(--text-main)">{c.name}</td>
                    <td className="py-1.5 pr-2 text-(--text-dim)">{c.kernelName || "—"}</td>
                    <td className="py-1.5 pr-2">
                      <input
                        type="radio"
                        name="sync-master"
                        aria-label={`设 ${c.name} 为主控`}
                        disabled={sessionActive || starting || busy || !c.cdpAvailable}
                        checked={selection.masterId === c.instanceId}
                        onChange={() => setSelection({ masterId: c.instanceId, followerIds: selectionRef.current.followerIds.filter((f) => f !== c.instanceId) })}
                      />
                    </td>
                    <td className="py-1.5 pr-2">
                      <input
                        type="checkbox"
                        aria-label={`设 ${c.name} 为跟随`}
                        disabled={sessionActive || starting || busy || !c.cdpAvailable || selection.masterId === c.instanceId}
                        checked={selection.followerIds.includes(c.instanceId)}
                        onChange={(e) => toggleFollower(c.instanceId, e.target.checked)}
                      />
                    </td>
                    <td className="py-1.5">
                      <span className={`inline-flex items-center gap-1.5 text-xs ${TONE_TEXT_CLS[tone]}`}>
                        <StatusDot tone={tone} />
                        {statusText}
                      </span>
                    </td>
                  </tr>
                );
              })}
              {sortedCandidates.length === 0 && state !== null && (
                <tr>
                  <td colSpan={5} className="py-3 text-(--text-faint)">尚无浏览器实例。请先在「浏览器实例」中创建并启动实例。</td>
                </tr>
              )}
            </tbody>
          </table>
        </SurfaceCard>
        )}

        <SurfaceCard className="text-sm leading-relaxed text-(--text-dim)">
          <h2 className="mb-2 text-sm font-medium text-(--text-main)">使用说明</h2>
          <ul className="list-disc space-y-1 pl-5">
            <li>选一个主控，勾选跟随实例（可一键「全选跟随」）</li>
            <li>默认开启「开始时自动排列窗口」，点击「开始同步」即可自动平铺并启动同步</li>
            <li>同步期间窗口重叠，同步暂停，再点「排列窗口」即可恢复</li>
          </ul>
        </SurfaceCard>
      </div>
    </PageShell>
  );
}
