// Cross-page UI & hook regression tests (modals, pickers, notifications, hooks, pages).
// Run with: npm test (tsx --test tests/ui/*.test.tsx, JSDOM via ./setup.ts).
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import App from "../../src/App.tsx";
import { AppStatus } from "../../bindings/events/index.ts";
import { AppEvents } from "../../src/lib/events.ts";
import { notifyBatchResult } from "../../src/lib/batchNotifications.ts";
import { Modal } from "../../src/components/Modal.tsx";
import ProxyNodePicker from "../../src/components/ProxyNodePicker.tsx";
import NotificationCenter from "../../src/components/notifications/NotificationCenter.tsx";
import { useInstancesData } from "../../src/hooks/useInstancesData.ts";
import { useProfilePicker } from "../../src/hooks/useProfilePicker.ts";
import { useKeyedAction } from "../../src/hooks/useAsyncAction.ts";
import BookmarksPage from "../../src/pages/BookmarksPage.tsx";
import SyncDialog from "../../src/pages/BookmarksPageSync.tsx";
import InstancesPage from "../../src/pages/InstancesPage.tsx";
import SettingsPage, { MAX_LOG_CAPACITY_MB } from "../../src/pages/SettingsPage.tsx";
import SyncPage from "../../src/pages/SyncPage.tsx";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";

const GET_SETTINGS_ID = 3087195619;
const GET_STATUS_ID = 1913897432;
const LIST_INSTANCES_ID = 1127233450;
const CREATE_INSTANCE_ID = 985557741;
const LIST_BROWSERS_ID = 4098277220;
const LIST_NODES_ID = 1554052754;
const LIST_BINDINGS_ID = 42450507;
const LIST_LIBRARY_ID = 2114615164;
const UPDATE_LIBRARY_NODE_ID = 826081263;
const SEARCH_BOOKMARKS_ID = 4110893655;
const APPLY_SEARCH_EDIT_ID = 2457382095;
const GET_SYNC_CANDIDATES_ID = 2682537635;
const GET_SYNC_STATE_ID = 2179054590;
const LIST_SYNC_MONITORS_ID = 897972822;
const ARRANGE_SYNC_WINDOWS_ID = 3619196690;
const GET_DATA_VIEW_ID = 2768550906;
const SET_LOG_CAPACITY_ID = 1400594823;
const RECORD_CLIENT_EVENT_ID = 2352367273;

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

function typeText(input: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")!.set!;
  act(() => {
    setter.call(input, text);
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
}

function mount(node: React.ReactElement) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(node);
  });
  return { container, root };
}

function unmount(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
}

function findButton(container: HTMLElement, text: string): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.trim() === text);
  assert.ok(btn, `button "${text}" not found`);
  return btn as HTMLButtonElement;
}

