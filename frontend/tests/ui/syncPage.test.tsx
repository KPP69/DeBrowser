// Page-level UI tests for SyncPage (src/pages/SyncPage.tsx).
// Covers loading state, empty / no-running-instances state, active running
// session (master & follower participant list), start/stop/pause/resume sync
// interactions, and status / monitor / operation error paths.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import SyncPage from "../../src/pages/SyncPage.tsx";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";
import type {
  SyncCandidate,
  SyncMonitor,
  SyncStateView,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service/models.ts";

// Binding method IDs from bindings/github.com/KPP69/DeBrowser/internal/service/syncservice.ts.
const ARRANGE_SYNC_WINDOWS_ID = 3619196690;
const GET_SYNC_CANDIDATES_ID = 2682537635;
const GET_SYNC_STATE_ID = 2179054590;
const LIST_SYNC_MONITORS_ID = 897972822;
const PAUSE_SYNC_ID = 739763575;
const RESUME_SYNC_ID = 1244477266;
const START_SYNC_ID = 179008001;
const STOP_SYNC_ID = 3456815841;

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

const DEFAULT_MONITORS: SyncMonitor[] = [
  { id: 1, primary: true, label: "主显示器 1920×1080" },
];

const STOPPED_STATE: SyncStateView = {
  phase: "已停止",
  phaseCode: "stopped",
  masterId: "",
  participants: [],
  hasSavedPlacements: false,
  pauseReason: "",
  lastStopReason: "",
  mirrorWarning: "",
};

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

function mountSyncPage() {
  useAppStore.setState({ page: "sync" });
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(false);

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<SyncPage />);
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

test("SyncPage shows loading state before initial sync snapshot resolves", async () => {
  calls.length = 0;
  let resolveCandidates!: (v: SyncCandidate[]) => void;
  let resolveState!: (v: SyncStateView) => void;

  handler = (methodID) => {
    if (methodID === LIST_SYNC_MONITORS_ID) return DEFAULT_MONITORS;
    if (methodID === GET_SYNC_CANDIDATES_ID) {
      return new Promise<SyncCandidate[]>((resolve) => {
        resolveCandidates = resolve;
      });
    }
    if (methodID === GET_SYNC_STATE_ID) {
      return new Promise<SyncStateView>((resolve) => {
        resolveState = resolve;
      });
    }
    return null;
  };

  const { container, root } = mountSyncPage();
  try {
    assert.match(container.textContent ?? "", /正在加载同步状态…/);
    assert.equal(findButton(container, "开始同步").disabled, true);

    resolveCandidates([]);
    resolveState(STOPPED_STATE);
    await flush();

    assert.doesNotMatch(container.textContent ?? "", /正在加载同步状态…/);
  } finally {
    cleanup(root, container);
  }
});

test("SyncPage renders empty state and disables selection when no running instances are available", async () => {
  calls.length = 0;
  let candidates: SyncCandidate[] = [];

  handler = (methodID) => {
    if (methodID === LIST_SYNC_MONITORS_ID) return DEFAULT_MONITORS;
    if (methodID === GET_SYNC_CANDIDATES_ID) return candidates;
    if (methodID === GET_SYNC_STATE_ID) return STOPPED_STATE;
    return null;
  };

  // 1. Empty state (no instances at all)
  const first = mountSyncPage();
  try {
    await flush();
    assert.match(
      first.container.textContent ?? "",
      /尚无浏览器实例。请先在「浏览器实例」中创建并启动实例。/,
    );
    assert.equal(findButton(first.container, "开始同步").disabled, true);
    assert.equal(findButton(first.container, "排列窗口").disabled, true);
  } finally {
    cleanup(first.root, first.container);
  }

  // 2. No running instances state (instances exist, but none have CDP available)
  candidates = [
    {
      instanceId: "inst-stopped-1",
      name: "账号 A",
      kernelName: "Chrome 131",
      running: false,
      cdpAvailable: false,
      reason: "实例未运行",
    },
  ];

  const second = mountSyncPage();
  try {
    await flush();
    const text = second.container.textContent ?? "";
    assert.match(text, /账号 A/);
    assert.match(text, /Chrome 131/);
    assert.match(text, /实例未运行/);

    const radio = second.container.querySelector<HTMLInputElement>('input[type="radio"]');
    const checkbox = second.container.querySelector<HTMLInputElement>('input[type="checkbox"]');
    assert.ok(radio && checkbox);
    assert.equal(radio.disabled, true);
    assert.equal(checkbox.disabled, true);
    assert.equal(findButton(second.container, "开始同步").disabled, true);
  } finally {
    cleanup(second.root, second.container);
  }
});

test("SyncPage renders active running session with master/follower status and supports pause/resume", async () => {
  calls.length = 0;
  const candidates: SyncCandidate[] = [
    {
      instanceId: "inst-1",
      name: "主控号",
      kernelName: "Chrome 131",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
    {
      instanceId: "inst-2",
      name: "跟随号 1",
      kernelName: "Chrome 131",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
    {
      instanceId: "inst-3",
      name: "跟随号 2",
      kernelName: "Edge 130",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
  ];

  let syncState: SyncStateView = {
    phase: "同步中",
    phaseCode: "running",
    masterId: "inst-1",
    hasSavedPlacements: false,
    pauseReason: "",
    lastStopReason: "",
    mirrorWarning: "",
    participants: [
      { instanceId: "inst-1", name: "主控号", role: "master", status: "同步中", reason: "" },
      { instanceId: "inst-2", name: "跟随号 1", role: "follower", status: "同步中", reason: "" },
      {
        instanceId: "inst-3",
        name: "跟随号 2",
        role: "follower",
        status: "失败",
        reason: "页面连接断开",
      },
    ],
  };

  handler = (methodID) => {
    if (methodID === LIST_SYNC_MONITORS_ID) return DEFAULT_MONITORS;
    if (methodID === GET_SYNC_CANDIDATES_ID) return candidates;
    if (methodID === GET_SYNC_STATE_ID) return syncState;
    if (methodID === PAUSE_SYNC_ID) {
      syncState = { ...syncState, phase: "已暂停", phaseCode: "paused" };
      return syncState;
    }
    if (methodID === RESUME_SYNC_ID) {
      syncState = { ...syncState, phase: "同步中", phaseCode: "running" };
      return syncState;
    }
    return null;
  };

  const { container, root } = mountSyncPage();
  try {
    await flush();

    const text = container.textContent ?? "";
    assert.match(text, /主控号/);
    assert.match(text, /跟随号 1/);
    assert.match(text, /跟随号 2/);
    assert.match(text, /失败（页面连接断开）/);
    assert.ok(findButton(container, "停止同步"));
    assert.ok(findButton(container, "暂停"));

    // Master radio & follower checkboxes are locked while session is active
    const radios = Array.from(
      container.querySelectorAll<HTMLInputElement>('input[type="radio"]'),
    );
    const checkboxes = Array.from(
      container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
    );
    assert.equal(radios.length, 3);
    assert.equal(radios[0].checked, true, "master radio should reflect active masterId");
    assert.ok(radios.every((r) => r.disabled), "all master radios disabled during active session");
    assert.ok(
      checkboxes.every((c) => c.disabled),
      "all follower checkboxes disabled during active session",
    );

    // Pause -> transitions to paused with 恢复 button
    act(() => {
      findButton(container, "暂停").click();
    });
    await flush();
    assert.equal(calls.filter((c) => c.methodID === PAUSE_SYNC_ID).length, 1);
    assert.ok(findButton(container, "恢复"));

    // Resume -> transitions back to running
    act(() => {
      findButton(container, "恢复").click();
    });
    await flush();
    assert.equal(calls.filter((c) => c.methodID === RESUME_SYNC_ID).length, 1);
    assert.ok(findButton(container, "暂停"));
  } finally {
    cleanup(root, container);
  }
});

test("SyncPage selects master & follower, starts sync, and stops sync", async () => {
  calls.length = 0;
  const candidates: SyncCandidate[] = [
    {
      instanceId: "m-1",
      name: "实例一",
      kernelName: "Chrome 131",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
    {
      instanceId: "f-1",
      name: "实例二",
      kernelName: "Chrome 131",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
  ];
  let syncState: SyncStateView = STOPPED_STATE;

  handler = (methodID, args) => {
    if (methodID === ARRANGE_SYNC_WINDOWS_ID) return null;
    if (methodID === LIST_SYNC_MONITORS_ID) return DEFAULT_MONITORS;
    if (methodID === GET_SYNC_CANDIDATES_ID) return candidates;
    if (methodID === GET_SYNC_STATE_ID) return syncState;
    if (methodID === START_SYNC_ID) {
      const masterId = args[1] as string;
      const followerIds = (args[2] as string[]) ?? [];
      syncState = {
        phase: "同步中",
        phaseCode: "running",
        masterId,
        hasSavedPlacements: false,
        pauseReason: "",
        lastStopReason: "",
        mirrorWarning: "",
        participants: [
          { instanceId: masterId, name: "实例一", role: "master", status: "同步中", reason: "" },
          ...followerIds.map((id) => ({
            instanceId: id,
            name: "实例二",
            role: "follower",
            status: "同步中",
            reason: "",
          })),
        ],
      };
      return syncState;
    }
    if (methodID === STOP_SYNC_ID) {
      syncState = STOPPED_STATE;
      return syncState;
    }
    return null;
  };

  const { container, root } = mountSyncPage();
  try {
    await flush();

    const rows = Array.from(container.querySelectorAll("tbody tr"));
    assert.equal(rows.length, 2);

    const startBtn = findButton(container, "开始同步");
    assert.equal(startBtn.disabled, true, "cannot start before selecting master and follower");

    // Pick 实例一 as master and 实例二 as follower
    const masterRadio = rows[0].querySelector<HTMLInputElement>('input[type="radio"]')!;
    const followerCheckbox = rows[1].querySelector<HTMLInputElement>('input[type="checkbox"]')!;

    act(() => {
      masterRadio.click();
    });
    act(() => {
      followerCheckbox.click();
    });

    assert.equal(findButton(container, "开始同步").disabled, false);

    // Start sync
    act(() => {
      findButton(container, "开始同步").click();
    });
    await flush();

    const arrangeCalls = calls.filter((c) => c.methodID === ARRANGE_SYNC_WINDOWS_ID);
    assert.equal(arrangeCalls.length, 1);
    assert.deepEqual(arrangeCalls[0].args[1], ["m-1", "f-1"]);
    assert.equal(arrangeCalls[0].args[2], 1);

    const startCalls = calls.filter((c) => c.methodID === START_SYNC_ID);
    assert.equal(startCalls.length, 1);
    assert.equal(startCalls[0].args[1], "m-1");
    assert.deepEqual(startCalls[0].args[2], ["f-1"]);
    assert.ok(findButton(container, "停止同步"));

    // Stop sync
    act(() => {
      findButton(container, "停止同步").click();
    });
    await flush();

    assert.equal(calls.filter((c) => c.methodID === STOP_SYNC_ID).length, 1);
    assert.ok(findButton(container, "开始同步"));
    assert.match(container.textContent ?? "", /已停止/);
  } finally {
    cleanup(root, container);
  }
});

test("SyncPage surfaces status load error, monitor load error, and start sync failure toast", async () => {
  calls.length = 0;
  let failStatus = true;
  let failMonitors = true;
  const candidates: SyncCandidate[] = [
    {
      instanceId: "m-1",
      name: "实例一",
      kernelName: "Chrome",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
    {
      instanceId: "f-1",
      name: "实例二",
      kernelName: "Chrome",
      running: true,
      cdpAvailable: true,
      reason: "",
    },
  ];

  handler = (methodID) => {
    if (methodID === LIST_SYNC_MONITORS_ID) {
      if (failMonitors) return Promise.reject(new Error("未检测到显示器"));
      return DEFAULT_MONITORS;
    }
    if (methodID === GET_SYNC_CANDIDATES_ID) {
      if (failStatus) return Promise.reject(new Error("后端通道不可用"));
      return candidates;
    }
    if (methodID === GET_SYNC_STATE_ID) {
      if (failStatus) return Promise.reject(new Error("后端通道不可用"));
      return STOPPED_STATE;
    }
    if (methodID === START_SYNC_ID) {
      return Promise.reject(new Error("主控 CDP 端口拒绝连接"));
    }
    return null;
  };

  const { container, root } = mountSyncPage();
  try {
    await flush();

    const text = container.textContent ?? "";
    assert.match(text, /同步状态读取失败：后端通道不可用/);
    assert.match(text, /显示器列表读取失败：未检测到显示器/);

    // Recover both monitors and status
    useNotificationStore.getState().clearAll();
    failMonitors = false;
    failStatus = false;

    const reloadButtons = Array.from(container.querySelectorAll("button")).filter(
      (b) => b.textContent?.trim() === "重新加载",
    ) as HTMLButtonElement[];
    assert.equal(reloadButtons.length, 2, "expected monitor and status 重新加载 buttons");
    act(() => {
      reloadButtons[0].click();
      reloadButtons[1].click();
    });
    await flush();

    assert.doesNotMatch(container.textContent ?? "", /同步状态读取失败/);
    assert.doesNotMatch(container.textContent ?? "", /显示器列表读取失败/);
    assert.equal(container.querySelectorAll("select option").length, 1);

    // Select master & follower, attempt StartSync -> surfaces error toast
    const rows = Array.from(container.querySelectorAll("tbody tr"));
    act(() => {
      rows[0].querySelector<HTMLInputElement>('input[type="radio"]')!.click();
    });
    act(() => {
      rows[1].querySelector<HTMLInputElement>('input[type="checkbox"]')!.click();
    });
    act(() => {
      findButton(container, "开始同步").click();
    });
    await flush();

    const toasts = useNotificationStore.getState().toasts;
    assert.equal(toasts.length, 1);
    assert.equal(toasts[0].kind, "error");
    assert.match(toasts[0].summary, /主控 CDP 端口拒绝连接/);
    assert.ok(findButton(container, "开始同步"));
  } finally {
    cleanup(root, container);
  }
});
