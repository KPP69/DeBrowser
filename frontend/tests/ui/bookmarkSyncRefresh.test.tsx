// Regression test for audit H-3 (BookmarksPageSync.tsx): the local
// `kind` in applyAndRefresh shadowed the outer search-kind state, so
// the refresh after a successful edit/delete passed "success" (or
// "warning"/"error"/"info") to SearchInstanceBookmarks instead of the
// original "bookmark"/"folder", and the backend rejected it with
// "搜索类型无效". The fix renames the local to `resultKind`.
// This test pins that the refresh call re-uses the original kind.
//
// Backend calls are faked with the runtime's public setTransport API
// (the generated bindings go through Call.ByID -> runtime transport),
// so no Wails backend is needed.
// Run with: npm test (node --test + tsx, JSDOM via ./setup.ts).
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import SyncDialog from "../../src/pages/BookmarksPageSync.tsx";

// Binding method IDs from the generated bindings/.../internal/service/*.ts.
const SEARCH_ID = 4110893655;
const APPLY_EDIT_ID = 2457382095;
const LIST_INSTANCES_ID = 1127233450;
const SYNC_BOOKMARKS_ID = 2247275675;

type TransportCall = { methodID: number; args: unknown[] };

const calls: TransportCall[] = [];

setTransport({
  call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
    const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
    calls.push({ methodID, args: callArgs });
    if (methodID === LIST_INSTANCES_ID) {
      return [
        { id: "i1", name: "实例一", status: "stopped" },
        { id: "i2", name: "实例二", status: "running" },
      ];
    }
    if (methodID === SEARCH_ID) {
      return {
        token: "tok-1",
        kind: callArgs[2],
        groups: [
          { key: "g1", name: "示例书签", url: "https://example.com/", instanceCount: 2 },
        ],
        uncheckedInstances: 0,
      };
    }
    if (methodID === APPLY_EDIT_ID) {
      return {
        updatedInstances: 2,
        failedInstances: 0,
        skippedInstances: 0,
        affectedNodes: 1,
        failedNodes: 0,
      };
    }
    // Record-only backend calls (e.g. RecordClientEvent) resolve empty.
    return null;
  },
});

function typeText(input: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(
    window.HTMLInputElement.prototype,
    "value",
  )!.set!;
  act(() => {
    setter.call(input, text);
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
}

function findButton(container: HTMLDivElement, label: string): HTMLButtonElement {
  const btn = Array.from(container.querySelectorAll("button")).find(
    (b) => b.textContent?.trim() === label,
  );
  assert.ok(btn, `button "${label}" not found`);
  return btn as HTMLButtonElement;
}

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

function renderDialog() {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<SyncDialog nodes={[]} onClose={() => {}} />);
  });
  return { container, root };
}

function cleanup(root: Root, container: HTMLDivElement) {
  act(() => {
    root.unmount();
  });
  container.remove();
}

test("after a successful edit, the refresh search re-uses the original kind", async () => {
  calls.length = 0;
  const { container, root } = renderDialog();
  try {
    // Switch to the edit tab.
    act(() => {
      findButton(container, "编辑").click();
    });

    // Search for a bookmark (default kind is "bookmark").
    const searchInput = container.querySelector(
      'input[placeholder="输入书签名称或网址"]',
    ) as HTMLInputElement;
    assert.ok(searchInput, "search input not found");
    typeText(searchInput, "示例");
    act(() => {
      findButton(container, "搜索").click();
    });
    await flush();

    const checkbox = container.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    assert.ok(checkbox, "search result group checkbox not found");
    act(() => {
      checkbox.click();
    });

    // Apply the edit with a new name.
    const nameInput = container.querySelector(
      'input[placeholder="留空表示不修改名称"]',
    ) as HTMLInputElement;
    assert.ok(nameInput, "new-name input not found");
    typeText(nameInput, "改名后");
    act(() => {
      findButton(container, "确认修改所选 1 项").click();
    });
    await flush();

    const searches = calls.filter((c) => c.methodID === SEARCH_ID);
    assert.equal(searches.length, 2, "expected one search plus one refresh search");
    assert.equal(searches[0].args[2], "bookmark", "initial search must use kind bookmark");
    assert.equal(
      searches[1].args[2],
      "bookmark",
      "refresh search must re-use the original kind, not the apply result kind",
    );
  } finally {
    cleanup(root, container);
  }
});

test("SyncDialog fetches lightweight instances on open via InstanceService.ListInstances", async () => {
  calls.length = 0;
  const { container, root } = renderDialog();
  try {
    await flush();
    const listCalls = calls.filter((c) => c.methodID === LIST_INSTANCES_ID);
    assert.equal(listCalls.length, 1, "expected one ListInstances call on open");
    const checkboxes = Array.from(
      container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
    );
    // checkboxes[0] is 全选, checkboxes[1] is 实例一, checkboxes[2] is 实例二
    assert.equal(checkboxes.length, 3);
    assert.equal(checkboxes[0].checked, false);
    assert.equal(checkboxes[1].checked, false);
    assert.equal(checkboxes[2].checked, false);
  } finally {
    cleanup(root, container);
  }
});

