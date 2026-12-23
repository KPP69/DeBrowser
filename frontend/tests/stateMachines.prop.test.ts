import { isCoreStarting, coreToggleMeta, isCoreToggleDisabled, describeCoreStatus, coreStatusTone } from "../src/pages/proxyLogic.ts";
import { checkSelectedSyncInstances } from "../src/pages/bookmarksLogic.ts";
import test from "node:test";
import assert from "node:assert/strict";
import { createLayerStack, createSeqGuard } from "../src/lib/seqGuard.ts";
import {
  MAX_NOTIFICATIONS,
  MAX_VISIBLE_TOASTS,
  type NotificationKind,
} from "../src/lib/notifications.ts";
import { useNotificationStore, type UnreadSeverity } from "../src/stores/useNotificationStore.ts";
import {
  canRunSyncAction,
  isSyncStopDisabled,
  phaseControls,
  refreshSelection,
  syncPrimaryToggleMeta,
  type SyncCandidateLike,
} from "../src/pages/syncLogic.ts";
import {
  planBatch,
  summarizeBatchSelection,
  type BatchCandidate,
} from "../src/pages/instancesLogic.ts";

function mulberry32(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const SEEDS = [0xde0071, 0xde0072, 0xde0073, 0xde0074];

test("Modal/TopLayer stack state machine: LIFO top-only Esc close and clean unmount across 250+ ops per seed", () => {
  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    const stack = createLayerStack();
    const refStack: { id: number }[] = [];
    const closed: { id: number }[] = [];
    let nextId = 1;

    const assertInvariants = (step: number) => {
      assert.equal(stack.size(), refStack.length, `seed=${seed} step=${step}: size mismatch`);
      let topCount = 0;
      for (let i = 0; i < refStack.length; i++) {
        const expectedTop = i === refStack.length - 1;
        const actualTop = stack.isTop(refStack[i]);
        assert.equal(actualTop, expectedTop, `seed=${seed} step=${step}: isTop mismatch at index ${i}`);
        if (actualTop) topCount++;
      }
      assert.equal(topCount, refStack.length > 0 ? 1 : 0, `seed=${seed} step=${step}: top count`);
      for (const c of closed.slice(-10)) {
        assert.equal(stack.isTop(c), false, `seed=${seed} step=${step}: closed layer reported top`);
      }
    };

    for (let step = 0; step < 250; step++) {
      const r = rand();
      if (r < 0.42 || refStack.length === 0) {
        // Open new layer
        const layer = { id: nextId++ };
        stack.push(layer);
        refStack.push(layer);
      } else if (r < 0.78) {
        // Esc press: only the single top layer reacts and closes
        const responders = refStack.filter((l) => stack.isTop(l));
        assert.equal(responders.length, 1, `seed=${seed} step=${step}: Esc must wake exactly 1 layer`);
        const top = responders[0];
        assert.equal(top, refStack[refStack.length - 1]);
        stack.remove(top);
        refStack.pop();
        closed.push(top);
      } else if (r < 0.94) {
        // Out-of-order unmount (e.g. lower dialog unmounted programmatically)
        const idx = Math.floor(rand() * refStack.length);
        const [removed] = refStack.splice(idx, 1);
        stack.remove(removed);
        closed.push(removed);
      } else if (closed.length > 0) {
        // Idempotent duplicate remove on already-closed layer must not disturb stack
        const stale = closed[Math.floor(rand() * closed.length)];
        stack.remove(stale);
      }
      assertInvariants(step);
    }

    // Clean unmount of all remaining layers in random order
    while (refStack.length > 0) {
      const idx = Math.floor(rand() * refStack.length);
      const [removed] = refStack.splice(idx, 1);
      stack.remove(removed);
      closed.push(removed);
      assertInvariants(999);
    }
    assert.equal(stack.size(), 0);
  }
});

