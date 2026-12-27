import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const FRONTEND_DIR = path.resolve(__dirname, "..");
const SRC_DIR = path.join(FRONTEND_DIR, "src");

function walkFiles(dir, exts) {
  const out = [];
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...walkFiles(full, exts));
    } else if (exts.some((ext) => entry.name.endsWith(ext))) {
      out.push(full);
    }
  }
  return out;
}

function toRelSlash(absPath) {
  return path.relative(path.resolve(FRONTEND_DIR, ".."), absPath).replace(/\\/g, "/");
}

function parseSource(relSlash, content) {
  const kind = relSlash.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  return ts.createSourceFile(relSlash, content, ts.ScriptTarget.Latest, true, kind);
}

function lineOf(sf, node) {
  return sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
}

function visit(node, fn) {
  fn(node);
  ts.forEachChild(node, (child) => visit(child, fn));
}

function isStringLikeLiteral(node) {
  return (
    ts.isStringLiteral(node) ||
    ts.isNoSubstitutionTemplateLiteral(node) ||
    ts.isTemplateHead(node) ||
    ts.isTemplateMiddle(node) ||
    ts.isTemplateTail(node)
  );
}

function getPropNameText(name) {
  if (!name) return "";
  if (ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)) {
    return name.text;
  }
  if (ts.isComputedPropertyName(name) && ts.isStringLiteralLike(name.expression)) {
    return name.expression.text;
  }
  return "";
}

function getJsxAttrStringValue(attr) {
  if (!attr.initializer) return null;
  if (ts.isStringLiteral(attr.initializer)) return attr.initializer.text;
  if (ts.isJsxExpression(attr.initializer) && attr.initializer.expression) {
    const expr = attr.initializer.expression;
    if (ts.isStringLiteralLike(expr)) return expr.text;
  }
  return null;
}

// --- 1. No hardcoded colors (hex, rgb/rgba/hsl/hsla, bare Tailwind palette) ---

