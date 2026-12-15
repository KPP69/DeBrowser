import type { ReactNode } from "react";

export type PageShellVariant = "standard" | "workspace";

export interface PageShellProps {
  variant: PageShellVariant;
  scrollable?: boolean;
  className?: string;
  children: ReactNode;
}

export function PageShell({
  variant,
  scrollable = false,
  className,
  children,
}: PageShellProps) {
  const baseCls =
    variant === "workspace"
      ? "flex h-full min-h-0 w-full flex-col gap-4 p-5"
      : scrollable
        ? "mx-auto flex w-full max-w-5xl flex-col gap-4 px-6 py-6"
        : "mx-auto flex h-full min-h-0 w-full max-w-5xl flex-col gap-4 px-6 py-6";

  return <div className={className ? `${baseCls} ${className}` : baseCls}>{children}</div>;
}

export type SurfaceCardPadding = "none" | "sm" | "md";

const CARD_PADDING_CLS: Record<SurfaceCardPadding, string> = {
  none: "",
  sm: "p-3",
  md: "p-4",
};

export interface SurfaceCardProps {
  padding?: SurfaceCardPadding;
  className?: string;
  children: ReactNode;
}

export function SurfaceCard({
  padding = "md",
  className,
  children,
}: SurfaceCardProps) {
  const pad = CARD_PADDING_CLS[padding];
  const baseCls = pad
    ? `rounded-lg border border-(--border) bg-(--panel-bg) ${pad}`
    : "rounded-lg border border-(--border) bg-(--panel-bg)";

  return <section className={className ? `${baseCls} ${className}` : baseCls}>{children}</section>;
}