test("SyncDialog cannot be closed via close button or Esc while busy", async () => {
  calls.length = 0;
  let resolveSearch!: (val: unknown) => void;
  let closed = false;

  setTransport({
    call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      calls.push({ methodID, args: callArgs });
      if (methodID === LIST_INSTANCES_ID) {
        return [{ id: "i1", name: "实例一", status: "stopped" }];
      }
      if (methodID === SEARCH_ID) {
        return new Promise((resolve) => {
          resolveSearch = resolve;
        });
      }
      return null;
    },
  });

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<SyncDialog nodes={[]} onClose={() => { closed = true; }} />);
  });
  try {
    await flush();
    act(() => {
      findButton(container, "编辑").click();
    });
    const searchInput = container.querySelector(
      'input[placeholder="输入书签名称或网址"]',
    ) as HTMLInputElement;
    typeText(searchInput, "挂起");
    act(() => {
      findButton(container, "搜索").click();
    });
    await flush(2);

    const closeBtn = container.querySelector(
      'button[aria-label="关闭同步窗口"]',
    ) as HTMLButtonElement;
    assert.ok(closeBtn, "close button not found");
    assert.equal(closeBtn.disabled, true, "close button must be disabled while busy");

    act(() => {
      closeBtn.click();
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    assert.equal(closed, false, "SyncDialog must not call onClose while busy");

    // Resolve the in-flight search so busy clears and closing works again.
    await act(async () => {
      resolveSearch({ token: "tok-2", kind: "bookmark", groups: [], uncheckedInstances: 0 });
    });
    await flush();

    assert.equal(closeBtn.disabled, false, "close button must re-enable after operation completes");
    act(() => {
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    assert.equal(closed, true, "SyncDialog should close on Escape once idle");
  } finally {
    cleanup(root, container);
  }
});

test("SyncDialog cannot be closed via close button or Esc while checking instances", async () => {
  calls.length = 0;
  let listCount = 0;
  let resolveCheckList!: (val: unknown) => void;
  let closed = false;

  setTransport({
    call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      calls.push({ methodID, args: callArgs });
      if (methodID === LIST_INSTANCES_ID) {
        listCount += 1;
        if (listCount === 1) {
          return [{ id: "i1", name: "实例一", status: "stopped" }];
        }
        return new Promise((resolve) => {
          resolveCheckList = resolve;
        });
      }
      if (methodID === SYNC_BOOKMARKS_ID) {
        return {
          successInstances: 1,
          failedInstances: 0,
          skippedInstances: 0,
          addedBookmarks: 1,
          skippedBookmarks: 0,
          failedBookmarks: 0,
          instances: [],
        };
      }
      return null;
    },
  });

  const nodes = [
    {
      id: "b1",
      parentId: "",
      kind: "bookmark" as const,
      name: "示例书签",
      url: "https://example.com/",
      sortOrder: 0,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
  ];
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<SyncDialog nodes={nodes} onClose={() => { closed = true; }} />);
  });
  try {
    await flush();
    const checkboxes = Array.from(
      container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
    );
    // checkboxes[0] is bookmark b1, checkboxes[1] is 全选, checkboxes[2] is 实例一
    assert.equal(checkboxes.length, 3);
    act(() => {
      checkboxes[0].click();
      checkboxes[2].click();
    });

    act(() => {
      findButton(container, "开始同步（1 项 · 1 个实例）").click();
    });
    await flush(2);

    assert.equal(listCount, 2, "expected pre-check ListInstances call to be in flight");
    const closeBtn = container.querySelector(
      'button[aria-label="关闭同步窗口"]',
    ) as HTMLButtonElement;
    assert.ok(closeBtn, "close button not found");
    assert.equal(closeBtn.disabled, true, "close button must be disabled while checking instances");

    act(() => {
      closeBtn.click();
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    assert.equal(closed, false, "SyncDialog must not call onClose while checking instances");

    // Resolve the in-flight pre-check so checking clears and closing works again.
    await act(async () => {
      resolveCheckList([{ id: "i1", name: "实例一", status: "stopped" }]);
    });
    await flush();

    assert.equal(closeBtn.disabled, false, "close button must re-enable after sync completes");
    act(() => {
      document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    assert.equal(closed, true, "SyncDialog should close on Escape once idle");
  } finally {
    cleanup(root, container);
  }
});

test("unmounting SyncDialog while ListInstances pre-check is in-flight does not invoke SyncBookmarks", async () => {
  calls.length = 0;
  let listCount = 0;
  let resolveCheckList!: (val: unknown) => void;

  setTransport({
    call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      calls.push({ methodID, args: callArgs });
      if (methodID === LIST_INSTANCES_ID) {
        listCount += 1;
        if (listCount === 1) {
          return [{ id: "i1", name: "实例一", status: "stopped" }];
        }
        return new Promise((resolve) => {
          resolveCheckList = resolve;
        });
      }
      if (methodID === SYNC_BOOKMARKS_ID) {
        return {
          successInstances: 1,
          failedInstances: 0,
          skippedInstances: 0,
          addedBookmarks: 1,
          skippedBookmarks: 0,
          failedBookmarks: 0,
          instances: [],
        };
      }
      return null;
    },
  });

  const nodes = [
    {
      id: "b1",
      parentId: "",
      kind: "bookmark" as const,
      name: "示例书签",
      url: "https://example.com/",
      sortOrder: 0,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
  ];
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<SyncDialog nodes={nodes} onClose={() => {}} />);
  });
  await flush();
  const checkboxes = Array.from(
    container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
  );
  act(() => {
    checkboxes[0].click();
    checkboxes[2].click();
  });
  act(() => {
    findButton(container, "开始同步（1 项 · 1 个实例）").click();
  });
  await flush(2);
  assert.equal(listCount, 2, "expected pre-check ListInstances call to be in flight");

  // Unmount while the pre-check is still pending.
  cleanup(root, container);

  // Now resolve the pre-check and verify SyncBookmarks is NOT invoked.
  await act(async () => {
    resolveCheckList([{ id: "i1", name: "实例一", status: "stopped" }]);
  });
  await flush();

  const syncCalls = calls.filter((c) => c.methodID === SYNC_BOOKMARKS_ID);
  assert.equal(syncCalls.length, 0, "SyncBookmarks must not be called after unmount");
});

