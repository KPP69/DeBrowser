package capture

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestScriptStaticGuards(t *testing.T) {
	required := []string{
		"window.top !== window.self",
		"window.__debrowserSyncInstalled",
		BindingName,
		"requestAnimationFrame",
		"pointercancel",
		"insertFromComposition",
		"insertReplacementText",
		"insertFromDrop",
		"flushPending",
	}
	for _, needle := range required {
		if !strings.Contains(Script, needle) {
			t.Fatalf("capture.Script missing required guard/token %q", needle)
		}
	}
}

func TestScriptInPageBehavior(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}

	harness := `
const fs = require("fs");
const scriptSrc = fs.readFileSync(0, "utf8");

function runScenario(fn) {
  const listeners = { window: {}, document: {} };
  let rafQueue = [];
  const sent = [];

  const win = {
    addEventListener(type, cb) {
      (listeners.window[type] = listeners.window[type] || []).push(cb);
    },
    __debrowserSyncReport(payload) {
      sent.push(JSON.parse(payload));
    },
  };
  win.top = win;
  win.self = win;

  const doc = {
    visibilityState: "visible",
    addEventListener(type, cb) {
      (listeners.document[type] = listeners.document[type] || []).push(cb);
    },
  };

  function dispatch(target, type, ev) {
    for (const cb of (listeners[target][type] || [])) cb(ev);
  }
  function flushRAF() {
    const q = rafQueue;
    rafQueue = [];
    for (const cb of q) cb();
  }
  function evalScript() {
    const runner = new Function("window", "document", "requestAnimationFrame", "setTimeout", scriptSrc);
    runner(win, doc, (cb) => { rafQueue.push(cb); return rafQueue.length; }, (cb) => { rafQueue.push(cb); return rafQueue.length; });
  }

  return fn({ win, doc, sent, dispatch, flushRAF, evalScript });
}

const results = {};

// 1. Double-injection guard (D5-P2-4)
results.doubleInject = runScenario(({ sent, dispatch, evalScript }) => {
  evalScript();
  evalScript(); // second injection must be ignored
  sent.length = 0;
  dispatch("window", "pointerdown", { clientX: 10, clientY: 20, button: 0, buttons: 1 });
  dispatch("window", "keydown", { key: "a", code: "KeyA", location: 0, repeat: false, isComposing: false });
  return sent;
});

// 2. rAF coalescing for pointermove & delta accumulation for wheel (D5-P1-4)
results.coalesce = runScenario(({ sent, dispatch, flushRAF, evalScript }) => {
  evalScript();
  sent.length = 0;
  for (let i = 1; i <= 50; i++) {
    dispatch("window", "pointermove", { clientX: i, clientY: i * 2, button: 0, buttons: 0 });
  }
  for (let i = 1; i <= 10; i++) {
    dispatch("window", "wheel", { clientX: 100 + i, clientY: 200 + i, deltaX: 2, deltaY: -15 });
  }
  const beforeRAF = sent.length;
  flushRAF();
  return { beforeRAF, events: sent };
});

// 3. Causal flush before discrete events (D5-P1-4)
results.causalOrder = runScenario(({ sent, dispatch, flushRAF, evalScript }) => {
  evalScript();
  sent.length = 0;
  dispatch("window", "pointermove", { clientX: 11, clientY: 22, button: 0, buttons: 0 });
  dispatch("window", "wheel", { clientX: 11, clientY: 22, deltaX: 0, deltaY: 40 });
  dispatch("window", "pointerdown", { clientX: 11, clientY: 22, button: 0, buttons: 1 });
  dispatch("window", "pointermove", { clientX: 33, clientY: 44, button: 0, buttons: 1 });
  dispatch("window", "keydown", { key: "x", code: "KeyX", location: 0, repeat: false, isComposing: false });
  flushRAF(); // nothing extra should remain
  return sent;
});

// 4. pointercancel emits synthetic pointerup release (D5-P2-7)
results.pointerCancel = runScenario(({ sent, dispatch, evalScript }) => {
  evalScript();
  sent.length = 0;
  dispatch("window", "pointerdown", { clientX: 50, clientY: 60, button: 1, buttons: 4 });
  dispatch("window", "pointercancel", { clientX: 70, clientY: 80, button: -1, buttons: 0 });
  return sent;
});

// 5. Input types + insertFromComposition dedup in both orders (D5-P2-8)
results.inputTypes = runScenario(({ sent, dispatch, evalScript }) => {
  evalScript();
  sent.length = 0;
  dispatch("window", "input", { isComposing: false, inputType: "insertText", data: "a" });
  dispatch("window", "input", { isComposing: false, inputType: "insertText", data: "a" });
  dispatch("window", "input", { isComposing: false, inputType: "insertReplacementText", data: "replaced" });
  dispatch("window", "input", { isComposing: false, inputType: "insertFromDrop", data: "dropped" });
  dispatch("window", "input", { isComposing: true, inputType: "insertText", data: "ignored" });
  // Order A: insertFromComposition then compositionend
  dispatch("window", "input", { isComposing: false, inputType: "insertFromComposition", data: "你好" });
  dispatch("window", "compositionend", { data: "你好" });
  // Order B: compositionend then insertFromComposition
  dispatch("window", "compositionend", { data: "世界" });
  dispatch("window", "input", { isComposing: false, inputType: "insertFromComposition", data: "世界" });
  // Standalone insertFromComposition
  dispatch("window", "input", { isComposing: false, inputType: "insertFromComposition", data: "单独" });
  return sent;
});

  // 6. Timerless VM sandbox (no requestAnimationFrame, no setTimeout) flushes synchronously
  results.timerlessVM = (() => {
    const vm = require("vm");
    const listeners = { window: {}, document: {} };
    const sent = [];
    const win = {
      addEventListener(type, cb) {
        (listeners.window[type] = listeners.window[type] || []).push(cb);
      },
      __debrowserSyncReport(payload) {
        sent.push(JSON.parse(payload));
      },
    };
    win.top = win;
    win.self = win;
    const doc = {
      visibilityState: "visible",
      addEventListener(type, cb) {
        (listeners.document[type] = listeners.document[type] || []).push(cb);
      },
    };
    vm.runInNewContext(scriptSrc, { window: win, document: doc });
    sent.length = 0;
    for (const cb of (listeners.window.pointermove || [])) cb({ clientX: 7, clientY: 9, button: 0, buttons: 0 });
    for (const cb of (listeners.window.wheel || [])) cb({ clientX: 7, clientY: 9, deltaX: 3, deltaY: -12 });
    return sent;
  })();

process.stdout.write(JSON.stringify(results));
`

	cmd := exec.Command(nodeBin, "-e", harness)
	cmd.Stdin = strings.NewReader(Script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("node harness failed: %v\nstderr: %s", err, stderr.String())
	}

	type jsEvent struct {
		Kind    string  `json:"kind"`
		X       float64 `json:"x"`
		Y       float64 `json:"y"`
		Button  int     `json:"button"`
		Buttons int     `json:"buttons"`
		DeltaX  float64 `json:"deltaX"`
		DeltaY  float64 `json:"deltaY"`
		Text    string  `json:"text"`
	}
	var out struct {
		DoubleInject []jsEvent `json:"doubleInject"`
		Coalesce     struct {
			BeforeRAF int       `json:"beforeRAF"`
			Events    []jsEvent `json:"events"`
		} `json:"coalesce"`
		CausalOrder   []jsEvent `json:"causalOrder"`
		PointerCancel []jsEvent `json:"pointerCancel"`
		InputTypes    []jsEvent `json:"inputTypes"`
		TimerlessVM   []jsEvent `json:"timerlessVM"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("decode harness output: %v\nraw: %s", err, stdout.String())
	}

	// 1. Double-injection guard
	if len(out.DoubleInject) != 2 || out.DoubleInject[0].Kind != "pointerdown" || out.DoubleInject[1].Kind != "keydown" {
		t.Fatalf("double-injection produced duplicate events: %+v", out.DoubleInject)
	}

	// 2. Coalescing
	if out.Coalesce.BeforeRAF != 0 {
		t.Fatalf("expected 0 events before rAF, got %d", out.Coalesce.BeforeRAF)
	}
	if len(out.Coalesce.Events) != 2 {
		t.Fatalf("expected 2 coalesced events after rAF, got %+v", out.Coalesce.Events)
	}
	mv, wh := out.Coalesce.Events[0], out.Coalesce.Events[1]
	if mv.Kind != "pointermove" || mv.X != 50 || mv.Y != 100 {
		t.Fatalf("coalesced pointermove = %+v, want latest (50, 100)", mv)
	}
	if wh.Kind != "wheel" || wh.DeltaX != 20 || wh.DeltaY != -150 || wh.X != 110 || wh.Y != 210 {
		t.Fatalf("coalesced wheel = %+v, want delta=(20,-150) at (110,210)", wh)
	}

	// 3. Causal flush before discrete events
	wantKinds := []string{"pointermove", "wheel", "pointerdown", "pointermove", "keydown"}
	if len(out.CausalOrder) != len(wantKinds) {
		t.Fatalf("causalOrder len = %d (%+v), want %v", len(out.CausalOrder), out.CausalOrder, wantKinds)
	}
	for i, k := range wantKinds {
		if out.CausalOrder[i].Kind != k {
			t.Fatalf("causalOrder[%d] = %q, want %q (all=%+v)", i, out.CausalOrder[i].Kind, k, out.CausalOrder)
		}
	}

	// 4. pointercancel -> native pointercancel (no forged pointerup)
	if len(out.PointerCancel) != 2 || out.PointerCancel[1].Kind != "pointercancel" || out.PointerCancel[1].Button != -1 || out.PointerCancel[1].X != 70 || out.PointerCancel[1].Y != 80 {
		t.Fatalf("pointerCancel events = %+v, want pointerdown + native pointercancel(button=-1,70,80)", out.PointerCancel)
	}

	// 5. Input types + dedup
	wantTexts := []string{"a", "a", "replaced", "dropped", "你好", "世界", "单独"}
	if len(out.InputTypes) != len(wantTexts) {
		t.Fatalf("inputTypes = %+v, want texts %v", out.InputTypes, wantTexts)
	}
	for i, want := range wantTexts {
		if out.InputTypes[i].Text != want {
			t.Fatalf("inputTypes[%d] = %+v, want text %q", i, out.InputTypes[i], want)
		}
	}

	// 6. Timerless VM sandbox flushes synchronously without ReferenceError
	if len(out.TimerlessVM) != 2 || out.TimerlessVM[0].Kind != "pointermove" || out.TimerlessVM[1].Kind != "wheel" || out.TimerlessVM[1].DeltaY != -12 {
		t.Fatalf("timerlessVM = %+v, want synchronous pointermove + wheel", out.TimerlessVM)
	}
}
