// 跨页面共享的表单与按钮样式常量（只引用设计 token）。
export const inputCls =
  "w-full rounded-md border border-(--border) bg-(--input-bg) px-2.5 py-1.5 text-sm text-(--text-main) outline-none placeholder:text-(--text-faint) disabled:opacity-50";

export const labelCls = "mb-1 block text-xs text-(--text-dim)";

export const modeGroupCls = "inline-flex overflow-hidden rounded-md border border-(--border-strong)";

export const modeButtonCls = (active: boolean) =>
  `h-8 px-3.5 text-sm transition-colors ${
    active
      ? "bg-(--accent) font-medium text-(--accent-contrast)"
      : "bg-(--input-bg) text-(--text-dim) hover:bg-(--hover-bg)"
  } disabled:cursor-not-allowed disabled:opacity-50`;

export const btnPrimary =
  "inline-flex h-9 items-center gap-1.5 rounded-md bg-(--accent) px-3 text-sm font-medium text-(--accent-contrast) transition hover:opacity-90 disabled:opacity-50";

export const btnSecondary =
  "inline-flex h-9 items-center gap-1.5 rounded-md border border-(--border-strong) bg-(--input-bg) px-3 text-sm text-(--text-main) transition hover:bg-(--hover-bg) disabled:opacity-50";

export const btnDanger =
  "inline-flex h-9 items-center gap-1.5 rounded-md bg-(--danger) px-3 text-sm font-medium text-(--danger-contrast) transition hover:opacity-90 disabled:opacity-50";

export const btnSmall =
  "inline-flex h-7 items-center gap-1 rounded-md border border-(--border-strong) bg-(--input-bg) px-2 text-xs text-(--text-main) transition hover:bg-(--hover-bg) disabled:opacity-50";

export const btnModalCancel =
  "rounded-md border border-(--border) px-3 py-1.5 text-sm text-(--text-dim) hover:bg-(--hover-bg) disabled:opacity-50";

export const btnModalPrimary =
  "rounded-md bg-(--accent) px-3 py-1.5 text-sm font-medium text-(--accent-contrast) hover:opacity-90 disabled:opacity-50";

export const btnModalDanger =
  "rounded-md bg-(--danger) px-3 py-1.5 text-sm font-medium text-(--danger-contrast) hover:opacity-90 disabled:opacity-50";

export const btnRetry =
  "mt-3 rounded-md border border-(--border-strong) bg-(--input-bg) px-3 py-1.5 text-sm text-(--text-main) hover:bg-(--hover-bg)";

export const segTabCls = (active: boolean) =>
  "rounded px-3 py-1 text-sm " + (active ? "bg-(--accent) text-(--accent-contrast)" : "text-(--text-main)");