test("Notification center (<=80) & Toast queue (<=3) state machine across 350+ random ops per seed", () => {
  const kinds: NotificationKind[] = ["info", "success", "warning", "error"];

  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    useNotificationStore.getState().clearAll();

    let refCenterIds: number[] = [];
    let refToastIds: number[] = [];

    for (let step = 0; step < 350; step++) {
      const r = rand();
      const store = useNotificationStore.getState();

      if (r < 0.62) {
        // Publish notification (important or normal)
        const kind = kinds[Math.floor(rand() * kinds.length)];
        const important = rand() < 0.45;
        store.notify({ kind, summary: `msg-${seed}-${step}`, important });
        const after = useNotificationStore.getState();
        const newest = after.notifications[after.notifications.length - 1];
        assert.ok(newest);
        refCenterIds = [...refCenterIds, newest.id].slice(-MAX_NOTIFICATIONS);
        if (important) {
          refToastIds = [...refToastIds, newest.id].slice(-MAX_VISIBLE_TOASTS);
          // Same entity reference shared between center and toast queue
          assert.equal(after.toasts[after.toasts.length - 1], newest);
        }
      } else if (r < 0.88 && refToastIds.length > 0) {
        // Toast expiry (oldest) or manual dismissal (random active toast)
        const idx = rand() < 0.5 ? 0 : Math.floor(rand() * refToastIds.length);
        const targetId = refToastIds[idx];
        const centerBefore = [...store.notifications];
        store.dismissToast(targetId);
        refToastIds = refToastIds.filter((id) => id !== targetId);
        // Dismissing a toast must NEVER alter notification center history
        assert.deepEqual(
          useNotificationStore.getState().notifications.map((n) => n.id),
          centerBefore.map((n) => n.id),
        );
      } else if (r < 0.94) {
        // Dismissing an unknown/already-expired toast ID is a safe no-op
        store.dismissToast(-999 - step);
      } else {
        // Clear all
        store.clearAll();
        refCenterIds = [];
        refToastIds = [];
      }

      const snap = useNotificationStore.getState();
      assert.ok(snap.notifications.length <= MAX_NOTIFICATIONS, `seed=${seed} step=${step}: center cap exceeded`);
      assert.ok(snap.toasts.length <= MAX_VISIBLE_TOASTS, `seed=${seed} step=${step}: toast cap exceeded`);
      assert.deepEqual(snap.notifications.map((n) => n.id), refCenterIds, `seed=${seed} step=${step}: center order mismatch`);
      assert.deepEqual(snap.toasts.map((t) => t.id), refToastIds, `seed=${seed} step=${step}: toast order mismatch`);
      for (let i = 1; i < snap.notifications.length; i++) {
        assert.ok(snap.notifications[i].id > snap.notifications[i - 1].id, "center IDs must be strictly increasing");
      }
      for (const toast of snap.toasts) {
        assert.equal(toast.important, true, "only important notifications may appear in toasts");
      }
    }
  }
  useNotificationStore.getState().clearAll();
});

test("Out-of-order async sequence guard state machine: stale responses never overwrite newer state across 250+ ops per seed", () => {
  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    const guard = createSeqGuard();
    const inFlight: { seq: number; value: string }[] = [];
    let latestIssuedSeq = 0;
    let invalidated = false;
    let committedSeq = 0;
    let committedValue = "";

    for (let step = 0; step < 250; step++) {
      const r = rand();
      if (r < 0.45 || inFlight.length === 0) {
        // Fire a new concurrent request
        const seq = guard.next();
        assert.ok(seq > latestIssuedSeq, "sequence numbers must strictly increase");
        latestIssuedSeq = seq;
        invalidated = false;
        inFlight.push({ seq, value: `resp-${seed}-${step}-${seq}` });
      } else if (r < 0.88) {
        // Resolve a random in-flight request out-of-order
        const idx = Math.floor(rand() * inFlight.length);
        const [req] = inFlight.splice(idx, 1);
        const accepted = guard.isCurrent(req.seq);
        const shouldAccept: boolean = !invalidated && req.seq === latestIssuedSeq;
        assert.equal(accepted, shouldAccept, `seed=${seed} step=${step}: stale/current decision mismatch`);
        if (accepted) {
          assert.ok(req.seq > committedSeq, "accepted response must never regress committed sequence");
          committedSeq = req.seq;
          committedValue = req.value;
        }
      } else {
        // Invalidate (e.g. dialog close / tab switch / unmount)
        guard.invalidate();
        invalidated = true;
      }

      // Verify committed state never regressed
      if (committedSeq > 0) {
        assert.ok(committedValue.endsWith(`-${committedSeq}`));
      }
    }

    // Invalidate and flush all remaining in-flight requests: NONE may be accepted
    guard.invalidate();
    while (inFlight.length > 0) {
      const [req] = inFlight.splice(Math.floor(rand() * inFlight.length), 1);
      assert.equal(guard.isCurrent(req.seq), false, "post-invalidate response must always be rejected");
    }
  }
});

