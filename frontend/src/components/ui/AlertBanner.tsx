import type { ReactNode } from "react";
import { AlertCircle, TriangleAlert } from "lucide-react";

export type AlertBannerTone = "danger" | "warn";

export interface AlertBannerProps {
  tone?: AlertBannerTone;
  icon?: "triangle" | "circle";
  children: ReactNode;
  action?: ReactNode;
  className?: string;
}

const TONE_CLS: Record<AlertBannerTone, string> = {
  danger: "border-(--danger-border) bg-(--danger-bg) text-(--danger)",
  warn: "border-(--warn) bg-(--warn-bg) text-(--warn)",
};

export function AlertBanner({
  tone = "danger",
  icon = "triangle",
  children,
  action,
  className = "",
}: AlertBannerProps) {
  const Icon = icon === "circle" ? AlertCircle : TriangleAlert;
  return (
    <div
      role="alert"
      className={`flex shrink-0 items-center gap-2 rounded-lg border px-3 py-2 text-sm ${TONE_CLS[tone]} ${className}`.trim()}
    >
      <Icon size={16} className="shrink-0" aria-hidden="true" />
      <span className="min-w-0 flex-1">{children}</span>
      {action}
    </div>
  );
}
