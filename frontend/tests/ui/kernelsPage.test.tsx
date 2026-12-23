// Page-level UI tests for KernelsPage (src/pages/KernelsPage.tsx).
// Covers loading state, empty state, kernel list rendering (name/version/path),
// load/refresh error & retry paths, and add / update-path / remove interactions.
/** @jsxRuntime automatic */
import "./setup.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setTransport } from "@wailsio/runtime";
import KernelsPage from "../../src/pages/KernelsPage.tsx";
import { useAppStore } from "../../src/stores/useAppStore.ts";
import { useNotificationStore } from "../../src/stores/useNotificationStore.ts";
import { PICKER_CANCELLED } from "../../src/lib/constants.ts";
import type { BrowserView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service/models.ts";

// Binding method IDs from bindings/github.com/KPP69/DeBrowser/internal/service/browserservice.ts.
const ADD_BROWSER_MANUALLY_ID = 1109893093;
const LIST_BROWSERS_ID = 4098277220;
const REMOVE_BROWSER_REGISTRATION_ID = 1558303854;
const UPDATE_BROWSER_PATH_ID = 2592547159;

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

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

function mountKernelsPage() {
  useAppStore.setState({ page: "kernels" });
  useNotificationStore.getState().clearAll();
  useNotificationStore.getState().setCenterOpen(false);

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => {
    root.render(<KernelsPage />);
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

test("KernelsPage shows loading state while fetching and empty state when no kernels are registered", async () => {
  calls.length = 0;
  let resolveList!: (value: BrowserView[]) => void;
  handler = (methodID) => {
    if (methodID === LIST_BROWSERS_ID) {
      return new Promise<BrowserView[]>((resolve) => {
        resolveList = resolve;
      });
    }
    return null;
  };

  const { container, root } = mountKernelsPage();
  try {
    // Loading state before ListBrowsers resolves
    assert.match(container.textContent ?? "", /加载中…/);

    resolveList([]);
    await flush();

    const text = container.textContent ?? "";
    assert.match(text, /尚未登记浏览器内核/);
    assert.match(text, /点击左上角「添加内核」，手动选择电脑中的浏览器程序。/);
  } finally {
    cleanup(root, container);
  }
});

test("KernelsPage renders registered kernels with name/version and executable path", async () => {
  calls.length = 0;
  const fixtures: BrowserView[] = [
    {
      id: "chrome-131",
      name: "Google Chrome 131.0.6778.86",
      executablePath: "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
      source: "manual",
    },
    {
      id: "edge-130",
      name: "Microsoft Edge 130.0",
      executablePath: "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
      source: "manual",
    },
  ];

  handler = (methodID) => {
    if (methodID === LIST_BROWSERS_ID) return fixtures;
    return null;
  };

  const { container, root } = mountKernelsPage();
  try {
    await flush();

    const items = container.querySelectorAll("li");
    assert.equal(items.length, 2);

    const firstText = items[0].textContent ?? "";
    assert.match(firstText, /Google Chrome 131\.0\.6778\.86/);
    assert.match(
      firstText,
      /C:\\Program Files\\Google\\Chrome\\Application\\chrome\.exe/,
    );
    assert.match(firstText, /重新选择路径/);
    assert.match(firstText, /移除登记/);

    const secondText = items[1].textContent ?? "";
    assert.match(secondText, /Microsoft Edge 130\.0/);
    assert.match(
      secondText,
      /C:\\Program Files \(x86\)\\Microsoft\\Edge\\Application\\msedge\.exe/,
    );
  } finally {
    cleanup(root, container);
  }
});

test("KernelsPage surfaces initial load error with retry and handles picker cancellation silently", async () => {
  calls.length = 0;
  let failList = true;
  handler = (methodID) => {
    if (methodID === LIST_BROWSERS_ID) {
      if (failList) return Promise.reject(new Error("数据库连接中断"));
      return [];
    }
    if (methodID === ADD_BROWSER_MANUALLY_ID) {
      return Promise.reject(new Error(PICKER_CANCELLED));
    }
    return null;
  };

  const { container, root } = mountKernelsPage();
  try {
    await flush();

    assert.match(container.textContent ?? "", /内核列表加载失败：数据库连接中断/);
    assert.equal(useNotificationStore.getState().toasts.length, 1);
    assert.match(
      useNotificationStore.getState().toasts[0].summary,
      /加载内核列表失败：数据库连接中断/,
    );

    // Retry succeeds
    useNotificationStore.getState().clearAll();
    failList = false;
    act(() => {
      findButton(container, "重新加载").click();
    });
    await flush();

    assert.match(container.textContent ?? "", /尚未登记浏览器内核/);

    // Picker cancellation does not trigger error toast
    act(() => {
      findButton(container, "添加内核").click();
    });
    await flush();

    assert.equal(
      useNotificationStore.getState().toasts.length,
      0,
      "cancelling file picker should not emit an error toast",
    );
  } finally {
    cleanup(root, container);
  }
});

test("KernelsPage supports adding, updating path, and removing a kernel registration", async () => {
  calls.length = 0;
  let browsers: BrowserView[] = [];

  handler = (methodID, args) => {
    if (methodID === LIST_BROWSERS_ID) return [...browsers];
    if (methodID === ADD_BROWSER_MANUALLY_ID) {
      const added: BrowserView = {
        id: "k-1",
        name: "Chromium 132",
        executablePath: "/opt/chromium/chrome",
        source: "manual",
      };
      browsers = [added];
      return added;
    }
    if (methodID === UPDATE_BROWSER_PATH_ID) {
      const id = args[1] as string;
      const updated: BrowserView = {
        id,
        name: "Chromium 132",
        executablePath: "/opt/chromium-new/chrome",
        source: "manual",
      };
      browsers = browsers.map((b) => (b.id === id ? updated : b));
      return updated;
    }
    if (methodID === REMOVE_BROWSER_REGISTRATION_ID) {
      const id = args[1] as string;
      browsers = browsers.filter((b) => b.id !== id);
      return null;
    }
    return null;
  };

  const { container, root } = mountKernelsPage();
  try {
    await flush();
    assert.match(container.textContent ?? "", /尚未登记浏览器内核/);

    // 1. Add kernel
    act(() => {
      findButton(container, "添加内核").click();
    });
    await flush();

    assert.equal(calls.filter((c) => c.methodID === ADD_BROWSER_MANUALLY_ID).length, 1);
    assert.match(container.textContent ?? "", /Chromium 132/);
    assert.match(container.textContent ?? "", /\/opt\/chromium\/chrome/);

    // 2. Update kernel path
    act(() => {
      findButton(container, "重新选择路径").click();
    });
    await flush();

    const updateCalls = calls.filter((c) => c.methodID === UPDATE_BROWSER_PATH_ID);
    assert.equal(updateCalls.length, 1);
    assert.equal(updateCalls[0].args[1], "k-1");
    assert.match(container.textContent ?? "", /\/opt\/chromium-new\/chrome/);

    // 3. Remove kernel via confirmation dialog
    act(() => {
      findButton(container, "移除登记").click();
    });
    await flush();

    assert.match(document.body.textContent ?? "", /移除内核登记「Chromium 132」/);
    assert.match(
      document.body.textContent ?? "",
      /不会删除或修改浏览器本身/,
    );

    act(() => {
      findButton(document.body, "确认移除登记").click();
    });
    await flush();

    const removeCalls = calls.filter((c) => c.methodID === REMOVE_BROWSER_REGISTRATION_ID);
    assert.equal(removeCalls.length, 1);
    assert.equal(removeCalls[0].args[1], "k-1");
    assert.match(container.textContent ?? "", /尚未登记浏览器内核/);
  } finally {
    cleanup(root, container);
  }
});

test("KernelsPage surfaces error toast when removing a referenced kernel fails and shows refresh alert on reload error", async () => {
  calls.length = 0;
  let failList = false;
  let failRemove = true;
  const kernel: BrowserView = {
    id: "k-busy",
    name: "Chrome Stable",
    executablePath: "/usr/bin/google-chrome",
    source: "manual",
  };

  handler = (methodID) => {
    if (methodID === LIST_BROWSERS_ID) {
      if (failList) return Promise.reject(new Error("读取超时"));
      return [kernel];
    }
    if (methodID === REMOVE_BROWSER_REGISTRATION_ID) {
      if (failRemove) return Promise.reject(new Error("仍有 2 个实例正在使用该内核"));
      return null;
    }
    if (methodID === UPDATE_BROWSER_PATH_ID) {
      failList = true;
      return kernel;
    }
    return null;
  };

  const { container, root } = mountKernelsPage();
  try {
    await flush();

    // Remove fails -> error toast shown, kernel remains listed
    act(() => {
      findButton(container, "移除登记").click();
    });
    await flush();
    act(() => {
      findButton(document.body, "确认移除登记").click();
    });
    await flush();

    const toasts = useNotificationStore.getState().toasts;
    assert.equal(toasts.length, 1);
    assert.equal(toasts[0].kind, "error");
    assert.match(toasts[0].summary, /仍有 2 个实例正在使用该内核/);

    // Close dialog then trigger an action whose post-success reload fails
    act(() => {
      findButton(document.body, "取消").click();
    });
    await flush();

    act(() => {
      findButton(container, "重新选择路径").click();
    });
    await flush();

    const alertEl = container.querySelector<HTMLElement>('[role="alert"]');
    assert.ok(alertEl, "expected refresh error alert banner");
    assert.match(alertEl.textContent ?? "", /列表刷新失败：读取超时/);

    // Clicking 重新加载 recovers
    failList = false;
    act(() => {
      findButton(alertEl, "重新加载").click();
    });
    await flush();

    assert.equal(container.querySelector('[role="alert"]'), null);
  } finally {
    cleanup(root, container);
  }
});

test("KernelsPage ignores synchronous double-click on 确认移除登记 via busyRef guard", async () => {
  calls.length = 0;
  let resolveRemove!: () => void;
  const browsers: BrowserView[] = [
    {
      id: "k-dup",
      name: "Edge 132",
      executablePath: "C:\\Program Files\\Edge\\msedge.exe",
      source: "manual",
    },
  ];

  handler = (methodID) => {
    if (methodID === LIST_BROWSERS_ID) return [...browsers];
    if (methodID === REMOVE_BROWSER_REGISTRATION_ID) {
      return new Promise<null>((resolve) => {
        resolveRemove = () => resolve(null);
      });
    }
    return null;
  };

  const { container, root } = mountKernelsPage();
  try {
    await flush();
    act(() => {
      findButton(container, "移除登记").click();
    });
    await flush();

    const confirmBtn = findButton(document.body, "确认移除登记");
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    await flush();

    assert.equal(
      calls.filter((c) => c.methodID === REMOVE_BROWSER_REGISTRATION_ID).length,
      1,
      "synchronous double-click must invoke RemoveBrowserRegistration only once",
    );

    resolveRemove();
    await flush();
  } finally {
    cleanup(root, container);
  }
});
