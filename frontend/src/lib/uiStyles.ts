import { buttonClass } from "../components/ui/Button";

// 跨页面共享的表单与弹窗按钮样式常量（只引用设计 token，按钮样式统一由 buttonClass 派生）。
export const inputCls =
  "w-full rounded-md border border-(--border) bg-(--input-bg) px-2.5 py-1.5 text-sm text-(--text-main) outline-none placeholder:text-(--text-faint) disabled:opacity-40 disabled:cursor-not-allowed";

export const labelCls = "mb-1 block text-xs text-(--text-dim)";

export const btnModalCancel = buttonClass({ variant: "secondary", size: "md" });

export const btnModalPrimary = buttonClass({ variant: "primary", size: "md" });

export const btnModalDanger = buttonClass({ variant: "danger", size: "md" });
