// Property & matrix tests for IME composition detection (src/lib/ime.ts)
// and the single-source-of-truth theme registry & type guard (src/lib/theme.ts).
import test from "node:test";
import assert from "node:assert/strict";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";
import { JSDOM } from "jsdom";
import { isImeComposing } from "../src/lib/ime.ts";
import { THEMES, isTheme } from "../src/lib/theme.ts";

function mulberry32(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const dom = new JSDOM("<!doctype html><html><body></body></html>");
const DomKeyboardEvent = dom.window.KeyboardEvent;

function makeNativeKeyboardEvent(opts: {
  key?: string;
  isComposing: boolean;
  keyCode: number;
}): KeyboardEvent {
  const evt = new DomKeyboardEvent("keydown", {
    key: opts.key ?? "Process",
    isComposing: opts.isComposing,
    bubbles: true,
    cancelable: true,
  });
  Object.defineProperty(evt, "keyCode", {
    value: opts.keyCode,
    configurable: true,
  });
  return evt as unknown as KeyboardEvent;
}

function makeReactKeyboardEvent(opts: {
  nativeIsComposing: boolean;
  nativeKeyCode: number;
  syntheticKeyCode: number;
  key?: string;
}): ReactKeyboardEvent {
  const nativeEvent = makeNativeKeyboardEvent({
    key: opts.key ?? "Escape",
    isComposing: opts.nativeIsComposing,
    keyCode: opts.nativeKeyCode,
  });
  return {
    key: opts.key ?? "Escape",
    keyCode: opts.syntheticKeyCode,
    nativeEvent,
  } as unknown as ReactKeyboardEvent;
}

const SAMPLE_KEY_CODES = [0, 8, 9, 13, 27, 32, 65, 90, 228, 229, 230] as const;

test("isImeComposing exhaustive matrix on native KeyboardEvent", () => {
  for (const isComposing of [true, false]) {
    for (const keyCode of SAMPLE_KEY_CODES) {
      const evt = makeNativeKeyboardEvent({
        key: keyCode === 27 ? "Escape" : keyCode === 13 ? "Enter" : "a",
        isComposing,
        keyCode,
      });
      const expected = isComposing || keyCode === 229;
      assert.equal(
        isImeComposing(evt),
        expected,
        `native KeyboardEvent(isComposing=${isComposing}, keyCode=${keyCode}) expected ${expected}`,
      );
    }
  }
});

test("isImeComposing exhaustive matrix on React synthetic KeyboardEvent", () => {
  const syntheticCodes = [13, 27, 65, 228, 229, 230] as const;
  for (const nativeIsComposing of [true, false]) {
    for (const nativeKeyCode of syntheticCodes) {
      for (const syntheticKeyCode of syntheticCodes) {
        const evt = makeReactKeyboardEvent({
          nativeIsComposing,
          nativeKeyCode,
          syntheticKeyCode,
        });
        const expected = nativeIsComposing || nativeKeyCode === 229 || syntheticKeyCode === 229;
        assert.equal(
          isImeComposing(evt),
          expected,
          `ReactKeyboardEvent(native.isComposing=${nativeIsComposing}, native.keyCode=${nativeKeyCode}, e.keyCode=${syntheticKeyCode}) expected ${expected}`,
        );
      }
    }
  }
});

test("isImeComposing deterministic property test across 300 random native & React events", () => {
  const rand = mulberry32(0x1e229a);
  for (let i = 0; i < 300; i++) {
    const isReact = rand() < 0.5;
    const nativeIsComposing = rand() < 0.25;
    const nativeKeyCode = rand() < 0.15 ? 229 : Math.floor(rand() * 300);
    if (!isReact) {
      const evt = makeNativeKeyboardEvent({
        isComposing: nativeIsComposing,
        keyCode: nativeKeyCode,
      });
      const expected = nativeIsComposing || nativeKeyCode === 229;
      assert.equal(isImeComposing(evt), expected, `trial ${i} (native)`);
    } else {
      const syntheticKeyCode = rand() < 0.15 ? 229 : Math.floor(rand() * 300);
      const evt = makeReactKeyboardEvent({
        nativeIsComposing,
        nativeKeyCode,
        syntheticKeyCode,
      });
      const expected = nativeIsComposing || nativeKeyCode === 229 || syntheticKeyCode === 229;
      assert.equal(isImeComposing(evt), expected, `trial ${i} (react)`);
    }
  }
});

test("THEMES single source of truth integrity and isTheme accepts all valid themes", () => {
  assert.ok(THEMES.length >= 3, "THEMES should define all supported themes");
  const values = THEMES.map((t) => t.value);
  assert.deepEqual(values, ["light", "warm", "dark"]);
  assert.equal(new Set(values).size, values.length, "THEMES values must be unique");

  for (const theme of THEMES) {
    assert.ok(theme.label.trim().length > 0, `theme ${theme.value} must have a non-empty label`);
    assert.equal(isTheme(theme.value), true, `isTheme(${JSON.stringify(theme.value)}) must be true`);
  }
});

test("isTheme rejects empty, whitespace, case variants, labels, prototype keys, and arbitrary invalid strings", () => {
  const invalidCandidates = [
    "",
    " ",
    "\t",
    "\n",
    " light",
    "light ",
    " warm ",
    "dark\n",
    "Light",
    "LIGHT",
    "lIgHt",
    "Warm",
    "WARM",
    "Dark",
    "DARK",
    "浅色",
    "暖色",
    "深色",
    "system",
    "auto",
    "default",
    "sepia",
    "midnight",
    "__proto__",
    "constructor",
    "toString",
    "hasOwnProperty",
    "valueOf",
  ];

  for (const candidate of invalidCandidates) {
    assert.equal(
      isTheme(candidate),
      false,
      `isTheme(${JSON.stringify(candidate)}) must be false`,
    );
  }

  // Deterministic property test over random & mutated strings.
  const rand = mulberry32(0x7468656d);
  const validSet = new Set<string>(THEMES.map((t) => t.value));
  const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 _-!@#浅暖深";
  for (let i = 0; i < 300; i++) {
    let candidate: string;
    const mode = i % 4;
    if (mode === 0) {
      // Mutate casing of a valid theme.
      const base = THEMES[Math.floor(rand() * THEMES.length)].value;
      candidate = base
        .split("")
        .map((ch, idx) => (idx === i % base.length ? ch.toUpperCase() : ch))
        .join("");
    } else if (mode === 1) {
      // Pad a valid theme with a prefix or suffix.
      const base = THEMES[Math.floor(rand() * THEMES.length)].value;
      const extra = alphabet[Math.floor(rand() * alphabet.length)];
      candidate = rand() < 0.5 ? `${extra}${base}` : `${base}${extra}`;
    } else if (mode === 2) {
      // Truncate a valid theme.
      const base = THEMES[Math.floor(rand() * THEMES.length)].value;
      candidate = base.slice(0, Math.max(0, base.length - 1));
    } else {
      // Fully random string of length 0..12.
      const len = Math.floor(rand() * 13);
      let s = "";
      for (let j = 0; j < len; j++) {
        s += alphabet[Math.floor(rand() * alphabet.length)];
      }
      candidate = s;
    }

    assert.equal(
      isTheme(candidate),
      validSet.has(candidate),
      `property trial ${i}: isTheme(${JSON.stringify(candidate)}) mismatch`,
    );
  }
});