test("useInstancesData 4-domain guard state machine: loading never sticks true and browsersLoaded/proxyNodes never starve across 250+ ops per seed", () => {
  type Domain = "instances" | "browsers" | "nodes" | "bindings";
  interface PendingReq {
    domain: Domain;
    seq: number;
    generation: number;
    ok: boolean;
  }

  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    const guards: Record<Domain, ReturnType<typeof createSeqGuard>> = {
      instances: createSeqGuard(),
      browsers: createSeqGuard(),
      nodes: createSeqGuard(),
      bindings: createSeqGuard(),
    };
    let loading = true;
    let browsersLoaded = false;
    let committed: Record<Domain, number> = { instances: 0, browsers: 0, nodes: 0, bindings: 0 };
    let pending: PendingReq[] = [];
    let gen = 0;
    let latestBrowsersOkAfterInitial = false;

    const fireLoadAll = (initial: boolean) => {
      if (initial) {
        browsersLoaded = false;
        loading = true;
        latestBrowsersOkAfterInitial = false;
      }
      gen++;
      pending.push({ domain: "instances", seq: guards.instances.next(), generation: gen, ok: rand() < 0.85 });
      const bOk = rand() < 0.85;
      latestBrowsersOkAfterInitial = bOk;
      pending.push({ domain: "browsers", seq: guards.browsers.next(), generation: gen, ok: bOk });
      pending.push({ domain: "nodes", seq: guards.nodes.next(), generation: gen, ok: rand() < 0.9 });
      pending.push({ domain: "bindings", seq: guards.bindings.next(), generation: gen, ok: rand() < 0.9 });
    };

    const fireRefreshInstances = () => {
      gen++;
      pending.push({ domain: "instances", seq: guards.instances.next(), generation: gen, ok: rand() < 0.85 });
      pending.push({ domain: "bindings", seq: guards.bindings.next(), generation: gen, ok: rand() < 0.9 });
    };

    const settle = (req: PendingReq) => {
      const g = guards[req.domain];
      if (!g.isCurrent(req.seq)) return;
      if (req.domain === "instances") {
        loading = false;
      }
      if (!req.ok) return;
      assert.ok(req.seq > committed[req.domain], `seed=${seed}: stale overwrite on ${req.domain}`);
      committed[req.domain] = req.seq;
      if (req.domain === "browsers") browsersLoaded = true;
    };

    // Always begin with initial loadAll(true)
    fireLoadAll(true);

    for (let step = 0; step < 250; step++) {
      const r = rand();
      if (r < 0.12) fireLoadAll(true);
      else if (r < 0.25) fireLoadAll(false);
      else if (r < 0.50) fireRefreshInstances();
      else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        settle(req);
      }
    }

    // Drain all remaining in-flight requests in random order
    while (pending.length > 0) {
      const idx = Math.floor(rand() * pending.length);
      const [req] = pending.splice(idx, 1);
      settle(req);
    }

    assert.equal(loading, false, `seed=${seed}: loading must ALWAYS be false once all requests settle`);
    if (latestBrowsersOkAfterInitial) {
      assert.equal(browsersLoaded, true, `seed=${seed}: browsersLoaded must be true when latest ListBrowsers succeeded`);
    }
  }
});

