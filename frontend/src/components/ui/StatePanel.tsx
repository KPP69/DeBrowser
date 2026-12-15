import type { ReactNode } from "react";
import { Loader2 } from "lucide-react";
import { Button } from "./Button";

export interface LoadingStateProps {
  label?: string;
  className?: string;
}

export function LoadingState({ label = "加载中…", className }: LoadingStateProps) {
  const baseCls = "flex items-center justify-center gap-2 py-8 text-sm text-(--text-dim)";
  return (
    <div role="status" className={className ? `${baseCls} ${className}` : baseCls}>
      <Loader2 size={16} className="animate-spin" aria-hidden="true" />
      <span>{label}</span>
    </div>
  );
}

export interface EmptyStateProps {
  icon?: ReactNode;
  title: string;
  description?: string;
  action?: ReactNode;
  className?: string;
}

export function EmptyState({
  icon,
  title,
  description,
  action,
  className,
}: EmptyStateProps) {
  const baseCls = "flex flex-col items-center justify-center gap-2 py-10 text-center";
  return (
    <div className={className ? `${baseCls} ${className}` : baseCls}>
      {icon && (
        <div className="mb-1 flex h-10 w-10 items-center justify-center rounded-xl bg-(--badge-bg) text-(--text-dim)">
          {icon}
        </div>
      )}
      <p className="text-sm font-medium text-(--text-main)">{title}</p>
      {description && <p className="max-w-md text-xs leading-relaxed text-(--text-faint)">{description}</p>}
      {action && <div className="mt-2">{action}</div>}
    </div>
  );
}

export interface ErrorStateProps {
  message: string;
  onRetry?: () => void;
  retryLabel?: string;
  className?: string;
}

export function ErrorState({
  message,
  onRetry,
  retryLabel = "重新加载",
  className,
}: ErrorStateProps) {
  const baseCls = "flex flex-col items-center justify-center gap-3 py-6 text-center";
  return (
    <div role="alert" className={className ? `${baseCls} ${className}` : baseCls}>
      <p className="text-sm text-(--danger)">{message}</p>
      {onRetry && (
        <Button variant="secondary" onClick={onRetry}>
          {retryLabel}
        </Button>
      )}
    </div>
  );
}
