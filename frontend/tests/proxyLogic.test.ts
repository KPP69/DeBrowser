import { test } from "node:test";
import assert from "node:assert/strict";
// @ts-ignore plain TS module import for node --test
import {
  coreStatusTone,
  coreToggleMeta,
  describeCoreStatus,
  isCoreToggleDisabled,
  proxySourcesDotTone,
} from "../src/pages/proxyLogic.ts";

test("coreToggleMeta separates success messages and natural error prefixes", () => {
  const start = coreToggleMeta({ running: false, starting: false, version: "v1", message: "" }, false);
  assert.equal(start.isStop, false);
  assert.equal(start.buttonLabel, "启动");
  assert.equal(start.successMessage, "代理核心已启动");
  assert.equal(start.errorPrefix, "启动代理核心失败：");

  const stop = coreToggleMeta({ running: true, starting: false, version: "v1", message: "" }, false);
  assert.equal(stop.isStop, true);
  assert.equal(stop.buttonLabel, "关闭");
  assert.equal(stop.successMessage, "代理核心已关闭");
  assert.equal(stop.errorPrefix, "关闭代理核心失败：");

  const cancel = coreToggleMeta({ running: false, starting: true, version: "v1", message: "代理核心正在启动中" }, true);
  assert.equal(cancel.isStop, true);
  assert.equal(cancel.buttonLabel, "取消启动");
  assert.equal(cancel.action, "proxy.core_stop");
  assert.equal(cancel.errorPrefix, "取消启动代理核心失败：");
});

test("isCoreToggleDisabled allows cancelling in-flight start once and blocks double click", () => {
  const stopped = { running: false, starting: false, version: "v1", message: "" };
  const starting = { running: false, starting: true, version: "v1", message: "代理核心正在启动中" };

  assert.equal(isCoreToggleDisabled(null, null, false, false), true);
  assert.equal(isCoreToggleDisabled(null, stopped, false, false), false);
  assert.equal(isCoreToggleDisabled("core", stopped, false, false), true);
  // While StartCore is running (busy === "core", localStarting === true), button stays clickable to cancel.
  assert.equal(isCoreToggleDisabled("core", stopped, true, false), false);
  assert.equal(isCoreToggleDisabled("core", starting, true, false), false);
  // Once cancel is clicked (localStopping === true), double click is blocked.
  assert.equal(isCoreToggleDisabled("core", starting, true, true), true);
  // Unrelated busy operation still disables toggle.
  assert.equal(isCoreToggleDisabled("add", starting, false, false), true);
});

test("describeCoreStatus never renders starting notice as an error", () => {
  const view = describeCoreStatus(
    { running: false, starting: true, version: "v1", message: "代理核心正在启动中" },
    false,
  );
  assert.equal(view.summary, "代理核心正在启动中…");
  assert.equal(view.errorMessage, "");

  const errView = describeCoreStatus(
    { running: false, starting: false, version: "v1", message: "端口被占用" },
    false,
  );
  assert.equal(errView.summary, "代理核心未启动");
  assert.equal(errView.errorMessage, "端口被占用");
});

test("coreStatusTone maps core states to semantic StatusTone", () => {
  assert.equal(coreStatusTone(null, false), "neutral");
  assert.equal(coreStatusTone(null, true), "accent");
  assert.equal(
    coreStatusTone({ running: false, starting: true, version: "v1", message: "代理核心正在启动中" }, false),
    "accent",
  );
  assert.equal(
    coreStatusTone({ running: true, starting: false, version: "v1", message: "" }, false),
    "ok",
  );
  assert.equal(
    coreStatusTone({ running: false, starting: false, version: "v1", message: "端口被占用" }, false),
    "danger",
  );
  assert.equal(
    coreStatusTone({ running: false, starting: false, version: "v1", message: "" }, false),
    "neutral",
  );
});

test("proxySourcesDotTone reflects empty, healthy, zero-node, and failed states", () => {
  assert.equal(proxySourcesDotTone([], new Set()), "empty");
  assert.equal(proxySourcesDotTone([{ id: "s1", nodeCount: 10 }], new Set()), "ok");
  assert.equal(proxySourcesDotTone([{ id: "s1", nodeCount: 0 }], new Set()), "danger");
  assert.equal(proxySourcesDotTone([{ id: "s1", nodeCount: 10 }], new Set(["s1"])), "danger");
});

test("describeCoreStatus and coreStatusTone keep restarting state visible across stop/start transition", () => {
  const stoppedMidRestart = { running: false, starting: false, version: "v1", message: "" };
  const view = describeCoreStatus(stoppedMidRestart, false, true);
  assert.equal(view.summary, "代理核心正在重启中…");
  assert.equal(view.errorMessage, "");
  assert.equal(coreStatusTone(stoppedMidRestart, false, true), "accent");
});