test("Notification unreadCount / unreadSeverity monotonic consistency across arbitrary op sequences", () => {
  const kinds: NotificationKind[] = ["info", "success", "warning", "error"];
  const rank = (s: UnreadSeverity | null): number =>
    s === "error" ? 3 : s === "warning" ? 2 : s === "info" ? 1 : 0;
  const toSeverity = (k: NotificationKind): UnreadSeverity =>
    k === "error" ? "error" : k === "warning" ? "warning" : "info";

  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    useNotificationStore.getState().clearAll();
    useNotificationStore.getState().setCenterOpen(false);

    let refOpen = false;
    let refUnread = 0;
    let refSeverity: UnreadSeverity | null = null;

    for (let step = 0; step < 300; step++) {
      const r = rand();
      const store = useNotificationStore.getState();

      if (r < 0.55) {
        const kind = kinds[Math.floor(rand() * kinds.length)];
        const important = rand() < 0.5;
        const prevUnread = store.unreadCount;
        const prevSeverity = store.unreadSeverity;

        store.notify({ kind, summary: `unread-${seed}-${step}`, important });

        if (!refOpen) {
          refUnread = Math.min(refUnread + 1, MAX_NOTIFICATIONS);
          const inc = toSeverity(kind);
          if (rank(inc) > rank(refSeverity)) refSeverity = inc;
        }
        const after = useNotificationStore.getState();
        // Monotonic while center remains closed
        if (!refOpen) {
          assert.ok(after.unreadCount >= prevUnread, `seed=${seed} step=${step}: unreadCount must be monotonic`);
          assert.ok(rank(after.unreadSeverity) >= rank(prevSeverity), `seed=${seed} step=${step}: unreadSeverity must be monotonic`);
        }
      } else if (r < 0.72 && store.toasts.length > 0) {
        // Dismissing a top-bar toast must NEVER clear unreadCount or unreadSeverity
        const target = store.toasts[Math.floor(rand() * store.toasts.length)];
        store.dismissToast(target.id);
      } else if (r < 0.86) {
        // Toggle notification center open/closed
        refOpen = !refOpen;
        store.setCenterOpen(refOpen);
        if (refOpen) {
          refUnread = 0;
          refSeverity = null;
        }
      } else {
        // Clear all notifications resets unread state to zero
        store.clearAll();
        refUnread = 0;
        refSeverity = null;
      }

      const cur = useNotificationStore.getState();
      assert.equal(cur.unreadCount, refUnread, `seed=${seed} step=${step}: unreadCount mismatch`);
      assert.equal(cur.unreadSeverity, refSeverity, `seed=${seed} step=${step}: unreadSeverity mismatch`);
      if (cur.unreadCount === 0) {
        assert.equal(cur.unreadSeverity, null, `seed=${seed} step=${step}: zero unread must have null severity`);
      } else {
        assert.notEqual(cur.unreadSeverity, null, `seed=${seed} step=${step}: non-zero unread must have severity`);
      }
    }

    useNotificationStore.getState().clearAll();
    useNotificationStore.getState().setCenterOpen(false);
  }
});

test("Sync page primary/secondary controls are strictly mutually exclusive across all phaseCodes", () => {
  const phaseCodes = ["stopped", "starting", "running", "paused", "stopping", "", "unknown", "error"];

  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    for (let step = 0; step < 200; step++) {
      const phaseCode =
        step < phaseCodes.length * 2
          ? phaseCodes[Math.floor(step / 2)]
          : phaseCodes[Math.floor(rand() * phaseCodes.length)];
      const starting = step < phaseCodes.length * 2 ? step % 2 === 1 : rand() < 0.5;

      const controls = phaseControls(phaseCode);
      const primary = syncPrimaryToggleMeta(phaseCode, starting);

      // 1. Primary toggle strictly chooses between 开始同步 vs 停止同步/取消启动
      if (primary.isStop) {
        assert.ok(
          primary.label === "停止同步" || primary.label === "取消启动",
          `seed=${seed} phase=${phaseCode} starting=${starting}: unexpected stop label ${primary.label}`,
        );
      } else {
        assert.equal(primary.label, "开始同步");
      }

      // 2. start and stop controls can NEVER both be enabled
      assert.equal(
        controls.start && controls.stop,
        false,
        `seed=${seed} phase=${phaseCode}: start and stop must be mutually exclusive`,
      );

      // 3. pause and resume controls can NEVER both be enabled
      assert.equal(
        controls.pause && controls.resume,
        false,
        `seed=${seed} phase=${phaseCode}: pause and resume must be mutually exclusive`,
      );

      // 4. When start is enabled, neither pause nor resume may be enabled
      if (controls.start) {
        assert.equal(controls.pause, false);
        assert.equal(controls.resume, false);
      }

      // 5. Whenever controls.start is true and not locally starting, primary must be start (not stop)
      if (controls.start && !starting) {
        assert.equal(primary.isStop, false);
      }
      // 6. Whenever controls.stop is true or starting is true, primary must be stop
      if (controls.stop || starting) {
        assert.equal(primary.isStop, true);
      }

      // 7. canRunSyncAction / isSyncStopDisabled agreement across busy/starting/stopping
      for (const busy of [false, true]) {
        for (const stopping of [false, true]) {
          const stopAllowed = canRunSyncAction("stop", busy, starting, stopping);
          const stopDisabled = isSyncStopDisabled(busy, starting, stopping, controls.stop);
          if (controls.stop || starting) {
            assert.equal(
              stopDisabled,
              !stopAllowed,
              `seed=${seed} phase=${phaseCode} busy=${busy} starting=${starting} stopping=${stopping}: stopDisabled must mirror !canRunSyncAction("stop")`,
            );
          } else {
            assert.equal(stopDisabled, true);
          }
          for (const other of ["start", "pause", "resume"]) {
            assert.equal(canRunSyncAction(other, busy, starting, stopping), !busy);
          }
        }
      }
    }
  }
});

