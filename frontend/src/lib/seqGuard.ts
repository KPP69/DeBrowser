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
