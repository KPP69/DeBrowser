// 统一的前端并发互斥与弹窗提交原语：封装 createExclusiveGuard + runOperation +
// React 忙碌态，消除各页面分散的手动 busyRef 布尔锁与状态不同步。
import { useCallback, useEffect, useRef, useState } from "react";
import { errText } from "../lib/errors";
import {
  newOperationId,
  recordOperationFeedback,
  runOperation,
  type OperationOutcome,
  type RunOperationOptions,
} from "../lib/operations";
import { createExclusiveGuard } from "../lib/seqGuard";
import { notifySuccess } from "../stores/useNotificationStore";

export interface ModalSubmitOptions {
  module: string;
  action: string;
  errorPrefix?: string;
  ignoreError?: string;
  important?: boolean;
  onFinally?: () => Promise<void> | void;
}

export interface ExclusiveAction<K extends string = string> {
  busyKey: K | null;
  busy: boolean;
  isBusy: () => boolean;
  run: (
    key: K,
    opts: RunOperationOptions,
    fn: (opId: string) => Promise<string | OperationOutcome | void>,
  ) => Promise<boolean>;
  runModal: (
    key: K,
    opts: ModalSubmitOptions,
    fn: (opId: string) => Promise<string | void>,
  ) => Promise<void>;
  runCustom: <T>(
    key: K,
    fn: (isCurrent: () => boolean) => Promise<T>,
    fallback: T,
  ) => Promise<T>;
}

/**
 * 页面/弹窗级单一互斥执行器：同一实例上的普通操作、弹窗提交与多步异步流程
 * 共用同一把 ExclusiveGuard 锁，卸载时自动作废。
 */
export function useExclusiveAction<K extends string = string>(): ExclusiveAction<K> {
  const guard = useRef(createExclusiveGuard()).current;
  const [busyKey, setBusyKey] = useState<K | null>(null);
  useEffect(() => () => guard.invalidate(), [guard]);

  const isBusy = useCallback(() => guard.isBusy(), [guard]);

  const run = useCallback(
    async (
      key: K,
      opts: RunOperationOptions,
      fn: (opId: string) => Promise<string | OperationOutcome | void>,
    ): Promise<boolean> => {
      const seq = guard.tryBegin();
      if (seq === null) return false;
      setBusyKey(key);
      try {
        return await runOperation(opts, fn);
      } finally {
        guard.end(seq);
        if (guard.isCurrent(seq)) setBusyKey(null);
      }
    },
    [guard],
  );

  const runModal = useCallback(
    async (
      key: K,
      opts: ModalSubmitOptions,
      fn: (opId: string) => Promise<string | void>,
    ): Promise<void> => {
      const seq = guard.tryBegin();
      if (seq === null) return;
      setBusyKey(key);
      const opId = newOperationId();
      try {
        const msg = await fn(opId);
        if (typeof msg === "string" && msg !== "") {
          notifySuccess(msg, { operationId: opId, important: Boolean(opts.important) });
          recordOperationFeedback(opId, true, msg, opts.module, opts.action);
        }
      } catch (err) {
        const message = errText(err);
        if (!opts.ignoreError || message !== opts.ignoreError) {
          const prefix = opts.errorPrefix ?? `${opts.action}失败：`;
          recordOperationFeedback(opId, false, `${prefix}${message}`, opts.module, opts.action);
          throw new Error(message);
        }
      } finally {
        try {
          await opts.onFinally?.();
        } finally {
          guard.end(seq);
          if (guard.isCurrent(seq)) setBusyKey(null);
        }
      }
    },
    [guard],
  );

  const runCustom = useCallback(
    async <T,>(
      key: K,
      fn: (isCurrent: () => boolean) => Promise<T>,
      fallback: T,
    ): Promise<T> => {
      const seq = guard.tryBegin();
      if (seq === null) return fallback;
      setBusyKey(key);
      try {
        return await fn(() => guard.isCurrent(seq));
      } finally {
        guard.end(seq);
        if (guard.isCurrent(seq)) setBusyKey(null);
      }
    },
    [guard],
  );

  return { busyKey, busy: busyKey !== null, isBusy, run, runModal, runCustom };
}

export type PageLockKey = "form" | "delete" | "batch" | "batchCreate";

export interface KeyedActionState {
  pageLock: PageLockKey | null;
  actingIds: ReadonlySet<string>;
  isPageLocked: () => boolean;
  isRowActing: (id: string) => boolean;
  runPageLock: <T>(
    key: PageLockKey,
    fn: () => Promise<T>,
    options?: { conflictRowId?: string; onConflict?: () => void },
  ) => Promise<T | undefined>;
  runRowAction: (
    rowId: string,
    opts: RunOperationOptions,
    fn: (opId: string) => Promise<string | OperationOutcome | void>,
  ) => Promise<boolean>;
}

/**
 * 协调「按行并发（启停单实例）」与「页面级互斥（表单保存、单删、批量执行、批量创建）」：
 * - 单行操作彼此可并行，但受页面批量锁或同 ID 锁互斥；
 * - 删除/编辑单实例时，若该实例正在执行单行操作或已有页面级互斥任务，则拒绝进入。
 */
export function useKeyedAction(): KeyedActionState {
  const [pageLock, setPageLock] = useState<PageLockKey | null>(null);
  const pageLockRef = useRef<PageLockKey | null>(null);
  const [actingIds, setActingIds] = useState<ReadonlySet<string>>(() => new Set());
  const actingRef = useRef<Set<string>>(new Set());
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const isPageLocked = useCallback(() => pageLockRef.current !== null, []);
  const isRowActing = useCallback((id: string) => actingRef.current.has(id), []);

  const runPageLock = useCallback(
    async <T,>(
      key: PageLockKey,
      fn: () => Promise<T>,
      options?: { conflictRowId?: string; onConflict?: () => void },
    ): Promise<T | undefined> => {
      if (pageLockRef.current !== null) {
        options?.onConflict?.();
        return undefined;
      }
      if (options?.conflictRowId && actingRef.current.has(options.conflictRowId)) {
        options?.onConflict?.();
        return undefined;
      }
      pageLockRef.current = key;
      if (mountedRef.current) setPageLock(key);
      try {
        return await fn();
      } finally {
        pageLockRef.current = null;
        if (mountedRef.current) setPageLock(null);
      }
    },
    [],
  );

  const runRowAction = useCallback(
    async (
      rowId: string,
      opts: RunOperationOptions,
      fn: (opId: string) => Promise<string | OperationOutcome | void>,
    ): Promise<boolean> => {
      if (pageLockRef.current !== null || actingRef.current.has(rowId)) return false;
      actingRef.current.add(rowId);
      if (mountedRef.current) setActingIds(new Set(actingRef.current));
      try {
        return await runOperation(opts, fn);
      } finally {
        actingRef.current.delete(rowId);
        if (mountedRef.current) setActingIds(new Set(actingRef.current));
      }
    },
    [],
  );

  return { pageLock, actingIds, isPageLocked, isRowActing, runPageLock, runRowAction };
}