// ---------------------------------------------------------------------------
// D6-P1-1 + D6-P2-12: SearchTab immediate token invalidation & kind-toggle reset
// ---------------------------------------------------------------------------
test("D6-P1-1 & D6-P2-12: SearchTab clears consumed search state on null result/refresh failure and resets inputs on kind toggle", async () => {
  let searchCall = 0;
  let applyMode: "zero" | "refresh-fail" = "zero";

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      if (methodID === LIST_INSTANCES_ID) return [];
      if (methodID === SEARCH_BOOKMARKS_ID) {
        searchCall += 1;
        if (applyMode === "refresh-fail" && searchCall >= 2) {
          throw new Error("refresh boom");
        }
        return {
          token: `tok-${searchCall}`,
          kind: callArgs[2],
          groups: [{ key: "g1", name: "测试书签", url: "https://a.example/", instanceCount: 1 }],
          uncheckedInstances: 0,
        };
      }
      if (methodID === APPLY_SEARCH_EDIT_ID) {
        if (applyMode === "zero") {
          return { updatedInstances: 0, failedInstances: 0, skippedInstances: 0, affectedNodes: 0, failedNodes: 0 };
        }
        return { updatedInstances: 1, failedInstances: 0, skippedInstances: 0, affectedNodes: 1, failedNodes: 0 };
      }
      return null;
    },
  });

  const { container, root } = mount(<SyncDialog nodes={[]} onClose={() => {}} />);
  try {
    await flush();
    act(() => findButton(container, "编辑").click());
    act(() => findButton(container, "搜索").click());
    await flush();

    // Select item, type newName & newUrl, then toggle bookmark -> folder -> bookmark: inputs must reset (P2-12).
    act(() => (container.querySelector('input[type="checkbox"]') as HTMLInputElement).click());
    typeText(container.querySelector('input[placeholder="留空表示不修改名称"]') as HTMLInputElement, "旧名称");
    typeText(container.querySelector('input[placeholder="留空表示不修改网址"]') as HTMLInputElement, "https://old.example/");
    act(() => findButton(container, "文件夹").click());
    const bookmarkBtns = Array.from(container.querySelectorAll("button")).filter((b) => b.textContent?.trim() === "书签");
    const innerBookmarkBtn = bookmarkBtns[bookmarkBtns.length - 1] as HTMLButtonElement;
    assert.ok(innerBookmarkBtn);
    act(() => innerBookmarkBtn.click());
    act(() => findButton(container, "搜索").click());
    await flush();
    act(() => (container.querySelector('input[type="checkbox"]') as HTMLInputElement).click());
    assert.equal((container.querySelector('input[placeholder="留空表示不修改名称"]') as HTMLInputElement).value, "");
    assert.equal((container.querySelector('input[placeholder="留空表示不修改网址"]') as HTMLInputElement).value, "");

    // Case A (P1-1): apply returns all-zero (resultKind === null) -> search results & token must be cleared.
    applyMode = "zero";
    typeText(container.querySelector('input[placeholder="留空表示不修改名称"]') as HTMLInputElement, "新名称");
    act(() => findButton(container, "确认修改所选 1 项").click());
    await flush();
    assert.equal(container.querySelectorAll('input[type="checkbox"]').length, 0, "consumed search snapshot must clear on resultKind===null");

    // Case B (P1-1): refresh search throws -> consumed search snapshot must STILL be cleared (not left active).
    searchCall = 0;
    applyMode = "refresh-fail";
    act(() => findButton(container, "搜索").click());
    await flush();
    act(() => (container.querySelector('input[type="checkbox"]') as HTMLInputElement).click());
    typeText(container.querySelector('input[placeholder="留空表示不修改名称"]') as HTMLInputElement, "改名2");
    act(() => findButton(container, "确认修改所选 1 项").click());
    await flush();
    assert.equal(container.querySelectorAll('input[type="checkbox"]').length, 0, "consumed search snapshot must clear even if refresh throws");
  } finally {
    unmount(root, container);
  }
});

