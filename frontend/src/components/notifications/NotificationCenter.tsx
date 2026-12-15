import { useEffect, useState } from "react";
import { ChevronDown, ChevronRight, Trash2, X } from "lucide-react";
import { formatNotificationTime, type AppNotification } from "../../lib/notifications";
import { useNotificationStore } from "../../stores/useNotificationStore";
import { useTopLayer } from "../Modal";
import { Button } from "../ui";
import { NotificationKindIcon } from "./NotificationToasts";

const ITEM_STATUS: Record<string, { label: string; cls: string }> = {
  success: { label: "成功", cls: "text-(--ok)" },
  failed: { label: "失败", cls: "text-(--danger)" },
  skipped: { label: "跳过", cls: "text-(--text-faint)" },
};

function RecordRow({ record }: { record: AppNotification }) {
  const [expanded, setExpanded] = useState(false);
  const items = record.items ?? [];
  return (
    <div className="border-b border-(--border) px-4 py-3">
      <div className="flex items-start gap-2">
        <span className="mt-0.5"><NotificationKindIcon kind={record.kind} size={15} /></span>
        <div className="min-w-0 flex-1">
          <p className="text-sm leading-snug text-(--text-main)">
            {record.summary}
            {record.important && (
              <span className="ml-2 inline-block rounded border border-(--border) bg-(--hover-bg) px-1 py-px align-middle text-[10px] leading-tight text-(--accent)">
                重点
              </span>
            )}
          </p>
          <p className="mt-0.5 text-xs text-(--text-faint)">{formatNotificationTime(record.createdAt, Date.now())}</p>
          {record.detail && <p className="mt-1 whitespace-pre-wrap break-words text-xs leading-relaxed text-(--text-dim)">{record.detail}</p>}
          {items.length > 0 && (
            <button type="button" className="mt-1.5 flex items-center gap-1 text-xs text-(--accent)" onClick={() => setExpanded((v) => !v)}>
              {expanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
              {expanded ? "收起逐项结果" : `查看逐项结果（${items.length} 项）`}
            </button>
          )}
        </div>
      </div>
      {items.length > 0 && expanded && (
        <ul className="mt-2 space-y-1 pl-6">
          {items.map((item, idx) => {
            const st = ITEM_STATUS[item.status] ?? ITEM_STATUS.success;
            return (
              <li key={idx} className="text-xs leading-relaxed text-(--text-dim)">
                <span className="text-(--text-main)">{item.name}</span>：
                <span className={st.cls}>{st.label}</span>
                {item.reason && <span> — {item.reason}</span>}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

// 通知台：右侧覆盖抽屉，倒序展示最近 80 条内存通知。
export default function NotificationCenter() {
  const open = useNotificationStore((s) => s.centerOpen);
  const setCenterOpen = useNotificationStore((s) => s.setCenterOpen);
  const notifications = useNotificationStore((s) => s.notifications);
  const clearAll = useNotificationStore((s) => s.clearAll);
  const isTopLayer = useTopLayer(open);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || !isTopLayer()) return;
      e.preventDefault();
      setCenterOpen(false);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, isTopLayer, setCenterOpen]);

  if (!open) return null;
  const ordered = [...notifications].reverse();

  return (
    <div className="fixed inset-0 z-50">
      <div className="absolute inset-0 bg-(--overlay)" onClick={() => setCenterOpen(false)} />
      <aside className="notification-drawer absolute right-0 top-0 flex h-full w-[380px] max-w-[92vw] flex-col border-l border-(--border) bg-(--panel-bg) shadow-xl">
        <div className="flex shrink-0 items-center gap-2 border-b border-(--border) px-4 py-3">
          <h2 className="text-[15px] font-semibold">通知台</h2>
          <div className="ml-auto flex items-center gap-1">
            <Button
              variant="ghost-icon"
              size="sm"
              disabled={notifications.length === 0}
              onClick={clearAll}
            >
              <Trash2 size={13} /> 清空
            </Button>
            <Button
              variant="ghost-icon"
              size="icon"
              aria-label="关闭通知台"
              onClick={() => setCenterOpen(false)}
            >
              <X size={16} />
            </Button>
          </div>
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto">
          {ordered.length === 0 ? (
            <p className="px-4 py-10 text-center text-sm text-(--text-faint)">暂无通知</p>
          ) : (
            ordered.map((record) => <RecordRow key={record.id} record={record} />)
          )}
        </div>
      </aside>
    </div>
  );
}
