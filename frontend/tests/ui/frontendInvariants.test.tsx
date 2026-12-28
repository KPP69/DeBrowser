// Permanent invariant & property regression tests for frontend theme default,
// runOperation return semantics, async request-sequence guards, stale picker
// cleanup, proxy error prefixes, and bookmark sync search refresh.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import { runOperation } from "../../src/lib/operations.ts";
import { useInstancesData } from "../../src/hooks/useInstancesData.ts";
import { useProfilePicker } from "../../src/hooks/useProfilePicker.ts";
import ProxyConfigPage from "../../src/pages/ProxyConfigPage.tsx";
import SyncDialog from "../../src/pages/BookmarksPageSync.tsx";
import ProxyNodePicker from "../../src/components/ProxyNodePicker.tsx";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

function typeText(input: HTMLInputElement, text: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")!.set!;
  act(() => {
    setter.call(input, text);
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
}

test("index.html defaults to data-theme='light'", () => {
  const html = fs.readFileSync(path.resolve("index.html"), "utf8");
  assert.match(html, /data-theme="light"/);
});

test("runOperation return value and onSuccess strictly obey OperationOutcome.ok across all combinations", async () => {
  setTransport({ call: async () => null });
  for (const ok of [true, false]) {
    for (const notified of [true, false]) {
      let successCalled = 0;
      const ret = await runOperation(
        {
          module: "测试",
          action: "test.outcome",
          onSuccess: () => {
            successCalled += 1;
          },
        },
        async () => ({ ok, message: ok ? "成功" : "失败", notified }),
      );
      assert.equal(ret, ok);
      assert.equal(successCalled, ok ? 1 : 0);
    }
  }
});

test("runOperation: ordinary success enters NotificationCenter only; important=true and failures show topbar toast", async () => {
  setTransport({ call: async () => null });
  useNotificationStore.getState().clearAll();

  await runOperation({ module: "测试", action: "test.quiet" }, async () => "普通保存成功");
  let st = useNotificationStore.getState();
  assert.equal(st.notifications.length, 1);
  assert.equal(st.notifications[0].summary, "普通保存成功");
  assert.equal(st.toasts.length, 0);

  await runOperation({ module: "测试", action: "test.important", important: true }, async () => "测速完成");
  st = useNotificationStore.getState();
  assert.equal(st.notifications.length, 2);
  assert.equal(st.toasts.length, 1);
  assert.equal(st.toasts[0].summary, "测速完成");

  useNotificationStore.getState().clearAll();
  const ok = await runOperation({ module: "测试", action: "test.fail", errorPrefix: "失败：" }, async () => {
    throw new Error("boom");
  });
  assert.equal(ok, false);
  st = useNotificationStore.getState();
  assert.equal(st.notifications.length, 1);
  assert.equal(st.toasts.length, 1);
  assert.equal(st.toasts[0].kind, "error");
  assert.equal(st.toasts[0].summary, "失败：boom");
  useNotificationStore.getState().clearAll();
});

test("useInstancesData ignores stale ListBrowsers and stale refreshInstances failures", async () => {
  const LIST_INSTANCES_ID = 1127233450;
  const LIST_BROWSERS_ID = 4098277220;
  const listInstancesCalls: ReturnType<typeof deferred<unknown[]>>[] = [];
  const listBrowsersCalls: ReturnType<typeof deferred<unknown[]>>[] = [];
  let interceptInstances = false;

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === LIST_INSTANCES_ID) {
        if (!interceptInstances) return [];
        const d = deferred<unknown[]>();
        listInstancesCalls.push(d);
        return d.promise;
      }
      if (methodID === LIST_BROWSERS_ID) {
        const d = deferred<unknown[]>();
        listBrowsersCalls.push(d);
        return d.promise;
      }
      return [];
    },
  });

  let latestData!: ReturnType<typeof useInstancesData>;
  function Harness() {
    latestData = useInstancesData();
    return null;
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<Harness />);
    });
    await flush();
    assert.equal(listBrowsersCalls.length, 1);

    // Start second full reload before first ListBrowsers finishes.
    act(() => {
      latestData.load();
    });
    await flush();
    assert.equal(listBrowsersCalls.length, 2);

    // Stale first ListBrowsers resolves: must NOT flip browsersLoaded=true.
    await act(async () => {
      listBrowsersCalls[0].resolve([{ id: "stale", name: "Stale", executablePath: "C:\\stale.exe" }]);
      await new Promise((r) => setTimeout(r, 0));
    });
    assert.equal(latestData.browsersLoaded, false);

    // Second ListBrowsers resolves: now browsersLoaded=true with fresh data.
    await act(async () => {
      listBrowsersCalls[1].resolve([{ id: "fresh", name: "Fresh", executablePath: "C:\\fresh.exe" }]);
      await new Promise((r) => setTimeout(r, 0));
    });
    assert.equal(latestData.browsersLoaded, true);
    assert.equal(latestData.browsers[0]?.id, "fresh");

    // Stale refreshInstances failures must not pause polling after a newer refresh succeeds.
    interceptInstances = true;
    const p1 = latestData.refreshInstances();
    const p2 = latestData.refreshInstances();
    const p3 = latestData.refreshInstances();
    const p4 = latestData.refreshInstances();
    await act(async () => {
      listInstancesCalls[3].resolve([]);
      await p4;
      listInstancesCalls[0].reject(new Error("stale fail 1"));
      listInstancesCalls[1].reject(new Error("stale fail 2"));
      listInstancesCalls[2].reject(new Error("stale fail 3"));
      await Promise.allSettled([p1, p2, p3]);
    });
    assert.equal(latestData.pollPaused, false);
  } finally {
    listBrowsersCalls.forEach((d) => d.resolve([]));
    listInstancesCalls.forEach((d) => d.resolve([]));
    act(() => root.unmount());
    container.remove();
  }
});