// ---------------------------------------------------------------------------
// D6-P1-2, D6-P2-1, D6-P2-9, N2: useInstancesData state machine fixes
// ---------------------------------------------------------------------------
test("D6-P1-2, D6-P2-1, D6-P2-9, N2: useInstancesData flips browsersLoaded=false on refresh error, resets pollPaused, skips ListBindings on failed poll, surfaces proxyError", async () => {
  useAppStore.setState({ page: "instances" });
  let failBrowsers = false;
  let failInstances = false;
  let failNodes = false;
  let bindingsCalls = 0;

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === LIST_INSTANCES_ID) {
        if (failInstances) throw new Error("instances down");
        return [];
      }
      if (methodID === LIST_BROWSERS_ID) {
        if (failBrowsers) throw new Error("browsers db down");
        return [{ id: "b1", name: "Chrome", executablePath: "C:\\chrome.exe" }];
      }
      if (methodID === LIST_NODES_ID) {
        if (failNodes) throw new Error("proxy nodes unavailable");
        return [{ id: "n1", name: "HK-1" }];
      }
      if (methodID === LIST_BINDINGS_ID) {
        bindingsCalls += 1;
        return [];
      }
      return [];
    },
  });

  let data!: ReturnType<typeof useInstancesData>;
  function Harness() {
    data = useInstancesData();
    return null;
  }
  const { container, root } = mount(<Harness />);
  try {
    await flush();
    assert.equal(data.browsersLoaded, true);
    assert.equal(data.proxyError, null);

    // P1-2 + N2: refresh() fails ListBrowsers and ListNodes -> browsersLoaded flips false AND proxyError surfaces.
    failBrowsers = true;
    failNodes = true;
    await act(async () => {
      await data.refresh();
    });
    assert.equal(data.browsersLoaded, false, "browsersLoaded must flip to false when refresh ListBrowsers fails");
    assert.match(data.browsersError ?? "", /browsers db down/);
    assert.match(data.proxyError ?? "", /proxy nodes unavailable/);

    // P2-9: refreshInstances() failure must NOT call ListBindings, and 3 failures pause polling.
    failInstances = true;
    bindingsCalls = 0;
    await act(async () => {
      await data.refreshInstances();
      await data.refreshInstances();
      await data.refreshInstances();
    });
    assert.equal(bindingsCalls, 0, "failed ListInstances poll must not fall through to ListBindings");
    assert.equal(data.pollPaused, true);

    // P2-1: successful loadAll (refresh) must reset pollPaused back to false and clear errors.
    failInstances = false;
    failBrowsers = false;
    failNodes = false;
    await act(async () => {
      await data.refresh();
    });
    assert.equal(data.pollPaused, false, "successful loadAll must reset pollPaused");
    assert.equal(data.browsersLoaded, true);
    assert.equal(data.proxyError, null);
  } finally {
    unmount(root, container);
  }
});

// ---------------------------------------------------------------------------
// D6-P1-3 + N4: SyncPage non-primary monitor fallback & Arrange disable guard
// ---------------------------------------------------------------------------
test("D6-P1-3 & N4: SyncPage falls back to first monitor when none is primary and disables Arrange when no monitors exist", async () => {
  useAppStore.setState({ page: "sync" });
  const arrangeCalls: unknown[][] = [];
  let monitors: Array<{ id: number; primary: boolean; label: string }> = [
    { id: 42, primary: false, label: "副屏 1" },
    { id: 43, primary: false, label: "副屏 2" },
  ];

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      if (methodID === LIST_SYNC_MONITORS_ID) return monitors;
      if (methodID === GET_SYNC_CANDIDATES_ID) {
        return [{ instanceId: "i1", name: "实例1", kernelName: "Chrome", running: true, cdpAvailable: true, reason: "" }];
      }
      if (methodID === GET_SYNC_STATE_ID) {
        return {
          phase: "已停止",
          phaseCode: "stopped",
          masterId: "",
          participants: [],
          hasSavedPlacements: false,
          pauseReason: "",
          lastStopReason: "",
          mirrorWarning: "",
        };
      }
      if (methodID === ARRANGE_SYNC_WINDOWS_ID) {
        arrangeCalls.push(callArgs);
        return null;
      }
      return null;
    },
  });

  const first = mount(<SyncPage />);
  try {
    await flush();
    const radio = first.container.querySelector<HTMLInputElement>('input[type="radio"]')!;
    act(() => radio.click());
    const arrangeBtn = findButton(first.container, "排列窗口");
    assert.equal(arrangeBtn.disabled, false);
    act(() => arrangeBtn.click());
    await flush();
    assert.equal(arrangeCalls.length, 1);
    assert.equal(arrangeCalls[0][2], 42, "ArrangeSyncWindows must receive first monitor id (42), never 0");
  } finally {
    unmount(first.root, first.container);
  }

  // N4: when monitors list is empty, Arrange button stays disabled even with selected master.
  monitors = [];
  const second = mount(<SyncPage />);
  try {
    await flush();
    const radio = second.container.querySelector<HTMLInputElement>('input[type="radio"]')!;
    act(() => radio.click());
    assert.equal(findButton(second.container, "排列窗口").disabled, true, "Arrange must be disabled when monitors is empty");
  } finally {
    unmount(second.root, second.container);
  }
});

