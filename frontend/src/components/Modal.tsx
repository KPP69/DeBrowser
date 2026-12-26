import { useCallback, useEffect, useId, useRef, type ReactNode } from "react";
import { isImeComposing } from "../lib/ime";
import { createLayerStack, type LayerKind, type LayerStack } from "../lib/seqGuard";
import { Button } from "./ui/Button";

export { createLayerStack, type LayerKind, type LayerStack };

const layerStack = createLayerStack();

function useLayerPresence(active: boolean, kind: LayerKind = "dialog"): {
  isTop: () => boolean;
  isTopDialog: () => boolean;
} {
  const entryRef = useRef<object | null>(null);
  if (entryRef.current === null) entryRef.current = {};
  useEffect(() => {
    if (!active) return;
    const entry = entryRef.current as object;
    layerStack.push(entry, kind);
    return () => layerStack.remove(entry);
  }, [active, kind]);
  const isTop = useCallback(() => layerStack.isTop(entryRef.current as object), []);
  const isTopDialog = useCallback(() => layerStack.isTopOfKind(entryRef.current as object, "dialog"), []);
  return { isTop, isTopDialog };
}

export function useTopLayer(active: boolean, kind: LayerKind = "dialog"): () => boolean {
  return useLayerPresence(active, kind).isTop;
}

const FOCUSABLE_SEL =
  'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])';

export function useDialogBehavior(
  open: boolean,
  containerRef: { current: HTMLElement | null },
  onClose: () => void,
  onSubmit?: () => void,
  busy = false,
): () => boolean {
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  const submitRef = useRef(onSubmit);
  submitRef.current = onSubmit;
  const busyRef = useRef(busy);
  busyRef.current = busy;
  const { isTop, isTopDialog } = useLayerPresence(open, "dialog");

  useEffect(() => {
    if (!open) return;
    const previous = document.activeElement as HTMLElement | null;
    const panel = containerRef.current;
    if (!panel) return;
    const focusables = () => Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE_SEL));
    const active = document.activeElement as HTMLElement | null;
    if (!active || !panel.contains(active)) {
      (panel.querySelector<HTMLElement>("[data-autofocus]") ?? focusables()[0])?.focus();
    }

    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Tab") {
        // Tab focus trapping stays bound to the topmost dialog even when a
        // child popover (e.g. ProxyNodePicker) is open above it.
        if (!isTopDialog()) return;
        const list = focusables();
        if (list.length === 0) {
          e.preventDefault();
          return;
        }
        const firstEl = list[0];
        const lastEl = list[list.length - 1];
        if (!panel.contains(document.activeElement)) {
          e.preventDefault();
          (e.shiftKey ? lastEl : firstEl).focus();
        } else if (e.shiftKey && document.activeElement === firstEl) {
          e.preventDefault();
          lastEl.focus();
        } else if (!e.shiftKey && document.activeElement === lastEl) {
          e.preventDefault();
          firstEl.focus();
        }
        return;
      }
      if (!isTop() || busyRef.current) return;
      if (e.key === "Escape") {
        if (isImeComposing(e)) return;
        e.preventDefault();
        closeRef.current();
        return;
      }
      if (e.key === "Enter" && submitRef.current) {
        if (isImeComposing(e)) return;
        const target = e.target as HTMLElement | null;
        const tag = target?.tagName;
        const noSubmit = target && typeof target.closest === "function" ? target.closest("[data-no-submit]") : null;
        if (tag !== "TEXTAREA" && tag !== "BUTTON" && tag !== "A" && tag !== "SELECT" && !noSubmit) {
          e.preventDefault();
          submitRef.current();
        }
      }
    };
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      if (previous && previous.isConnected && !document.activeElement?.closest?.('[role="dialog"]')) {
        previous.focus?.();
      }
    };
  }, [open, containerRef, isTop, isTopDialog]);

  return isTop;
}

