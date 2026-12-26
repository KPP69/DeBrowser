import { test } from "node:test";
import assert from "node:assert/strict";
// @ts-ignore plain TS module import for node --test
import {
  refreshSelection,
  canStart,
  phaseControls,
  canRunSyncAction,
  isSyncStopDisabled,
  syncPrimaryToggleMeta,
  syncPhaseTone,
  syncParticipantTone,
} from "../src/pages/syncLogic.ts";

const cands = [
  { instanceId: "a", cdpAvailable: true },
  { instanceId: "b", cdpAvailable: true },
  { instanceId: "c", cdpAvailable: false },
];

test("selection survives repeated polls unchanged", () => {
  let sel = { masterId: "a", followerIds: ["b"] };
  for (let i = 0; i < 10; i++) {
    sel = refreshSelection(sel, cands, false, "");
  }
  assert.deepEqual(sel, { masterId: "a", followerIds: ["b"] });
});

test("incapable or vanished entries are dropped", () => {
  const sel = refreshSelection(
    { masterId: "c", followerIds: ["b", "gone"] },
    cands,
    false,
    "",
  );
  assert.deepEqual(sel, { masterId: "", followerIds: ["b"] });
});

test("master is never its own follower", () => {
  const sel = refreshSelection(
    { masterId: "a", followerIds: ["a", "b"] },
    cands,
    false,
    "",
  );
  assert.deepEqual(sel.followerIds, ["b"]);
});

test("active session selection is pinned to the session master", () => {
  const sel = refreshSelection(
    { masterId: "", followerIds: ["a", "b"] },
    cands,
    true,
    "a",
  );
  assert.equal(sel.masterId, "a");
  assert.deepEqual(sel.followerIds, ["b"]);
});

test("canStart requires master plus a follower", () => {
  assert.equal(canStart({ masterId: "a", followerIds: ["b"] }), true);
  assert.equal(canStart({ masterId: "a", followerIds: [] }), false);
  assert.equal(canStart({ masterId: "", followerIds: ["b"] }), false);
});

test("phase controls follow the session state", () => {
  assert.deepEqual(phaseControls("running"), { start: false, pause: true, resume: false, stop: true });
  assert.deepEqual(phaseControls("paused"), { start: false, pause: false, resume: true, stop: true });
  assert.deepEqual(phaseControls("stopped"), { start: true, pause: false, resume: false, stop: false });
  assert.deepEqual(phaseControls("starting"), { start: false, pause: false, resume: false, stop: false });
  assert.deepEqual(phaseControls("stopping"), { start: false, pause: false, resume: false, stop: false });
});

test("stop is allowed once while StartSync is in flight and blocks double click", () => {
  assert.equal(canRunSyncAction("start", false, false, false), true);
  assert.equal(isSyncStopDisabled(false, false, false, false), true);

  assert.equal(canRunSyncAction("start", true, true, false), false);
  assert.equal(canRunSyncAction("pause", true, true, false), false);
  assert.equal(canRunSyncAction("stop", true, true, false), true);
  assert.equal(isSyncStopDisabled(true, true, false, false), false);

  assert.equal(canRunSyncAction("stop", true, true, true), false);
  assert.equal(isSyncStopDisabled(true, true, true, false), true);
});

test("syncPrimaryToggleMeta maps session phase and starting flag to in-place label", () => {
  assert.deepEqual(syncPrimaryToggleMeta("stopped", false), { isStop: false, label: "开始同步" });
  assert.deepEqual(syncPrimaryToggleMeta("stopped", true), { isStop: true, label: "取消启动" });
  assert.deepEqual(syncPrimaryToggleMeta("starting", false), { isStop: true, label: "取消启动" });
  assert.deepEqual(syncPrimaryToggleMeta("running", false), { isStop: true, label: "停止同步" });
  assert.deepEqual(syncPrimaryToggleMeta("paused", false), { isStop: true, label: "停止同步" });
  assert.deepEqual(syncPrimaryToggleMeta("stopping", false), { isStop: true, label: "停止同步" });
});

test("syncPhaseTone and syncParticipantTone return semantic tones", () => {
  assert.equal(syncPhaseTone("running", false), "ok");
  assert.equal(syncPhaseTone("paused", false), "warn");
  assert.equal(syncPhaseTone("starting", false), "accent");
  assert.equal(syncPhaseTone("stopping", false), "accent");
  assert.equal(syncPhaseTone("stopped", true), "accent");
  assert.equal(syncPhaseTone("stopped", false), "neutral");

  assert.equal(syncParticipantTone("同步中", true), "ok");
  assert.equal(syncParticipantTone("运行中", true), "ok");
  assert.equal(syncParticipantTone("已暂停", true), "warn");
  assert.equal(syncParticipantTone("连接断开", true), "danger");
  assert.equal(syncParticipantTone("同步失败", true), "danger");
  assert.equal(syncParticipantTone("状态异常", true), "danger");
  assert.equal(syncParticipantTone(null, true), "accent");
  assert.equal(syncParticipantTone(null, false), "neutral");
});

test("active session selection restores followers from active participants on reload", () => {
  const sel = refreshSelection(
    { masterId: "", followerIds: [] },
    cands,
    true,
    "a",
    ["a", "b"],
  );
  assert.equal(sel.masterId, "a");
  assert.deepEqual(sel.followerIds, ["b"]);
});
