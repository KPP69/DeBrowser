/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act, useState, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import InstanceTable from "../../src/components/instances/InstanceTable.tsx";
import ProxyNodePicker from "../../src/components/ProxyNodePicker.tsx";
import InstanceFormDialog, { EMPTY_FORM } from "../../src/components/instances/InstanceFormDialog.tsx";
import BatchCreateDialog from "../../src/components/instances/BatchCreateDialog.tsx";
import BookmarkTree from "../../src/components/bookmarks/BookmarkTree.tsx";
import { ImportFromInstanceDialog } from "../../src/components/bookmarks/BookmarkDialogs.tsx";
import { Modal } from "../../src/components/Modal.tsx";
import { setTransport } from "@wailsio/runtime";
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

function makeInst(overrides: { id: string; name: string; status?: string }): Instance {
  return {
    id: overrides.id,
    name: overrides.name,
    kernelId: "k1",
    kernelName: "Chrome",
    kernelVersion: "130",
    kernelExecutablePath: "C:\\chrome.exe",
    userDataDir: `profiles/${overrides.id}`,
    startUrl: "",
    status: (overrides.status ?? "stopped") as InstanceStatus,
    sortOrder: 0,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

test("P1-1: InstanceTable Shift+click triggers onRangeSelect and plain click triggers onToggleSelected", () => {
  const rangeCalls: Array<[string, boolean]> = [];
  const toggleCalls: Array<[string, boolean]> = [];
  const insts = [
    makeInst({ id: "i1", name: "Inst 1" }),
    makeInst({ id: "i2", name: "Inst 2" }),
  ];

  const { container, root } = mount(
    <InstanceTable
      instances={insts}
      displayInstances={insts}
      loading={false}
      instancesError={null}
      onRetryLoad={() => {}}
      selectedIds={new Set(["i1"])}
      allSelected={false}
      batchBusy={false}
      browsersLoaded
      actingIds={new Set()}
      proxyBindings={[]}
      onToggleSelected={(id, checked) => toggleCalls.push([id, checked])}
      onRangeSelect={(id, checked) => rangeCalls.push([id, checked])}
      onToggleSelectAll={() => {}}
      onRunAction={() => {}}
      onEdit={() => {}}
      onDelete={() => {}}
    />,
  );
  try {
    const cb2 = container.querySelector<HTMLInputElement>('input[aria-label="选择实例 Inst 2"]')!;
    act(() => {
      cb2.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true, shiftKey: true }));
    });
    assert.deepEqual(rangeCalls, [["i2", true]], "Shift+click must invoke onRangeSelect");
    assert.deepEqual(toggleCalls, [], "Shift+click must not invoke single onToggleSelected");

    const cb1 = container.querySelector<HTMLInputElement>('input[aria-label="选择实例 Inst 1"]')!;
    act(() => {
      cb1.click();
    });
    assert.deepEqual(toggleCalls, [["i1", false]], "Plain click after Shift+click must reset shift state and invoke onToggleSelected");
  } finally {
    unmount(root, container);
  }
});

test("P1-4: ProxyNodePicker uses z-30 and auto-closes when focus moves into another dialog", () => {
  function Harness() {
    const [dialogOpen, setDialogOpen] = useState(false);
    return (
      <div>
        <ProxyNodePicker
          nodes={[{ id: "n1", sourceName: "Sub", name: "HK-01", type: "ss" }]}
          value="n1"
          onChange={() => {}}
          ariaLabel="行内节点"
        />
        <button type="button" onClick={() => setDialogOpen(true)}>打开弹窗</button>
        {dialogOpen && (
          <Modal open title="顶层弹窗" onClose={() => setDialogOpen(false)}>
            <button type="button">弹窗内按钮</button>
          </Modal>
        )}
      </div>
    );
  }

  const { container, root } = mount(<Harness />);
  try {
    const trigger = container.querySelector<HTMLButtonElement>('button[aria-label="行内节点"]')!;
    act(() => trigger.click());
    const listbox = document.body.querySelector('[role="listbox"]');
    assert.ok(listbox, "dropdown must open");
    const menuWrapper = listbox.parentElement as HTMLElement;
    assert.ok(menuWrapper.className.includes("z-30"), "dropdown must use z-30");
    assert.ok(!menuWrapper.className.includes("z-[70]"), "dropdown must not use z-[70]");

    const openBtn = Array.from(container.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
      b.textContent?.includes("打开弹窗"),
    )!;
    act(() => openBtn.click());
    assert.equal(document.body.querySelector('[role="listbox"]'), null, "opening a Modal must auto-close open ProxyNodePicker");
  } finally {
    unmount(root, container);
  }
});