test("refreshSelection never produces master-as-follower or incapable selections across random polls", () => {
  for (const seed of SEEDS) {
    const rand = mulberry32(seed + 909);
    for (let trial = 0; trial < 200; trial++) {
      const count = Math.floor(rand() * 10);
      const candidates: SyncCandidateLike[] = [];
      for (let i = 0; i < count; i++) {
        candidates.push({ instanceId: `inst-${i}`, cdpAvailable: rand() < 0.65 });
      }
      const capable = new Set(candidates.filter((c) => c.cdpAvailable).map((c) => c.instanceId));
      const allIds = [...candidates.map((c) => c.instanceId), "ghost-1", ""];
      const prevMaster = allIds[Math.floor(rand() * allIds.length)];
      const prevFollowers = allIds.filter((id) => id !== "" && rand() < 0.45);
      const sessionActive = rand() < 0.35;
      const sessionMasterId = candidates.length > 0 ? candidates[0].instanceId : "inst-0";

      const next = refreshSelection(
        { masterId: prevMaster, followerIds: prevFollowers },
        candidates,
        sessionActive,
        sessionMasterId,
      );

      if (next.masterId !== "") {
        assert.equal(
          next.followerIds.includes(next.masterId),
          false,
          `seed=${seed} trial=${trial}: master must never appear in followerIds`,
        );
      }
      if (sessionActive) {
        assert.equal(next.masterId, sessionMasterId);
      } else {
        if (next.masterId !== "") {
          assert.ok(capable.has(next.masterId), `seed=${seed} trial=${trial}: idle master must be capable`);
        }
        for (const f of next.followerIds) {
          assert.ok(capable.has(f), `seed=${seed} trial=${trial}: idle follower ${f} must be capable`);
        }
      }
    }
  }
});

test("summarizeBatchSelection is strictly equivalent to planBatch across random instances and subsets", () => {
  const statuses = ["stopped", "running", "starting", "stopping", "error", "unknown", "custom_invalid"];

  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    for (let trial = 0; trial < 200; trial++) {
      const count = Math.floor(rand() * 25);
      const instances: BatchCandidate[] = [];
      for (let i = 0; i < count; i++) {
        instances.push({
          id: `inst-${i}`,
          name: `实例-${i}`,
          status: statuses[Math.floor(rand() * statuses.length)],
        });
      }

      const selectedIds = new Set<string>();
      for (const inst of instances) {
        if (rand() < 0.5) selectedIds.add(inst.id);
      }
      // Also inject phantom/stale IDs not present in instances to verify they are ignored
      if (rand() < 0.4) selectedIds.add("phantom-id-1");
      if (rand() < 0.2) selectedIds.add("phantom-id-2");

      const summary = summarizeBatchSelection(instances, selectedIds);
      const selected = instances.filter((i) => selectedIds.has(i.id));

      const startPlan = planBatch("start", selected);
      const stopPlan = planBatch("stop", selected);
      const deletePlan = planBatch("delete", selected);

      assert.equal(summary.selectedCount, selected.length, `seed=${seed} trial=${trial}: selectedCount`);
      assert.equal(
        summary.canStartCount,
        startPlan.filter((p) => p.run).length,
        `seed=${seed} trial=${trial}: canStartCount`,
      );
      assert.equal(
        summary.canStopCount,
        stopPlan.filter((p) => p.run).length,
        `seed=${seed} trial=${trial}: canStopCount`,
      );
      assert.equal(
        summary.canDeleteCount,
        deletePlan.filter((p) => p.run).length,
        `seed=${seed} trial=${trial}: canDeleteCount`,
      );
      // Sanity: running instances cannot be started or deleted; stopped/error cannot be stopped
      assert.ok(summary.canStartCount + summary.canStopCount <= summary.selectedCount);
      assert.ok(summary.canDeleteCount + summary.canStopCount <= summary.selectedCount);
    }
  }
});

