// Page-level UI tests for SettingsPage (src/pages/SettingsPage.tsx).
// Covers the two-card layout ("外观主题" & "本地存储"), removed legacy copy guards,
// 4-row local storage breakdown, OpenDirectory whitelist arguments, database &
// log degradation alerts, theme switching persistence without intrusive toast,
// and log capacity modal updates.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import SettingsPage from "../../src/pages/SettingsPage.tsx";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";
import type { DataView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service/models.ts";

// Binding method IDs from bindings/github.com/KPP69/DeBrowser/internal/service/*.ts.
const GET_DATA_VIEW_ID = 2768550906;
const OPEN_DIRECTORY_ID = 2573283988;
const RECORD_CLIENT_EVENT_ID = 2352367273;
const SET_LOG_CAPACITY_ID = 1400594823;
const SAVE_THEME_ID = 3806798152;

const MB = 1024 * 1024;

type TransportCall = { methodID: number; args: unknown[] };
type TransportHandler = (methodID: number, args: unknown[]) => Promise<unknown> | unknown;

const calls: TransportCall[] = [];
let handler: TransportHandler = () => null;

setTransport({
  call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
    const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
    calls.push({ methodID, args: callArgs });
    return await handler(methodID, callArgs);
  },
});

function makeDataView(overrides: Partial<DataView> = {}): DataView {
  return {
    appName: "DeBrowser",
    appVersion: "1.4.2",
    databaseStatus: "ok",
    databaseBytes: 2 * MB,
    profilesBytes: Math.round(1.5 * MB),
    instanceCount: 3,
    logCapacityLimitBytes: 100 * MB,
    logUsedBytes: 512 * 1024,
    logRemainingBytes: 100 * MB - 512 * 1024,
    logWriteErrors: 0,
    logHasCleanupErrors: false,
    ...overrides,
  };
}

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

function mountSettingsPage(initialTheme: "light" | "warm" | "dark" = "light") {
  useAppStore.setState({
    page: "settings",
    theme: initialTheme,
    status: { name: "DeBrowser", version: "1.4.2", database: "ok" },
  });
  document.documentElement.dataset.theme = initialTheme;
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(false);

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<SettingsPage />);
  });
  return { container, root };
}

function cleanup(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(false);
}

function findButton(container: HTMLElement, label: string): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll("button")).find(
    (b) => b.textContent?.trim() === label,
  );
  assert.ok(btn, `button "${label}" not found`);
  return btn as HTMLButtonElement;
}

test("SettingsPage renders two cards, 4 storage rows with real sizes, and excludes removed legacy copy", async () => {
  calls.length = 0;
  handler = (methodID) => {
    if (methodID === GET_DATA_VIEW_ID) return makeDataView();
    return null;
  };

  const { container, root } = mountSettingsPage();
  try {
    await flush();

    // Exactly two card headings: 外观主题 & 本地存储
    const headings = Array.from(container.querySelectorAll("h3")).map((h) =>
      h.textContent?.trim(),
    );
    assert.deepEqual(headings, ["外观主题", "本地存储"]);

    const fullText = container.textContent ?? "";
    assert.doesNotMatch(fullText, /日志导出/);
    assert.doesNotMatch(fullText, /切换后即时生效并自动保存，重启后保持/);
    assert.doesNotMatch(fullText, /Profiles/);
    assert.doesNotMatch(fullText, /本地存储（便携模式）/);

    // 4 local storage rows with real values and action buttons
    assert.match(fullText, /实例文件/);
    assert.match(fullText, /共\s*3\s*个实例\s*·\s*1\.50 MB/);

    assert.match(fullText, /应用数据/);
    assert.match(fullText, /数据库\s*2\.00 MB/);

    assert.match(fullText, /运行日志/);
    assert.match(fullText, /512\.0 KB\s*\/\s*100 MB/);

    assert.match(fullText, /程序目录/);
    assert.match(fullText, /DeBrowser\s*v1\.4\.2/);
    assert.doesNotMatch(fullText, /便携模式/);

    const openDirButtons = Array.from(container.querySelectorAll("button")).filter(
      (b) => b.textContent?.trim() === "打开目录",
    );
    assert.equal(openDirButtons.length, 3, "expected 3 打开目录 buttons");
    assert.ok(findButton(container, "打开程序目录"));
    assert.ok(findButton(container, "修改上限"));
  } finally {
    cleanup(root, container);
  }
});

test("SettingsPage directory buttons call OpenDirectory with whitelist targets", async () => {
  calls.length = 0;
  handler = (methodID) => {
    if (methodID === GET_DATA_VIEW_ID) return makeDataView();
    if (methodID === OPEN_DIRECTORY_ID) return null;
    return null;
  };

  const { container, root } = mountSettingsPage();
  try {
    await flush();

    const openDirButtons = Array.from(container.querySelectorAll("button")).filter(
      (b) => b.textContent?.trim() === "打开目录",
    ) as HTMLButtonElement[];
    assert.equal(openDirButtons.length, 3);
    const openRootButton = findButton(container, "打开程序目录");

    // Row 1: 实例文件 -> "profiles"
    act(() => {
      openDirButtons[0].click();
    });
    await flush();

    // Row 2: 应用数据 -> "data"
    act(() => {
      openDirButtons[1].click();
    });
    await flush();

    // Row 3: 运行日志 -> "logs"
    act(() => {
      openDirButtons[2].click();
    });
    await flush();

    // Row 4: 程序目录 -> "root"
    act(() => {
      openRootButton.click();
    });
    await flush();

    const openCalls = calls
      .filter((c) => c.methodID === OPEN_DIRECTORY_ID)
      .map((c) => c.args[0]);
    assert.deepEqual(openCalls, ["profiles", "data", "logs", "root"]);
  } finally {
    cleanup(root, container);
  }
});