test("P1-5: running unbound instance disables proxy picker; running bound instance allows hot-switch but disables clearing", () => {
  const runningUnbound = makeInst({ id: "u1", name: "运行未绑", status: "running" });
  const runningBound = makeInst({ id: "b1", name: "运行已绑", status: "running" });
  const nodes = [
    { id: "n1", sourceName: "Sub", name: "HK-01", type: "ss" },
    { id: "n2", sourceName: "Sub", name: "JP-01", type: "ss" },
  ];
  const bindings = [{ instanceId: "b1", nodeId: "n1", nodeName: "HK-01", sourceName: "Sub", listenPort: 21001 }];

  const { container, root } = mount(
    <InstanceTable
      instances={[runningUnbound, runningBound]}
      displayInstances={[runningUnbound, runningBound]}
      loading={false}
      instancesError={null}
      onRetryLoad={() => {}}
      selectedIds={new Set()}
      allSelected={false}
      batchBusy={false}
      browsersLoaded
      actingIds={new Set()}
      proxyBindings={bindings}
      proxyNodes={nodes}
      onToggleSelected={() => {}}
      onToggleSelectAll={() => {}}
      onChangeProxy={() => {}}
      onRunAction={() => {}}
      onEdit={() => {}}
      onDelete={() => {}}
    />,
  );
  try {
    const unboundTrigger = container.querySelector<HTMLButtonElement>('button[aria-label="实例 运行未绑 的代理节点"]')!;
    const boundTrigger = container.querySelector<HTMLButtonElement>('button[aria-label="实例 运行已绑 的代理节点"]')!;
    assert.equal(unboundTrigger.disabled, true, "running unbound instance must disable proxy picker");
    assert.equal(boundTrigger.disabled, false, "running bound instance must allow hot-switching proxy");

    act(() => boundTrigger.click());
    const clearOption = Array.from(document.body.querySelectorAll<HTMLButtonElement>('[role="option"]')).find((el) =>
      el.textContent?.includes("未设置"),
    )!;
    assert.equal(clearOption.disabled, true, "running bound instance must disable clearing proxy to 未设置");
  } finally {
    unmount(root, container);
  }
});

test("P1-5: InstanceFormDialog disables proxy picker for running unbound instance", () => {
  const runningUnbound = makeInst({ id: "u1", name: "运行未绑", status: "running" });
  const { container, root } = mount(
    <InstanceFormDialog
      editing={runningUnbound}
      initial={{ ...EMPTY_FORM, id: "u1", name: "运行未绑", browserId: "k1", profileMode: "rename", profileName: "u1" }}
      browsers={[{ id: "k1", name: "Chrome", version: "130", executablePath: "C:\\chrome.exe" } as any]}
      browsersLoaded
      browsersError={null}
      proxyNodes={[{ id: "n1", sourceName: "Sub", name: "HK-01", type: "ss" }]}
      proxyBindings={[]}
      busy={false}
      pickerBusy={false}
      profileNote={null}
      appliedProfileName={null}
      onAppliedProfileName={() => {}}
      onOpenProfilePicker={() => {}}
      onClearProfileNote={() => {}}
      onNavigate={() => {}}
      onClose={() => {}}
      onCancel={() => {}}
      onSubmit={async () => {}}
    />,
  );
  try {
    const trigger = container.querySelector<HTMLButtonElement>('button[aria-label="代理节点"]')!;
    assert.equal(trigger.disabled, true, "InstanceFormDialog must disable proxy picker when editing running unbound instance");
  } finally {
    unmount(root, container);
  }
});

