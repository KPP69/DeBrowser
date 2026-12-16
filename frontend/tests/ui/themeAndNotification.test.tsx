// UI regression tests for:
// 1. App startup GetSettings() theme race vs manual user setTheme() (themeVersion guard).
// 2. notifyError default important: true invariant (with explicit { important: false } opt-out).
// 3. NotificationCenter rendering all 4 kinds (success/warning/error/info) and
//    ignoring Escape while IME is composing (isComposing: true / keyCode === 229).
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import App from "../../src/App.tsx";
import TopBar from "../../src/components/layout/TopBar.tsx";
import NotificationCenter from "../../src/components/notifications/NotificationCenter.tsx";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import {
  notify,
  notifyError,
  notifySuccess,
  notifyWarning,
  useNotificationStore,
} from "../../src/stores/useNotificationStore.ts";

const GET_SETTINGS_ID = 3087195619;
const GET_STATUS_ID = 1913897432;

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

function resetStores() {
  document.documentElement.dataset.theme = "light";
  useAppStore.setState({
    page: "instances",
    status: null,
    theme: "light",
    themeVersion: 0,
  });
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(false);
}

function mountElement(element: React.ReactElement) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(element);
  });
  return { container, root };
}

function unmountElement(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
}

function dispatchEscape(opts: { isComposing?: boolean; keyCode?: number } = {}) {
  const evt = new window.KeyboardEvent("keydown", {
    key: "Escape",
    isComposing: opts.isComposing ?? false,
    bubbles: true,
    cancelable: true,
  });
  if (opts.keyCode !== undefined) {
    Object.defineProperty(evt, "keyCode", {
      value: opts.keyCode,
      configurable: true,
    });
  }
  act(() => {
    document.dispatchEvent(evt);
  });
}

// ---------- 主题启动竞态回归测试 ----------

test("App startup: delayed GetSettings() never overwrites a manual setTheme() choice", async () => {
  resetStores();
  const settingsDeferred = deferred<{ theme: string }>();
  let getSettingsCalls = 0;

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = (args ?? {}) as { methodID?: number };
      if (methodID === GET_SETTINGS_ID) {
        getSettingsCalls += 1;
        return settingsDeferred.promise;
      }
      if (methodID === GET_STATUS_ID) {
        return { version: "test", runningCount: 0, totalCount: 0 };
      }
      return [];
    },
  });

  const { container, root } = mountElement(<App />);
  try {
    await flush();
    assert.equal(getSettingsCalls, 1, "App should call GetSettings() on startup");
    assert.equal(useAppStore.getState().theme, "light");
    assert.equal(useAppStore.getState().themeVersion, 0);

    // User manually switches to "dark" before GetSettings() resolves.
    act(() => {
      useAppStore.getState().setTheme("dark");
    });
    assert.equal(useAppStore.getState().theme, "dark");
    assert.equal(useAppStore.getState().themeVersion, 1);
    assert.equal(document.documentElement.dataset.theme, "dark");

    // Stale GetSettings() resolves late with old theme "light".
    await act(async () => {
      settingsDeferred.resolve({ theme: "light" });
      await new Promise((r) => setTimeout(r, 0));
    });
    await flush();

    // Must NOT overwrite the user's "dark" choice or advance themeVersion again.
    assert.equal(useAppStore.getState().theme, "dark");
    assert.equal(useAppStore.getState().themeVersion, 1);
    assert.equal(document.documentElement.dataset.theme, "dark");
  } finally {
    unmountElement(root, container);
    resetStores();
  }
});

test("App startup: GetSettings() applies saved initial theme when user has not switched manually", async () => {
  resetStores();
  const settingsDeferred = deferred<{ theme: string }>();

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = (args ?? {}) as { methodID?: number };
      if (methodID === GET_SETTINGS_ID) {
        return settingsDeferred.promise;
      }
      if (methodID === GET_STATUS_ID) {
        return { version: "test", runningCount: 0, totalCount: 0 };
      }
      return [];
    },
  });

  const { container, root } = mountElement(<App />);
  try {
    await flush();
    assert.equal(useAppStore.getState().theme, "light");
    assert.equal(useAppStore.getState().themeVersion, 0);

    await act(async () => {
      settingsDeferred.resolve({ theme: "warm" });
      await new Promise((r) => setTimeout(r, 0));
    });
    await flush();

    assert.equal(useAppStore.getState().theme, "warm");
    assert.equal(useAppStore.getState().themeVersion, 1);
    assert.equal(document.documentElement.dataset.theme, "warm");
  } finally {
    unmountElement(root, container);
    resetStores();
  }
});

// ---------- notifyError 默认 important: true 强约束测试 ----------

