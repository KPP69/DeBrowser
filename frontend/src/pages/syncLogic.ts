// Pure selection/state logic for the sync page, kept apart
// from the component so it is unit-testable.
import type { StatusTone } from "../components/ui/StatusBadge";

export interface SyncCandidateLike {
  instanceId: string;
  cdpAvailable: boolean;
}

export interface SyncSelection {
  masterId: string;
  followerIds: string[];
}

// refreshSelection reconciles the user's selection with the
// latest candidate list after a poll: entries whose instance
// vanished or lost sync capability are dropped, the master is
// never its own follower, and when a session is active its
// master/followers come from the active session participants.
export function refreshSelection(
  prev: SyncSelection,
  candidates: SyncCandidateLike[],
  sessionActive: boolean,
  sessionMasterId: string,
  sessionFollowerIds?: readonly string[],
): SyncSelection {
  if (sessionActive) {
    const followers = sessionFollowerIds ?? prev.followerIds;
    return {
      masterId: sessionMasterId,
      followerIds: followers.filter((id) => id !== sessionMasterId),
    };
  }
  const capable = new Set(
    candidates.filter((c) => c.cdpAvailable).map((c) => c.instanceId),
  );
  const masterId = capable.has(prev.masterId) ? prev.masterId : "";
  const followerIds = prev.followerIds.filter(
    (id) => capable.has(id) && id !== masterId,
  );
  return { masterId, followerIds };
}

// canStart reports whether the current selection can start a
// session: one master, at least one follower, all capable.
export function canStart(sel: SyncSelection): boolean {
  return sel.masterId !== "" && sel.followerIds.length > 0;
}

// phaseControls maps the session phaseCode to which control
// buttons are enabled.
export function phaseControls(phaseCode: string): {
  start: boolean;
  pause: boolean;
  resume: boolean;
  stop: boolean;
} {
  switch (phaseCode) {
    case "running":
      return { start: false, pause: true, resume: false, stop: true };
    case "paused":
      return { start: false, pause: false, resume: true, stop: true };
    case "starting":
    case "stopping":
      return { start: false, pause: false, resume: false, stop: false };
    default: // stopped
      return { start: true, pause: false, resume: false, stop: false };
  }
}

// canRunSyncAction reports whether an action can start given current
// in-flight flags: StopSync is allowed once while StartSync is in flight.
export function canRunSyncAction(
  action: string,
  busy: boolean,
  starting: boolean,
  stopping: boolean,
): boolean {
  if (!busy) return true;
  return action === "stop" && starting && !stopping;
}

// isSyncStopDisabled reports whether the Stop button should be disabled.
export function isSyncStopDisabled(
  busy: boolean,
  starting: boolean,
  stopping: boolean,
  controlStop: boolean,
): boolean {
  return (busy && (!starting || stopping)) || (!controlStop && !starting);
}

// syncPrimaryToggleMeta maps the current session phase + local starting flag
// to the mutually exclusive in-place primary toggle button state.
export function syncPrimaryToggleMeta(
  phaseCode: string,
  starting: boolean,
): { isStop: boolean; label: string } {
  if (starting || phaseCode === "starting") {
    return { isStop: true, label: "取消启动" };
  }
  if (phaseCode === "running" || phaseCode === "paused" || phaseCode === "stopping") {
    return { isStop: true, label: "停止同步" };
  }
  return { isStop: false, label: "开始同步" };
}

// syncPhaseTone maps the session phase to a unified StatusTone.
export function syncPhaseTone(phaseCode: string, starting: boolean): StatusTone {
  if (starting || phaseCode === "starting" || phaseCode === "stopping") {
    return "accent";
  }
  if (phaseCode === "running") return "ok";
  if (phaseCode === "paused") return "warn";
  return "neutral";
}

// syncParticipantTone maps each row's sync participant status or readiness
// to a unified StatusTone.
export function syncParticipantTone(
  status: string | null,
  cdpAvailable: boolean,
): StatusTone {
  if (status) {
    if (
      status.includes("异常") ||
      status.includes("失败") ||
      status.includes("断开") ||
      status.includes("错误")
    ) {
      return "danger";
    }
    if (status.includes("暂停")) return "warn";
    if (status.includes("同步中") || status.includes("运行")) return "ok";
    return "neutral";
  }
  return cdpAvailable ? "accent" : "neutral";
}
