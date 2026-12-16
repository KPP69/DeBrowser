export type StatusTone = "ok" | "accent" | "warn" | "danger" | "neutral";

export const TONE_TEXT_CLS: Record<StatusTone, string> = {
  ok: "text-(--ok)",
  accent: "text-(--accent)",
  warn: "text-(--warn)",
  danger: "text-(--danger)",
  neutral: "text-(--text-dim)",
};

const DOT_CLS: Record<StatusTone, string> = {
  ok: "bg-(--ok)",
  accent: "bg-(--accent)",
  warn: "bg-(--warn)",
  danger: "bg-(--danger)",
  neutral: "bg-(--text-faint)",
};

const BADGE_CLS: Record<StatusTone, string> = {
  ok: "border-[color-mix(in_srgb,var(--ok)_28%,transparent)] bg-[color-mix(in_srgb,var(--ok)_12%,transparent)] text-(--ok)",
  accent:
    "border-[color-mix(in_srgb,var(--accent)_28%,transparent)] bg-(--accent-soft) text-(--accent)",
  warn: "border-[color-mix(in_srgb,var(--warn)_32%,transparent)] bg-(--warn-bg) text-(--warn)",
  danger: "border-(--danger-border) bg-(--danger-bg) text-(--danger)",
  neutral: "border-(--border) bg-(--badge-bg) text-(--text-dim)",
};

export interface StatusDotProps {
  tone?: StatusTone;
  className?: string;
}

export function StatusDot({ tone = "neutral", className }: StatusDotProps) {
  const baseCls = `inline-block h-2 w-2 shrink-0 rounded-full ${DOT_CLS[tone]}`;
  return <span aria-hidden="true" className={className ? `${baseCls} ${className}` : baseCls} />;
}

export interface StatusBadgeProps {
  tone?: StatusTone;
  label: string;
  showDot?: boolean;
  live?: boolean;
  title?: string;
  className?: string;
}

export function StatusBadge({
  tone = "neutral",
  label,
  showDot = true,
  live = false,
  title,
  className,
}: StatusBadgeProps) {
  const baseCls = `inline-flex max-w-full items-center gap-1.5 rounded-full border px-2 py-0.5 text-xs font-medium ${BADGE_CLS[tone]}`;
  return (
    <span
      role={live ? "status" : undefined}
      title={title}
      className={className ? `${baseCls} ${className}` : baseCls}
    >
      {showDot && <StatusDot tone={tone} />}
      <span className="min-w-0 truncate">{label}</span>
    </span>
  );
}
