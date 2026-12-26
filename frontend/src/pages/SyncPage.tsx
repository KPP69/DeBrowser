import { useCallback, useEffect, useRef, useState } from "react";
import { AppWindow, Pause, Play, RotateCcw, Square } from "lucide-react";
import { SyncService, type SyncCandidate, type SyncMonitor, type SyncStateView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { runOperation } from "../lib/operations";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";
import { notifyError } from "../stores/useNotificationStore";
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
  const [busy, setBusy] = useState(false);
  const [starting, setStarting] = useState(false);
  const [stopping, setStopping] = useState(false);
  const inFlightRef = useRef(0);
  const refreshFailedRef = useRef(false);
  const refreshGuard = useRef(createSeqGuard()).current;
  const monitorsGuard = useRef(createSeqGuard()).current;
  const lastCandsRef = useRef("");
  const lastStateRef = useRef("");
  const hasStateRef = useRef(false);
  const [statusError, setStatusError] = useState<string | null>(null);
  const [monitorsError, setMonitorsError] = useState<string | null>(null);
  const selectionRef = useRef<SyncSelection>({ masterId: "", followerIds: [] });
  const [selection, setSelectionState] = useState<SyncSelection>(selectionRef.current);
  const setSelection = (next: SyncSelection) => {
    selectionRef.current = next;
    setSelectionState(next);
  };

  const phaseCode = state?.phaseCode ?? "stopped";
  const sessionActive = state !== null && phaseCode !== "stopped";
  const hasSavedPlacements = state?.hasSavedPlacements ?? false;
  const controls = phaseControls(phaseCode);
  const primaryMeta = syncPrimaryToggleMeta(phaseCode, starting);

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
      const sessionFollowers = (st.participants ?? [])
        .filter((p) => p.role === "follower")
        .map((p) => p.instanceId);
      const nextSel = refreshSelection(
        selectionRef.current,
        list.map((c) => ({ instanceId: c.instanceId, cdpAvailable: c.cdpAvailable })),
        st.phaseCode !== "stopped",
        st.masterId,
        sessionFollowers,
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
  usePageRefresh("sync", loadMonitors);

  useEffect(() => {
    if (appPage !== "sync") return;
    void refresh();
    const unsub = subscribeEvent(AppEvents.SyncChanged, () => void refresh());
    const t = setInterval(() => void refresh(), 15000);
    return () => { unsub(); clearInterval(t); };
  }, [refresh, appPage]);

  const run = async (action: string, fn: (op: string) => Promise<unknown>, okMessage: string) => {
    if (!canRunSyncAction(action, busy, starting, stopping)) return;
    await runOperation(
      {
        module: "sync",
        action,
        successMessage: okMessage,
        onStart: () => {
          inFlightRef.current += 1;
          setBusy(true);
          if (action === "start") setStarting(true);
          if (action === "stop") setStopping(true);
        },
        onFinally: () => {
          inFlightRef.current = Math.max(0, inFlightRef.current - 1);
          if (action === "start") setStarting(false);
          if (action === "stop") setStopping(false);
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

  const arrangeIds = [...(selection.masterId ? [selection.masterId] : []), ...selection.followerIds];

  return (
    <PageShell variant="standard">
      <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2">
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          {!primaryMeta.isStop ? (
            <Button
              variant="primary"
              size="md"
              disabled={busy || !controls.start || !canStart(selection)}
              onClick={() => void run("start", (op) => SyncService.StartSync(op, selection.masterId, selection.followerIds), "同步已开始")}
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
            disabled={busy || arrangeIds.length === 0}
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
        </div>
        <div className="flex shrink-0 flex-nowrap items-center gap-2">
          <select
            className="h-9 rounded-md border border-(--border-strong) bg-(--panel-bg) px-2 text-sm text-(--text-main)"
            value={monitorId}
            onChange={(e) => setMonitorId(Number(e.target.value))}
          >
            {monitors.map((m) => <option key={m.id} value={m.id}>{m.label}</option>)}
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

        {state !== null && (
          <SurfaceCard>
            <div className="mb-3 flex items-center justify-between gap-2">
              <h2 className="text-sm font-medium text-(--text-main)">同步控制</h2>
              <StatusBadge live tone={syncPhaseTone(phaseCode, starting)} label={starting ? "启动中" : (state.phase ?? "已停止")} />
            </div>
            {phaseCode === "paused" && state.pauseReason && (
              <div className="mb-3 rounded-md border border-[color-mix(in_srgb,var(--warn)_35%,transparent)] bg-(--warn-bg) px-3 py-2 text-xs text-(--warn)">
                暂停原因：{state.pauseReason}
              </div>
            )}
            {phaseCode === "stopped" && state.lastStopReason && (
              <div className="mb-3 rounded-md border border-(--border-strong) bg-(--hover-bg) px-3 py-2 text-xs text-(--text-dim)">
                上次同步已自动停止：{state.lastStopReason}
              </div>
            )}
            {state.mirrorWarning && (
              <div className="mb-3 rounded-md border border-[color-mix(in_srgb,var(--warn)_35%,transparent)] bg-(--warn-bg) px-3 py-2 text-xs text-(--warn)">
                同步提示：{state.mirrorWarning}
              </div>
            )}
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
                {candidates.map((c) => {
                  const participant = state.participants?.find((p) => p.instanceId === c.instanceId);
                  const statusText = participant
                    ? participant.status + (participant.reason ? `（${participant.reason}）` : "")
                    : c.cdpAvailable ? "可同步" : c.reason;
                  const tone = syncParticipantTone(participant?.status ?? null, c.cdpAvailable);
                  return (
                    <tr key={c.instanceId} className="border-t border-(--border)">
                      <td className="py-1.5 pr-2 text-(--text-main)">{c.name}</td>
                      <td className="py-1.5 pr-2 text-(--text-dim)">{c.kernelName || "—"}</td>
                      <td className="pr-2">
                        <label className="flex cursor-pointer items-center py-1.5">
                          <input
                            type="radio"
                            name="sync-master"
                            aria-label={`设 ${c.name} 为主控`}
                            disabled={sessionActive || !c.cdpAvailable}
                            checked={selection.masterId === c.instanceId}
                            onChange={() => setSelection({ masterId: c.instanceId, followerIds: selectionRef.current.followerIds.filter((f) => f !== c.instanceId) })}
                          />
                        </label>
                      </td>
                      <td className="pr-2">
                        <label className="flex cursor-pointer items-center py-1.5">
                          <input
                            type="checkbox"
                            aria-label={`勾选 ${c.name} 为跟随`}
                            disabled={sessionActive || !c.cdpAvailable || selection.masterId === c.instanceId}
                            checked={selection.followerIds.includes(c.instanceId)}
                            onChange={(e) => toggleFollower(c.instanceId, e.target.checked)}
                          />
                        </label>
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
                {candidates.length === 0 && (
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
            <li>选一个主控，勾选跟随实例</li>
            <li>先点「排列窗口」，后点「开始同步」</li>
            <li>同步期间可在「排列窗口」和「恢复窗口」之间切换布局；出现浏览器弹窗或主窗口标签异常时，同步会自动暂停</li>
          </ul>
        </SurfaceCard>
      </div>
    </PageShell>
  );
}