test("notifyError defaults to important: true and triggers TopBar toast; explicit { important: false } suppresses toast", () => {
  resetStores();
  const { container, root } = mountElement(<TopBar />);
  try {
    // Default notifyError -> important: true -> appears in notifications AND TopBar toast slot.
    act(() => {
      notifyError("连接内核失败", { detail: "timeout" });
    });

    let st = useNotificationStore.getState();
    assert.equal(st.notifications.length, 1);
    assert.equal(st.notifications[0].kind, "error");
    assert.equal(st.notifications[0].important, true);
    assert.equal(st.toasts.length, 1);
    assert.equal(st.toasts[0].summary, "连接内核失败");

    const toastEl = container.querySelector<HTMLElement>('[role="status"]');
    assert.ok(toastEl, "default notifyError must render TopBar feedback toast");
    assert.match(toastEl.textContent ?? "", /连接内核失败/);

    // Explicit { important: false } -> respects caller: enters NotificationCenter only, no toast.
    act(() => {
      useNotificationStore.getState().clearAll();
      notifyError("静默错误记录", { important: false });
    });

    st = useNotificationStore.getState();
    assert.equal(st.notifications.length, 1);
    assert.equal(st.notifications[0].kind, "error");
    assert.equal(st.notifications[0].important, false);
    assert.equal(st.toasts.length, 0);
    assert.equal(
      container.querySelector('[role="status"]'),
      null,
      "notifyError with { important: false } must not pop a TopBar toast",
    );

    // Other helpers still default to important: false.
    act(() => {
      notifySuccess("普通成功");
      notifyWarning("普通警告");
      notify("info", "普通信息");
    });
    st = useNotificationStore.getState();
    assert.equal(st.notifications.length, 4);
    assert.equal(st.toasts.length, 0);
  } finally {
    unmountElement(root, container);
    resetStores();
  }
});

// ---------- NotificationCenter 全状态渲染与 IME Escape 守卫 ----------

test("NotificationCenter renders all 4 kinds (success/warning/error/info) without crashing", () => {
  resetStores();
  const { container, root } = mountElement(<NotificationCenter />);
  try {
    act(() => {
      notifySuccess("启动实例成功", { detail: "耗时 120ms" });
      notifyWarning("代理节点延迟较高", {
        items: [
          { name: "节点 A", status: "success" },
          { name: "节点 B", status: "skipped", reason: "已禁用" },
        ],
      });
      notifyError("保存配置失败", {
        detail: "磁盘权限不足",
        items: [{ name: "settings.json", status: "failed", reason: "EACCES" }],
      });
      notify("info", "已完成书签同步");
      useNotificationStore.getState().setCenterOpen(true);
    });

    const drawer = container.querySelector("aside.notification-drawer");
    assert.ok(drawer, "NotificationCenter drawer should be rendered");
    const text = drawer.textContent ?? "";
    assert.match(text, /启动实例成功/);
    assert.match(text, /代理节点延迟较高/);
    assert.match(text, /保存配置失败/);
    assert.match(text, /已完成书签同步/);
    assert.match(text, /耗时 120ms/);
    assert.match(text, /磁盘权限不足/);

    // Expand itemized results to ensure all item status badges (success/failed/skipped) render cleanly.
    const expandButtons = Array.from(drawer.querySelectorAll("button")).filter((btn) =>
      btn.textContent?.includes("查看逐项结果"),
    );
    assert.equal(expandButtons.length, 2);
    for (const btn of expandButtons) {
      act(() => {
        btn.click();
      });
    }
    const expandedText = drawer.textContent ?? "";
    assert.match(expandedText, /节点 A/);
    assert.match(expandedText, /节点 B/);
    assert.match(expandedText, /settings\.json/);
    assert.match(expandedText, /EACCES/);
  } finally {
    unmountElement(root, container);
    resetStores();
  }
});

test("NotificationCenter ignores Escape during IME composition (isComposing / keyCode 229) and closes on plain Escape", () => {
  resetStores();
  const { container, root } = mountElement(<NotificationCenter />);
  try {
    act(() => {
      notify("info", "测试抽屉关闭");
      useNotificationStore.getState().setCenterOpen(true);
    });
    assert.equal(useNotificationStore.getState().centerOpen, true);
    assert.ok(container.querySelector("aside.notification-drawer"));

    // Escape while isComposing: true must NOT close drawer.
    dispatchEscape({ isComposing: true, keyCode: 27 });
    assert.equal(
      useNotificationStore.getState().centerOpen,
      true,
      "Escape with isComposing=true must keep NotificationCenter open",
    );
    assert.ok(container.querySelector("aside.notification-drawer"));

    // Escape with keyCode === 229 (IME Process key) must NOT close drawer.
    dispatchEscape({ isComposing: false, keyCode: 229 });
    assert.equal(
      useNotificationStore.getState().centerOpen,
      true,
      "Escape with keyCode=229 must keep NotificationCenter open",
    );
    assert.ok(container.querySelector("aside.notification-drawer"));

    // Plain Escape (not composing, keyCode 27) MUST close drawer.
    dispatchEscape({ isComposing: false, keyCode: 27 });
    assert.equal(
      useNotificationStore.getState().centerOpen,
      false,
      "Plain Escape must close NotificationCenter",
    );
    assert.equal(container.querySelector("aside.notification-drawer"), null);
  } finally {
    unmountElement(root, container);
    resetStores();
  }
});
