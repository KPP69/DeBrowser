import { Events } from "@wailsio/runtime";

export const AppEvents = {
  InstancesChanged: "instances:changed",
  ProxyChanged: "proxy:changed",
  SyncChanged: "sync:changed",
  FrontendReady: "app:ready",
  CloseRequested: "app:close-requested",
  ConfirmClose: "app:confirm-close",
} as const;

/**
 * Subscribe to a backend push event safely; returns an unsubscribe
 * function (no-op when running outside the Wails WebView runtime,
 * e.g. in jsdom unit tests).
 */
export function subscribeEvent(eventName: string, handler: () => void): () => void {
  try {
    return Events.On(eventName, () => {
      handler();
    });
  } catch {
    return () => {};
  }
}

/**
 * Emit a custom event to the Wails backend safely (swallows transport
 * errors when running outside the Wails WebView runtime, e.g. in jsdom).
 */
export function emitEvent(eventName: string, data: unknown = null): void {
  try {
    void Events.Emit(eventName, data).catch(() => {});
  } catch {
    // No-op outside the Wails WebView runtime.
  }
}