test("useProfilePicker discards stale ListAvailableProfiles response after form closes", async () => {
  const d = deferred<{ name: string; path: string }[]>();
  setTransport({ call: async () => d.promise });

  let latestPicker!: ReturnType<typeof useProfilePicker>;
  function Harness({ open }: { open: boolean }) {
    latestPicker = useProfilePicker(open);
    return null;
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<Harness open={true} />);
    });
    let openPromise!: Promise<void>;
    act(() => {
      openPromise = latestPicker.openProfilePicker("");
    });
    act(() => {
      root.render(<Harness open={false} />);
    });
    await act(async () => {
      d.resolve([{ name: "P-9", path: "profiles/P-9" }]);
      await openPromise;
    });
    assert.equal(latestPicker.profilePicker, null);
  } finally {
    act(() => root.unmount());
    container.remove();
  }
});

test("ProxyConfigPage refresh failure uses clean Chinese error prefix", async () => {
  const GET_CORE_STATUS = 362664474;
  const LIST_SOURCES = 2630003097;
  const LIST_NODES = 1554052754;
  const LIST_BINDINGS = 42450507;
  const LIST_INSTANCES = 1127233450;
  const REFRESH_SOURCE = 1220340565;

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === GET_CORE_STATUS) return { running: false, version: "1.19.34", message: "" };
      if (methodID === LIST_SOURCES) return [{ id: "s1", name: "测试订阅", kind: "subscription", nodeCount: 2 }];
      if (methodID === LIST_NODES || methodID === LIST_BINDINGS || methodID === LIST_INSTANCES) return [];
      if (methodID === REFRESH_SOURCE) throw new Error("network timeout");
      return null;
    },
  });

  useNotificationStore.getState().clearAll();
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<ProxyConfigPage />);
    });
    await flush();
    const sourcesBtn = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent?.trim().includes("代理源"),
    );
    assert.ok(sourcesBtn);
    act(() => {
      sourcesBtn.click();
    });
    await flush();
    const refreshBtn = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent?.trim() === "更新",
    );
    assert.ok(refreshBtn);
    act(() => {
      refreshBtn.click();
    });
    await flush();

    const errNotif = useNotificationStore.getState().notifications.find((n) => n.kind === "error");
    assert.ok(errNotif);
    assert.equal(errNotif.summary, "更新订阅「测试订阅」失败：network timeout");
  } finally {
    act(() => root.unmount());
    container.remove();
  }
});

