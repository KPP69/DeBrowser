// UI regression tests for InstancesToolbar
// (src/components/instances/InstancesToolbar.tsx): selection-driven batch
// button enablement & semantic variants (stopped / running / mixed), and
// jitter-free font-mono tabular-nums on batch progress done/total.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import InstancesToolbar, {
  type InstancesToolbarProps,
} from "../../src/components/instances/InstancesToolbar.tsx";
import { summarizeBatchSelection } from "../../src/pages/instancesLogic.ts";

function renderToolbar(over: Partial<InstancesToolbarProps> = {}) {
  const calls: string[] = [];
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  const props: InstancesToolbarProps = {
    batchBusy: false,
    selectionSummary: {
      selectedCount: 0,
      canStartCount: 0,
      canStopCount: 0,
      canDeleteCount: 0,
    },
    batchProgress: null,
    pollPaused: false,
    onCreate: () => calls.push("create"),
    onOpenBatchCreate: () => calls.push("batchCreate"),
    onRunBatch: (action) => calls.push(`batch:${action}`),
    onClearSelection: () => calls.push("clear"),
    onRetryPoll: () => calls.push("retryPoll"),
    ...over,
  };
  act(() => {
    root.render(<InstancesToolbar {...props} />);
  });
  return { container, root, calls };
}

function cleanup(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
}

function buttonByText(container: HTMLDivElement, text: string): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll("button")).find((b) =>
    b.textContent?.includes(text),
  );
  assert.ok(btn, `expected button containing "${text}"`);
  return btn;
}

const SAMPLE_INSTANCES = [
  { id: "s1", name: "停用1", status: "stopped" },
  { id: "r1", name: "运行1", status: "running" },
];

test("InstancesToolbar enables and styles batch buttons according to stopped, running, and mixed selections", () => {
  // 1. Stopped-only selection: start (soft-accent) & delete (soft-danger) enabled; stop disabled (secondary)
  const stoppedSummary = summarizeBatchSelection(SAMPLE_INSTANCES, new Set(["s1"]));
  const stoppedView = renderToolbar({ selectionSummary: stoppedSummary });
  try {
    const startBtn = buttonByText(stoppedView.container, "批量启动");
    const stopBtn = buttonByText(stoppedView.container, "批量关闭");
    const deleteBtn = buttonByText(stoppedView.container, "批量删除");
    const clearBtn = buttonByText(stoppedView.container, "取消选择");

    assert.equal(startBtn.disabled, false);
    assert.match(startBtn.className, /bg-\(--accent-soft\)/);
    assert.equal(stopBtn.disabled, true);
    assert.match(stopBtn.className, /bg-\(--input-bg\)/);
    assert.equal(deleteBtn.disabled, false);
    assert.match(deleteBtn.className, /bg-\(--danger-bg\)/);
    assert.equal(clearBtn.disabled, false);

    act(() => {
      startBtn.click();
      deleteBtn.click();
      clearBtn.click();
    });
    assert.deepEqual(stoppedView.calls, ["batch:start", "batch:delete", "clear"]);
  } finally {
    cleanup(stoppedView.root, stoppedView.container);
  }

  // 2. Running-only selection: stop (soft-danger) enabled; start & delete disabled (secondary)
  const runningSummary = summarizeBatchSelection(SAMPLE_INSTANCES, new Set(["r1"]));
  const runningView = renderToolbar({ selectionSummary: runningSummary });
  try {
    const startBtn = buttonByText(runningView.container, "批量启动");
    const stopBtn = buttonByText(runningView.container, "批量关闭");
    const deleteBtn = buttonByText(runningView.container, "批量删除");

    assert.equal(startBtn.disabled, true);
    assert.match(startBtn.className, /bg-\(--input-bg\)/);
    assert.equal(stopBtn.disabled, false);
    assert.match(stopBtn.className, /bg-\(--danger-bg\)/);
    assert.equal(deleteBtn.disabled, true);
    assert.match(deleteBtn.className, /bg-\(--input-bg\)/);
  } finally {
    cleanup(runningView.root, runningView.container);
  }

  // 3. Mixed selection: all three enabled with semantic variants
  const mixedSummary = summarizeBatchSelection(SAMPLE_INSTANCES, new Set(["s1", "r1"]));
  const mixedView = renderToolbar({ selectionSummary: mixedSummary });
  try {
    const startBtn = buttonByText(mixedView.container, "批量启动");
    const stopBtn = buttonByText(mixedView.container, "批量关闭");
    const deleteBtn = buttonByText(mixedView.container, "批量删除");

    assert.equal(startBtn.disabled, false);
    assert.match(startBtn.className, /bg-\(--accent-soft\)/);
    assert.equal(stopBtn.disabled, false);
    assert.match(stopBtn.className, /bg-\(--danger-bg\)/);
    assert.equal(deleteBtn.disabled, false);
    assert.match(deleteBtn.className, /bg-\(--danger-bg\)/);
  } finally {
    cleanup(mixedView.root, mixedView.container);
  }
});

test("InstancesToolbar renders batchProgress done/total with font-mono tabular-nums and disables buttons when busy", () => {
  const mixedSummary = summarizeBatchSelection(SAMPLE_INSTANCES, new Set(["s1", "r1"]));
  const { container, root } = renderToolbar({
    batchBusy: true,
    selectionSummary: mixedSummary,
    batchProgress: { verb: "启动", done: 2, total: 5, current: "实例-2" },
  });
  try {
    const statusEl = container.querySelector<HTMLElement>('[role="status"]');
    assert.ok(statusEl, "expected live status badge for batch progress");
    assert.match(statusEl.textContent ?? "", /正在批量启动：2\/5 · 实例-2/);
    assert.match(statusEl.className, /\bfont-mono\b/);
    assert.match(statusEl.className, /\btabular-nums\b/);

    for (const label of ["新建实例", "批量创建", "批量启动", "批量关闭", "批量删除", "取消选择"]) {
      assert.equal(buttonByText(container, label).disabled, true, `${label} should be disabled when batchBusy`);
    }
  } finally {
    cleanup(root, container);
  }
});
