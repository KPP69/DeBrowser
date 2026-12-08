import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fc from "fast-check";
import {
  sortInstancesByName,
  compareInstances,
  planBatch,
  pruneSelection,
} from "../src/pages/instancesLogic.ts";
import {
  buildTree,
  selectionScope,
  visibleRows,
  searchVisibleIds,
  type LibraryNodeLike,
} from "../src/pages/bookmarksLogic.ts";
import {
  phaseControls,
  refreshSelection,
  canStart,
} from "../src/pages/syncLogic.ts";
import {
  pushNotification,
  pushToast,
  MAX_NOTIFICATIONS,
  MAX_VISIBLE_TOASTS,
  type AppNotification,
} from "../src/lib/notifications.ts";
import { classifyCounts } from "../src/lib/operationResult.ts";

describe("PBT: instancesLogic", () => {
  it("sortInstancesByName is idempotent and respects compareInstances total order", () => {
    fc.assert(
      fc.property(
        fc.array(
          fc.record({
            id: fc.string({ minLength: 1, maxLength: 8 }),
            name: fc.string({ minLength: 0, maxLength: 16 }),
            createdAt: fc.constant("2026-01-01T00:00:00Z"),
          }),
          { maxLength: 30 },
        ),
        (items) => {
          const once = sortInstancesByName(items);
          const twice = sortInstancesByName(once);
          assert.deepEqual(once, twice);
          for (let i = 1; i < once.length; i++) {
            assert.ok(compareInstances(once[i - 1], once[i]) <= 0);
          }
        },
      ),
    );
  });

  it("pruneSelection is always a subset of both selected and visibleIds", () => {
    fc.assert(
      fc.property(
        fc.array(fc.string({ minLength: 1, maxLength: 6 }), { maxLength: 20 }),
        fc.array(fc.string({ minLength: 1, maxLength: 6 }), { maxLength: 20 }),
        (selArr, visArr) => {
          const selected = new Set(selArr);
          const visSet = new Set(visArr);
          const pruned = pruneSelection(selected, visArr);
          for (const id of pruned) {
            assert.ok(selected.has(id));
            assert.ok(visSet.has(id));
          }
        },
      ),
    );
  });

  it("planBatch preserves cardinality of selected candidates", () => {
    const statuses = ["stopped", "running", "starting", "stopping", "error", "unknown"];
    fc.assert(
      fc.property(
        fc.constantFrom("start" as const, "stop" as const, "delete" as const),
        fc.array(
          fc.record({
            id: fc.string({ minLength: 1, maxLength: 6 }),
            name: fc.string({ minLength: 1, maxLength: 10 }),
            status: fc.constantFrom(...statuses),
          }),
          { maxLength: 20 },
        ),
        (action, candidates) => {
          const plan = planBatch(action, candidates);
          assert.equal(plan.length, candidates.length);
        },
      ),
    );
  });
});

describe("PBT: bookmarksLogic", () => {
  it("buildTree + visibleRows with empty collapsed set visits every acyclic node exactly once", () => {
    fc.assert(
      fc.property(fc.integer({ min: 0, max: 20 }), (n) => {
        const nodes: LibraryNodeLike[] = [];
        for (let i = 0; i < n; i++) {
          const parentIdx = Math.floor((i - 1) / 2);
          const parentId = i === 0 || parentIdx % 3 === 2 ? null : `f-${parentIdx}`;
          nodes.push({
            id: `f-${i}`,
            kind: i % 3 === 2 ? "bookmark" : "folder",
            name: `Node ${i}`,
            url: i % 3 === 2 ? `https://example.com/${i}` : "",
            parentId,
            sortOrder: i,
            createdAt: "2026-01-01T00:00:00Z",
          });
        }
        const tree = buildTree(nodes);
        const rows = visibleRows(tree, new Set());
        assert.equal(rows.length, nodes.length);
        const scope = selectionScope(nodes, new Set(nodes.map((x) => x.id)));
        assert.equal(scope.bookmarks + scope.folders, nodes.length);
      }),
    );
  });
});