test("P2-2: ImportFromInstanceDialog allows stopped and error instances and labels unknown distinctly", async () => {
  setTransport({
    call: async () => [
      makeInst({ id: "s1", name: "已关闭", status: "stopped" }),
      makeInst({ id: "e1", name: "异常已停", status: "error" }),
      makeInst({ id: "r1", name: "运行中实例", status: "running" }),
      makeInst({ id: "u1", name: "未知实例", status: "unknown" }),
    ],
  });
  const { container, root } = mount(
    <ImportFromInstanceDialog busy={false} onClose={() => {}} onSubmit={async () => {}} />,
  );
  try {
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    const options = Array.from(container.querySelectorAll<HTMLOptionElement>("option"));
    const byVal = new Map<string, HTMLOptionElement>(options.map((o) => [o.value, o]));
    assert.equal(byVal.get("s1")?.disabled, false, "stopped instance must be selectable");
    assert.equal(byVal.get("e1")?.disabled, false, "error instance must be selectable");
    assert.equal(byVal.get("r1")?.disabled, true, "running instance must be disabled");
    assert.equal(byVal.get("u1")?.disabled, true, "unknown instance must be disabled");
    assert.match(byVal.get("u1")?.textContent ?? "", /状态无法确认/, "unknown instance must show 状态无法确认");
  } finally {
    unmount(root, container);
    setTransport({ call: async () => null });
  }
});

test("P2-4a: BatchCreateDialog shows quick-add kernel button when provided and selects added kernel", async () => {
  let latest = { prefix: "测试", count: "2", browserId: "" };
  const { container, root } = mount(
    <BatchCreateDialog
      batchCreate={latest}
      onChange={(next) => { latest = next; }}
      kernelOptions={[]}
      browsersLoaded
      busy={false}
      onQuickAddKernel={async () => ({ id: "k-new", name: "Edge", version: "131", executablePath: "C:\\edge.exe" } as any)}
      onNavigate={() => {}}
      error={null}
      maxCount={20}
      onClose={() => {}}
      onCancel={() => {}}
      onSubmit={() => {}}
    />,
  );
  try {
    const addBtn = Array.from(container.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
      b.textContent?.includes("选择浏览器文件"),
    );
    assert.ok(addBtn, "BatchCreateDialog must render quick-add kernel button");
    await act(async () => {
      addBtn!.click();
      await Promise.resolve();
    });
    assert.equal(latest.browserId, "k-new", "quick-add kernel must select newly added browserId");
  } finally {
    unmount(root, container);
  }
});

test("P2-4b: BookmarkTree double-clicking folder row toggles collapse but double-clicking checkbox or edit button does not", () => {
  let toggled = 0;
  const folder = { id: "f1", kind: "folder", name: "工作", url: "", parentId: null, sortOrder: 0 } as BookmarkNode;
  const { container, root } = mount(
    <BookmarkTree
      rows={[{ node: folder, depth: 0, hasChildren: true }]}
      collapsed={new Set()}
      selected={new Set()}
      busy={false}
      onToggleCollapse={() => { toggled += 1; }}
      onToggleSelect={() => {}}
      onEdit={() => {}}
      onDragStart={() => {}}
      onDragEnd={() => {}}
      onDrop={() => {}}
    />,
  );
  try {
    const rowText = Array.from(container.querySelectorAll<HTMLSpanElement>("span")).find((el) => el.textContent === "工作")!;
    act(() => {
      rowText.dispatchEvent(new window.MouseEvent("dblclick", { bubbles: true }));
    });
    assert.equal(toggled, 1, "double-clicking folder text must toggle collapse");

    const checkbox = container.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    act(() => {
      checkbox.dispatchEvent(new window.MouseEvent("dblclick", { bubbles: true }));
    });
    assert.equal(toggled, 1, "double-clicking checkbox must not toggle collapse");

    const editBtn = Array.from(container.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "编辑")!;
    act(() => {
      editBtn.dispatchEvent(new window.MouseEvent("dblclick", { bubbles: true }));
    });
    assert.equal(toggled, 1, "double-clicking edit button must not toggle collapse");
  } finally {
    unmount(root, container);
  }
});


