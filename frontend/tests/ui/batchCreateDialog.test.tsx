/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import BatchCreateDialog, {
  type BatchCreateState,
} from "../../src/components/instances/BatchCreateDialog.tsx";

function renderDialog(
  batchCreate: BatchCreateState,
  opts?: { busy?: boolean },
) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(
      <BatchCreateDialog
        batchCreate={batchCreate}
        onChange={() => {}}
        kernelOptions={[{ id: "k1", label: "Chrome" }]}
        browsersLoaded
        busy={opts?.busy ?? false}
        error={null}
        maxCount={50}
        onClose={() => {}}
        onCancel={() => {}}
        onSubmit={() => {}}
      />,
    );
  });
  return { container, root };
}

function cleanup(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
}

test("count === 1 preview shows only prefix1 without prefix2", () => {
  const { container, root } = renderDialog({
    prefix: "测试",
    count: "1",
    browserId: "k1",
  });
  try {
    const text = container.textContent ?? "";
    assert.ok(text.includes("将创建：测试1（共 1 个）"));
    assert.ok(!text.includes("测试2"));
  } finally {
    cleanup(root, container);
  }
});

test("count === 2 and count > 2 previews show expected ranges", () => {
  const two = renderDialog({ prefix: "测试", count: "2", browserId: "k1" });
  try {
    const text = two.container.textContent ?? "";
    assert.ok(text.includes("将创建：测试1、测试2（共 2 个）"));
  } finally {
    cleanup(two.root, two.container);
  }

  const five = renderDialog({ prefix: "测试", count: "5", browserId: "k1" });
  try {
    const text = five.container.textContent ?? "";
    assert.ok(text.includes("将创建：测试1、测试2 …… 测试5（共 5 个）"));
  } finally {
    cleanup(five.root, five.container);
  }
});

test("busy disables cancel and submit buttons", () => {
  const { container, root } = renderDialog(
    { prefix: "测试", count: "1", browserId: "k1" },
    { busy: true },
  );
  try {
    const buttons = Array.from(container.querySelectorAll("button"));
    const cancelBtn = buttons.find((b) => b.textContent === "取消");
    const submitBtn = buttons.find((b) => b.textContent === "创建");
    assert.ok(cancelBtn?.disabled);
    assert.ok(submitBtn?.disabled);
  } finally {
    cleanup(root, container);
  }
});

test("count input uses plain numeric text input without native spinner controls", () => {
  const { container, root } = renderDialog({
    prefix: "测试",
    count: "5",
    browserId: "k1",
  });
  try {
    const inputs = Array.from(container.querySelectorAll("input"));
    assert.equal(inputs.some((el) => el.type === "number"), false);
    const countInput = inputs.find((el) => el.value === "5");
    assert.ok(countInput);
    assert.equal(countInput.type, "text");
    assert.equal(countInput.inputMode, "numeric");
  } finally {
    cleanup(root, container);
  }
});