test("Proxy core toggle & status tone exhaustive state matrix across all (status, localStarting, localStopping, busy) combinations", () => {
  const bools = [false, true];
  const busyKinds: (string | null)[] = [null, "core", "refresh", "other"];
  const messages = ["", "core failed"];

  // Null status must always disable toggle and return neutral tone.
  for (const busy of busyKinds) {
    for (const localStarting of bools) {
      for (const localStopping of bools) {
        assert.equal(isCoreToggleDisabled(busy, null, localStarting, localStopping), true);
        const desc = describeCoreStatus(null, localStarting);
        assert.ok(desc.summary.length > 0);
      }
    }
  }

  for (const running of bools) {
    for (const starting of bools) {
      for (const localStarting of bools) {
        for (const localStopping of bools) {
          for (const busy of busyKinds) {
            for (const message of messages) {
              const status = {
                running,
                starting,
                version: "1.19.0",
                message,
              };
              const effStarting = isCoreStarting(status, localStarting);
              assert.equal(effStarting, localStarting || starting);

              const meta = coreToggleMeta(status, localStarting);
              assert.ok(meta.buttonLabel.length > 0 && meta.action.length > 0 && meta.errorPrefix.length > 0);
              if (effStarting) {
                assert.equal(meta.isStop, true);
                assert.equal(meta.action, "proxy.core_stop");
              } else if (running) {
                assert.equal(meta.isStop, true);
                assert.equal(meta.action, "proxy.core_stop");
              } else {
                assert.equal(meta.isStop, false);
                assert.equal(meta.action, "proxy.core_start");
              }

              const disabled = isCoreToggleDisabled(busy, status, localStarting, localStopping);
              if (effStarting) {
                // In-flight StartCore can be cancelled once while busy==="core", unless already stopping.
                const expected = localStopping || (busy !== null && busy !== "core");
                assert.equal(disabled, expected);
              } else {
                assert.equal(disabled, busy !== null);
              }

              const desc = describeCoreStatus(status, localStarting);
              assert.ok(desc.summary.length > 0);
              const tone = coreStatusTone(status, localStarting);
              assert.ok(["ok", "accent", "danger", "neutral"].includes(tone));
              if (effStarting) assert.equal(tone, "accent");
              else if (running) assert.equal(tone, "ok");
              else if (message) assert.equal(tone, "danger");
              else assert.equal(tone, "neutral");
            }
          }
        }
      }
    }
  }
});

test("Bookmarks sync gate property: never returns ready when any selected instance is running or unknown", () => {
  const statuses = ["stopped", "running", "starting", "stopping", "unknown", "error"] as const;
  for (const seed of SEEDS) {
    const rand = mulberry32(seed);
    for (let trial = 0; trial < 80; trial++) {
      const n = 1 + Math.floor(rand() * 8);
      const instances = Array.from({ length: n }, (_, i) => ({
        id: `inst-${i}`,
        name: `实例${i}`,
        status: statuses[Math.floor(rand() * statuses.length)],
      }));
      const selected = new Set<string>();
      for (const inst of instances) {
        if (rand() < 0.6) selected.add(inst.id);
      }
      const res = checkSelectedSyncInstances(instances as any, selected);
      const selInsts = instances.filter((i) => selected.has(i.id));
      const hasUnknown = selInsts.some((i) => i.status === "unknown");
      const hasActive = selInsts.some((i) => i.status === "running" || i.status === "starting" || i.status === "stopping");
      if (hasUnknown) {
        assert.equal(res.kind, "blocked");
      } else if (hasActive) {
        assert.equal(res.kind, "confirm");
      } else {
        assert.equal(res.kind, "ready");
      }
    }
  }
});
