import "./setup.ts";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot } from "react-dom/client";
import ProxyNodePicker from "../../src/components/ProxyNodePicker.tsx";

const NODES = [
  { id: "n1", sourceName: "S1", name: "JP 01", type: "ss" },
  { id: "n2", sourceName: "S1", name: "SG 02", type: "ss" },
];

test("ProxyNodePicker renders a fixed floating menu and flips upward near viewport bottom", () => {
  const origHeight = window.innerHeight;
  Object.defineProperty(window, "innerHeight", { value: 600, configurable: true });
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  let chosen = "";
  try {
    act(() => {
      root.render(
        <ProxyNodePicker
          nodes={NODES}
          value="n1"
          onChange={(id) => {
            chosen = id;
          }}
          ariaLabel="测试节点选择器"
        />,
      );
    });
    const trigger = container.querySelector('button[aria-label="测试节点选择器"]') as HTMLButtonElement;
    assert.ok(trigger);
    trigger.getBoundingClientRect = () =>
      ({
        top: 520,
        bottom: 552,
        left: 300,
        right: 524,
        width: 224,
        height: 32,
        x: 300,
        y: 520,
        toJSON: () => ({}),
      }) as DOMRect;

    act(() => {
      trigger.click();
    });

    const menu = container.querySelector('[data-picker-menu="true"]') as HTMLDivElement;
    assert.ok(menu, "floating picker menu should render inside component tree");
    assert.equal(menu.style.position, "fixed");
    assert.ok(menu.style.bottom !== "", "menu near viewport bottom should flip upward using bottom positioning");

    const sgBtn = Array.from(menu.querySelectorAll("button")).find((b) => b.textContent?.includes("SG 02"));
    assert.ok(sgBtn);
    act(() => {
      sgBtn.click();
    });
    assert.equal(chosen, "n2");
    assert.equal(container.querySelector('[data-picker-menu="true"]'), null);
    assert.equal(document.activeElement, trigger, "focus should return to trigger after choosing");
  } finally {
    act(() => root.unmount());
    container.remove();
    Object.defineProperty(window, "innerHeight", { value: origHeight, configurable: true });
  }
});

test("ProxyNodePicker closes on external scroll, ignores internal scroll, and clears query + restores focus on Escape", () => {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(
        <ProxyNodePicker
          nodes={NODES}
          value="n1"
          onChange={() => {}}
          ariaLabel="回归测试选择器"
        />,
      );
    });
    const trigger = container.querySelector('button[aria-label="回归测试选择器"]') as HTMLButtonElement;
    assert.ok(trigger);

    // Open and type a search query.
    act(() => {
      trigger.click();
    });
    const input = container.querySelector("input") as HTMLInputElement;
    assert.ok(input);
    act(() => {
      const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")?.set;
      setter?.call(input, "SG");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    assert.equal(input.value, "SG");

    // Internal menu scroll must keep the menu open.
    const menu = container.querySelector('[data-picker-menu="true"]') as HTMLDivElement;
    act(() => {
      menu.dispatchEvent(new Event("scroll", { bubbles: false }));
    });
    assert.ok(container.querySelector('[data-picker-menu="true"]'), "internal scroll should not close menu");

    // Escape closes menu, restores focus to trigger, and clears stale search query.
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    assert.equal(container.querySelector('[data-picker-menu="true"]'), null);
    assert.equal(document.activeElement, trigger, "Escape should restore focus to trigger");

    // Reopening should start with an empty search query.
    act(() => {
      trigger.click();
    });
    const reopenedInput = container.querySelector("input") as HTMLInputElement;
    assert.equal(reopenedInput.value, "", "stale search query must be cleared on close");

    // External scroll must close the floating menu.
    act(() => {
      window.dispatchEvent(new Event("scroll"));
    });
    assert.equal(container.querySelector('[data-picker-menu="true"]'), null, "external scroll should close menu");
  } finally {
    act(() => root.unmount());
    container.remove();
  }
});
