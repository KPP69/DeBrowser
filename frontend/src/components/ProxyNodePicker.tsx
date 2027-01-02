import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Check, ChevronDown, Search } from "lucide-react";
import type { NodeTestResultView, NodeView } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { isImeComposing } from "../lib/ime";
import { useTopLayer } from "./Modal";

const MENU_WIDTH = 272;
const MENU_MAX_HEIGHT = 336;
const MENU_GAP = 4;
const VIEWPORT_MARGIN = 8;

// 代理节点选择器：代理配置页与浏览器实例页共用的同一个组件。
// 菜单通过 Portal 挂载到 document.body 并使用 fixed 浮层定位，避免被外层
// overflow/transform 容器裁切，同时保留 useTopLayer(open, "popover") 与 isInvalid 提示。
export default function ProxyNodePicker({
  nodes,
  value,
  onChange,
  disabled,
  allowClear = true,
  clearDisabledReason,
  disabledTitle,
  ariaLabel,
  testResults,
}: {
  nodes: NodeView[];
  // 当前绑定的节点 ID；"" 表示未设置。
  value: string;
  onChange: (nodeId: string) => void;
  disabled?: boolean;
  // 运行中实例不允许取消代理绑定时传 false，禁止选择「未设置」。
  allowClear?: boolean;
  clearDisabledReason?: string;
  disabledTitle?: string;
  ariaLabel?: string;
  testResults?: Record<string, NodeTestResultView>;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(-1);
  const [menuPos, setMenuPos] = useState<{ left: number; width: number; top?: number; bottom?: number; maxHeight?: number } | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const optionRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const isTopLayer = useTopLayer(open, "popover");

  const selected = nodes.find((n) => n.id === value);
  const isInvalid = value !== "" && !selected;

  const duplicateNames = useMemo(() => {
    const counts = new Map<string, number>();
    for (const n of nodes) {
      counts.set(n.name, (counts.get(n.name) ?? 0) + 1);
    }
    const dups = new Set<string>();
    for (const [name, count] of counts) {
      if (count > 1) dups.add(name);
    }
    return dups;
  }, [nodes]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    const matched = q
      ? nodes.filter((n) => n.name.toLowerCase().includes(q) || n.sourceName.toLowerCase().includes(q))
      : nodes;
    if (!testResults || Object.keys(testResults).length === 0) return matched;
    const rank = (n: NodeView): [number, number] => {
      const r = testResults[n.id];
      if (!r) return [1, 0];
      if (r.ok) return [0, r.delayMs];
      return [2, 0];
    };
    return [...matched].sort((a, b) => {
      const [ga, da] = rank(a);
      const [gb, db] = rank(b);
      if (ga !== gb) return ga - gb;
      return da - db;
    });
  }, [nodes, query, testResults]);

  useEffect(() => {
    if (disabled) setOpen(false);
  }, [disabled]);

  useEffect(() => {
    if (!open) {
      setQuery("");
      setActiveIndex(-1);
    }
  }, [open]);

  const totalOptions = filtered.length + 1; // index 0 = "未设置", 1..filtered.length = filtered[i-1]
  const effectiveMinIndex = allowClear && query.trim() === "" ? 0 : 1;
  const maxIdx = filtered.length;
  const effectiveActiveIndex =
    activeIndex < 0
      ? -1
      : maxIdx < effectiveMinIndex
        ? -1
        : activeIndex < effectiveMinIndex
          ? effectiveMinIndex
          : activeIndex > maxIdx
            ? maxIdx
            : activeIndex;

  useEffect(() => {
    if (effectiveActiveIndex < 0) return;
    optionRefs.current[effectiveActiveIndex]?.scrollIntoView?.({ block: "nearest" });
  }, [effectiveActiveIndex]);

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

  // 点击组件外（排除触发器与 Portal 菜单）、滚动外层容器或按 Escape 关闭菜单。
  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      const target = e.target as Node | null;
      if (rootRef.current?.contains(target)) return;
      if (menuRef.current?.contains(target)) return;
      setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (isImeComposing(e)) return;
      if (e.key === "Escape") {
        if (!isTopLayer()) return;
        e.stopImmediatePropagation();
        setOpen(false);
        triggerRef.current?.focus();
        return;
      }
      if (e.key === "Tab") {
        if (!isTopLayer()) return;
        if (menuRef.current?.contains(document.activeElement)) {
          e.preventDefault();
          e.stopImmediatePropagation();
          setOpen(false);
          triggerRef.current?.focus();
        } else if (rootRef.current?.contains(document.activeElement)) {
          setOpen(false);
        }
      }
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
    const onFocusIn = (e: FocusEvent) => {
      const target = e.target;
      if (!(target instanceof Element)) return;
      if (rootRef.current?.contains(target)) return;
      if (menuRef.current?.contains(target)) return;
      const targetDialog = target.closest('[role="dialog"]');
      const hostDialog = rootRef.current?.closest('[role="dialog"]') ?? null;
      if (targetDialog && targetDialog !== hostDialog) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("focusin", onFocusIn);
    document.addEventListener("keydown", onKey, true);
    window.addEventListener("resize", updateMenuPosition);
    window.addEventListener("scroll", onScroll, true);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("focusin", onFocusIn);
      document.removeEventListener("keydown", onKey, true);
      window.removeEventListener("resize", updateMenuPosition);
      window.removeEventListener("scroll", onScroll, true);
    };
  }, [open, isTopLayer, updateMenuPosition]);

  const choose = (nodeId: string) => {
    if (disabled) return;
    if (nodeId === "" && !allowClear) return;
    setOpen(false);
    setQuery("");
    setActiveIndex(-1);
    onChange(nodeId);
  };

  const handleSearchKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (isImeComposing(e.nativeEvent)) return;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      e.stopPropagation();
      if (effectiveMinIndex >= totalOptions) return;
      const next = effectiveActiveIndex < effectiveMinIndex ? effectiveMinIndex : effectiveActiveIndex + 1;
      setActiveIndex(next >= totalOptions ? effectiveMinIndex : next);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      e.stopPropagation();
      if (effectiveMinIndex >= totalOptions) return;
      setActiveIndex(effectiveActiveIndex <= effectiveMinIndex ? totalOptions - 1 : effectiveActiveIndex - 1);
    } else if (e.key === "Enter" && effectiveActiveIndex >= 0) {
      e.preventDefault();
      e.stopPropagation();
      if (effectiveActiveIndex === 0) {
        if (allowClear) choose("");
      } else {
        const target = filtered[effectiveActiveIndex - 1];
        if (target) choose(target.id);
      }
    }
  };

  const selectedResult = selected && testResults ? testResults[selected.id] : undefined;
  const rowCls =
    "flex w-full items-center gap-2 px-3 py-2 text-left text-sm text-(--text-main) transition hover:bg-(--hover-bg)";

  optionRefs.current.length = totalOptions;

  const menuNode = open && !disabled ? (
    <div
      ref={menuRef}
      style={menuPos ?? undefined}
      className="fixed z-30 flex flex-col overflow-hidden rounded-lg border border-(--border-strong) bg-(--panel-bg) shadow-xl"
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
            onChange={(e) => {
              const next = e.target.value;
              setQuery(next);
              setActiveIndex(next.trim() !== "" ? 1 : -1);
            }}
            onKeyDown={handleSearchKeyDown}
          />
        </div>
      </div>
      <div role="listbox" aria-label={ariaLabel || "代理节点"} className="flex min-h-0 flex-1 flex-col">
        <button
          ref={(el) => { optionRefs.current[0] = el; }}
          type="button"
          role="option"
          aria-selected={value === ""}
          disabled={disabled || !allowClear}
          title={!allowClear ? (clearDisabledReason || "实例运行中不能取消代理绑定，请先关闭实例") : undefined}
          className={`shrink-0 ${rowCls} disabled:cursor-not-allowed disabled:opacity-40 ${effectiveActiveIndex === 0 ? "bg-(--hover-bg)" : ""}`}
          onMouseEnter={() => { if (allowClear) setActiveIndex(0); }}
          onClick={() => choose("")}
        >
          <span className="min-w-0 flex-1 truncate">未设置</span>
          {value === "" && <Check size={14} className="shrink-0 text-(--accent)" />}
        </button>
        <div role="presentation" className="min-h-0 flex-1 max-h-60 overflow-y-auto border-t border-(--border) py-1">
          {filtered.length === 0 ? (
            <p className="px-3 py-2 text-sm text-(--text-faint)">无匹配结果</p>
          ) : (
            filtered.map((n, idx) => {
              const optIdx = idx + 1;
              const result = testResults?.[n.id];
              const showSource = duplicateNames.has(n.name) && n.sourceName;
              return (
                <button
                  key={n.id}
                  ref={(el) => { optionRefs.current[optIdx] = el; }}
                  type="button"
                  role="option"
                  aria-selected={value === n.id}
                  disabled={disabled}
                  title={n.sourceName ? `${n.name}（${n.sourceName}）` : n.name}
                  className={`${rowCls} ${effectiveActiveIndex === optIdx ? "bg-(--hover-bg)" : ""}`}
                  onMouseEnter={() => setActiveIndex(optIdx)}
                  onClick={() => choose(n.id)}
                >
                  <span className="min-w-0 flex-1 truncate">
                    {n.name}
                    {showSource && <span className="ml-1.5 text-xs text-(--text-faint)">{n.sourceName}</span>}
                  </span>
                  {result && (
                    result.ok ? (
                      <span className="shrink-0 font-mono text-xs tabular-nums text-(--accent)">{result.delayMs} ms</span>
                    ) : (
                      <span className="shrink-0 text-xs text-(--danger)">不可用</span>
                    )
                  )}
                  {value === n.id && <Check size={14} className="shrink-0 text-(--accent)" />}
                </button>
              );
            })
          )}
        </div>
      </div>
    </div>
  ) : null;

  return (
    <div ref={rootRef} className="relative w-full">
      <button
        ref={triggerRef}
        type="button"
        disabled={disabled}
        aria-label={ariaLabel}
        aria-expanded={open}
        aria-haspopup="listbox"
        title={disabled && disabledTitle ? disabledTitle : (selected && selected.sourceName ? `${selected.name}（${selected.sourceName}）` : undefined)}
        className={`flex w-full items-center gap-2 rounded-md border bg-(--input-bg) px-2.5 py-1.5 text-left text-sm outline-none transition enabled:hover:bg-(--hover-bg) disabled:opacity-40 disabled:cursor-not-allowed ${
          isInvalid ? "border-(--warn) text-(--warn)" : "border-(--border) text-(--text-main)"
        }`}
        onClick={() => { if (!disabled) setOpen((v) => !v); }}
      >
        <span className="min-w-0 flex-1 truncate">{selected ? selected.name : isInvalid ? "已失效节点" : "未设置"}</span>
        {selectedResult && (
          selectedResult.ok ? (
            <span className="shrink-0 font-mono text-xs tabular-nums text-(--accent)">{selectedResult.delayMs} ms</span>
          ) : (
            <span className="shrink-0 text-xs text-(--danger)">不可用</span>
          )
        )}
        <ChevronDown size={14} className="shrink-0 text-(--text-faint)" />
      </button>
      {menuNode && createPortal(menuNode, document.body)}
    </div>
  );
}
