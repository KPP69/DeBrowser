// Package capture owns the in-page observer script of
// multi-instance synchronization (delivered over CDP, see
// ScriptFor). Observation only: nothing in this package injects
// input anywhere, and the script never reads the clipboard —
// paste keystrokes travel as ordinary keyboard events and
// each follower's own clipboard decides the outcome.
package capture

import "strings"

// BindingName is the default Runtime binding name; live sync sessions
// generate a random per-session binding name via ScriptFor so the main
// world cannot probe or fingerprint a fixed global identifier.
const BindingName = "__debrowserSyncReport"

// Script is the observer script template bound to BindingName.
const Script = `
(function () {
  if (window.top !== window.self) return;
  if (window.__debrowserSyncInstalled) return;
  var report = window.__debrowserSyncReport;
  if (typeof report !== "function") return;
  window.__debrowserSyncInstalled = true;
  var pendingMove = null;
  var pendingWheel = null;
  var rafId = 0;
  function sendRaw(kind, fields) {
    var ev = { kind: kind };
    for (var k in fields) ev[k] = fields[k];
    try { report(JSON.stringify(ev)); } catch (e) {}
  }
  function flushCoalesced() {
    rafId = 0;
    if (pendingMove) {
      var m = pendingMove;
      pendingMove = null;
      sendRaw("pointermove", m);
    }
    if (pendingWheel) {
      var w = pendingWheel;
      pendingWheel = null;
      sendRaw("wheel", w);
    }
  }
  function scheduleFlush() {
    if (typeof window.requestAnimationFrame === "function") {
      if (!rafId) {
        rafId = window.requestAnimationFrame(flushCoalesced);
      }
    } else {
      flushCoalesced();
    }
  }
  function send(kind, fields) {
    flushCoalesced();
    sendRaw(kind, fields);
  }
  function mods(e) {
    return { ctrl: !!e.ctrlKey, alt: !!e.altKey, shift: !!e.shiftKey, meta: !!e.metaKey };
  }
  function pointerFields(e) {
    var f = { x: e.clientX, y: e.clientY, button: e.button, buttons: e.buttons, clickCount: e.detail || 1 };
    var m = mods(e); for (var k in m) f[k] = m[k];
    return f;
  }
  window.addEventListener("pointerdown", function (e) {
    send("pointerdown", pointerFields(e));
  }, true);
  window.addEventListener("pointerup", function (e) {
    send("pointerup", pointerFields(e));
  }, true);
  window.addEventListener("pointercancel", function (e) {
    send("pointerup", pointerFields(e));
  }, true);
  window.addEventListener("pointermove", function (e) {
    pendingMove = pointerFields(e);
    scheduleFlush();
  }, true);
  window.addEventListener("wheel", function (e) {
    var m = mods(e);
    if (pendingWheel) {
      pendingWheel.x = e.clientX;
      pendingWheel.y = e.clientY;
      pendingWheel.deltaX += e.deltaX;
      pendingWheel.deltaY += e.deltaY;
      pendingWheel.ctrl = m.ctrl; pendingWheel.alt = m.alt; pendingWheel.shift = m.shift; pendingWheel.meta = m.meta;
    } else {
      pendingWheel = { x: e.clientX, y: e.clientY, deltaX: e.deltaX, deltaY: e.deltaY, ctrl: m.ctrl, alt: m.alt, shift: m.shift, meta: m.meta };
    }
    scheduleFlush();
  }, true);
  window.addEventListener("keydown", function (e) {
    if (e.key === "Dead") return;
    var f = { key: e.key, code: e.code, location: e.location || 0, repeat: !!e.repeat, composing: !!e.isComposing };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("keydown", f);
  }, true);
  window.addEventListener("keyup", function (e) {
    if (e.key === "Dead") return;
    var f = { key: e.key, code: e.code, location: e.location || 0, repeat: false, composing: !!e.isComposing };
    var m = mods(e); for (var k in m) f[k] = m[k];
    send("keyup", f);
  }, true);
  window.addEventListener("input", function (e) {
    if (e.isComposing) return;
    if (e.inputType === "insertText" && typeof e.data === "string" && e.data) {
      send("input", { text: e.data });
    }
  }, true);
  window.addEventListener("compositionend", function (e) {
    var text = e.data || "";
    if (text) send("compositionend", { text: text });
  }, true);
  function visibility() { send("visibility", { visible: document.visibilityState === "visible" }); }
  document.addEventListener("visibilitychange", visibility);
  visibility();
})();
`

// ScriptFor returns the observer script bound to the given per-session
// isolated-world binding name.
func ScriptFor(bindingName string) string {
	if bindingName == "" || bindingName == BindingName {
		return Script
	}
	return strings.ReplaceAll(Script, BindingName, bindingName)
}