describe("PBT: syncLogic & notifications & operationResult", () => {
  it("BUG-42: phaseControls keeps start/pause/resume mutually exclusive", () => {
    fc.assert(
      fc.property(
        fc.constantFrom("idle", "starting", "active", "paused", "stopping", "unknown"),
        (phase) => {
          const c = phaseControls(phase);
          assert.ok(!(c.pause && c.resume));
          assert.ok(!(c.start && c.stop));
        },
      ),
    );
  });

  it("refreshSelection never keeps a masterId as a follower", () => {
    fc.assert(
      fc.property(
        fc.array(fc.string({ minLength: 1, maxLength: 5 }), { minLength: 0, maxLength: 12 }),
        fc.boolean(),
        (rawIds, active) => {
          const unique = Array.from(new Set(rawIds));
          const candidates = unique.map((id) => ({ instanceId: id, cdpAvailable: true }));
          const prev = {
            masterId: unique[0] ?? "",
            followerIds: unique,
          };
          const next = refreshSelection(prev, candidates, active, unique[0] ?? "");
          if (next.masterId) {
            assert.ok(!next.followerIds.includes(next.masterId));
          }
          if (canStart(next)) {
            assert.ok(next.masterId !== "" && next.followerIds.length > 0);
          }
        },
      ),
    );
  });

  it("BUG-41: pushNotification caps at MAX_NOTIFICATIONS and pushToast caps at MAX_VISIBLE_TOASTS", () => {
    fc.assert(
      fc.property(fc.integer({ min: 1, max: 120 }), (count) => {
        let items: AppNotification[] = [];
        let toasts: AppNotification[] = [];
        for (let i = 0; i < count; i++) {
          items = pushNotification(items, { kind: "info", summary: `t-${i}` }, i + 1, i * 1000);
          toasts = pushToast(toasts, items[items.length - 1]);
        }
        assert.ok(items.length <= MAX_NOTIFICATIONS);
        assert.ok(toasts.length <= MAX_VISIBLE_TOASTS);
      }),
    );
  });

  it("classifyCounts returns valid NotificationKind or null for any non-negative (ok, fail, skipped)", () => {
    fc.assert(
      fc.property(
        fc.nat({ max: 100 }),
        fc.nat({ max: 100 }),
        fc.nat({ max: 100 }),
        (ok, fail, skipped) => {
          const res = classifyCounts(ok, fail, skipped);
          if (res !== null) {
            assert.ok(["success", "warning", "error", "info"].includes(res));
          }
        },
      ),
    );
  });
});

describe("PBT: EXT-02 out-of-order async sequence guard (INV-11)", () => {
  it("latest request sequence always wins under arbitrary completion interleavings", async () => {
    await fc.assert(
      fc.asyncProperty(
        fc.scheduler(),
        fc.array(fc.string({ minLength: 1, maxLength: 8 }), { minLength: 2, maxLength: 6 }),
        async (s, payloads) => {
          let latestSeq = 0;
          let state = "";
          let errors = 0;

          const runLoad = async (payload: string, shouldFail: boolean) => {
            const seq = ++latestSeq;
            try {
              const res = await s.schedule(
                shouldFail ? Promise.reject(new Error("net")) : Promise.resolve(payload),
              );
              if (seq !== latestSeq) return;
              state = res;
            } catch {
              if (seq !== latestSeq) return;
              errors++;
            }
          };

          const tasks = payloads.map((p, idx) => runLoad(p, idx < payloads.length - 1 && idx % 2 === 1));
          await s.waitFor(Promise.all(tasks));
          assert.equal(state, payloads[payloads.length - 1]);
          assert.equal(errors, 0);
        },
      ),
    );
  });
});

describe("PBT: bookmarksLogic cycle guard", () => {
  it("searchVisibleIds always terminates even on cyclic parent graphs", () => {
    fc.assert(
      fc.property(fc.integer({ min: 2, max: 10 }), (n) => {
        const nodes: LibraryNodeLike[] = Array.from({ length: n }, (_, i) => ({
          id: `n-${i}`,
          parentId: `n-${(i + 1) % n}`,
          kind: i === 0 ? "bookmark" : "folder",
          name: i === 0 ? "target-match" : `folder-${i}`,
          url: i === 0 ? "https://example.com" : "",
          sortOrder: i,
          createdAt: "",
        }));
        const vis = searchVisibleIds(nodes, "target-match");
        assert.ok(vis !== null);
        assert.equal(vis.size, n);
      }),
      { numRuns: 50 },
    );
  });
});