// ---------------------------------------------------------------------------
// D6-P2-2, D6-P2-4, D6-P2-11: ProxyNodePicker invalid node label, Tab trap, backdrop click
// ---------------------------------------------------------------------------
test("D6-P2-2, D6-P2-4, D6-P2-11: ProxyNodePicker shows 已失效节点, preserves parent Modal Tab trap, and backdrop click closes only dropdown", () => {
  let modalClosed = 0;
  const outsideBtn = document.createElement("button");
  outsideBtn.textContent = "外部";
  document.body.appendChild(outsideBtn);

  function Harness() {
    const [val, setVal] = useState("deleted-node-id");
    return (
      <Modal open title="测试表单" onClose={() => { modalClosed += 1; }}>
        <ProxyNodePicker
          nodes={[{ id: "n1", sourceName: "Sub", name: "HK-01", type: "ss" }]}
          value={val}
          onChange={setVal}
          ariaLabel="选择节点"
        />
        <button type="button">保存</button>
      </Modal>
    );
  }

  const { container, root } = mount(<Harness />);
  try {
    const trigger = container.querySelector<HTMLButtonElement>('button[aria-label="选择节点"]')!;
    assert.match(trigger.textContent ?? "", /已失效节点/, "missing nodeId must display 已失效节点 rather than 未设置");

    // Open dropdown popover inside Modal.
    act(() => trigger.click());
    assert.ok(document.body.textContent?.includes("HK-01"), "dropdown must open");
    assert.ok(document.body.textContent?.includes("当前节点已失效"), "dropdown must explain invalid binding");

    // P2-2: Tab from outside MUST still trap focus inside parent Modal while popover is open.
    outsideBtn.focus();
    act(() => {
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
    });
    const dialog = container.querySelector('[role="dialog"]')!;
    assert.ok(dialog.contains(document.activeElement), "parent Modal Tab focus trap must stay active with open ProxyNodePicker");

    // P2-11: clicking Modal backdrop while dropdown is open closes ONLY the dropdown, NOT the Modal!
    const backdrop = dialog.parentElement as HTMLDivElement;
    act(() => {
      backdrop.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true }));
    });
    assert.equal(modalClosed, 0, "backdrop mousedown while ProxyNodePicker is open must not close parent Modal");
    assert.equal(document.body.textContent?.includes("HK-01"), false, "backdrop mousedown must close ProxyNodePicker");
  } finally {
    unmount(root, container);
    outsideBtn.remove();
  }
});