const HEX_COLOR_RE = /#[0-9a-fA-F]{3,8}\b/;
const FUNC_COLOR_RE = /\b(?:rgba?|hsla?)\s*\(/;
const TW_PALETTE_RE =
  /\b(?:bg|text|border|ring|ring-offset|outline|fill|stroke|from|to|via|accent|decoration|divide|placeholder|shadow|caret)-(?:(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-(?:50|[1-9]00|950)|white|black)\b/;

function checkNoHardcodedColors(relSlash, content) {
  const sf = parseSource(relSlash, content);
  const errs = [];
  visit(sf, (node) => {
    if (!isStringLikeLiteral(node) && !ts.isJsxText(node)) return;
    const text = node.text;
    if (!text) return;
    const ln = lineOf(sf, node);
    const hex = text.match(HEX_COLOR_RE);
    if (hex) {
      errs.push(`${relSlash}:${ln}: hardcoded hex color "${hex[0]}" (use CSS variables from index.css)`);
    }
    const fn = text.match(FUNC_COLOR_RE);
    if (fn) {
      errs.push(`${relSlash}:${ln}: hardcoded CSS color function "${fn[0]}" (use CSS variables from index.css)`);
    }
    const tw = text.match(TW_PALETTE_RE);
    if (tw) {
      errs.push(`${relSlash}:${ln}: bare Tailwind palette class "${tw[0]}" (use CSS variables from index.css)`);
    }
  });
  return errs;
}

// --- 2. Simplified Chinese UI only ---

const URL_LITERAL_RE = /https?:\/\/\S+/g;
const ENGLISH_WORD_RE = /[A-Za-z][A-Za-z0-9-]*/g;
const UI_TECH_ALLOWLIST = new Set([
  "debrowser",
  "de",
  "browser",
  "mihomo",
  "clash",
  "cdp",
  "profile",
  "url",
  "zip",
  "yaml",
  "sha-256",
  "webview2",
  "jsonl",
  "sqlite",
  "http",
  "https",
  "socks5",
  "mb",
  "kb",
  "gb",
  "ms",
  "v",
  "p-1",
  "p-2",
  "p-3",
  "esc",
  "enter",
  "id",
]);

function checkUITextSegment(relSlash, ln, kind, seg) {
  const cleaned = seg.replace(URL_LITERAL_RE, " ");
  const errs = [];
  for (const m of cleaned.matchAll(ENGLISH_WORD_RE)) {
    const word = m[0];
    if (!UI_TECH_ALLOWLIST.has(word.toLowerCase())) {
      errs.push(`${relSlash}:${ln}: non-Chinese UI ${kind} contains disallowed English word "${word}" in "${seg.trim()}"`);
    }
  }
  return errs;
}

const UI_ATTR_NAMES = new Set(["title", "placeholder", "aria-label"]);

function checkSimplifiedChineseUI(relSlash, content) {
  const sf = parseSource(relSlash, content);
  const errs = [];
  visit(sf, (node) => {
    if (ts.isJsxText(node)) {
      const seg = node.getText(sf).trim();
      if (seg) {
        errs.push(...checkUITextSegment(relSlash, lineOf(sf, node), "JSX text", seg));
      }
      return;
    }
    if (ts.isJsxAttribute(node)) {
      const name = node.name.getText(sf);
      if (!UI_ATTR_NAMES.has(name)) return;
      const val = getJsxAttrStringValue(node);
      if (val) {
        errs.push(...checkUITextSegment(relSlash, lineOf(sf, node), "attribute", val));
      }
    }
  });
  return errs;
}

// --- 3. Top-level *Page.tsx renders <PageShell> ---

function checkPageUsesPageShell(relSlash, content) {
  const sf = parseSource(relSlash, content);
  let hasPageShell = false;
  visit(sf, (node) => {
    if (hasPageShell) return;
    if ((ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) && node.tagName.getText(sf) === "PageShell") {
      hasPageShell = true;
    }
  });
  if (!hasPageShell) {
    return [`${relSlash}: 一级页面必须使用 <PageShell> 承载布局，请从 components/ui 导入并包裹页面内容`];
  }
  return [];
}

// --- 4. Site-wide UI invariants ---

const ROUNDED_XL_ALLOWLIST = new Set([
  "frontend/src/components/Modal.tsx",
  "frontend/src/components/instances/ProfilePickerDialog.tsx",
  "frontend/src/pages/BookmarksPageSync.tsx",
  "frontend/src/components/ui/StatePanel.tsx",
]);

const DANGER_BTN_ALLOWLIST = new Set([
  "frontend/src/components/Modal.tsx",
  "frontend/src/components/ui/Button.tsx",
]);

const ROUNDED_XL_RE = /\brounded-xl\b/;
const TOP_16_RE = /\btop-16\b/;
const DISABLED_OPACITY_RE = /\bdisabled:opacity-(\d+)\b/g;

function checkUIInvariants(relSlash, content) {
  const sf = parseSource(relSlash, content);
  const errs = [];
  visit(sf, (node) => {
    if (isStringLikeLiteral(node)) {
      const text = node.text;
      const ln = lineOf(sf, node);
      if (!ROUNDED_XL_ALLOWLIST.has(relSlash) && ROUNDED_XL_RE.test(text)) {
        errs.push(`${relSlash}:${ln}: 业务卡片禁止使用 rounded-xl（仅弹窗外壳白名单允许），请改用 rounded-lg`);
      }
      if (TOP_16_RE.test(text)) {
        errs.push(`${relSlash}:${ln}: 禁止使用 top-16 悬浮提示覆盖层，请使用 TopBar 内联反馈槽或统一通知台`);
      }
      for (const m of text.matchAll(DISABLED_OPACITY_RE)) {
        if (m[1] !== "40") {
          errs.push(`${relSlash}:${ln}: 禁止使用 disabled:opacity-${m[1]}，禁用态请统一使用 disabled:opacity-40`);
        }
      }
      return;
    }
    if (!DANGER_BTN_ALLOWLIST.has(relSlash)) {
      if (ts.isJsxAttribute(node) && node.name.getText(sf) === "variant") {
        if (getJsxAttrStringValue(node) === "danger") {
          errs.push(`${relSlash}:${lineOf(sf, node)}: 禁止在 ConfirmDialog / ModalFooter 之外直接使用 variant="danger"`);
        }
      } else if (ts.isIdentifier(node) && node.text === "btnModalDanger") {
        errs.push(`${relSlash}:${lineOf(sf, node)}: 禁止在 ConfirmDialog / ModalFooter 之外直接使用 btnModalDanger`);
      }
    }
  });
  return errs;
}

// --- 5. No browser-native dialogs (handles multiline & bracket access) ---

const NATIVE_DIALOG_NAMES = new Set(["alert", "confirm", "prompt"]);
const GLOBAL_DIALOG_RECEIVERS = new Set(["window", "globalThis", "self"]);

function checkNoNativeDialogs(relSlash, content) {
  const sf = parseSource(relSlash, content);
  const errs = [];
  visit(sf, (node) => {
    if (!ts.isCallExpression(node)) return;
    const expr = node.expression;
    const ln = lineOf(sf, node);
    if (ts.isIdentifier(expr) && NATIVE_DIALOG_NAMES.has(expr.text)) {
      errs.push(`${relSlash}:${ln}: 禁止调用独立原生 ${expr.text}()，请改用 ConfirmDialog 或通知台`);
      return;
    }
    if (ts.isPropertyAccessExpression(expr)) {
      if (
        ts.isIdentifier(expr.expression) &&
        GLOBAL_DIALOG_RECEIVERS.has(expr.expression.text) &&
        NATIVE_DIALOG_NAMES.has(expr.name.text)
      ) {
        errs.push(`${relSlash}:${ln}: 禁止调用原生 ${expr.expression.text}.${expr.name.text}()，请改用 ConfirmDialog 或通知台`);
      }
      return;
    }
    if (ts.isElementAccessExpression(expr)) {
      if (
        ts.isIdentifier(expr.expression) &&
        GLOBAL_DIALOG_RECEIVERS.has(expr.expression.text) &&
        expr.argumentExpression &&
        ts.isStringLiteralLike(expr.argumentExpression) &&
        NATIVE_DIALOG_NAMES.has(expr.argumentExpression.text)
      ) {
        errs.push(
          `${relSlash}:${ln}: 禁止调用原生 ${expr.expression.text}["${expr.argumentExpression.text}"]()，请改用 ConfirmDialog 或通知台`
        );
      }
    }
  });
  return errs;
}

// --- 6. Navigation consistency (navItems.ts, useAppStore.ts, App.tsx) ---

const CANONICAL_NAV_ORDER = ["instances", "proxyconfig", "bookmarks", "sync", "kernels", "settings"];

function checkNavigationConsistency(navSrc, storeSrc, appSrc) {
  const errs = [];

  // 1. NAV_ITEMS array in navItems.ts
  const navSF = parseSource("navItems.ts", navSrc);
  let navKeys = null;
  visit(navSF, (node) => {
    if (!ts.isVariableDeclaration(node) || !ts.isIdentifier(node.name) || node.name.text !== "NAV_ITEMS") return;
    let init = node.initializer;
    while (init && (ts.isAsExpression(init) || ts.isSatisfiesExpression(init) || ts.isParenthesizedExpression(init))) {
      init = init.expression;
    }
    if (init && ts.isArrayLiteralExpression(init)) {
      navKeys = [];
      for (const elem of init.elements) {
        if (!ts.isObjectLiteralExpression(elem)) continue;
        for (const prop of elem.properties) {
          if (ts.isPropertyAssignment(prop) && getPropNameText(prop.name) === "key" && ts.isStringLiteralLike(prop.initializer)) {
            navKeys.push(prop.initializer.text);
          }
        }
      }
    }
  });
  if (!navKeys) {
    errs.push("navItems.ts: 未找到 NAV_ITEMS 定义");
  } else if (navKeys.length !== CANONICAL_NAV_ORDER.length) {
    errs.push(`navItems.ts: 一级导航数量必须严格为 6 页，实际为 ${navKeys.length}: ${navKeys.join(", ")}`);
  } else {
    for (let i = 0; i < CANONICAL_NAV_ORDER.length; i++) {
      if (navKeys[i] !== CANONICAL_NAV_ORDER[i]) {
        errs.push(`navItems.ts: 一级导航顺序漂移，索引 ${i} 为 "${navKeys[i]}"，期望 "${CANONICAL_NAV_ORDER[i]}"`);
      }
    }
  }

  // 2. PageKey union in useAppStore.ts
  const storeSF = parseSource("useAppStore.ts", storeSrc);
  let storeKeys = null;
  visit(storeSF, (node) => {
    if (!ts.isTypeAliasDeclaration(node) || node.name.text !== "PageKey") return;
    storeKeys = [];
    const collect = (t) => {
      if (ts.isUnionTypeNode(t)) {
        t.types.forEach(collect);
      } else if (ts.isLiteralTypeNode(t) && ts.isStringLiteral(t.literal)) {
        storeKeys.push(t.literal.text);
      }
    };
    collect(node.type);
  });
  if (!storeKeys) {
    errs.push("useAppStore.ts: 未找到 export type PageKey 定义");
  }

  // 3. PAGE_COMPONENTS map in App.tsx
  const appSF = parseSource("App.tsx", appSrc);
  let appKeys = null;
  visit(appSF, (node) => {
    if (!ts.isVariableDeclaration(node) || !ts.isIdentifier(node.name) || node.name.text !== "PAGE_COMPONENTS") return;
    let init = node.initializer;
    while (init && (ts.isAsExpression(init) || ts.isSatisfiesExpression(init) || ts.isParenthesizedExpression(init))) {
      init = init.expression;
    }
    if (init && ts.isObjectLiteralExpression(init)) {
      appKeys = init.properties.map((p) => getPropNameText(p.name)).filter(Boolean);
    }
  });
  if (!appKeys) {
    errs.push("App.tsx: 未找到一级页面映射 PAGE_COMPONENTS");
  }

  const wantSet = new Set(CANONICAL_NAV_ORDER);
  const checkExactSet = (source, keys) => {
    if (!keys) return;
    const seen = new Set();
    for (const k of keys) {
      if (seen.has(k)) errs.push(`${source}: 存在重复页面 key "${k}"`);
      seen.add(k);
    }
    if (seen.size !== CANONICAL_NAV_ORDER.length) {
      errs.push(`${source}: 一级页面集合大小必须为 6，实际为 ${seen.size}: ${keys.join(", ")}`);
    }
    for (const w of CANONICAL_NAV_ORDER) {
      if (!seen.has(w)) errs.push(`${source}: 缺少一级页面 "${w}"`);
    }
    for (const k of keys) {
      if (!wantSet.has(k)) errs.push(`${source}: 出现未在 6 页规范中的页面 "${k}"`);
    }
  };
  checkExactSet("useAppStore.ts(PageKey)", storeKeys);
  checkExactSet("App.tsx(PAGE_COMPONENTS)", appKeys);
  return errs;
}

// --- 7. important: true toast allowlist (handles multiline & computed key) ---

const IMPORTANT_TOAST_ALLOWLIST = new Set([
  "frontend/src/lib/batchNotifications.ts",
  "frontend/src/lib/operations.ts",
  "frontend/src/pages/BookmarksPageSync.tsx",
  "frontend/src/pages/InstancesPage.tsx",
  "frontend/src/pages/ProxyConfigPage.tsx",
]);

function checkImportantToastAllowlist(relSlash, content) {
  if (IMPORTANT_TOAST_ALLOWLIST.has(relSlash)) return [];
  const sf = parseSource(relSlash, content);
  const errs = [];
  visit(sf, (node) => {
    if (!ts.isPropertyAssignment(node)) return;
    if (getPropNameText(node.name) !== "important") return;
    if (node.initializer.kind === ts.SyntaxKind.TrueKeyword) {
      errs.push(`${relSlash}:${lineOf(sf, node)}: 禁止在白名单之外使用 important: true`);
    }
  });
  return errs;
}

// --- 8. Single <h1> ownership (TopBar.tsx only) ---

function countH1Elements(relSlash, content) {
  const sf = parseSource(relSlash, content);
  let count = 0;
  visit(sf, (node) => {
    if ((ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) && node.tagName.getText(sf) === "h1") {
      count++;
    }
  });
  return count;
}

// --- 9. createSeqGuard invalidated on unmount (real TS AST, replaces 190-LOC Go JS lexer) ---

function isCallTo(node, name) {
  if (!ts.isCallExpression(node)) return false;
  if (ts.isIdentifier(node.expression)) return node.expression.text === name;
  if (ts.isPropertyAccessExpression(node.expression)) return node.expression.name.text === name;
  return false;
}

function isCreateSeqGuardRefInit(expr) {
  if (!expr) return false;
  // Pattern A: useRef(createSeqGuard()).current
  if (ts.isPropertyAccessExpression(expr) && expr.name.text === "current") {
    return isCreateSeqGuardRefInit(expr.expression);
  }
  // Pattern B: useRef(createSeqGuard())
  if (isCallTo(expr, "useRef") && expr.arguments.length >= 1) {
    return isCallTo(expr.arguments[0], "createSeqGuard");
  }
  return false;
}

function cleanupCallsInvalidate(cleanupNode, guardName) {
  let found = false;
  visit(cleanupNode, (node) => {
    if (found || !ts.isCallExpression(node)) return;
    if (!ts.isPropertyAccessExpression(node.expression) || node.expression.name.text !== "invalidate") return;
    const recv = node.expression.expression;
    // guard.invalidate()
    if (ts.isIdentifier(recv) && recv.text === guardName) {
      found = true;
      return;
    }
    // guard.current.invalidate()
    if (
      ts.isPropertyAccessExpression(recv) &&
      recv.name.text === "current" &&
      ts.isIdentifier(recv.expression) &&
      recv.expression.text === guardName
    ) {
      found = true;
    }
  });
  return found;
}

function collectUseEffectCleanups(sf) {
  const cleanups = [];
  visit(sf, (node) => {
    if (!isCallTo(node, "useEffect") || node.arguments.length === 0) return;
    const effectCb = node.arguments[0];
    if (!ts.isArrowFunction(effectCb) && !ts.isFunctionExpression(effectCb)) return;
    const body = effectCb.body;
    // Concise arrow: useEffect(() => () => guard.invalidate(), [...])
    if (!ts.isBlock(body)) {
      if (ts.isArrowFunction(body) || ts.isFunctionExpression(body)) {
        cleanups.push(body);
      }
      return;
    }
    // Block body: collect ONLY direct return statements belonging to effectCb,
    // NEVER descending into nested functions/arrows/classes.
    const scanBlock = (stmt) => {
      if (ts.isArrowFunction(stmt) || ts.isFunctionExpression(stmt) || ts.isFunctionDeclaration(stmt) || ts.isClassLike(stmt)) {
        return;
      }
      if (ts.isReturnStatement(stmt) && stmt.expression) {
        if (ts.isArrowFunction(stmt.expression) || ts.isFunctionExpression(stmt.expression)) {
          cleanups.push(stmt.expression);
        }
        return;
      }
      ts.forEachChild(stmt, scanBlock);
    };
    body.statements.forEach(scanBlock);
  });
  return cleanups;
}

function checkSeqGuardInvalidation(relSlash, content) {
  if (relSlash === "frontend/src/lib/seqGuard.ts") return [];
  const sf = parseSource(relSlash, content);
  let callsCreateSeqGuard = false;
  const guardNames = [];
  visit(sf, (node) => {
    if (isCallTo(node, "createSeqGuard")) {
      callsCreateSeqGuard = true;
    }
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && isCreateSeqGuardRefInit(node.initializer)) {
      guardNames.push(node.name.text);
    }
  });
  if (!callsCreateSeqGuard) return [];
  if (guardNames.length === 0) {
    return [
      `${relSlash}: calls createSeqGuard() without recognizable \`const <name> = useRef(createSeqGuard())\` binding; ensure it is invalidated on unmount`,
    ];
  }
  const cleanups = collectUseEffectCleanups(sf);
  const errs = [];
  for (const name of guardNames) {
    if (!cleanups.some((blk) => cleanupCallsInvalidate(blk, name))) {
      errs.push(`${relSlash}: seqGuard "${name}" must call ${name}.invalidate() inside a useEffect unmount cleanup callback`);
    }
  }
  return errs;
}

// --- 10. Dialogs have accessible name (AST check for <Modal hideTitle> & fixed inset-0) ---

function checkDialogsAccessibleName(relSlash, content) {
  const sf = parseSource(relSlash, content);
  const errs = [];
  let hasFixedInset0 = false;
  let hasDialogRoleOrLayer = false;

  visit(sf, (node) => {
    if (isStringLikeLiteral(node) && node.text.includes("fixed inset-0")) {
      hasFixedInset0 = true;
    }
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node.tagName.getText(sf);
      if (tag === "DialogLayer" || tag === "Modal") {
        hasDialogRoleOrLayer = true;
      }
      if (tag === "Modal") {
        let hasHideTitle = false;
        let titleAttr = null;
        for (const prop of node.attributes.properties) {
          if (!ts.isJsxAttribute(prop)) continue;
          const attrName = prop.name.getText(sf);
          if (attrName === "hideTitle") {
            const val = prop.initializer;
            if (!val || (ts.isJsxExpression(val) && val.expression?.kind === ts.SyntaxKind.TrueKeyword)) {
              hasHideTitle = true;
            }
          } else if (attrName === "title") {
            titleAttr = prop;
          }
        }
        if (hasHideTitle) {
          const titleVal = titleAttr ? getJsxAttrStringValue(titleAttr) : "";
          if (titleVal !== null && titleVal.trim() === "") {
            errs.push(`${relSlash}:${lineOf(sf, node)}: <Modal hideTitle> must still pass a non-empty accessible title`);
          }
        }
      }
    }
    if (ts.isJsxAttribute(node) && node.name.getText(sf) === "role" && getJsxAttrStringValue(node) === "dialog") {
      hasDialogRoleOrLayer = true;
    }
  });

  if (
    hasFixedInset0 &&
    !hasDialogRoleOrLayer &&
    !relSlash.endsWith("/Modal.tsx") &&
    !relSlash.endsWith("/DialogLayer.tsx")
  ) {
    errs.push(`${relSlash}: fixed inset-0 overlay must expose role="dialog" or use DialogLayer/Modal`);
  }
  return errs;
}

