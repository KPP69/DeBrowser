/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import ProxyNodePicker from "../../src/components/ProxyNodePicker.tsx";
import InstanceFormDialog from "../../src/components/instances/InstanceFormDialog.tsx";
import BatchCreateDialog from "../../src/components/instances/BatchCreateDialog.tsx";
import { SyncBookmarksTab } from "../../src/pages/BookmarksPageSync.tsx";
import type { BookmarkNode, Instance, InstanceStatus } from "../../bindings/github.com/KPP69/DeBrowser/internal/model/index.ts";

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

test("ProxyNodePicker: async nodes shrink 1 -> 0 while query non-empty does not clamp to clear or unbind on Enter", () => {
  const chosen: string[] = [];
  const initialNodes = [
    { id: "n1", name: "日本-东京-01", type: "ss", sourceName: "主订阅" },
    { id: "n2", name: "美国-洛杉矶-02", type: "vmess", sourceName: "主订阅" },
  ];
  const shrunkNodes = [
    { id: "n2", name: "美国-洛杉矶-02", type: "vmess", sourceName: "主订阅" },
  ];
  const { container, root } = mount(
    <ProxyNodePicker
      nodes={initialNodes}
      value="n2"
      allowClear={true}
      onChange={(id) => chosen.push(id)}
    />,
  );
  try {
    const trigger = container.querySelector("button");
    assert.ok(trigger);
    act(() => {
      trigger.click();
    });
    const searchInput = document.body.querySelector('input[placeholder*="搜索"]') as HTMLInputElement | null;
    assert.ok(searchInput);

    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")?.set;
    act(() => {
      setter?.call(searchInput, "东京");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });

    // Simulate async node list refresh removing "n1" while query="东京" stays active.
    act(() => {
      root.render(
        <ProxyNodePicker
          nodes={shrunkNodes}
          value="n2"
          allowClear={true}
          onChange={(id) => chosen.push(id)}
        />,
      );
    });

    // Pressing Enter must NOT clamp activeIndex to 0 ("未设置") or call onChange("").
    act(() => {
      searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    assert.deepEqual(chosen, []);
  } finally {
    unmount(root, container);
  }
});

test("SyncBookmarksTab: collapsing folder prunes hidden selected bookmarks and displays selected/hidden instance counts", () => {
  const nodes: BookmarkNode[] = [
    { id: "f1", kind: "folder", name: "工作", url: "", parentId: null, sortOrder: 0, createdAt: "", updatedAt: "" },
    { id: "b1", kind: "bookmark", name: "文档", url: "https://example.com", parentId: "f1", sortOrder: 0, createdAt: "", updatedAt: "" },
  ];
  const instances: Instance[] = [
    makeInst({ id: "i1", name: "甲实例" }),
    makeInst({ id: "i2", name: "乙实例" }),
  ];

  const { container, root } = mount(
    <SyncBookmarksTab
      nodes={nodes}
      instances={instances}
      instancesLoading={false}
      instancesError={null}
      busy={false}
      checking={false}
      onCheckingChange={() => {}}
      onInstancesUpdated={() => {}}
      onReloadInstances={() => {}}
      run={async () => true}
    />,
  );
  try {
    // Select child bookmark "文档" and instance "甲实例"
    const bmBox = container.querySelector('input[aria-label="选择 文档"]') as HTMLInputElement | null;
    assert.ok(bmBox, "child bookmark checkbox should render");
    act(() => {
      bmBox.click();
    });

    const instCheckboxes = Array.from(container.querySelectorAll('input[type="checkbox"]')).filter(
      (el) => !el.getAttribute("aria-label")?.startsWith("选择 "),
    ) as HTMLInputElement[];
    // instCheckboxes[0] is "全选", [1] is "甲实例", [2] is "乙实例"
    assert.equal(instCheckboxes.length, 3);
    act(() => {
      instCheckboxes[1].click();
    });

    const syncBtn = () =>
      Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes("开始同步")) as HTMLButtonElement;
    assert.equal(syncBtn().disabled, false);
    assert.match(syncBtn().textContent ?? "", /1 项 · 1 个实例/);

    // Filter instances to "乙" so selected "甲实例" is hidden -> cross-search selection preserved with explicit hint.
    const searchInput = container.querySelector('input[placeholder="搜索"]') as HTMLInputElement | null;
    assert.ok(searchInput);
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")?.set;
    act(() => {
      setter?.call(searchInput, "乙");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    assert.match(container.textContent ?? "", /含 1 个当前筛选隐藏的已选实例/);
    assert.equal(syncBtn().disabled, false);

    // Collapse folder "工作" -> hidden selected child bookmark "文档" must be pruned and sync button disabled.
    const collapseBtn = container.querySelector('button[aria-label="收起文件夹 工作"]') as HTMLButtonElement | null;
    assert.ok(collapseBtn);
    act(() => {
      collapseBtn.click();
    });
    assert.equal(syncBtn().disabled, true, "collapsing folder must prune hidden selected bookmark");
  } finally {
    unmount(root, container);
  }
});