// ---------------------------------------------------------------------------
// D6-P2-3 + D6-P2-10: BookmarksPage dragEnd reset & descendant-cycle drop guard
// ---------------------------------------------------------------------------
test("D6-P2-3 & D6-P2-10: BookmarksPage clears dragId on dragEnd and blocks dropping folder into its own subtree", async () => {
  useAppStore.setState({ page: "bookmarks" });
  const updateCalls: unknown[] = [];
  const nodes = [
    { id: "f1", kind: "folder", name: "父文件夹", url: "", parentId: null, sortOrder: 0 },
    { id: "f2", kind: "folder", name: "子文件夹", url: "", parentId: "f1", sortOrder: 0 },
    { id: "b1", kind: "bookmark", name: "内部书签", url: "https://a.example/", parentId: "f2", sortOrder: 0 },
    { id: "b2", kind: "bookmark", name: "外部书签", url: "https://b.example/", parentId: null, sortOrder: 1 },
  ];

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      if (methodID === LIST_LIBRARY_ID) return nodes;
      if (methodID === UPDATE_LIBRARY_NODE_ID) {
        updateCalls.push(callArgs);
        return nodes[0];
      }
      return null;
    },
  });

  const { container, root } = mount(<BookmarksPage />);
  try {
    await flush();
    const rowOf = (text: string) =>
      Array.from(container.querySelectorAll<HTMLDivElement>("div[draggable]")).find((el) => el.textContent?.includes(text))!;
    const parentRow = rowOf("父文件夹");
    const childRow = rowOf("子文件夹");
    const insideBookmarkRow = rowOf("内部书签");
    const outsideBookmarkRow = rowOf("外部书签");
    assert.ok(parentRow && childRow && insideBookmarkRow && outsideBookmarkRow);

    // Stub bounding rect so ratio = 0.5 ("into" for folder) or 0.1 ("before").
    for (const el of [childRow, insideBookmarkRow, outsideBookmarkRow]) {
      el.getBoundingClientRect = () => ({ top: 0, height: 100, bottom: 100, left: 0, right: 100, width: 100, x: 0, y: 0, toJSON: () => ({}) });
    }

    // P2-10a: Drag 父文件夹 "into" 子文件夹 -> must be blocked client-side (0 RPC calls).
    act(() => { parentRow.dispatchEvent(new window.Event("dragstart", { bubbles: true })); });
    act(() => { childRow.dispatchEvent(new window.MouseEvent("drop", { bubbles: true, clientY: 50 })); });
    await flush(2);
    assert.equal(updateCalls.length, 0, "dropping folder into its own descendant folder must be blocked");

    // P2-10b: Drag 父文件夹 "before" 内部书签 (whose parentId is f2, inside f1's subtree) -> must be blocked.
    act(() => { parentRow.dispatchEvent(new window.Event("dragstart", { bubbles: true })); });
    act(() => { insideBookmarkRow.dispatchEvent(new window.MouseEvent("drop", { bubbles: true, clientY: 10 })); });
    await flush(2);
    assert.equal(updateCalls.length, 0, "dropping folder next to a node inside its own subtree must be blocked");

    // P2-3: Drag 父文件夹 then cancel via dragend -> subsequent drop onto 外部书签 must NOT move 父文件夹.
    act(() => { parentRow.dispatchEvent(new window.Event("dragstart", { bubbles: true })); });
    act(() => { parentRow.dispatchEvent(new window.Event("dragend", { bubbles: true })); });
    act(() => { outsideBookmarkRow.dispatchEvent(new window.MouseEvent("drop", { bubbles: true, clientY: 10 })); });
    await flush(2);
    assert.equal(updateCalls.length, 0, "cancelled drag (dragend) must clear dragId so later drops do nothing");
  } finally {
    unmount(root, container);
  }
});

// ---------------------------------------------------------------------------
// D6-P2-5: useProfilePicker resets appliedProfileName & profileNote on close
// ---------------------------------------------------------------------------
test("D6-P2-5: useProfilePicker clears appliedProfileName and profileNote when form closes", () => {
  let picker!: ReturnType<typeof useProfilePicker>;
  function Harness({ open }: { open: boolean }) {
    picker = useProfilePicker(open);
    return null;
  }
  const { container, root } = mount(<Harness open={true} />);
  try {
    act(() => {
      picker.setAppliedProfileName("P-7");
      picker.setProfileNote("提示信息");
    });
    assert.equal(picker.appliedProfileName, "P-7");
    assert.equal(picker.profileNote, "提示信息");

    act(() => {
      root.render(<Harness open={false} />);
    });
    assert.equal(picker.appliedProfileName, null, "appliedProfileName must reset on form close");
    assert.equal(picker.profileNote, null, "profileNote must reset on form close");
  } finally {
    unmount(root, container);
  }
});