test("SyncDialog SearchTab refreshes with last searched query and strips newUrl in folder mode", async () => {
  const SEARCH_ID = 4110893655;
  const APPLY_EDIT_ID = 2457382095;
  const LIST_INSTANCES_ID = 1127233450;
  const calls: { methodID: number; args: unknown[] }[] = [];

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      calls.push({ methodID, args: callArgs });
      if (methodID === LIST_INSTANCES_ID) return [];
      if (methodID === SEARCH_ID) {
        return {
          token: "tok-1",
          kind: callArgs[2],
          groups: [{ key: "g1", name: "测试文件夹", url: "", instanceCount: 1 }],
          uncheckedInstances: 0,
        };
      }
      if (methodID === APPLY_EDIT_ID) {
        return { updatedInstances: 1, failedInstances: 0, skippedInstances: 0, affectedNodes: 1, failedNodes: 0 };
      }
      return null;
    },
  });

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<SyncDialog nodes={[]} onClose={() => {}} />);
    });
    await flush();
    const btn = (label: string) => {
      const b = Array.from(container.querySelectorAll("button")).find((x) => x.textContent?.trim() === label);
      assert.ok(b, `button ${label} not found`);
      return b as HTMLButtonElement;
    };

    // Go to Edit tab, switch to Folder mode, search "旧词".
    act(() => btn("编辑").click());
    act(() => btn("文件夹").click());
    const searchInput = container.querySelector('input[placeholder="输入文件夹名称"]') as HTMLInputElement;
    typeText(searchInput, "旧词");
    act(() => btn("搜索").click());
    await flush();

    // Mutate search input without clicking Search, then select group & apply rename.
    typeText(searchInput, "未提交的新词");
    const cb = container.querySelector('input[type="checkbox"]') as HTMLInputElement;
    act(() => cb.click());
    const nameInput = container.querySelector('input[placeholder="留空表示不修改名称"]') as HTMLInputElement;
    typeText(nameInput, "新文件夹名");
    act(() => btn("确认修改所选 1 项").click());
    await flush();

    const searches = calls.filter((c) => c.methodID === SEARCH_ID);
    assert.equal(searches.length, 2);
    assert.equal(searches[1].args[1], "旧词", "refresh search must reuse last searched query");

    const edits = calls.filter((c) => c.methodID === APPLY_EDIT_ID);
    assert.equal(edits.length, 1);
    assert.equal(edits[0].args[4], "", "folder edit must pass empty newUrl");
  } finally {
    act(() => root.unmount());
    container.remove();
  }
});

test("useInstancesData: overlapping refreshInstances during initial load never leaves loading stuck true", async () => {
  const LIST_INSTANCES_ID = 1127233450;
  const LIST_BROWSERS_ID = 4098277220;
  const LIST_NODES_ID = 1554052754;
  const LIST_BINDINGS_ID = 42450507;
  const instanceCalls: ReturnType<typeof deferred<unknown[]>>[] = [];

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === LIST_INSTANCES_ID) {
        const d = deferred<unknown[]>();
        instanceCalls.push(d);
        return d.promise;
      }
      if (methodID === LIST_BROWSERS_ID) return [{ id: "b1", name: "Chrome", executablePath: "C:\\chrome.exe" }];
      if (methodID === LIST_NODES_ID) return [{ id: "n1", name: "Node1", sourceId: "s1", sourceName: "Sub1" }];
      if (methodID === LIST_BINDINGS_ID) return [];
      return [];
    },
  });

  let latestData!: ReturnType<typeof useInstancesData>;
  function Harness() {
    latestData = useInstancesData();
    return null;
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<Harness />);
    });
    await flush();
    assert.equal(latestData.loading, true);
    assert.equal(instanceCalls.length, 1);

    // Overlapping refreshInstances() fires while initial loadAll(true) is still in flight.
    const refreshPromise = latestData.refreshInstances();
    await flush();
    assert.equal(instanceCalls.length, 2);

    // Resolve both in-flight ListInstances calls.
    await act(async () => {
      instanceCalls[0].resolve([]);
      instanceCalls[1].resolve([]);
      await refreshPromise;
    });
    await flush();

    assert.equal(latestData.loading, false, "loading must never stay stuck true after overlapping refreshInstances");
  } finally {
    instanceCalls.forEach((d) => d.resolve([]));
    act(() => root.unmount());
    container.remove();
  }
});

test("useInstancesData: overlapping refreshInstances during initial load never leaves browsersLoaded false or proxyNodes empty", async () => {
  const LIST_INSTANCES_ID = 1127233450;
  const LIST_BROWSERS_ID = 4098277220;
  const LIST_NODES_ID = 1554052754;
  const LIST_BINDINGS_ID = 42450507;
  const browsersDeferred = deferred<unknown[]>();

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID } = args as { methodID: number };
      if (methodID === LIST_INSTANCES_ID) return [];
      if (methodID === LIST_BROWSERS_ID) return browsersDeferred.promise;
      if (methodID === LIST_NODES_ID) return [{ id: "n1", name: "Node1", sourceId: "s1", sourceName: "Sub1" }];
      if (methodID === LIST_BINDINGS_ID) return [];
      return [];
    },
  });

  let latestData!: ReturnType<typeof useInstancesData>;
  function Harness() {
    latestData = useInstancesData();
    return null;
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<Harness />);
    });
    await flush();
    assert.equal(latestData.browsersLoaded, false);

    // Background refreshInstances() completes while initial ListBrowsers is still in flight.
    await act(async () => {
      await latestData.refreshInstances();
    });
    await flush();

    // Now ListBrowsers finishes: browsersLoaded must become true and proxyNodes must populate.
    await act(async () => {
      browsersDeferred.resolve([{ id: "b1", name: "Chrome", executablePath: "C:\\chrome.exe" }]);
    });
    await flush();

    assert.equal(latestData.browsersLoaded, true, "browsersLoaded must become true even after overlapping refreshInstances");
    assert.equal(latestData.browsers.length, 1);
    assert.equal(latestData.proxyNodes.length, 1, "proxyNodes must populate even after overlapping refreshInstances");
  } finally {
    browsersDeferred.resolve([]);
    act(() => root.unmount());
    container.remove();
  }
});