export function DialogLayer({
  open,
  onClose,
  onSubmit,
  busy = false,
  zIndex = 10,
  children,
}: {
  open: boolean;
  onClose: () => void;
  onSubmit?: () => void;
  busy?: boolean;
  zIndex?: number;
  children: ReactNode;
}) {
  const layerRef = useRef<HTMLDivElement | null>(null);
  const isTop = useDialogBehavior(open, layerRef, onClose, onSubmit, busy);
  if (!open) return null;
  return (
    <div
      ref={layerRef}
      style={{ zIndex }}
      className="fixed inset-0 flex items-center justify-center bg-(--overlay) px-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && isTop() && !busy) onClose();
      }}
    >
      {children}
    </div>
  );
}

export function Modal({
  open,
  title,
  onClose,
  children,
  footer,
  labelledBy,
  hideTitle = false,
  onSubmit,
  busy = false,
  zIndex,
  maxWidth = "max-w-md",
}: {
  open: boolean;
  title: string;
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
  labelledBy?: string;
  hideTitle?: boolean;
  onSubmit?: () => void;
  busy?: boolean;
  zIndex?: number;
  maxWidth?: string;
}) {
  const autoId = useId();
  const titleId = labelledBy ?? autoId;
  return (
    <DialogLayer open={open} onClose={onClose} onSubmit={onSubmit} busy={busy} zIndex={zIndex}>
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={hideTitle ? undefined : titleId}
        aria-label={hideTitle ? (title || undefined) : undefined}
        className={`w-full ${maxWidth} rounded-xl border border-(--border) bg-(--panel-bg) p-5 shadow-xl`}
      >
        {!hideTitle && <h3 id={titleId} className="text-base font-semibold">{title}</h3>}
        <div className={hideTitle ? "" : "mt-3"}>{children}</div>
        {footer && <div className="mt-5 flex justify-end gap-2">{footer}</div>}
      </div>
    </DialogLayer>
  );
}

export function ModalFooter({
  cancelLabel = "取消",
  submitLabel,
  danger = false,
  busy = false,
  cancelDisabled = busy,
  submitDisabled = busy,
  autoFocusCancel = false,
  onCancel,
  onSubmit,
}: {
  cancelLabel?: string;
  submitLabel: string;
  danger?: boolean;
  busy?: boolean;
  cancelDisabled?: boolean;
  submitDisabled?: boolean;
  autoFocusCancel?: boolean;
  onCancel: () => void;
  onSubmit: () => void;
}) {
  return (
    <>
      <Button variant="secondary" size="md" data-autofocus={autoFocusCancel ? "" : undefined} disabled={cancelDisabled} onClick={onCancel}>
        {cancelLabel}
      </Button>
      <Button variant={danger ? "danger" : "primary"} size="md" loading={busy} disabled={submitDisabled} onClick={onSubmit}>
        {submitLabel}
      </Button>
    </>
  );
}

export function ConfirmDialog({
  open,
  title,
  impact,
  count,
  countLabel,
  details,
  note,
  confirmLabel,
  cancelLabel = "取消",
  danger = true,
  busy = false,
  zIndex,
  onConfirm,
  onCancel,
}: {
  open: boolean;
  title: string;
  impact: string;
  count?: number;
  countLabel?: string;
  details?: ReactNode;
  note?: string;
  confirmLabel: string;
  cancelLabel?: string;
  danger?: boolean;
  busy?: boolean;
  zIndex?: number;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <Modal
      open={open}
      title={title}
      busy={busy}
      zIndex={zIndex}
      onClose={onCancel}
      footer={
        <ModalFooter
          cancelLabel={cancelLabel}
          submitLabel={confirmLabel}
          danger={danger}
          busy={busy}
          autoFocusCancel
          onCancel={onCancel}
          onSubmit={onConfirm}
        />
      }
    >
      <p className="text-sm leading-relaxed text-(--text-dim)">{impact}</p>
      {count !== undefined && <p className="mt-2 text-sm text-(--text-main)">数量：{count} {countLabel ?? ""}</p>}
      {details}
      {note && <p className="mt-2 text-xs text-(--text-faint)">{note}</p>}
    </Modal>
  );
}

