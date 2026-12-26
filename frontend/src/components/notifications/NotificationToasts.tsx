import { useEffect, useRef, useState } from "react";
import { AlertTriangle, CheckCircle2, Info, X, XCircle } from "lucide-react";
import {
  itemCounts,
  toastDurationMs,
  type AppNotification,
  type NotificationKind,
} from "../../lib/notifications";
import { useNotificationStore } from "../../stores/useNotificationStore";

export function NotificationKindIcon({ kind, size = 16 }: { kind: NotificationKind; size?: number }) {
  if (kind === "success") return <CheckCircle2 size={size} className="shrink-0 text-(--ok)" />;
  if (kind === "warning") return <AlertTriangle size={size} className="shrink-0 text-(--warn)" />;
  if (kind === "error") return <XCircle size={size} className="shrink-0 text-(--danger)" />;
  return <Info size={size} className="shrink-0 text-(--accent)" />;
}

function countsLine(record: AppNotification): string | null {
  if (!record.items || record.items.length === 0) return null;
  const c = itemCounts(record.items);
  const parts = [`成功 ${c.success} 个`];
  if (c.failed > 0) parts.push(`失败 ${c.failed} 个`);
  if (c.skipped > 0) parts.push(`跳过 ${c.skipped} 个`);
  return parts.join(" · ");
}

const TOAST_TONE_CLS: Record<NotificationKind, string> = {
  error: "border-(--danger-border) bg-(--danger-bg)",
  warning: "border-[color-mix(in_srgb,var(--warn)_35%,transparent)] bg-(--warn-bg)",
  success: "border-[color-mix(in_srgb,var(--ok)_35%,transparent)] bg-(--panel-bg)",
  info: "border-(--border-strong) bg-(--panel-bg)",
};

/**
 * 为队列中的每条活跃提示维持独立的自动关闭定时器：
 * 错误/警告停留 7000ms，成功/信息停留 3000ms；鼠标悬停在顶栏提示条上时暂停倒计时。
 */
function ToastTimer({ id, kind, paused }: { id: number; kind: NotificationKind; paused: boolean }) {
  const dismissToast = useNotificationStore((s) => s.dismissToast);
  const remainingRef = useRef<number>(toastDurationMs(kind));
  const startedAtRef = useRef<number>(0);

  useEffect(() => {
    if (paused) return;
    if (remainingRef.current <= 0) {
      dismissToast(id);
      return;
    }
    startedAtRef.current = Date.now();
    const t = setTimeout(() => {
      remainingRef.current = 0;
      dismissToast(id);
    }, remainingRef.current);
    return () => {
      clearTimeout(t);
      const elapsed = Date.now() - startedAtRef.current;
      remainingRef.current = Math.max(0, remainingRef.current - elapsed);
    };
  }, [id, paused, dismissToast]);

  return null;
}

/**
 * 顶栏内联反馈槽：嵌在 TopBar 中间空闲区域，彻底消除对业务区右上角控件的遮挡。
 * 无活跃提示时不渲染；有活跃提示时只展示最新一条（单行截断，队列多于 1 条显示 +N），
 * 点击可打开通知台查看完整历史。
 */
export default function NotificationToasts() {
  const toasts = useNotificationStore((s) => s.toasts);
  const dismissToast = useNotificationStore((s) => s.dismissToast);
  const setCenterOpen = useNotificationStore((s) => s.setCenterOpen);
  const [hovered, setHovered] = useState(false);

  useEffect(() => {
    if (toasts.length === 0) setHovered(false);
  }, [toasts.length]);

  if (toasts.length === 0) return null;

  const latest = toasts[toasts.length - 1];
  const counts = countsLine(latest);
  const tooltipParts = [latest.summary];
  if (counts) tooltipParts.push(counts);
  if (latest.detail) tooltipParts.push(latest.detail);
  const fullTitle = tooltipParts.join("\n");

  return (
    <>
      {toasts.map((record) => (
        <ToastTimer key={record.id} id={record.id} kind={record.kind} paused={hovered} />
      ))}
      <div
        key={latest.id}
        role="status"
        className={`notification-toast inline-flex h-9 max-w-[520px] min-w-0 cursor-pointer items-center gap-2 rounded-md border px-2.5 text-sm transition-colors ${TOAST_TONE_CLS[latest.kind]}`}
        onMouseEnter={() => setHovered(true)}
        onMouseLeave={() => setHovered(false)}
        onClick={() => setCenterOpen(true)}
        title={fullTitle}
      >
        <NotificationKindIcon kind={latest.kind} size={15} />
        <span className="min-w-0 flex-1 truncate text-(--text-main)">
          {latest.summary}
          {counts && <span className="text-xs text-(--text-dim)"> · {counts}</span>}
        </span>
        {toasts.length > 1 && (
          <span className="shrink-0 rounded-full bg-(--badge-bg) px-1.5 py-0.5 font-mono text-[11px] font-medium leading-none tabular-nums text-(--text-dim)">
            +{toasts.length - 1}
          </span>
        )}
        <button
          type="button"
          aria-label="关闭通知"
          className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded text-(--text-faint) transition-colors hover:bg-(--hover-bg) hover:text-(--text-main)"
          onClick={(e) => {
            e.stopPropagation();
            dismissToast(latest.id);
          }}
        >
          <X size={13} />
        </button>
      </div>
    </>
  );
}
