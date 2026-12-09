// Pure selection/state logic for the sync page, kept apart
// from the component so it is unit-testable.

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
// never its own follower, and a running session's selection
// is left untouched (the session owns it).
export function refreshSelection(
  prev: SyncSelection,
  candidates: SyncCandidateLike[],
  sessionActive: boolean,
  sessionMasterId: string,
): SyncSelection {
  if (sessionActive) {
    return {
      masterId: sessionMasterId,
      followerIds: prev.followerIds.filter((id) => id !== sessionMasterId),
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