// ---------------------------------------------------------------------------
// D6-P2-6 + N6: InstancesPage keeps BatchCreateDialog open & accurate title when all fail
// ---------------------------------------------------------------------------
test("D6-P2-6 & N6: InstancesPage keeps BatchCreateDialog open with inline error and failure title when all creates fail", async () => {
  useAppStore.setState({ page: "instances" });
  useNotificationStore.getState().clearAll();

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === LIST_INSTANCES_ID) return [];
      if (methodID === LIST_BROWSERS_ID) return [{ id: "b1", name: "Chrome", executablePath: "C:\\chrome.exe" }];
      if (methodID === LIST_NODES_ID || methodID === LIST_BINDINGS_ID) return [];
      if (methodID === CREATE_INSTANCE_ID) throw new Error("磁盘空间不足");
      return null;
    },
  });

  const { container, root } = mount(<InstancesPage />);
  try {
    await flush();
    act(() => findButton(container, "批量创建").click());
    await flush(2);

    const prefixInput = container.querySelector<HTMLInputElement>('input[placeholder="例如：测试浏览器"]')!;
    typeText(prefixInput, "号");
    const select = container.querySelector<HTMLSelectElement>("select")!;
    act(() => {
      select.value = "b1";
      select.dispatchEvent(new window.Event("change", { bubbles: true }));
    });
    act(() => findButton(container, "创建").click());
    await flush();

    // Dialog MUST stay open with user's prefix preserved and inline error shown.
    assert.ok(container.querySelector('[role="dialog"]'), "BatchCreateDialog must remain open when all creates fail");
    assert.equal((container.querySelector<HTMLInputElement>('input[placeholder="例如：测试浏览器"]')!).value, "号");
    assert.match(container.textContent ?? "", /磁盘空间不足/);

    // Notification summary must NOT say "批量创建完成".
    const notifs = useNotificationStore.getState().notifications;
    assert.ok(notifs.some((n) => n.summary.startsWith("批量创建失败：") && Boolean(n.operationId)));
    assert.equal(notifs.some((n) => n.summary.includes("批量创建完成")), false);
  } finally {
    unmount(root, container);
    useNotificationStore.getState().clearAll();
  }
});

// ---------------------------------------------------------------------------
// D6-P2-7 + D6-P2-8: App graceful slow shutdown (>3s) + typed AppStatus + unmount guard
// ---------------------------------------------------------------------------
test("D6-P2-7 & D6-P2-8: App keeps closing lock on >3s accepted shutdown, handles AppStatus via subscribeTypedEvent, and guards unmounted refreshStatus", async () => {
  useAppStore.setState({ page: "instances", status: null, theme: "light", themeVersion: 0 });
  useNotificationStore.getState().clearAll();
  const statusDeferred = deferred<unknown>();

  const origSetTimeout = globalThis.setTimeout;
  const origClearTimeout = globalThis.clearTimeout;
  let capturedTimeoutFn: (() => void) | null = null;
  globalThis.setTimeout = ((fn: TimerHandler, ms?: number, ...rest: unknown[]) => {
    if (ms === 3000 && typeof fn === "function") {
      capturedTimeoutFn = fn as () => void;
      return 99999 as unknown as ReturnType<typeof setTimeout>;
    }
    return origSetTimeout(fn, ms, ...rest);
  }) as typeof setTimeout;
  globalThis.clearTimeout = ((id?: ReturnType<typeof setTimeout>) => {
    if (id === (99999 as unknown as ReturnType<typeof setTimeout>)) {
      capturedTimeoutFn = null;
      return;
    }
    origClearTimeout(id);
  }) as typeof clearTimeout;

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const payload = (args ?? {}) as { methodID?: number; name?: string };
      if (typeof payload.name === "string") return false; // Events.Emit resolves -> emitEvent returns true
      if (payload.methodID === GET_SETTINGS_ID) return { theme: "light" };
      if (payload.methodID === GET_STATUS_ID) return statusDeferred.promise;
      return [];
    },
  });

  const { container, root } = mount(<App />);
  try {
    await flush(3);
    const wails = (window as unknown as { _wails?: { dispatchWailsEvent?: (ev: { name: string; data: unknown }) => void } })._wails;

    // P2-8: AppStatus typed event updates store cleanly via subscribeTypedEvent.
    act(() => {
      wails?.dispatchWailsEvent?.({ name: AppStatus, data: { name: "DeBrowser", version: "9.9.9", database: "ok" } });
    });
    assert.equal(useAppStore.getState().status?.version, "9.9.9");

    // P2-7: ConfirmClose resolves true, then 3s elapses while backend drains -> NO error toast, lock stays held, slowShutdown note appears.
    act(() => {
      wails?.dispatchWailsEvent?.({ name: AppEvents.CloseRequested, data: 1 });
    });
    await flush(2);
    act(() => findButton(container, "确认退出").click());
    await flush(3);

    assert.ok(capturedTimeoutFn, "expected 3000ms shutdown timer to be scheduled");
    act(() => { capturedTimeoutFn!(); });
    await flush(2);

    assert.equal(useNotificationStore.getState().toasts.length, 0, "accepted shutdown >3s must NOT emit false error toast");
    assert.equal(findButton(container, "正在退出...").disabled, true, "closing lock must stay held during slow shutdown");
    assert.match(container.textContent ?? "", /正在等待后台服务安全退出…/);

    // P2-8: Unmount App BEFORE initial GetStatus() rejects -> must NOT notifyError after unmount.
    unmount(root, container);
    statusDeferred.reject(new Error("late status fail"));
    await flush(3);
    assert.equal(useNotificationStore.getState().toasts.length, 0, "unmounted refreshStatus error must be ignored");
  } finally {
    globalThis.setTimeout = origSetTimeout;
    globalThis.clearTimeout = origClearTimeout;
    if (container.isConnected) unmount(root, container);
    useNotificationStore.getState().clearAll();
  }
});