// ============================================================================
// Live repository checks + negative fixture self-tests
// ============================================================================

const ALL_TS_FILES = walkFiles(SRC_DIR, [".ts", ".tsx"]);
const ALL_TSX_FILES = ALL_TS_FILES.filter((f) => f.endsWith(".tsx"));

test("AST gate: no hardcoded colors in frontend/src", () => {
  const errs = [];
  for (const f of ALL_TS_FILES) {
    errs.push(...checkNoHardcodedColors(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  // Negative self-test (catches hex, css color fn, tailwind palette, multiline template; ignores comments).
  const bad = `// comment #ffffff rgba(0,0,0,1) bg-red-500 ignored
export function Bad() {
  const cls = \`flex
    bg-red-500
    text-blue-600\`;
  return <div className={cls} style={{ color: "#ff0000", background: "rgba(0,0,0,0.5)", borderColor: "hsl(120, 50%, 50%)" }} />;
}`;
  assert.ok(checkNoHardcodedColors("frontend/src/Bad.tsx", bad).length >= 4);
  const commentOnly = `// #123456 bg-red-500 rgba(1,2,3,0.4)\nexport const x = "var(--accent)";\n`;
  assert.deepEqual(checkNoHardcodedColors("frontend/src/Good.tsx", commentOnly), []);
});

test("AST gate: Simplified Chinese UI only in frontend/src", () => {
  const errs = [];
  for (const f of ALL_TSX_FILES) {
    errs.push(...checkSimplifiedChineseUI(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const bad = `export function Bad() {
  return (
    <div>
      <button title="Delete item">Confirm Delete</button>
      <input placeholder="Enter name" aria-label="Close modal" />
      <span>实例文件（Profiles）</span>
    </div>
  );
}`;
  assert.ok(checkSimplifiedChineseUI("frontend/src/Bad.tsx", bad).length >= 5);
  const good = `export function Good() {
  return <button title="导出 ZIP">导出 ZIP（含 SHA-256）</button>;
}`;
  assert.deepEqual(checkSimplifiedChineseUI("frontend/src/Good.tsx", good), []);
});

test("AST gate: top-level *Page.tsx renders <PageShell>", () => {
  const pagesDir = path.join(SRC_DIR, "pages");
  const pageFiles = fs
    .readdirSync(pagesDir)
    .filter((n) => n.endsWith("Page.tsx"))
    .map((n) => path.join(pagesDir, n));
  assert.ok(pageFiles.length >= 6);
  const errs = [];
  for (const f of pageFiles) {
    errs.push(...checkPageUsesPageShell(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const bad = `// <PageShell> in comment must not fool AST check
export function DemoPage() { return <div>{"<PageShell>"}</div>; }`;
  assert.equal(checkPageUsesPageShell("frontend/src/pages/DemoPage.tsx", bad).length, 1);
});

test("AST gate: site-wide UI invariants (rounded-xl, top-16, disabled:opacity, danger button)", () => {
  const errs = [];
  for (const f of ALL_TS_FILES) {
    errs.push(...checkUIInvariants(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const bad = `export function BadCard() {
  return (
    <div className="rounded-xl fixed top-16">
      <button className="disabled:opacity-50 disabled:opacity-60">X</button>
      <Button
        variant={
          "danger"
        }
      >删除</Button>
    </div>
  );
}`;
  assert.ok(checkUIInvariants("frontend/src/components/BadCard.tsx", bad).length >= 5);
});

test("AST gate: no browser-native alert/confirm/prompt (including multiline & bracket access)", () => {
  const errs = [];
  for (const f of ALL_TS_FILES) {
    errs.push(...checkNoNativeDialogs(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const bad = `export function BadDialogs() {
  window
    .alert("a");
  window["confirm"]("b");
  globalThis.prompt("c");
  alert("d");
  confirm("e");
  return prompt("f");
}`;
  assert.equal(checkNoNativeDialogs("frontend/src/BadDialogs.tsx", bad).length, 6);

  const good = `export function GoodDialogs(dialog: { confirm: (m: string) => void }) {
  dialog.confirm("ok");
  function confirm() { return true; }
  return confirm;
}`;
  assert.deepEqual(checkNoNativeDialogs("frontend/src/GoodDialogs.tsx", good), []);
});

test("AST gate: 6-page navigation consistency across navItems, useAppStore, App", () => {
  const navSrc = fs.readFileSync(path.join(SRC_DIR, "components", "layout", "navItems.ts"), "utf8");
  const storeSrc = fs.readFileSync(path.join(SRC_DIR, "stores", "useAppStore.ts"), "utf8");
  const appSrc = fs.readFileSync(path.join(SRC_DIR, "App.tsx"), "utf8");
  assert.deepEqual(checkNavigationConsistency(navSrc, storeSrc, appSrc), []);

  const badNav = `export const NAV_ITEMS = [
  { key: "instances" }, { key: "proxyconfig" }, { key: "bookmarks" },
  { key: "sync" }, { key: "settings" }, { key: "kernels" },
];`;
  const badStore = `export type PageKey = "instances" | "sync" | "bookmarks" | "proxyconfig" | "kernels" | "settings" | "logs";`;
  const badApp = `const PAGE_COMPONENTS = { instances: A, sync: B, bookmarks: C, proxyconfig: D, kernels: E };`;
  assert.ok(checkNavigationConsistency(badNav, badStore, badApp).length >= 4);
});

test("AST gate: important: true toast allowlist (including multiline)", () => {
  const errs = [];
  for (const f of ALL_TS_FILES) {
    errs.push(...checkImportantToastAllowlist(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const bad = `notifySuccess("已保存", {\n  important:\n    true,\n});`;
  assert.equal(checkImportantToastAllowlist("frontend/src/pages/SettingsPage.tsx", bad).length, 1);
  assert.deepEqual(checkImportantToastAllowlist("frontend/src/lib/operations.ts", bad), []);
});

test("AST gate: single <h1> ownership (TopBar.tsx only)", () => {
  const topBarRel = "frontend/src/components/layout/TopBar.tsx";
  const topBarCount = countH1Elements(topBarRel, fs.readFileSync(path.join(SRC_DIR, "components", "layout", "TopBar.tsx"), "utf8"));
  assert.ok(topBarCount >= 1, "TopBar.tsx must render <h1>");

  const errs = [];
  for (const f of ALL_TSX_FILES) {
    const rel = toRelSlash(f);
    if (rel === topBarRel) continue;
    if (countH1Elements(rel, fs.readFileSync(f, "utf8")) > 0) {
      errs.push(`${rel}: 禁止在 TopBar.tsx 之外渲染 <h1>`);
    }
  }
  assert.deepEqual(errs, []);

  assert.equal(countH1Elements("TopBar.tsx", `export default function TopBar() { return <header><span>DeBrowser</span></header>; }`), 0);
  assert.equal(countH1Elements("DemoPage.tsx", `export default function DemoPage() { return <PageShell><h1>重复</h1></PageShell>; }`), 1);
});

test("AST gate: createSeqGuard invalidated on unmount via useEffect cleanup", () => {
  const errs = [];
  for (const f of ALL_TS_FILES) {
    errs.push(...checkSeqGuardInvalidation(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const missingCleanup = `import { useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function Bad() {
  const reqGuard = useRef(createSeqGuard()).current;
  return () => reqGuard.invalidate();
}`;
  assert.equal(checkSeqGuardInvalidation("frontend/src/pages/Bad.tsx", missingCleanup).length, 1);

  const deadNestedHelper = `import { useEffect, useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function DeadNested() {
  const reqGuard = useRef(createSeqGuard()).current;
  useEffect(() => {
    const neverCalled = () => { return () => reqGuard.invalidate(); };
    void neverCalled;
  }, [reqGuard]);
  return null;
}`;
  assert.equal(checkSeqGuardInvalidation("frontend/src/pages/DeadNested.tsx", deadNestedHelper).length, 1);

  const validConcise = `import { useEffect, useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function Good() {
  const reqGuard = useRef(createSeqGuard()).current;
  useEffect(() => () => reqGuard.invalidate(), [reqGuard]);
  return null;
}`;
  assert.deepEqual(checkSeqGuardInvalidation("frontend/src/pages/Good.tsx", validConcise), []);

  const validBlockWithBraces = `import { useEffect, useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function GoodBlock(cond: boolean) {
  const reqGuard = useRef(createSeqGuard()).current;
  useEffect(() => {
    const s = \`\${cond ? \`}\` : ""}\`;
    const r = /}/;
    void s; void r;
    return () => { if (cond) reqGuard.invalidate(); };
  }, [reqGuard, cond]);
  return null;
}`;
  assert.deepEqual(checkSeqGuardInvalidation("frontend/src/pages/GoodBlock.tsx", validBlockWithBraces), []);
});

test("AST gate: dialogs have accessible names", () => {
  const errs = [];
  for (const f of ALL_TSX_FILES) {
    errs.push(...checkDialogsAccessibleName(toRelSlash(f), fs.readFileSync(f, "utf8")));
  }
  assert.deepEqual(errs, []);

  const badModal = `export function Bad() {
  return (
    <Modal
      open={true}
      onClose={() => {}}
      hideTitle
      className="max-w-lg"
      title=""
    />
  );
}`;
  assert.equal(checkDialogsAccessibleName("frontend/src/BadModal.tsx", badModal).length, 1);

  const badOverlay = `export function BadOverlay() {
  return <div className="fixed inset-0 z-50">oops</div>;
}`;
  assert.equal(checkDialogsAccessibleName("frontend/src/BadOverlay.tsx", badOverlay).length, 1);
});

// --- 11. Referenced CSS custom properties must exist in index.css ---

const CSS_TOKEN_DEF_RE = /(--[a-z][a-z0-9-]*)\s*:/g;
const CSS_TOKEN_REF_RE = /var\(\s*(--[a-z][a-z0-9-]*)\s*(?:,|\))|(?:^|[\s:'"!])[a-z][a-z0-9-]*-\((--[a-z][a-z0-9-]*)\)(?=$|[\s'"/!])/g;
const THEME_BLOCK_RE = /:root\[data-theme="(light|warm|dark)"\]\s*\{([^}]*)\}/g;

function extractDefinedCssTokens(cssContent) {
  const stripped = cssContent.replace(/\/\*[\s\S]*?\*\//g, "");
  const tokens = new Set();
  for (const m of stripped.matchAll(CSS_TOKEN_DEF_RE)) {
    tokens.add(m[1]);
  }
  return tokens;
}

function extractThemeTokenSets(cssContent) {
  const stripped = cssContent.replace(/\/\*[\s\S]*?\*\//g, "");
  const themes = new Map();
  for (const m of stripped.matchAll(THEME_BLOCK_RE)) {
    const [, themeName, body] = m;
    const set = new Set();
    for (const dm of body.matchAll(CSS_TOKEN_DEF_RE)) {
      set.add(dm[1]);
    }
    themes.set(themeName, set);
  }
  return themes;
}

function checkDefinedCssTokens(relSlash, content, definedTokens) {
  const sf = parseSource(relSlash, content);
  const errs = [];
  visit(sf, (node) => {
    if (!isStringLikeLiteral(node)) return;
    const text = node.text;
    if (!text || !text.includes("--")) return;
    const ln = lineOf(sf, node);
    for (const m of text.matchAll(CSS_TOKEN_REF_RE)) {
      const token = m[1] || m[2];
      if (!definedTokens.has(token)) {
        errs.push(`${relSlash}:${ln}: references undefined CSS token "${token}" (must be defined in frontend/src/index.css)`);
      }
    }
  });
  return errs;
}

test("AST gate: all referenced CSS custom properties are defined in index.css", () => {
  const cssContent = fs.readFileSync(path.join(SRC_DIR, "index.css"), "utf8");
  const defined = extractDefinedCssTokens(cssContent);
  assert.ok(defined.size >= 20, "index.css should define theme tokens");

  const themes = extractThemeTokenSets(cssContent);
  assert.deepEqual([...themes.keys()].sort(), ["dark", "light", "warm"]);
  const lightTokens = [...themes.get("light")].sort();
  assert.deepEqual([...themes.get("warm")].sort(), lightTokens, "warm theme token set must match light");
  assert.deepEqual([...themes.get("dark")].sort(), lightTokens, "dark theme token set must match light");

  const errs = [];
  for (const f of ALL_TS_FILES) {
    errs.push(...checkDefinedCssTokens(toRelSlash(f), fs.readFileSync(f, "utf8"), defined));
  }
  assert.deepEqual(errs, []);

  const bad = `export function Bad() { return <div className="bg-(--bg-subtle) !text-(--bad-imp)" style={{ color: "var(--not-real, #fff)" }} title="use (--flag)" />; }`;
  assert.equal(checkDefinedCssTokens("frontend/src/Bad.tsx", bad, defined).length, 3);

  const driftCss = `:root[data-theme="light"] { --a: 1; --b: 2; } :root[data-theme="warm"] { --a: 1; } :root[data-theme="dark"] { --a: 1; --b: 2; }`;
  const driftThemes = extractThemeTokenSets(driftCss);
  assert.notDeepEqual([...driftThemes.get("warm")].sort(), [...driftThemes.get("light")].sort());
});
