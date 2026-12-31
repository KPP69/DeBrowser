// Package capture owns the in-page observer script of
// multi-instance synchronization (delivered over CDP, see
// Script). Observation only: nothing in this package injects
// input anywhere, and the script never reads the clipboard —
// paste keystrokes travel as ordinary keyboard events and
// each follower's own clipboard decides the outcome.
package capture

// BindingName is the Runtime binding the page script reports
// through. It exists only in the isolated world the sync
// engine creates for the script.
const BindingName = "__debrowserSyncReport"

// Script is the page observer. Installed only on the MASTER
// instance's pages, only in an isolated execution world, only
// on the top frame. It reports compact event descriptors and
// never calls preventDefault — the page behaves exactly as if
// the script were absent. For native <select> elements, it
// reports the selected option value on change so followers can
// mirror OS-rendered dropdowns that do not respond to synthetic
// mouse clicks.
//
// Event model (JSON):
//
//	pointerdown/pointerup {x, y, button, buttons, clickCount, ctrl, alt, shift, meta}
//	pointermove/pointercancel {x, y, button, buttons, ctrl, alt, shift, meta}
//	wheel   {x, y, deltaX, deltaY, ctrl, alt, shift, meta}
//	keydown/keyup {key, code, location, repeat, ctrl, alt, shift, meta, composing}
//	input   {text}          — an insertion increment only
//	compositionend {text}   — final IME text
//	selectchange {x, y, text} — native <select> value selection
//	visibility {visible}
//	blur
//
// High-rate pointermove/wheel traffic is coalesced per animation frame
// (requestAnimationFrame) and flushed immediately before any discrete
// event or modifier/button transition so causal ordering is strictly
// preserved without flooding CDP.
//
// Input increments: the script diffs nothing and stores no
// field content; it forwards the InputEvent's own data payload
// (the inserted text). Deletions carry no text: they arrive as
// keydown events (Backspace/Delete).
const Script = `
(function () {
  if (window.top !== window.self) return;
  var report = window.__debrowserSyncReport;
  if (typeof report !== "function") return;
  if (window.__debrowserSyncInstalled) return;
  window.__debrowserSyncInstalled = true;
  function send(kind, fields) {
    var ev = { kind: kind };
    for (var k in fields) ev[k] = fields[k];
    try { report(JSON.stringify(ev)); } catch (e) {}
  }
  function mods(e) {
    return { ctrl: !!e.ctrlKey, alt: !!e.altKey, shift: !!e.shiftKey, meta: !!e.metaKey };
  }
  function sameMods(a, b) {
    return a.ctrl === b.ctrl && a.alt === b.alt && a.shift === b.shift && a.meta === b.meta;
  }
  var pendingMove = null;
  var pendingWheel = null;
  var pendingFirst = "";
  var rafScheduled = false;
  var lastCompKind = "";
  var lastCompText = "";
  var lastCompAt = 0;
  var lastClickAt = 0;
  var lastClickX = 0;
  var lastClickY = 0;
  var lastClickBtn = -1;
  var curClickCount = 1;
  function flushMove() {
    if (pendingMove) {
      var m = pendingMove;
      pendingMove = null;
      send("pointermove", m);
    }
  }
  function flushWheel() {
    if (pendingWheel) {
      var w = pendingWheel;
      pendingWheel = null;
      send("wheel", w);
    }
  }
  function flushPending() {
    rafScheduled = false;
    var first = pendingFirst;
    pendingFirst = "";
    if (first === "wheel") {
      flushWheel();
      flushMove();
    } else {
      flushMove();
      flushWheel();
    }
  }
  function scheduleFlush() {
    if (rafScheduled) return;
    rafScheduled = true;
    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(flushPending);
    } else if (typeof setTimeout === "function") {
      setTimeout(flushPending, 16);
    } else {
      flushPending();
    }
  }
  window.addEventListener("pointerdown", function (e) {
    flushPending();
    lastCompKind = "";
    var now = Date.now();
    var dx = e.clientX - lastClickX;
    var dy = e.clientY - lastClickY;
    if (e.button === lastClickBtn && (now - lastClickAt) <= 500 && (dx * dx + dy * dy) <= 25) {
      curClickCount = curClickCount < 3 ? curClickCount + 1 : 3;
    } else {
      curClickCount = 1;
    }
    lastClickAt = now;
    lastClickX = e.clientX;
    lastClickY = e.clientY;
    lastClickBtn = e.button;
    var f = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons, clickCount: curClickCount };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("pointerdown", f);
  }, true);
  window.addEventListener("pointerup", function (e) {
    flushPending();
    var f = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons, clickCount: curClickCount };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("pointerup", f);
  }, true);
  window.addEventListener("pointercancel", function (e) {
    flushPending();
    curClickCount = 1;
    var btn = (typeof e.button === "number" && e.button >= 0 && e.button < 5) ? e.button : -1;
    var f = { x: e.clientX, y: e.clientY, button: btn, buttons: 0 };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("pointercancel", f);
  }, true);
  window.addEventListener("pointermove", function (e) {
    var m = mods(e);
    if (pendingMove && (pendingMove.buttons !== e.buttons || !sameMods(pendingMove, m))) {
      flushMove();
    }
    if (!pendingMove && !pendingFirst) pendingFirst = "move";
    pendingMove = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons, ctrl: m.ctrl, alt: m.alt, shift: m.shift, meta: m.meta };
    scheduleFlush();
  }, true);
  window.addEventListener("wheel", function (e) {
    var m = mods(e);
    if (pendingWheel && !sameMods(pendingWheel, m)) {
      flushWheel();
    }
    if (!pendingWheel && !pendingFirst) pendingFirst = "wheel";
    if (!pendingWheel) {
      pendingWheel = { x: e.clientX, y: e.clientY, deltaX: e.deltaX, deltaY: e.deltaY, ctrl: m.ctrl, alt: m.alt, shift: m.shift, meta: m.meta };
    } else {
      pendingWheel.x = e.clientX;
      pendingWheel.y = e.clientY;
      pendingWheel.deltaX += e.deltaX;
      pendingWheel.deltaY += e.deltaY;
    }
    scheduleFlush();
  }, true);
  window.addEventListener("keydown", function (e) {
    if (e.key === "Dead") return;
    flushPending();
    lastCompKind = "";
    var f = { key: e.key, code: e.code, location: e.location || 0, repeat: !!e.repeat, composing: !!e.isComposing };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("keydown", f);
  }, true);
  window.addEventListener("keyup", function (e) {
    if (e.key === "Dead") return;
    flushPending();
    var f = { key: e.key, code: e.code, location: e.location || 0, repeat: false, composing: !!e.isComposing };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("keyup", f);
  }, true);
  window.addEventListener("input", function (e) {
    if (e.isComposing) return;
    var t = e.inputType;
    if ((t === "insertText" || t === "insertFromComposition" || t === "insertReplacementText" || t === "insertFromDrop") &&
        typeof e.data === "string" && e.data) {
      flushPending();
      var now = Date.now();
      if ((t === "insertText" || t === "insertFromComposition") &&
          lastCompKind === "compositionend" && lastCompText === e.data && now - lastCompAt < 50) {
        lastCompKind = "";
        return;
      }
      if (t === "insertFromComposition") {
        lastCompKind = "insertFromComposition";
        lastCompText = e.data;
        lastCompAt = now;
      } else {
        lastCompKind = "";
      }
      send("input", { text: e.data });
    }
  }, true);
  window.addEventListener("compositionend", function (e) {
    var text = e.data || "";
    if (!text) return;
    flushPending();
    var now = Date.now();
    if (lastCompKind === "insertFromComposition" && lastCompText === text && now - lastCompAt < 50) {
      lastCompKind = "";
      return;
    }
    lastCompKind = "compositionend";
    lastCompText = text;
    lastCompAt = now;
    send("compositionend", { text: text });
  }, true);
  window.addEventListener("change", function (e) {
    var el = e.target;
    if (!el || el.tagName !== "SELECT") return;
    flushPending();
    var rect = el.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return;
    var payload = {
      x: rect.left + rect.width / 2,
      y: rect.top + rect.height / 2,
      text: typeof el.value === "string" ? el.value : "",
      selectedIndex: typeof el.selectedIndex === "number" ? el.selectedIndex : -1
    };
    if (el.multiple) {
      var indices = [];
      for (var i = 0; i < el.options.length; i++) {
        if (el.options[i].selected) indices.push(i);
      }
      payload.selectedIndices = indices;
    }
    send("selectchange", payload);
  }, true);
  function visibility() {
    if (document.visibilityState !== "visible") flushPending();
    send("visibility", {
      visible: document.visibilityState === "visible",
      focused: typeof document.hasFocus === "function" ? document.hasFocus() : false
    });
  }
  window.addEventListener("blur", function () {
    flushPending();
    curClickCount = 1;
    lastCompKind = "";
    send("blur", {});
    visibility();
  });
  window.addEventListener("focus", visibility);
  document.addEventListener("visibilitychange", visibility);
  visibility();
})();
`
