import { Events } from "@wailsio/runtime";

export const AppEvents = {
  InstancesChanged: "instances:changed",
  ProxyChanged: "proxy:changed",
  SyncChanged: "sync:changed",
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
