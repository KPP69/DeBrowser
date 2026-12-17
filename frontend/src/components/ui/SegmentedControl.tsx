export interface SegmentedOption<T extends string> {
  value: T;
  label: string;
  disabled?: boolean;
}

export interface SegmentedControlProps<T extends string> {
  options: readonly SegmentedOption<T>[];
  value: T;
  onChange: (value: T) => void;
  disabled?: boolean;
  ariaLabel?: string;
  className?: string;
}

export function SegmentedControl<T extends string>({
  options,
  value,
  onChange,
  disabled = false,
  ariaLabel,
  className,
}: SegmentedControlProps<T>) {
  const outerCls =
    "inline-flex overflow-hidden rounded-md border border-(--border-strong) bg-(--input-bg)";

  return (
    <div
      role="group"
      aria-label={ariaLabel}
      className={className ? `${outerCls} ${className}` : outerCls}
    >
      {options.map((option) => {
        const selected = option.value === value;
        const optDisabled = disabled || Boolean(option.disabled);
        return (
          <button
            key={option.value}
            type="button"
            disabled={optDisabled}
            aria-pressed={selected}
            onClick={() => onChange(option.value)}
            className={`h-8 px-3.5 text-sm transition-colors disabled:opacity-40 disabled:cursor-not-allowed ${
              selected
                ? "bg-(--accent) font-medium text-(--accent-contrast)"
                : "text-(--text-dim) enabled:hover:bg-(--hover-bg) enabled:hover:text-(--text-main)"
            }`}
          >
            {option.label}
          </button>
        );
      })}
    </div>
  );
}