test("rapid double-invoke of SearchTab.doSearch in the same tick still renders Call 1 result", async () => {
  calls.length = 0;
  let resolveSearch!: (val: unknown) => void;
  setTransport({
    call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      calls.push({ methodID, args: callArgs });
      if (methodID === LIST_INSTANCES_ID) {
        return [{ id: "i1", name: "实例一", status: "stopped" }];
      }
      if (methodID === SEARCH_ID) {
        return new Promise((resolve) => {
          resolveSearch = resolve;
        });
      }
      return null;
    },
  });

  const { container, root } = renderDialog();
  try {
    act(() => {
      findButton(container, "编辑").click();
    });
    const searchInput = container.querySelector(
      'input[placeholder="输入书签名称或网址"]',
    ) as HTMLInputElement;
    assert.ok(searchInput, "search input not found");
    typeText(searchInput, "示例");

    const searchBtn = findButton(container, "搜索");
    // Fire two clicks in the same tick before React commits busy=true.
    act(() => {
      searchBtn.click();
      searchBtn.click();
    });
    await flush(2);
    const searchCalls = calls.filter((c) => c.methodID === SEARCH_ID);
    assert.equal(searchCalls.length, 1, "runBusyRef must drop the second click");

    await act(async () => {
      resolveSearch({
        token: "tok-double",
        kind: "bookmark",
        groups: [
          { key: "g1", name: "双击保留结果", url: "https://example.com/", instanceCount: 1 },
        ],
        uncheckedInstances: 0,
      });
    });
    await flush();
    assert.ok(
      container.textContent?.includes("双击保留结果"),
      "Call 1 valid search result must not be invalidated by the dropped Call 2",
    );
  } finally {
    cleanup(root, container);
  }
});

test("shrinking props.nodes during pre-check prevents SyncBookmarks with deleted IDs", async () => {
  calls.length = 0;
  let listCount = 0;
  let resolveCheckList!: (val: unknown) => void;
  setTransport({
    call: async (_objectID: unknown, _method: unknown, _windowName: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      calls.push({ methodID, args: callArgs });
      if (methodID === LIST_INSTANCES_ID) {
        listCount += 1;
        if (listCount === 1) {
          return [{ id: "i1", name: "实例一", status: "stopped" }];
        }
        return new Promise((resolve) => {
          resolveCheckList = resolve;
        });
      }
      return null;
    },
  });

  const initialNodes = [
    {
      id: "b1",
      parentId: "",
      kind: "bookmark" as const,
      name: "待删书签",
      url: "https://example.com/",
      sortOrder: 0,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
  ];
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<SyncDialog nodes={initialNodes} onClose={() => {}} />);
    });
    await flush();
    const checkboxes = Array.from(
      container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
    );
    act(() => {
      checkboxes[0].click();
      checkboxes[2].click();
    });
    act(() => {
      findButton(container, "开始同步（1 项 · 1 个实例）").click();
    });
    await flush(2);
    assert.equal(listCount, 2, "expected pre-check ListInstances call in flight");

    // Shrink props.nodes to empty while pre-check is pending.
    act(() => {
      root.render(<SyncDialog nodes={[]} onClose={() => {}} />);
    });
    await flush(2);

    await act(async () => {
      resolveCheckList([{ id: "i1", name: "实例一", status: "stopped" }]);
    });
    await flush();

    const syncCalls = calls.filter((c) => c.methodID === SYNC_BOOKMARKS_ID);
    assert.equal(syncCalls.length, 0, "SyncBookmarks must not send deleted bookmark IDs");
  } finally {
    cleanup(root, container);
  }
});


