/** 全站外观主题单一数据源（值、展示文案与类型）。 */
export const THEMES = [
  { value: "light", label: "浅色" },
  { value: "warm", label: "暖色" },
  { value: "dark", label: "深色" },
] as const;

export type Theme = (typeof THEMES)[number]["value"];

const THEME_SET: ReadonlySet<string> = new Set<Theme>(THEMES.map((t) => t.value));

export function isTheme(value: string): value is Theme {
  return THEME_SET.has(value);
}
