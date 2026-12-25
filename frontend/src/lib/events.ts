import { Events } from "@wailsio/runtime";

export const AppEvents = {
  InstancesChanged: "instances:changed",
  ProxyChanged: "proxy:changed",
  SyncChanged: "sync:changed",
  FrontendReady: "app:ready",
  CloseRequested: "app:close-requested",
  ClosePromptAck: "app:close-prompt-ack",
  ConfirmClose: "app:confirm-close",
} as const;

/**
 * Subscribe to a backend push event safely; returns an unsubscribe
 * function (no-op when running outside the Wails WebView runtime,
 * e.g. in jsdom unit tests).
 */
export function subscribeEvent(eventName: string, handler: (data?: unknown) => void): () => void {
  try {
    return Events.On(eventName, (event) => {
      handler(event?.data);
    });
  } catch {
    return () => {};
  }
}

/**
 * Subscribe to a typed Wails custom event safely; preserves generated payload
 * types while guarding against runtime errors outside the WebView.
 */
export function subscribeTypedEvent<K extends keyof Events.CustomEvents>(
  eventName: K,
  handler: (data: Events.CustomEvents[K]) => void,
): () => void {
  try {
    return Events.On(eventName, (event) => {
      if (event?.data !== undefined) {
        handler(event.data as Events.CustomEvents[K]);
      }
    });
  } catch {
    return () => {};
  }
}

/**
 * Emit a custom event to the Wails backend safely. Resolves to true when
 * dispatched without error, or false if the transport rejects or is unavailable.
 */
export function emitEvent(eventName: string, data: unknown = null): Promise<boolean> {
  try {
    return Events.Emit(eventName, data).then(
      () => true,
      () => false,
    );
  } catch {
    return Promise.resolve(false);
  }
}
