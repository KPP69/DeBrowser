import { buttonClass } from "../components/ui/Button";

// 跨页面共享的表单与按钮样式常量（只引用设计 token，按钮样式统一由 buttonClass 派生）。
export const inputCls =
  "w-full rounded-md border border-(--border) bg-(--input-bg) px-2.5 py-1.5 text-sm text-(--text-main) outline-none placeholder:text-(--text-faint) disabled:opacity-40 disabled:cursor-not-allowed";

export const labelCls = "mb-1 block text-xs text-(--text-dim)";

export const modeGroupCls =
  "inline-flex overflow-hidden rounded-md border border-(--border-strong) bg-(--input-bg)";

export const modeButtonCls = (active: boolean) =>
  `h-8 px-3.5 text-sm transition-colors ${
    active
      ? "bg-(--accent) font-medium text-(--accent-contrast)"
      : "text-(--text-dim) hover:bg-(--hover-bg) hover:text-(--text-main)"
  } disabled:opacity-40 disabled:cursor-not-allowed`;

export const btnPrimary = buttonClass({ variant: "primary", size: "md" });

export const btnSecondary = buttonClass({ variant: "secondary", size: "md" });

export const btnDanger = buttonClass({ variant: "danger", size: "md" });

export const btnSmall = buttonClass({ variant: "secondary", size: "sm" });

export const btnModalCancel = buttonClass({ variant: "secondary", size: "md" });

export const btnModalPrimary = buttonClass({ variant: "primary", size: "md" });

export const btnModalDanger = buttonClass({ variant: "danger", size: "md" });

export const btnRetry = buttonClass({ variant: "secondary", size: "md", className: "mt-3" });

export const segTabCls = (active: boolean) =>
  "rounded px-3 py-1 text-sm " +
  (active ? "bg-(--accent) text-(--accent-contrast)" : "text-(--text-main)");
