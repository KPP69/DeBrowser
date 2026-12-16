import { create } from "zustand";
import {
  MAX_NOTIFICATIONS,
  pushNotification,
  pushToast,
  type AppNotification,
  type NotificationKind,
  type NotifyInput,
} from "../lib/notifications.ts";

// 全局通知状态：一套通知数据，两种展示层级。
//
// - notifications 是唯一的通知列表，通知台据此全面显示
//   最近 80 条（仅内存，不持久化）。
// - toasts 是当前顶栏反馈槽展示列表，保存重点通知的同一实体
//   引用，最多 3 条、先进先出；提示条的关闭（自动或手动）
//   只从 toasts 移除，不影响 notifications 与未读计数。
// 业务页面只调用 notify 发布一次，不分别维护两份数据。

export type UnreadSeverity = "error" | "warning" | "info";

const SEVERITY_RANK: Record<UnreadSeverity, number> = {
  info: 1,
  warning: 2,
  error: 3,
};

function mergeUnreadSeverity(
  current: UnreadSeverity | null,
  kind: NotificationKind,
): UnreadSeverity {
  const incoming: UnreadSeverity =
    kind === "error" ? "error" : kind === "warning" ? "warning" : "info";
  if (!current || SEVERITY_RANK[incoming] > SEVERITY_RANK[current]) {
    return incoming;
  }
  return current;
}

interface NotificationState {
  notifications: AppNotification[];
  toasts: AppNotification[];
  centerOpen: boolean;
  readonly unreadCount: number;
  readonly unreadSeverity: UnreadSeverity | null;
  notify: (input: NotifyInput) => void;
  dismissToast: (id: number) => void;
  clearAll: () => void;
  setCenterOpen: (open: boolean) => void;
}

let nextId = 1;

export const useNotificationStore = create<NotificationState>()((set) => ({
  notifications: [],
  toasts: [],
  centerOpen: false,
  unreadCount: 0,
  unreadSeverity: null,

  notify: (input) =>
    set((state) => {
      const notifications = pushNotification(state.notifications, input, nextId++, Date.now());
      const created = notifications[notifications.length - 1];
      // 重点通知在进入通知台的同时触发顶栏反馈槽（同一实体）。
      const toasts = created.important ? pushToast(state.toasts, created) : state.toasts;
      const unreadCount = state.centerOpen
        ? state.unreadCount
        : Math.min(state.unreadCount + 1, MAX_NOTIFICATIONS);
      const unreadSeverity = state.centerOpen
        ? state.unreadSeverity
        : mergeUnreadSeverity(state.unreadSeverity, created.kind);
      return { notifications, toasts, unreadCount, unreadSeverity };
    }),

  // 只移除提示条展示，不删除通知台中的通知，也不清零未读状态。
  dismissToast: (id) =>
    set((state) => ({ toasts: state.toasts.filter((t) => t.id !== id) })),

  clearAll: () => set({ notifications: [], toasts: [], unreadCount: 0, unreadSeverity: null }),

  setCenterOpen: (open) =>
    set(open ? { centerOpen: true, unreadCount: 0, unreadSeverity: null } : { centerOpen: false }),
}));

interface NotifyOptions {
  detail?: string;
  items?: NotifyInput["items"];
  operationId?: string;
  /** 重点通知触发顶栏反馈提示条；notifyError 默认 true，其余类型缺省 false（只进入通知台）。 */
  important?: boolean;
}

/** 业务调用点发布通知的统一入口（只发布一次）。 */
export function notify(kind: NotificationKind, summary: string, opts?: NotifyOptions): void {
  useNotificationStore.getState().notify({
    kind,
    summary,
    detail: opts?.detail,
    items: opts?.items,
    operationId: opts?.operationId,
    important: opts?.important,
  });
}

export function notifySuccess(summary: string, opts?: NotifyOptions): void {
  notify("success", summary, opts);
}

export function notifyWarning(summary: string, opts?: NotifyOptions): void {
  notify("warning", summary, opts);
}

/** 错误通知默认作为重点提醒弹出顶栏提示条，除非显式传入 important: false。 */
export function notifyError(summary: string, opts?: NotifyOptions): void {
  notify("error", summary, { ...opts, important: opts?.important ?? true });
}
