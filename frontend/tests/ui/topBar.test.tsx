// UI regression tests for TopBar (src/components/layout/TopBar.tsx) and its
// inline notification feedback slot (NotificationToasts): single-line latest
// toast + "+N" badge, dismissing toast without clearing unread state, unread
// badge severity styling + tabular-nums, and opening NotificationCenter.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import TopBar from "../../src/components/layout/TopBar.tsx";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";

function mountTopBar() {
  useAppStore.setState({ page: "instances" });
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(false);

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<TopBar />);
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

test("TopBar renders latest important toast with +N tabular-nums badge and preserves unread on toast dismiss", () => {
  const { container, root } = mountTopBar();
  try {
    act(() => {
      useNotificationStore.getState().notify({
        kind: "info",
        summary: "第一条重点提示",
        important: true,
      });
      useNotificationStore.getState().notify({
        kind: "warning",
        summary: "第二条重点提示",
        important: true,
      });
      useNotificationStore.getState().notify({
        kind: "success",
        summary: "第三条最新提示",
        important: true,
      });
    });

    const toastEl = container.querySelector<HTMLElement>('[role="status"]');
    assert.ok(toastEl, "expected inline feedback toast in TopBar");
    assert.match(toastEl.textContent ?? "", /第三条最新提示/);
    assert.doesNotMatch(toastEl.textContent ?? "", /第一条重点提示/);

    const plusBadge = Array.from(toastEl.querySelectorAll("span")).find(
      (el) => el.textContent?.trim() === "+2",
    );
    assert.ok(plusBadge, "expected +2 queue count badge");
    assert.match(plusBadge.className, /\bfont-mono\b/);
    assert.match(plusBadge.className, /\btabular-nums\b/);

    // Dismissing the top-bar toast must NOT clear unreadCount or unreadSeverity
    const closeBtn = container.querySelector<HTMLButtonElement>('button[aria-label="关闭通知"]');
    assert.ok(closeBtn, "expected toast close button");
    act(() => {
      closeBtn.click();
    });

    const stateAfterDismiss = useNotificationStore.getState();
    assert.equal(stateAfterDismiss.unreadCount, 3);
    assert.equal(stateAfterDismiss.unreadSeverity, "warning");
    // Next toast in queue is now shown with +1
    assert.match(container.textContent ?? "", /第二条重点提示/);
    assert.match(container.textContent ?? "", /\+1/);
  } finally {
    cleanup(root, container);
  }
});

test("TopBar unread badge escalates severity color, uses tabular-nums, and clears when opening NotificationCenter", () => {
  const { container, root } = mountTopBar();
  try {
    const findUnreadBadge = () => {
      const bellBtn = Array.from(container.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("通知台"),
      );
      assert.ok(bellBtn, "expected 通知台 button");
      return {
        bellBtn,
        badge: bellBtn.querySelector<HTMLSpanElement>("span"),
      };
    };

    // Initially no unread badge
    assert.equal(findUnreadBadge().badge, null);

    // Info notification -> accent-soft badge
    act(() => {
      useNotificationStore.getState().notify({ kind: "info", summary: "普通消息" });
    });
    let { badge } = findUnreadBadge();
    assert.ok(badge);
    assert.equal(badge.textContent?.trim(), "1");
    assert.match(badge.className, /\bfont-mono\b/);
    assert.match(badge.className, /\btabular-nums\b/);
    assert.match(badge.className, /bg-\(--accent-soft\)/);

    // Warning notification -> escalates to warn-bg
    act(() => {
      useNotificationStore.getState().notify({ kind: "warning", summary: "警告消息" });
    });
    badge = findUnreadBadge().badge;
    assert.ok(badge);
    assert.equal(badge.textContent?.trim(), "2");
    assert.match(badge.className, /bg-\(--warn-bg\)/);

    // Error notification -> escalates to danger
    act(() => {
      useNotificationStore.getState().notify({ kind: "error", summary: "错误消息" });
    });
    badge = findUnreadBadge().badge;
    assert.ok(badge);
    assert.equal(badge.textContent?.trim(), "3");
    assert.match(badge.className, /bg-\(--danger\)/);

    // Clicking 通知台 opens center and clears unread badge
    act(() => {
      findUnreadBadge().bellBtn.click();
    });
    assert.equal(useNotificationStore.getState().centerOpen, true);
    assert.equal(useNotificationStore.getState().unreadCount, 0);
    assert.equal(findUnreadBadge().badge, null);
  } finally {
    cleanup(root, container);
  }
});
