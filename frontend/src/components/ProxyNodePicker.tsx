import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Check, ChevronDown, Search } from "lucide-react";
import type { NodeView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { isImeComposing } from "../lib/ime";
import { useTopLayer } from "./Modal";

const MENU_WIDTH = 256;
const MENU_MAX_HEIGHT = 336;
const MENU_GAP = 4;
const VIEWPORT_MARGIN = 8;

// 代理节点选择器：代理配置页与浏览器实例页共用的同一个组件。
// 菜单使用 fixed 浮层定位，避免被外层滚动容器裁切，同时保留
// useTopLayer(open, "popover") 与 isInvalid 提示。
export default function ProxyNodePicker({
  nodes,
  value,
  onChange,
  disabled,
  ariaLabel,
}: {
  nodes: NodeView[];
  // 当前绑定的节点 ID；"" 表示未设置。
  value: string;
  onChange: (nodeId: string) => void;
  disabled?: boolean;
  ariaLabel?: string;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [menuPos, setMenuPos] = useState<{ left: number; width: number; top?: number; bottom?: number; maxHeight?: number } | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const isTopLayer = useTopLayer(open, "popover");

  const selected = nodes.find((n) => n.id === value);
  const isInvalid = value !== "" && !selected;
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return nodes;
    return nodes.filter((n) => n.name.toLowerCase().includes(q));
  }, [nodes, query]);

  useEffect(() => {
    if (disabled) setOpen(false);
  }, [disabled]);

  useEffect(() => {
    if (!open) setQuery("");
  }, [open]);

  const updateMenuPosition = useCallback(() => {
    const btn = triggerRef.current;
    if (!btn) return;
    const rect = btn.getBoundingClientRect();
    const width = Math.min(Math.max(MENU_WIDTH, rect.width), window.innerWidth - VIEWPORT_MARGIN * 2);
    const spaceBelow = window.innerHeight - rect.bottom - VIEWPORT_MARGIN;
    const spaceAbove = rect.top - VIEWPORT_MARGIN;
    const openUp = spaceBelow < 220 && spaceAbove > spaceBelow;
    const rawLeft = rect.right - width;
    const left = Math.max(VIEWPORT_MARGIN, Math.min(rawLeft, window.innerWidth - width - VIEWPORT_MARGIN));
    if (openUp) {
      setMenuPos({
        bottom: window.innerHeight - rect.top + MENU_GAP,
        maxHeight: Math.max(0, Math.min(MENU_MAX_HEIGHT, spaceAbove - MENU_GAP)),
        left,
        width,
      });
    } else {
      setMenuPos({
        top: rect.bottom + MENU_GAP,
        maxHeight: Math.max(0, Math.min(MENU_MAX_HEIGHT, spaceBelow - MENU_GAP)),
        left,
        width,
      });
    }
  }, []);

  useLayoutEffect(() => {
    if (!open) {
      setMenuPos(null);
      return;
    }
    updateMenuPosition();
  }, [open, updateMenuPosition]);

  // 点击组件外、滚动外层容器或按 Escape 关闭菜单。
  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || isImeComposing(e)) return;
      if (!isTopLayer()) return;
      e.stopImmediatePropagation();
      setOpen(false);
      triggerRef.current?.focus();
    };
    const onScroll = (e: Event) => {
      if (menuRef.current && e.target instanceof Node && menuRef.current.contains(e.target)) {
        return;
      }
      const btn = triggerRef.current;
      if (btn) {
        const rect = btn.getBoundingClientRect();
        if (rect.bottom < 0 || rect.top > window.innerHeight) {
          setOpen(false);
          return;
        }
      }
      updateMenuPosition();
    };
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    window.addEventListener("resize", updateMenuPosition);
    window.addEventListener("scroll", onScroll, true);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", updateMenuPosition);
      window.removeEventListener("scroll", onScroll, true);
    };
  }, [open, isTopLayer, updateMenuPosition]);

  const choose = (nodeId: string) => {
    if (disabled) return;
    setOpen(false);
    setQuery("");
    onChange(nodeId);
  };

  const rowCls =
    "flex w-full items-center gap-2 px-3 py-2 text-left text-sm text-(--text-main) transition hover:bg-(--hover-bg)";

  return (
    <div ref={rootRef} className="relative w-full">
      <button
        ref={triggerRef}
        type="button"
        disabled={disabled}
        aria-label={ariaLabel}
        aria-expanded={open}
        aria-haspopup="listbox"
        className={`flex w-full items-center gap-2 rounded-md border bg-(--input-bg) px-2.5 py-1.5 text-left text-sm outline-none transition enabled:hover:bg-(--hover-bg) disabled:opacity-40 disabled:cursor-not-allowed ${
          isInvalid ? "border-(--warn) text-(--warn)" : "border-(--border) text-(--text-main)"
        }`}
        onClick={() => { if (!disabled) setOpen((v) => !v); }}
      >
        <span className="min-w-0 flex-1 truncate">{selected ? selected.name : isInvalid ? "已失效节点" : "未设置"}</span>
        <ChevronDown size={14} className="shrink-0 text-(--text-faint)" />
      </button>
      {open && !disabled && (
        <div
          ref={menuRef}
          style={menuPos ?? undefined}
          className="fixed z-50 flex flex-col overflow-hidden rounded-lg border border-(--border-strong) bg-(--panel-bg) shadow-xl"
        >
          {isInvalid && (
            <p className="border-b border-(--border) bg-(--warn-bg) px-3 py-1.5 text-xs text-(--warn)">
              当前节点已失效，请重新选择或改为未设置
            </p>
          )}
          <div className="border-b border-(--border) p-2">
            <div className="relative">
              <Search
                size={14}
                className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-(--text-faint)"
              />
              <input
                autoFocus
                data-no-submit
                className="w-full rounded-md border border-(--border) bg-(--input-bg) py-1.5 pl-7 pr-2 text-sm text-(--text-main) outline-none placeholder:text-(--text-faint)"
                placeholder="搜索节点名称"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
            </div>
          </div>
          <div role="listbox" aria-label={ariaLabel || "代理节点"} className="flex min-h-0 flex-1 flex-col">
            <button
              type="button"
              role="option"
              aria-selected={value === ""}
              disabled={disabled}
              className={`shrink-0 ${rowCls}`}
              onClick={() => choose("")}
            >
              <span className="min-w-0 flex-1 truncate">未设置</span>
              {value === "" && <Check size={14} className="shrink-0 text-(--accent)" />}
            </button>
            <div role="presentation" className="min-h-0 flex-1 max-h-60 overflow-y-auto border-t border-(--border) py-1">
              {filtered.length === 0 ? (
                <p className="px-3 py-2 text-sm text-(--text-faint)">无匹配结果</p>
              ) : (
                filtered.map((n) => (
                  <button
                    key={n.id}
                    type="button"
                    role="option"
                    aria-selected={value === n.id}
                    disabled={disabled}
                    className={rowCls}
                    onClick={() => choose(n.id)}
                  >
                    <span className="min-w-0 flex-1 truncate">{n.name}</span>
                    {value === n.id && <Check size={14} className="shrink-0 text-(--accent)" />}
                  </button>
                ))
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