test("v1-audit: ImportFromInstanceDialog renders ErrorState with retry when ListInstances fails", async () => {
  let attempt = 0;
  setTransport({
    call: async () => {
      attempt += 1;
      if (attempt === 1) throw new Error("数据库繁忙");
      return [makeInst({ id: "s1", name: "恢复实例", status: "stopped" })];
    },
  });
  const { container, root } = mount(
    <ImportFromInstanceDialog busy={false} onClose={() => {}} onSubmit={async () => {}} />,
  );
  try {
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    assert.match(container.textContent ?? "", /加载实例列表失败：数据库繁忙/, "must show load error via ErrorState");
    assert.doesNotMatch(container.textContent ?? "", /尚无浏览器实例/, "must not misreport load failure as empty state");
    const retryBtn = Array.from(container.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
      (b.textContent ?? "").includes("重新加载"),
    );
    assert.ok(retryBtn, "ErrorState must provide a retry button");
    await act(async () => {
      retryBtn!.click();
      await Promise.resolve();
      await Promise.resolve();
    });
    const options = Array.from(container.querySelectorAll<HTMLOptionElement>("option"));
    assert.ok(options.some((o) => o.value === "s1"), "retry must load instances on success");
  } finally {
    unmount(root, container);
    setTransport({ call: async () => null });
  }
});

test("v1-audit: ProxyNodePicker Tab from option inside Modal closes popover and restores focus to trigger", () => {
  const { container, root } = mount(
    <Modal open title="测试弹窗" onClose={() => {}}>
      <button type="button">首按钮</button>
      <ProxyNodePicker
        ariaLabel="代理节点"
        nodes={[{ id: "n1", sourceName: "Sub", name: "HK-01", type: "ss" }]}
        value=""
        onChange={() => {}}
      />
    </Modal>,
  );
  try {
    const trigger = container.querySelector<HTMLButtonElement>('button[aria-label="代理节点"]')!;
    act(() => {
      trigger.click();
    });
    const optBtn = document.body.querySelector<HTMLButtonElement>('div[role="listbox"] button[role="option"]');
    assert.ok(optBtn, "popover option must be rendered");
    act(() => {
      optBtn!.focus();
      optBtn!.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
    });
    assert.equal(document.body.querySelector('div[role="listbox"]'), null, "Tab from option must close popover");
    assert.equal(document.activeElement, trigger, "Tab from option must restore focus to trigger");
  } finally {
    unmount(root, container);
  }
});

test("v1-audit: BookmarkTree suppresses drop indicator and onDrop on invalidDropIds targets", () => {
  const dropped: string[] = [];
  const rows = [
    { node: { id: "f1", kind: "folder", name: "父文件夹", url: "", parentId: null, sortOrder: 0 } as any, depth: 0, hasChildren: true },
    { node: { id: "c1", kind: "bookmark", name: "子书签", url: "https://example.com", parentId: "f1", sortOrder: 0 } as any, depth: 1, hasChildren: false },
  ];
  const { container, root } = mount(
    <BookmarkTree
      rows={rows}
      selected={new Set()}
      collapsed={new Set()}
      invalidDropIds={new Set(["f1", "c1"])}
      busy={false}
      onToggleSelect={() => {}}
      onToggleCollapse={() => {}}
      onEdit={() => {}}
      onDragStart={() => {}}
      onDrop={(t) => dropped.push(t.id)}
    />,
  );
  try {
    const rowEls = Array.from(container.querySelectorAll<HTMLDivElement>('div[draggable="true"]'));
    assert.equal(rowEls.length, 2);
    act(() => {
      rowEls[0].dispatchEvent(new Event("dragstart", { bubbles: true }));
    });
    const dragOverEvt = new Event("dragover", { bubbles: true, cancelable: true });
    act(() => {
      rowEls[1].dispatchEvent(dragOverEvt);
    });
    assert.equal(dragOverEvt.defaultPrevented, false, "invalid descendant target must not call preventDefault on dragover");
    act(() => {
      rowEls[1].dispatchEvent(new Event("drop", { bubbles: true, cancelable: true }));
    });
    assert.deepEqual(dropped, [], "onDrop must not fire for invalidDropIds target");
  } finally {
    unmount(root, container);
  }
});

