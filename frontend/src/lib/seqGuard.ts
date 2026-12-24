// 并发异步请求的序号守卫、顶层弹出栈与集合切换纯工具。
export interface SeqGuard {
  next(): number;
  isCurrent(seq: number): boolean;
  invalidate(): void;
}

export function createSeqGuard(): SeqGuard {
  let seq = 0;
  return {
    next: () => ++seq,
    isCurrent: (s: number) => s === seq,
    invalidate: () => {
      seq += 1;
    },
  };
}

export interface ExclusiveGuard {
  tryBegin(): number | null;
  isCurrent(seq: number): boolean;
  end(seq: number): void;
  invalidate(): void;
  isBusy(): boolean;
}

// 原子组合“互斥忙碌锁 + 序号守卫”：只有在成功拿到互斥锁时才递增序号，
// 从根源上杜绝“快速双击先作废前一次序号再被 busy 拦截”导致的结果丢弃。
export function createExclusiveGuard(): ExclusiveGuard {
  let seq = 0;
  let busy = false;
  let activeSeq: number | null = null;
  return {
    tryBegin: () => {
      if (busy) return null;
      busy = true;
      seq += 1;
      activeSeq = seq;
      return seq;
    },
    isCurrent: (s: number) => s === seq,
    end: (s: number) => {
      if (activeSeq === s) {
        busy = false;
        activeSeq = null;
      }
    },
    invalidate: () => {
      seq += 1;
      busy = false;
      activeSeq = null;
    },
    isBusy: () => busy,
  };
}

export interface LayerStack {
  push(entry: object): void;
  remove(entry: object): void;
  isTop(entry: object): boolean;
  size(): number;
}

export function createLayerStack(): LayerStack {
  const stack: object[] = [];
  return {
    push(entry) {
      stack.push(entry);
    },
    remove(entry) {
      const i = stack.indexOf(entry);
      if (i >= 0) stack.splice(i, 1);
    },
    isTop(entry) {
      return stack.length > 0 && stack[stack.length - 1] === entry;
    },
    size: () => stack.length,
  };
}

export function toggleSet<T>(prev: ReadonlySet<T>, value: T, force?: boolean): Set<T> {
  const next = new Set(prev);
  const add = force ?? !next.has(value);
  if (add) next.add(value);
  else next.delete(value);
  return next;
}
