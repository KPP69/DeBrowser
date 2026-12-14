import test from "node:test";
import assert from "node:assert/strict";
import { createLayerStack, createSeqGuard } from "../src/lib/seqGuard.ts";
import {
  MAX_NOTIFICATIONS,
  MAX_VISIBLE_TOASTS,
  type NotificationKind,
} from "../src/lib/notifications.ts";
import { useNotificationStore } from "../src/stores/useNotificationStore.ts";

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
