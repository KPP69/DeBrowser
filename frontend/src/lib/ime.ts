import type { KeyboardEvent as ReactKeyboardEvent } from "react";

type AnyKeyboardEvent = KeyboardEvent | ReactKeyboardEvent;

/**
 * 判断当前键盘事件是否处于输入法（IME）组合态。
 * 同时兼容原生 KeyboardEvent 与 React 合成事件，并兼容 keyCode === 229。
 */
export function isImeComposing(e: AnyKeyboardEvent): boolean {
  const native = "nativeEvent" in e ? e.nativeEvent : e;
  return Boolean(native.isComposing || native.keyCode === 229 || e.keyCode === 229);
}
