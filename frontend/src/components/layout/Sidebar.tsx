import { NAV_ITEMS } from "./navItems";
import { useAppStore } from "../../stores/useAppStore";

function BrandMark() {
  return (
    <span
      className="flex h-[30px] w-[30px] shrink-0 items-center justify-center rounded-[8px]"
      style={{
        backgroundColor: "color-mix(in srgb, var(--accent) 13%, transparent)",
        border: "1px solid color-mix(in srgb, var(--accent) 28%, transparent)",
      }}
      aria-hidden="true"
    >
      <svg width="18" height="18" viewBox="0 0 24 24" fill="none">
        <rect x="3.5" y="3.5" width="6.2" height="17" rx="2.2" fill="var(--accent)" />
        <path
          d="M12.2 3.5H14C17.87 3.5 20.8 6.43 20.8 10.3V10.6H12.2V3.5Z"
          fill="var(--accent)"
          fillOpacity="0.72"
        />
        <path
          d="M12.2 13.4H20.8V13.7C20.8 17.57 17.87 20.5 14 20.5H12.2V13.4Z"
          fill="var(--accent)"
          fillOpacity="0.34"
        />
      </svg>
    </span>
  );
}

export default function Sidebar() {
  const page = useAppStore((state) => state.page);
  const setPage = useAppStore((state) => state.setPage);

  return (
    <aside className="flex w-60 shrink-0 flex-col border-r border-(--border) bg-(--sidebar-bg)">
      <div className="flex h-14 shrink-0 items-center gap-[11px] border-b border-(--border) px-6">
        <BrandMark />
        <span className="inline-flex select-none items-baseline text-[17px] leading-none tracking-[-0.015em]">
          <span className="font-bold text-(--accent)">De</span>
          <span className="font-semibold text-(--text-main)">Browser</span>
        </span>
      </div>

      <nav className="flex-1 space-y-1 overflow-y-auto px-3 py-3">
        {NAV_ITEMS.map((item) => {
          const Icon = item.icon;
          const active = page === item.key;
          return (
            <button
              key={item.key}
              type="button"
              aria-current={active ? "page" : undefined}
              onClick={() => setPage(item.key)}
              className={`flex w-full items-center gap-3 rounded-md px-3 py-2 text-left text-[13px] transition-colors ${
                active
                  ? "bg-(--accent-soft) text-(--text-main)"
                  : "text-(--text-dim) hover:bg-(--hover-bg) hover:text-(--text-main)"
              }`}
            >
              <Icon size={17} strokeWidth={2} />
              <span className="flex-1">{item.label}</span>
            </button>
          );
        })}
      </nav>
    </aside>
  );
}
