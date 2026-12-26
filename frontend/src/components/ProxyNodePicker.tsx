import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { Check, ChevronDown, Search } from "lucide-react";
import type { NodeView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { isImeComposing } from "../lib/ime";
import { useTopLayer } from "./Modal";

const MENU_MIN_WIDTH = 256;
const MENU_EDGE_GAP = 8;
const MENU_OFFSET = 4;
const MENU_ESTIMATED_HEIGHT = 336;
const MENU_MIN_LIST_HEIGHT = 120;
const MENU_MAX_LIST_HEIGHT = 240;

// 代理节点选择器：代理配置页与浏览器实例页共用的同一个组件。
// 下拉面板采用基于触发按钮坐标的 fixed 浮层定位（不脱离组件树），
// 既保持弹窗内键盘焦点与 LIFO Esc 行为，又不会在实例列表中撑出
// 滚动条、挤压右侧端口列或被卡片底部裁切。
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
  const [menuStyle, setMenuStyle] = useState<CSSProperties | null>(null);
  const [listMaxHeight, setListMaxHeight] = useState(MENU_MAX_LIST_HEIGHT);
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  // 菜单打开时注册为顶层栈的一层：Esc 先由菜单响应，
  // 而不是直接关掉下层表单弹窗。
  const isTopLayer = useTopLayer(open);

  const selected = nodes.find((n) => n.id === value);
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return nodes;
    return nodes.filter((n) => n.name.toLowerCase().includes(q));
  }, [nodes, query]);

  const closePicker = useCallback((restoreFocus = false) => {
    setOpen(false);
    setQuery("");
    if (restoreFocus) {
      const btn = triggerRef.current;
      if (btn && btn.isConnected && !btn.disabled) {
        btn.focus();
      }
    }
  }, []);

  const updatePosition = useCallback(() => {
    const btn = triggerRef.current;
    if (!btn) return;
    const rect = btn.getBoundingClientRect();
    const vw = window.innerWidth || 1024;
    const vh = window.innerHeight || 768;
    const width = Math.min(Math.max(rect.width, MENU_MIN_WIDTH), Math.max(160, vw - MENU_EDGE_GAP * 2));
    const left = Math.min(Math.max(MENU_EDGE_GAP, rect.right - width), Math.max(MENU_EDGE_GAP, vw - width - MENU_EDGE_GAP));

    const spaceBelow = vh - rect.bottom - MENU_EDGE_GAP - MENU_OFFSET;
    const spaceAbove = rect.top - MENU_EDGE_GAP - MENU_OFFSET;
    const openUpward = spaceBelow < MENU_ESTIMATED_HEIGHT && spaceAbove > spaceBelow;
    const available = Math.max(180, openUpward ? spaceAbove : spaceBelow);
    // Reserve ~96px for the fixed search header and "未设置" row.
    const nextListMax = Math.max(MENU_MIN_LIST_HEIGHT, Math.min(MENU_MAX_LIST_HEIGHT, available - 96));
    setListMaxHeight(nextListMax);

    if (openUpward) {
      setMenuStyle({
        position: "fixed",
        left,
        bottom: Math.max(MENU_EDGE_GAP, vh - rect.top + MENU_OFFSET),
        width,
        zIndex: 50,
      });
    } else {
      setMenuStyle({
        position: "fixed",
        left,
        top: Math.max(MENU_EDGE_GAP, rect.bottom + MENU_OFFSET),
        width,
        zIndex: 50,
      });
    }
  }, []);

  useLayoutEffect(() => {
    if (!open) {
      setMenuStyle(null);
      return;
    }
    updatePosition();
  }, [open, updatePosition]);

  // 点击组件外、按 Escape、窗口缩放或外层容器滚动时更新定位或关闭。
  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      if (!isTopLayer()) return;
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        closePicker(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (!isTopLayer()) return;
      if (e.key === "Escape") {
        if (isImeComposing(e)) return;
        e.stopImmediatePropagation();
        closePicker(true);
        return;
      }
      if (e.key !== "Tab") return;
      const menu = menuRef.current;
      if (!menu) return;
      const list = Array.from(
        menu.querySelectorAll<HTMLElement>("input:not([disabled]), button:not([disabled])"),
      );
      if (list.length === 0) {
        e.preventDefault();
        return;
      }
      const firstEl = list[0];
      const lastEl = list[list.length - 1];
      if (!menu.contains(document.activeElement)) {
        e.preventDefault();
        (e.shiftKey ? lastEl : firstEl).focus();
      } else if (e.shiftKey && document.activeElement === firstEl) {
        e.preventDefault();
        lastEl.focus();
      } else if (!e.shiftKey && document.activeElement === lastEl) {
        e.preventDefault();
        firstEl.focus();
      }
    };
    const onScroll = (e: Event) => {
      if (menuRef.current && e.target instanceof Node && menuRef.current.contains(e.target)) {
        return;
      }
      closePicker(false);
    };
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    window.addEventListener("resize", updatePosition);
    window.addEventListener("scroll", onScroll, true);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", updatePosition);
      window.removeEventListener("scroll", onScroll, true);
    };
  }, [open, isTopLayer, updatePosition, closePicker]);

  const choose = (nodeId: string) => {
    closePicker(true);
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
        className="flex w-full items-center gap-2 rounded-md border border-(--border) bg-(--input-bg) px-2.5 py-1.5 text-left text-sm text-(--text-main) outline-none transition enabled:hover:bg-(--hover-bg) disabled:opacity-40 disabled:cursor-not-allowed"
        onClick={() => (open ? closePicker(false) : setOpen(true))}
      >
        <span className="min-w-0 flex-1 truncate">{selected ? selected.name : "未设置"}</span>
        <ChevronDown size={14} className="shrink-0 text-(--text-faint)" />
      </button>
      {open && (
        <div
          ref={menuRef}
          data-picker-menu="true"
          style={menuStyle ?? { position: "fixed", visibility: "hidden", zIndex: 50 }}
          className="overflow-hidden rounded-md border border-(--border-strong) bg-(--panel-bg) shadow-xl"
        >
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
          <button type="button" className={rowCls} onClick={() => choose("")}>
            <span className="min-w-0 flex-1 truncate">未设置</span>
            {value === "" && <Check size={14} className="shrink-0 text-(--accent)" />}
          </button>
          <div
            style={{ maxHeight: listMaxHeight }}
            className="overflow-y-auto border-t border-(--border) py-1"
          >
            {filtered.length === 0 ? (
              <p className="px-3 py-2 text-sm text-(--text-faint)">无匹配结果</p>
            ) : (
              filtered.map((n) => (
                <button key={n.id} type="button" className={rowCls} onClick={() => choose(n.id)}>
                  <span className="min-w-0 flex-1 truncate">{n.name}</span>
                  {value === n.id && <Check size={14} className="shrink-0 text-(--accent)" />}
                </button>
              ))
            )}
          </div>
        </div>
      )}
    </div>
  );
}
