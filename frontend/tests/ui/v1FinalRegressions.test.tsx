/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import ProxyNodePicker from "../../src/components/ProxyNodePicker.tsx";
import InstanceFormDialog from "../../src/components/instances/InstanceFormDialog.tsx";
import BatchCreateDialog from "../../src/components/instances/BatchCreateDialog.tsx";
import type { Instance, InstanceStatus } from "../../bindings/github.com/KPP69/DeBrowser/internal/model/index.ts";

function mount(element: ReactElement): { container: HTMLDivElement; root: Root } {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => root.render(element));
  return { container, root };
}

function unmount(root: Root, container: HTMLDivElement) {
  act(() => root.unmount());
  container.remove();
}

function makeInst(overrides: Partial<Instance> & { id: string; name: string }): Instance {
  return {
    id: overrides.id,
    name: overrides.name,
    kernelId: overrides.kernelId ?? "k1",
    kernelName: overrides.kernelName ?? "Chrome",
    kernelVersion: overrides.kernelVersion ?? "130",
    kernelExecutablePath: overrides.kernelExecutablePath ?? "C:\\chrome.exe",
    userDataDir: overrides.userDataDir ?? `profiles/${overrides.id}`,
    startUrl: overrides.startUrl ?? "",
    status: (overrides.status ?? "stopped") as InstanceStatus,
    sortOrder: overrides.sortOrder ?? 0,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

test("ProxyNodePicker: single-match search ArrowDown + Enter selects match and never wraps to clear", () => {
  const chosen: string[] = [];
  const nodes = [
    { id: "n1", name: "日本-东京-01", type: "ss", sourceName: "主订阅" },
    { id: "n2", name: "美国-洛杉矶-02", type: "vmess", sourceName: "主订阅" },
  ];
  const { container, root } = mount(
    <ProxyNodePicker
      nodes={nodes}
      value="n2"
      allowClear={true}
      onChange={(id) => chosen.push(id)}
    />,
  );
  try {
    const trigger = container.querySelector("button");
    assert.ok(trigger, "trigger button should render");
    act(() => {
      trigger.click();
    });
    const searchInput = document.body.querySelector('input[placeholder*="搜索"]') as HTMLInputElement | null;
    assert.ok(searchInput, "search input should render inside portal menu");

    // Type query matching exactly 1 node ("东京")
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")?.set;
    act(() => {
      setter?.call(searchInput, "东京");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });

    // Press ArrowDown then Enter — must pick "n1", NEVER wrap to 0 ("未设置" / "")
    act(() => {
      searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    act(() => {
      searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    assert.deepEqual(chosen, ["n1"]);
  } finally {
    unmount(root, container);
  }
});

test("InstanceFormDialog: edit-retry with same initial.id resets profileMode and profileName", () => {
  const editingBefore = makeInst({ id: "inst-1", name: "Alpha", userDataDir: "P-1" });
  const editingAfterSwap = makeInst({ id: "inst-1", name: "Alpha", userDataDir: "P-2" });
  const browsers = [{ id: "k1", name: "Chrome", executablePath: "C:\\chrome.exe", source: "manual", createdAt: "2026-01-01T00:00:00Z" }];
  const submitted: Array<{ profileMode: string; profileName: string; proxyNodeId: string }> = [];

  const renderDialog = (
    editing: Instance,
    initial: { id: string; name: string; browserId: string; profileMode: "default" | "rename" | "swap" | "create" | "reuse"; profileName: string; proxyNodeId: string },
  ) => (
    <InstanceFormDialog
      editing={editing}
      initial={initial}
      browsers={browsers}
      browsersLoaded
      browsersError={null}
      proxyBindings={[]}
      pickerBusy={false}
      onClearProfileNote={() => {}}
      onNavigate={() => {}}
      proxyNodes={[{ id: "n1", name: "JP", type: "ss", sourceName: "sub" }]}
      busy={false}
      appliedProfileName={null}
      onAppliedProfileName={() => {}}
      profileNote={null}
      onOpenProfilePicker={() => {}}
      onClose={() => {}}
      onCancel={() => {}}
      onSubmit={async (vals) => {
        submitted.push({
          profileMode: vals.profileMode,
          profileName: vals.profileName,
          proxyNodeId: vals.proxyNodeId,
        });
      }}
    />
  );

  const { container, root } = mount(
    renderDialog(editingBefore, {
      id: "inst-1",
      name: "Alpha",
      browserId: "k1",
      profileMode: "swap",
      profileName: "P-2",
      proxyNodeId: "n1",
    }),
  );
  try {
    // Simulate edit save succeeded (swapped P-1 -> P-2) but proxy bind failed:
    // parent re-renders with SAME id "inst-1", profileMode="rename", profileName="P-2", persisted proxyNodeId="".
    act(() => {
      root.render(
        renderDialog(editingAfterSwap, {
          id: "inst-1",
          name: "Alpha",
          browserId: "k1",
          profileMode: "rename",
          profileName: "P-2",
          proxyNodeId: "",
        }),
      );
    });

    const submitBtn = Array.from(document.body.querySelectorAll("button")).find((b) =>
      b.textContent?.includes("保存"),
    );
    assert.ok(submitBtn, "save button should exist");
    act(() => {
      submitBtn.click();
    });
    assert.equal(submitted.length, 1);
    assert.equal(submitted[0].profileMode, "rename");
    assert.equal(submitted[0].profileName, "P-2");
    // Unsaved proxy selection ("n1") inside the dialog must remain preserved for retry.
    assert.equal(submitted[0].proxyNodeId, "n1");
  } finally {
    unmount(root, container);
  }
});

test("BatchCreateDialog: disables prefix and count inputs while quickAddBusy is true", () => {
  const { container, root } = mount(
    <BatchCreateDialog
      batchCreate={{ prefix: "测试", count: "3", browserId: "" }}
      onChange={() => {}}
      kernelOptions={[]}
      browsersLoaded
      busy={false}
      quickAddBusy={true}
      error={null}
      maxCount={50}
      onClose={() => {}}
      onCancel={() => {}}
      onSubmit={() => {}}
    />,
  );
  try {
    const inputs = Array.from(document.body.querySelectorAll("input"));
    assert.equal(inputs.length, 2);
    assert.equal(inputs[0].disabled, true, "prefix input should be disabled during quickAddBusy");
    assert.equal(inputs[1].disabled, true, "count input should be disabled during quickAddBusy");
  } finally {
    unmount(root, container);
  }
});
