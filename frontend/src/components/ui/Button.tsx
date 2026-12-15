import type { ButtonHTMLAttributes } from "react";
import { Loader2 } from "lucide-react";

export type ButtonVariant =
  | "primary"
  | "secondary"
  | "soft-accent"
  | "soft-danger"
  | "danger"
  | "ghost-icon";

export type ButtonSize = "md" | "sm" | "icon";

export interface ButtonClassOptions {
  variant?: ButtonVariant;
  size?: ButtonSize;
  dangerHover?: boolean;
  className?: string;
}

const BASE_CLS =
  "inline-flex shrink-0 items-center justify-center transition-colors disabled:opacity-40 disabled:cursor-not-allowed";

const VARIANT_CLS: Record<Exclude<ButtonVariant, "ghost-icon">, string> = {
  primary: "bg-(--accent) font-medium text-(--accent-contrast) enabled:hover:opacity-90",
  secondary:
    "border border-(--border-strong) bg-(--input-bg) text-(--text-main) enabled:hover:bg-(--hover-bg)",
  "soft-accent":
    "border border-[color-mix(in_srgb,var(--accent)_28%,transparent)] bg-(--accent-soft) font-medium text-(--accent) enabled:hover:bg-[color-mix(in_srgb,var(--accent)_18%,var(--panel-bg))]",
  "soft-danger":
    "border border-(--danger-border) bg-(--danger-bg) font-medium text-(--danger) enabled:hover:bg-[color-mix(in_srgb,var(--danger)_18%,var(--panel-bg))]",
  danger: "bg-(--danger) font-medium text-(--danger-contrast) enabled:hover:opacity-90",
};

const SIZE_CLS: Record<ButtonSize, string> = {
  md: "h-9 px-3 text-sm gap-1.5 rounded-md",
  sm: "h-7 px-2.5 text-xs gap-1 rounded-md",
  icon: "h-7 w-7 rounded-md justify-center",
};

export function buttonClass({
  variant = "secondary",
  size = "md",
  dangerHover = false,
  className,
}: ButtonClassOptions = {}): string {
  const variantCls =
    variant === "ghost-icon"
      ? dangerHover
        ? "text-(--text-dim) enabled:hover:bg-(--danger-bg) enabled:hover:text-(--danger)"
        : "text-(--text-dim) enabled:hover:bg-(--hover-bg) enabled:hover:text-(--text-main)"
      : VARIANT_CLS[variant];

  return className
    ? `${BASE_CLS} ${SIZE_CLS[size]} ${variantCls} ${className}`
    : `${BASE_CLS} ${SIZE_CLS[size]} ${variantCls}`;
}

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  dangerHover?: boolean;
  loading?: boolean;
}

export function Button({
  variant = "secondary",
  size = "md",
  dangerHover = false,
  loading = false,
  disabled,
  type = "button",
  className,
  children,
  ...rest
}: ButtonProps) {
  return (
    <button
      type={type}
      disabled={disabled || loading}
      className={buttonClass({ variant, size, dangerHover, className })}
      {...rest}
    >
      {loading && (
        <Loader2
          size={size === "sm" ? 13 : 14}
          className="animate-spin"
          aria-hidden="true"
        />
      )}
      {children}
    </button>
  );
}