// ---------------------------------------------------------------------------
// D6-P2-13: SettingsPage custom log capacity upper-bound / int64 guard
// ---------------------------------------------------------------------------
test("D6-P2-13: SettingsPage rejects custom log capacity exceeding MAX_LOG_CAPACITY_MB or non-finite values", async () => {
  useAppStore.setState({ page: "settings", theme: "light", status: { name: "DeBrowser", version: "1.0.0", database: "ok" } });
  let setCapCalls = 0;
  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === GET_DATA_VIEW_ID) {
        return {
          appName: "DeBrowser",
          appVersion: "1.0.0",
          databaseStatus: "ok",
          databaseBytes: 1024,
          profilesBytes: 1024,
          instanceCount: 0,
          logCapacityLimitBytes: 100 * 1024 * 1024,
          logUsedBytes: 0,
          logRemainingBytes: 100 * 1024 * 1024,
          logWriteErrors: 0,
          logHasCleanupErrors: false,
        };
      }
      if (methodID === SET_LOG_CAPACITY_ID) {
        setCapCalls += 1;
      }
      return null;
    },
  });

  const { container, root } = mount(<SettingsPage />);
  try {
    await flush();
    act(() => findButton(container, "修改上限").click());
    await flush(2);

    const input = document.querySelector<HTMLInputElement>('input[placeholder="容量"]')!;
    for (const bad of [String(MAX_LOG_CAPACITY_MB + 1), "1e30", "Infinity", "0", ""]) {
      typeText(input, bad);
      act(() => findButton(document.body, "保存").click());
      await flush(2);
      assert.equal(setCapCalls, 0, `invalid custom capacity ${JSON.stringify(bad)} must not call SetLogCapacity`);
      assert.match(document.body.textContent ?? "", /自定义容量必须在 1 MB 到 1024 GB 之间/);
    }
  } finally {
    unmount(root, container);
  }
});

// ---------------------------------------------------------------------------
// D6-P2-14: batchNotifications attaches operationId & records client feedback
// ---------------------------------------------------------------------------
test("D6-P2-14: notifyBatchResult attaches operationId and calls recordOperationFeedback even for skipped-only batches", async () => {
  useNotificationStore.getState().clearAll();
  const recorded: unknown[] = [];
  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      if (methodID === RECORD_CLIENT_EVENT_ID) recorded.push(callArgs[0]);
      return null;
    },
  });

  notifyBatchResult("批量启动完成", [], [{ name: "实例A", reason: "已在运行" }], [], {
    operationId: "batch-op-123",
    module: "浏览器实例",
    action: "instance.start",
  });
  await flush(2);

  const notifs = useNotificationStore.getState().notifications;
  assert.equal(notifs.length, 1);
  assert.equal(notifs[0].operationId, "batch-op-123");
  assert.equal(recorded.length, 1);
  assert.equal((recorded[0] as { operationId: string }).operationId, "batch-op-123");
  useNotificationStore.getState().clearAll();
});

