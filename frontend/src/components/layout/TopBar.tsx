import { Bell } from "lucide-react";
import { NAV_ITEMS } from "./navItems";
import { useAppStore } from "../../stores/useAppStore";
import { useNotificationStore, type UnreadSeverity } from "../../stores/useNotificationStore";
import NotificationToasts from "../notifications/NotificationToasts";
import { Button } from "../ui";

const UNREAD_BADGE_CLS: Record<UnreadSeverity, string> = {
  error: "bg-(--danger) text-(--danger-contrast)",
  warning:
    "border border-[color-mix(in_srgb,var(--warn)_35%,transparent)] bg-(--warn-bg) text-(--warn)",
  info: "bg-(--accent-soft) text-(--accent)",
};

// 顶栏是页面标题的唯一所有者：左侧显示当前一级页面名称，
// 中间空闲区域承载内联通知反馈槽，右侧是全局「通知台」入口与未读计数。
export default function TopBar() {
  const page = useAppStore((state) => state.page);
  const setCenterOpen = useNotificationStore((state) => state.setCenterOpen);
  const unreadCount = useNotificationStore((state) => state.unreadCount);
  const unreadSeverity = useNotificationStore((state) => state.unreadSeverity);
  const current = NAV_ITEMS.find((item) => item.key === page);

  const badgeTone: UnreadSeverity = unreadSeverity ?? "info";

  return (
    <header className="flex h-14 shrink-0 items-center gap-3 border-b border-(--border) bg-(--topbar-bg) px-6">
      <h1 className="shrink-0 text-xl font-semibold">{current?.label ?? "DeBrowser"}</h1>
      <div className="flex min-w-0 flex-1 items-center justify-end">
        <NotificationToasts />
      </div>
      <Button
        variant="secondary"
        size="md"
        onClick={() => setCenterOpen(true)}
        className="shrink-0"
      >
        <Bell size={14} />
        通知台
        {unreadCount > 0 && (
          <span
            className={`inline-flex min-w-[18px] items-center justify-center rounded-full px-1.5 py-0.5 font-mono text-[11px] font-medium leading-none tabular-nums ${UNREAD_BADGE_CLS[badgeTone]}`}
          >
            {unreadCount > 99 ? "99+" : unreadCount}
          </span>
        )}
      </Button>
    </header>
  );
}