test("SyncDialog SearchTab disables kind switch while apply is in flight and preserves lastKindRef", async () => {
  const SEARCH_ID = 4110893655;
  const APPLY_EDIT_ID = 2457382095;
  const LIST_INSTANCES_ID = 1127233450;
  const applyDeferred = deferred<unknown>();
  const searches: unknown[][] = [];

  setTransport({
    call: async (_o: unknown, _m: unknown, _w: unknown, args: unknown) => {
      const { methodID, args: callArgs } = args as { methodID: number; args: unknown[] };
      if (methodID === LIST_INSTANCES_ID) return [];
      if (methodID === SEARCH_ID) {
        searches.push(callArgs);
        return {
          token: "tok-1",
          kind: callArgs[2],
          groups: [{ key: "g1", name: "书签A", url: "https://a.example", instanceCount: 1 }],
          uncheckedInstances: 0,
        };
      }
      if (methodID === APPLY_EDIT_ID) return applyDeferred.promise;
      return null;
    },
  });

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  try {
    act(() => {
      root.render(<SyncDialog nodes={[]} onClose={() => {}} />);
    });
    await flush();
    const btn = (label: string) => {
      const b = Array.from(container.querySelectorAll("button")).find((x) => x.textContent?.trim() === label);
      assert.ok(b, `button ${label} not found`);
      return b as HTMLButtonElement;
    };

    act(() => btn("编辑").click());
    const searchInput = container.querySelector('input[placeholder="输入书签名称或网址"]') as HTMLInputElement;
    typeText(searchInput, "书签A");
    act(() => btn("搜索").click());
    await flush();

    const cb = container.querySelector('input[type="checkbox"]') as HTMLInputElement;
    act(() => cb.click());
    const nameInput = container.querySelector('input[placeholder="留空表示不修改名称"]') as HTMLInputElement;
    typeText(nameInput, "书签B");
    act(() => btn("确认修改所选 1 项").click());
    await flush();

    // Kind toggle button must be disabled while apply is in flight.
    const folderToggle = btn("文件夹");
    assert.equal(folderToggle.disabled, true, "kind toggle must be disabled while apply is in flight");

    await act(async () => {
      applyDeferred.resolve({ updatedInstances: 1, failedInstances: 0, skippedInstances: 0, affectedNodes: 1, failedNodes: 0 });
    });
    await flush();
    assert.equal(searches.length, 2);
    assert.equal(searches[1][2], "bookmark", "post-apply refresh must keep last searched kind");
  } finally {
    applyDeferred.resolve({ updatedInstances: 0, failedInstances: 0, skippedInstances: 0, affectedNodes: 0, failedNodes: 0 });
    act(() => root.unmount());
    container.remove();
  }
});

test("ProxyNodePicker closes dropdown and blocks selection when disabled turns true", async () => {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  const changes: string[] = [];
  const nodes = [
    { id: "n1", sourceId: "s1", sourceName: "Sub-1", name: "HK-01", type: "ss", latencyMs: 50, updatedAt: "" },
    { id: "n2", sourceId: "s1", sourceName: "Sub-1", name: "JP-01", type: "ss", latencyMs: 60, updatedAt: "" },
  ];
  try {
    act(() => {
      root.render(
        <ProxyNodePicker
          nodes={nodes}
          value="n1"
          disabled={false}
          ariaLabel="选择代理节点"
          onChange={(id) => changes.push(id)}
        />,
      );
    });
    const trigger = container.querySelector('button[aria-label="选择代理节点"]') as HTMLButtonElement;
    assert.ok(trigger);
    act(() => trigger.click());
    assert.ok(document.body.textContent?.includes("JP-01"), "popover must open");

    // Parent transitions disabled -> true while popover was open
    act(() => {
      root.render(
        <ProxyNodePicker
          nodes={nodes}
          value="n1"
          disabled={true}
          ariaLabel="选择代理节点"
          onChange={(id) => changes.push(id)}
        />,
      );
    });
    assert.equal(document.body.textContent?.includes("JP-01"), false, "popover must close when disabled becomes true");
    assert.equal(changes.length, 0);
  } finally {
    act(() => root.unmount());
    container.remove();
  }
});