// ---------------------------------------------------------------------------
// D6-P2-15: useKeyedAction prevents delete/form racing with active row action
// ---------------------------------------------------------------------------
test("D6-P2-15: useKeyedAction blocks confirmDelete/formSubmit while target row is acting and vice versa", async () => {
  setTransport({ call: async () => null });
  let keyed!: ReturnType<typeof useKeyedAction>;
  function Harness() {
    keyed = useKeyedAction();
    return null;
  }
  const { container, root } = mount(<Harness />);
  try {
    const rowDeferred = deferred<void>();
    let deleteRan = false;
    let rowPromise!: Promise<boolean>;

    act(() => {
      rowPromise = keyed.runRowAction("i1", { module: "浏览器实例", action: "instance.start" }, async () => {
        await rowDeferred.promise;
        return "ok";
      });
    });

    // While i1 is acting, deleting i1 MUST be rejected by conflictRowId.
    await act(async () => {
      await keyed.runPageLock("delete", async () => { deleteRan = true; }, { conflictRowId: "i1" });
    });
    assert.equal(deleteRan, false, "delete must be blocked while target instance is acting");

    // Once row finishes, delete can proceed — and while delete holds pageLock, starting i1 is blocked.
    await act(async () => {
      rowDeferred.resolve();
      await rowPromise;
    });
    const delDeferred = deferred<void>();
    let delPromise!: Promise<void | undefined>;
    act(() => {
      delPromise = keyed.runPageLock("delete", async () => {
        deleteRan = true;
        await delDeferred.promise;
      }, { conflictRowId: "i1" });
    });
    let rowRanDuringDelete = false;
    await act(async () => {
      rowRanDuringDelete = await keyed.runRowAction("i1", { module: "浏览器实例", action: "instance.start" }, async () => "ok");
    });
    assert.equal(deleteRan, true);
    assert.equal(rowRanDuringDelete, false, "row action must be blocked while delete holds pageLock");
    await act(async () => {
      delDeferred.resolve();
      await delPromise;
    });
  } finally {
    unmount(root, container);
  }
});

// ---------------------------------------------------------------------------
// N5: NotificationCenter backdrop uses mousedown + isTopLayer (ignores stacked Modal & drag-out click)
// ---------------------------------------------------------------------------
test("N5: NotificationCenter ignores backdrop clicks while ConfirmDialog is stacked above and ignores drag-out click events", () => {
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(true);

  const { container, root } = mount(
    <>
      <NotificationCenter />
      <Modal open zIndex={60} title="顶层确认" onClose={() => {}}>
        <p>确认</p>
      </Modal>
    </>,
  );
  try {
    const ncBackdrop = container.querySelector<HTMLDivElement>(".z-50 > .bg-\\(--overlay\\)")!;
    assert.ok(ncBackdrop, "NotificationCenter backdrop must exist");

    // Stacked Modal is above NotificationCenter: mousedown on NotificationCenter backdrop must NOT close it.
    act(() => {
      ncBackdrop.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true }));
    });
    assert.equal(useNotificationStore.getState().centerOpen, true, "backdrop mousedown below top Modal must not close NotificationCenter");

    // Unmount top Modal -> now NotificationCenter is top layer; plain click (without mousedown) must NOT close it (drag-out safety),
    // while direct mousedown on backdrop DOES close it.
    act(() => {
      root.render(<NotificationCenter />);
    });
    const activeBackdrop = container.querySelector<HTMLDivElement>(".z-50 > .bg-\\(--overlay\\)")!;
    act(() => {
      activeBackdrop.dispatchEvent(new window.MouseEvent("click", { bubbles: true }));
    });
    assert.equal(useNotificationStore.getState().centerOpen, true, "click without backdrop mousedown must not close NotificationCenter");
    act(() => {
      activeBackdrop.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true }));
    });
    assert.equal(useNotificationStore.getState().centerOpen, false, "direct mousedown on top NotificationCenter backdrop must close it");
  } finally {
    useNotificationStore.getState().setCenterOpen(false);
    unmount(root, container);
  }
});
