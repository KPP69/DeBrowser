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
// on the top frame. It reports compact event descriptors; it
// never reads element values, text content or the DOM, and it
// never calls preventDefault — the page behaves exactly as if
// the script were absent.
//
// Event model (JSON):
//
//	pointerdown/pointerup/pointermove {x, y, button, buttons}
//	wheel   {x, y, deltaX, deltaY}
//	keydown/keyup {key, code, location, repeat, ctrl, alt, shift, meta, composing}
//	input   {text}          — an insertion increment only
//	compositionend {text}   — final IME text
//	visibility {visible}
//	blur
//
// High-rate pointermove/wheel traffic is coalesced per animation frame
// (requestAnimationFrame) and flushed immediately before any discrete
// event so causal ordering is strictly preserved without flooding CDP.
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
  var pendingMove = null;
  var pendingWheel = null;
  var rafScheduled = false;
  var pressedButtons = 0;
  var lastCompKind = "";
  var lastCompText = "";
  var lastCompAt = 0;
  function flushPending() {
    rafScheduled = false;
    if (pendingMove) {
      var m = pendingMove;
      pendingMove = null;
      send("pointermove", m);
    }
    if (pendingWheel) {
      var w = pendingWheel;
      pendingWheel = null;
      send("wheel", w);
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
    if (typeof e.button === "number" && e.button >= 0 && e.button < 5) {
      pressedButtons |= (1 << e.button);
    }
    var f = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons };
    send("pointerdown", f);
  }, true);
  window.addEventListener("pointerup", function (e) {
    flushPending();
    if (typeof e.button === "number" && e.button >= 0 && e.button < 5) {
      pressedButtons &= ~(1 << e.button);
    }
    var f = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons };
    send("pointerup", f);
  }, true);
  window.addEventListener("pointercancel", function (e) {
    flushPending();
    var released = false;
    if (typeof e.button === "number" && e.button >= 0 && e.button < 5) {
      pressedButtons &= ~(1 << e.button);
      send("pointerup", { x: e.clientX, y: e.clientY, button: e.button, buttons: 0 });
      released = true;
    }
    for (var b = 0; b < 5; b++) {
      if (pressedButtons & (1 << b)) {
        pressedButtons &= ~(1 << b);
        send("pointerup", { x: e.clientX, y: e.clientY, button: b, buttons: 0 });
        released = true;
      }
    }
    if (!released) {
      send("pointerup", { x: e.clientX, y: e.clientY, button: 0, buttons: 0 });
    }
  }, true);
  window.addEventListener("pointermove", function (e) {
    pendingMove = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons };
    scheduleFlush();
  }, true);
  window.addEventListener("wheel", function (e) {
    if (!pendingWheel) {
      pendingWheel = { x: e.clientX, y: e.clientY, deltaX: e.deltaX, deltaY: e.deltaY };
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
      if (t === "insertFromComposition") {
        var now = Date.now();
        if (lastCompKind === "compositionend" && lastCompText === e.data && now - lastCompAt < 50) {
          lastCompKind = "";
          return;
        }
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
  window.addEventListener("blur", function () {
    flushPending();
    pressedButtons = 0;
    lastCompKind = "";
    send("blur", {});
  });
  function visibility() {
    if (document.visibilityState !== "visible") flushPending();
    send("visibility", { visible: document.visibilityState === "visible" });
  }
  document.addEventListener("visibilitychange", visibility);
  visibility();
})();
`