test("v1-audit: BookmarkTree clears drop indicator when dragging over a disabled row", () => {
  const f1 = { id: "f1", kind: "folder", name: "目录A", url: "", parentId: null, sortOrder: 0 } as BookmarkNode;
  const f2 = { id: "f2", kind: "folder", name: "目录B", url: "", parentId: null, sortOrder: 1 } as BookmarkNode;
  const { container, root } = mount(
    <BookmarkTree
      rows={[
        { node: f1, depth: 0, hasChildren: false },
        { node: f2, depth: 0, hasChildren: false },
      ]}
      collapsed={new Set()}
      selected={new Set()}
      invalidDropIds={new Set(["f1"])}
      busy={false}
      onToggleCollapse={() => {}}
      onToggleSelect={() => {}}
      onEdit={() => {}}
      onDragStart={() => {}}
      onDragEnd={() => {}}
      onDrop={() => {}}
    />,
  );
  try {
    const rows = Array.from(container.querySelectorAll<HTMLDivElement>('div[draggable="true"]'));
    assert.equal(rows.length, 2);
    const [row1, row2] = rows;
    row2.getBoundingClientRect = () => ({ top: 0, bottom: 30, left: 0, right: 200, width: 200, height: 30, x: 0, y: 0, toJSON: () => ({}) } as DOMRect);
    act(() => {
      row1.dispatchEvent(new window.Event("dragstart", { bubbles: true }));
    });
    act(() => {
      const ev = new window.MouseEvent("dragover", { bubbles: true, cancelable: true, clientY: 15 });
      row2.dispatchEvent(ev);
    });
    assert.match(row2.className, /bg-\(--accent-soft\)/, "hovering valid folder row must show drop indicator");

    act(() => {
      const ev = new window.MouseEvent("dragover", { bubbles: true, cancelable: true, clientY: 15 });
      row1.dispatchEvent(ev);
    });
    assert.doesNotMatch(row2.className, /bg-\(--accent-soft\)/, "hovering disabled row must clear previous drop indicator");
  } finally {
    unmount(root, container);
  }
});

test("BookmarkTree clears active drag state when busy flips true mid-drag", () => {
  const rows = [
    { node: { id: "f1", parentId: "", kind: "folder", name: "工作", url: "", sortOrder: 0, createdAt: "", updatedAt: "" }, depth: 0, hasChildren: false },
    { node: { id: "f2", parentId: "", kind: "folder", name: "资料", url: "", sortOrder: 1, createdAt: "", updatedAt: "" }, depth: 0, hasChildren: false },
  ];
  let dragEndCount = 0;
  const { root, container } = mount(
    <BookmarkTree
      rows={rows}
      selected={new Set()}
      collapsed={new Set()}
      busy={false}
      onToggleCollapse={() => {}}
      onToggleSelect={() => {}}
      onEdit={() => {}}
      onDragStart={() => {}}
      onDragEnd={() => { dragEndCount += 1; }}
      onDrop={() => {}}
    />,
  );
  try {
    const rowEls = Array.from(container.querySelectorAll<HTMLDivElement>('div[draggable="true"]'));
    rowEls[1].getBoundingClientRect = () => ({ top: 0, bottom: 30, left: 0, right: 200, width: 200, height: 30, x: 0, y: 0, toJSON: () => ({}) } as DOMRect);
    act(() => {
      rowEls[0].dispatchEvent(new window.Event("dragstart", { bubbles: true }));
    });
    act(() => {
      rowEls[1].dispatchEvent(new window.MouseEvent("dragover", { bubbles: true, cancelable: true, clientY: 15 }));
    });
    assert.match(rowEls[1].className, /bg-\(--accent-soft\)/);

    act(() => {
      root.render(
        <BookmarkTree
          rows={rows}
          selected={new Set()}
          collapsed={new Set()}
          busy={true}
          onToggleCollapse={() => {}}
          onToggleSelect={() => {}}
          onEdit={() => {}}
          onDragStart={() => {}}
          onDragEnd={() => { dragEndCount += 1; }}
          onDrop={() => {}}
        />,
      );
    });
    assert.equal(dragEndCount, 1, "flipping busy to true mid-drag must call onDragEnd and clear drag indicator");
    assert.doesNotMatch(rowEls[1].className, /bg-\(--accent-soft\)/);
  } finally {
    unmount(root, container);
  }
});