test("SettingsPage shows database alert banner and log degradation warnings when unhealthy", async () => {
  calls.length = 0;
  handler = (methodID) => {
    if (methodID === GET_DATA_VIEW_ID) {
      return makeDataView({
        databaseStatus: "readonly",
        logWriteErrors: 5,
        logHasCleanupErrors: true,
      });
    }
    return null;
  };

  const { container, root } = mountSettingsPage();
  try {
    await flush();

    const alertEl = container.querySelector<HTMLElement>('[role="alert"]');
    assert.ok(alertEl, "expected top-level database alert banner");
    assert.match(
      alertEl.textContent ?? "",
      /本地数据库状态异常（readonly），请先检查数据目录读写权限或重启应用。/,
    );

    const fullText = container.textContent ?? "";
    assert.match(
      fullText,
      /有\s*5\s*条记录写入失败，日志系统已降级运行，业务操作不受影响。/,
    );
    assert.match(fullText, /部分日志清理曾失败，详情见运行日志。/);
  } finally {
    cleanup(root, container);
  }
});

test("SettingsPage theme switch persists without intrusive toast on success and rolls back on failure", async () => {
  calls.length = 0;
  let shouldFailSave = false;
  handler = (methodID) => {
    if (methodID === GET_DATA_VIEW_ID) return makeDataView();
    if (methodID === SAVE_THEME_ID) {
      if (shouldFailSave) {
        return Promise.reject(new Error("磁盘只读"));
      }
      return { theme: "dark" };
    }
    return null;
  };

  const { container, root } = mountSettingsPage("light");
  try {
    await flush();

    // Switch to dark theme -> succeeds silently (no intrusive toast)
    const darkBtn = findButton(container, "深色");
    act(() => {
      darkBtn.click();
    });
    await flush();

    const saveCalls = calls.filter((c) => c.methodID === SAVE_THEME_ID);
    assert.equal(saveCalls.length, 1);
    assert.equal(saveCalls[0].args[1], "dark");
    assert.equal(useAppStore.getState().theme, "dark");
    assert.equal(document.documentElement.dataset.theme, "dark");
    assert.equal(
      useNotificationStore.getState().toasts.length,
      0,
      "successful theme switch must not pop an intrusive toast",
    );
    assert.ok(
      calls.some((c) => c.methodID === RECORD_CLIENT_EVENT_ID),
      "expected operation feedback event to be recorded",
    );

    // Switch to warm theme when backend fails -> rolls back to dark & emits error toast
    shouldFailSave = true;
    const warmBtn = findButton(container, "暖色");
    act(() => {
      warmBtn.click();
    });
    await flush();

    assert.equal(useAppStore.getState().theme, "dark", "theme should roll back on failure");
    assert.equal(document.documentElement.dataset.theme, "dark");
    const toasts = useNotificationStore.getState().toasts;
    assert.equal(toasts.length, 1);
    assert.equal(toasts[0].kind, "error");
    assert.match(toasts[0].summary, /保存主题失败：磁盘只读/);
  } finally {
    cleanup(root, container);
  }
});

test("SettingsPage handles GetDataView failure with retry and updates log capacity via modal", async () => {
  calls.length = 0;
  let failLoad = true;
  let currentLimit = 100 * MB;

  handler = (methodID, args) => {
    if (methodID === GET_DATA_VIEW_ID) {
      if (failLoad) return Promise.reject(new Error("存储快照超时"));
      return makeDataView({ logCapacityLimitBytes: currentLimit });
    }
    if (methodID === SET_LOG_CAPACITY_ID) {
      currentLimit = args[1] as number;
      return null;
    }
    return null;
  };

  const { container, root } = mountSettingsPage();
  try {
    await flush();

    assert.match(container.textContent ?? "", /无法读取本地存储与日志信息：存储快照超时/);
    assert.equal(useNotificationStore.getState().toasts.length, 1);

    // Retry and succeed
    failLoad = false;
    act(() => {
      findButton(container, "重新加载").click();
    });
    await flush();

    assert.match(container.textContent ?? "", /512\.0 KB\s*\/\s*100 MB/);

    // Open capacity modal, choose 200 MB, save
    act(() => {
      findButton(container, "修改上限").click();
    });
    await flush();

    const radio200 = Array.from(document.querySelectorAll("label"))
      .find((label) => label.textContent?.trim() === "200 MB")
      ?.querySelector<HTMLInputElement>('input[type="radio"]');
    assert.ok(radio200, "200 MB radio option not found");
    act(() => {
      radio200.click();
    });

    const saveBtn = findButton(document.body, "保存");
    act(() => {
      saveBtn.click();
    });
    await flush();

    const setCapCalls = calls.filter((c) => c.methodID === SET_LOG_CAPACITY_ID);
    assert.equal(setCapCalls.length, 1);
    assert.equal(setCapCalls[0].args[1], 200 * MB);
    assert.match(container.textContent ?? "", /512\.0 KB\s*\/\s*200 MB/);
  } finally {
    cleanup(root, container);
  }
});
