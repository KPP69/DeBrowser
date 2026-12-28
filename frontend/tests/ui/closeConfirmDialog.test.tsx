// UI regression tests for main window close confirmation dialog in App.tsx:
// 1. App emits app:ready on mount so backend knows the UI can handle close prompts.
// 2. Receiving app:close-requested opens the confirmation dialog and emits app:close-prompt-ack.
// 3. Clicking 取消 or pressing Escape closes the dialog without emitting app:confirm-close.
// 4. Clicking 确认退出 emits app:confirm-close exactly once (double-click guarded).
// 5. If Events.Emit(app:confirm-close) rejects, closing state recovers so the dialog is never trapped.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import App from "../../src/App.tsx";
import { AppEvents } from "../../src/lib/events.ts";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";

const GET_SETTINGS_ID = 3087195619;
const GET_STATUS_ID = 1913897432;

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

function mountApp() {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<App />);
  });
  return { container, root };
}

function unmountApp(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
}

function dispatchBackendEvent(name: string, data: unknown = null) {
  const wails = (window as unknown as { _wails?: { dispatchWailsEvent?: (ev: { name: string; data: unknown }) => void } })._wails;
  assert.ok(wails?.dispatchWailsEvent, "Wails event dispatcher should be initialized");
  act(() => {
    wails.dispatchWailsEvent!({ name, data });
  });
}

function findButtonByText(container: HTMLElement, text: string): HTMLButtonElement | undefined {
  return Array.from(container.querySelectorAll("button")).find(
    (btn) => btn.textContent?.trim() === text,
  );
}

test("App close confirmation: ack, cancel, Escape, and single-emit confirm flow", async () => {
  resetStores();
  const emittedEvents: string[] = [];
  const emittedEventPayloads: Array<{ name: string; data: unknown }> = [];

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const payload = (args ?? {}) as { methodID?: number; name?: string; data?: unknown };
      if (typeof payload.name === "string") {
        emittedEvents.push(payload.name);
        emittedEventPayloads.push({ name: payload.name, data: payload.data });
        return false;
      }
      if (payload.methodID === GET_SETTINGS_ID) {
        return { theme: "light" };
      }
      if (payload.methodID === GET_STATUS_ID) {
        return { version: "test", runningCount: 0, totalCount: 0 };
      }
      return [];
    },
  });

  const { container, root } = mountApp();
  try {
    await flush();

    // 1. Mount must notify backend that frontend is ready.
    assert.ok(
      emittedEvents.includes(AppEvents.FrontendReady),
      `expected ${AppEvents.FrontendReady} to be emitted on mount, got ${JSON.stringify(emittedEvents)}`,
    );
    assert.equal(container.querySelector('[role="dialog"]'), null, "dialog should be closed initially");

    // 2. Backend sends app:close-requested with seq=2 -> dialog opens and echoes seq=2 in app:close-prompt-ack.
    dispatchBackendEvent(AppEvents.CloseRequested, 2);
    await flush(2);
    const dialog = container.querySelector('[role="dialog"]');
    assert.ok(dialog, "close confirmation dialog should open on app:close-requested");
    assert.ok(dialog.textContent?.includes("确认退出 DeBrowser 吗？"), "dialog should display confirmation text");
    const ackEvents = emittedEventPayloads.filter((e) => e.name === AppEvents.ClosePromptAck);
    assert.equal(ackEvents.length, 1, "opening close dialog must emit app:close-prompt-ack");
    assert.equal(ackEvents[0].data, 2, "app:close-prompt-ack must echo close request sequence");

    // 3. Clicking 取消 closes dialog without emitting app:confirm-close.
    const cancelBtn = findButtonByText(container, "取消");
    assert.ok(cancelBtn, "取消 button should be rendered");
    act(() => {
      cancelBtn.click();
    });
    await flush(2);
    assert.equal(container.querySelector('[role="dialog"]'), null, "clicking 取消 should dismiss dialog");
    assert.equal(
      emittedEvents.filter((e) => e === AppEvents.ConfirmClose).length,
      0,
      "取消 must not emit app:confirm-close",
    );

    // 4. Re-open with { seq, runningCount } payload -> shows runningCount, echoes numeric seq, and Escape dismisses.
    dispatchBackendEvent(AppEvents.CloseRequested, { seq: 5, runningCount: 3 });
    await flush(2);
    const secondDialog = container.querySelector('[role="dialog"]');
    assert.ok(secondDialog, "dialog should re-open on second close request");
    assert.ok(secondDialog.textContent?.includes("当前有 3 个浏览器实例正在运行"), "dialog should display runningCount");
    const ackAfterObj = emittedEventPayloads.filter((e) => e.name === AppEvents.ClosePromptAck);
    assert.equal(ackAfterObj[ackAfterObj.length - 1]?.data, 5, "app:close-prompt-ack must echo numeric seq from object payload");
    act(() => {
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    await flush(2);
    assert.equal(container.querySelector('[role="dialog"]'), null, "Escape should dismiss dialog");
    assert.equal(
      emittedEvents.filter((e) => e === AppEvents.ConfirmClose).length,
      0,
      "Escape must not emit app:confirm-close",
    );

    // 5. Re-open and click 确认退出 twice -> emits app:confirm-close exactly once.
    dispatchBackendEvent(AppEvents.CloseRequested);
    await flush(2);
    const confirmBtn = findButtonByText(container, "确认退出");
    assert.ok(confirmBtn, "确认退出 button should be rendered");
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    await flush(2);
    assert.equal(
      emittedEvents.filter((e) => e === AppEvents.ConfirmClose).length,
      1,
      "确认退出 must emit app:confirm-close exactly once",
    );
    assert.ok(
      findButtonByText(container, "正在退出...")?.disabled,
      "confirm button should enter disabled busy state after confirmation",
    );
  } finally {
    unmountApp(root, container);
    resetStores();
  }
});

test("App close confirmation recovers cleanly when Events.Emit(app:confirm-close) rejects", async () => {
  resetStores();
  let rejectConfirm = true;
  let confirmAttempts = 0;

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const payload = (args ?? {}) as { methodID?: number; name?: string };
      if (payload.name === AppEvents.ConfirmClose) {
        confirmAttempts += 1;
        if (rejectConfirm) {
          throw new Error("transport disconnected");
        }
        return false;
      }
      if (typeof payload.name === "string") {
        return false;
      }
      if (payload.methodID === GET_SETTINGS_ID) {
        return { theme: "light" };
      }
      if (payload.methodID === GET_STATUS_ID) {
        return { version: "test", runningCount: 0, totalCount: 0 };
      }
      return [];
    },
  });

  const { container, root } = mountApp();
  try {
    await flush();
    dispatchBackendEvent(AppEvents.CloseRequested);
    await flush(2);

    const confirmBtn = findButtonByText(container, "确认退出");
    assert.ok(confirmBtn);
    act(() => {
      confirmBtn.click();
    });
    await flush(4);

    assert.equal(confirmAttempts, 1);
    assert.equal(findButtonByText(container, "确认退出")?.disabled, false, "confirm button must re-enable after emit failure");
    assert.equal(findButtonByText(container, "取消")?.disabled, false, "cancel button must re-enable after emit failure");
    assert.ok(
      useNotificationStore.getState().toasts.some((t) => t.summary.includes("退出请求发送失败")),
      "emit failure should surface an error toast",
    );

    // Escape must dismiss the dialog once recovered.
    act(() => {
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    await flush(2);
    assert.equal(container.querySelector('[role="dialog"]'), null, "Escape must dismiss dialog after emit failure recovery");
  } finally {
    unmountApp(root, container);
    resetStores();
  }
});
