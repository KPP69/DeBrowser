package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/capture"
	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/winmgr"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// TestPR2D_AntiForgery_AddBindingWorldNameAndContextEviction verifies D5-P2-1 and NEW-1:
//   - Runtime.addBinding passes executionContextName = syncWorldName;
//   - Runtime.executionContextDestroyed evicts the destroyed isolated context ID;
//   - Runtime.executionContextsCleared (cross-origin renderer swap) evicts all stale IDs
//     so an untrusted main-world context colliding on ID 1 cannot forge PageEvents.
func TestPR2D_AntiForgery_AddBindingWorldNameAndContextEviction(t *testing.T) {
	var (
		mu              sync.Mutex
		addBindingParam map[string]any
		evCh            = make(chan map[string]any, 8)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		go func() {
			for {
				select {
				case <-r.Context().Done():
					return
				case ev := <-evCh:
					_ = wsjson.Write(r.Context(), conn, ev)
				}
			}
		}()
		for {
			var req struct {
				ID        int64           `json:"id"`
				Method    string          `json:"method"`
				SessionID string          `json:"sessionId"`
				Params    json.RawMessage `json:"params"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			switch req.Method {
			case "Target.attachToTarget":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "S1"}})
			case "Runtime.addBinding":
				var p map[string]any
				_ = json.Unmarshal(req.Params, &p)
				mu.Lock()
				addBindingParam = p
				mu.Unlock()
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			case "Page.getFrameTree":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"frameTree": map[string]any{"frame": map[string]any{"id": "F1"}},
				}})
			case "Page.createIsolatedWorld":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"executionContextId": 1}})
			default:
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, err := cdp.Dial(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	var gotMu sync.Mutex
	var got []PageEvent
	tracker := newPageTracker(client, true, func(_ string, ev PageEvent) {
		gotMu.Lock()
		got = append(got, ev)
		gotMu.Unlock()
	}, nil)

	if err := tracker.Attach(context.Background(), "T1"); err != nil {
		t.Fatalf("Attach: %v", err)
	}

	mu.Lock()
	gotWorld := addBindingParam["executionContextName"]
	gotName := addBindingParam["name"]
	mu.Unlock()
	if gotName != capture.BindingName || gotWorld != syncWorldName {
		t.Fatalf("Runtime.addBinding params = (%v, %v), want (%q, %q)", gotName, gotWorld, capture.BindingName, syncWorldName)
	}

	// Register a second isolated context (2), then destroy it.
	evCh <- map[string]any{
		"method":    "Runtime.executionContextCreated",
		"sessionId": "S1",
		"params":    map[string]any{"context": map[string]any{"id": 2, "name": syncWorldName}},
	}
	evCh <- map[string]any{
		"method":    "Runtime.executionContextDestroyed",
		"sessionId": "S1",
		"params":    map[string]any{"executionContextId": 2},
	}
	// Destroyed context 2 must be rejected.
	evCh <- map[string]any{
		"method":    "Runtime.bindingCalled",
		"sessionId": "S1",
		"params": map[string]any{
			"name":               capture.BindingName,
			"executionContextId": 2,
			"payload":            `{"kind":"keydown","code":"KeyZ"}`,
		},
	}
	// Cross-origin swap clears all contexts, then untrusted main-world context 1 tries to forge.
	evCh <- map[string]any{
		"method":    "Runtime.executionContextsCleared",
		"sessionId": "S1",
		"params":    map[string]any{},
	}
	evCh <- map[string]any{
		"method":    "Runtime.bindingCalled",
		"sessionId": "S1",
		"params": map[string]any{
			"name":               capture.BindingName,
			"executionContextId": 1,
			"payload":            `{"kind":"keydown","code":"KeyX"}`,
		},
	}
	// Fresh isolated world context 3 after swap IS accepted (also serves as ordering barrier).
	evCh <- map[string]any{
		"method":    "Runtime.executionContextCreated",
		"sessionId": "S1",
		"params":    map[string]any{"context": map[string]any{"id": 3, "name": syncWorldName}},
	}
	evCh <- map[string]any{
		"method":    "Runtime.bindingCalled",
		"sessionId": "S1",
		"params": map[string]any{
			"name":               capture.BindingName,
			"executionContextId": 3,
			"payload":            `{"kind":"keydown","code":"KeyA"}`,
		},
	}

	waitFor(t, "post-swap isolated world event delivered", func() bool {
		gotMu.Lock()
		defer gotMu.Unlock()
		return len(got) >= 1
	})
	gotMu.Lock()
	defer gotMu.Unlock()
	if len(got) != 1 || got[0].Code != "KeyA" {
		t.Fatalf("forged event slipped through or valid event dropped: %+v", got)
	}
}

// TestPR2D_PageTracker_ReadyOnlyAfterInstallAndNoForgetResurrection verifies
// D5-P2-2 and NEW-4: ready stays false until installInExistingWorld succeeds,
// and concurrent Forget during Attach never resurrects sessions/mainFrames/ready.
func TestPR2D_PageTracker_ReadyOnlyAfterInstallAndNoForgetResurrection(t *testing.T) {
	t.Run("ready_false_until_install_completes", func(t *testing.T) {
		evalStarted := make(chan struct{})
		releaseEval := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			for {
				var req struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if err := wsjson.Read(r.Context(), conn, &req); err != nil {
					return
				}
				switch req.Method {
				case "Target.attachToTarget":
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "S1"}})
				case "Page.getFrameTree":
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
						"frameTree": map[string]any{"frame": map[string]any{"id": "F1"}},
					}})
				case "Page.createIsolatedWorld":
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"executionContextId": 7}})
				case "Runtime.evaluate":
					close(evalStarted)
					<-releaseEval
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
				default:
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
				}
			}
		}))
		defer srv.Close()

		client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		tracker := newPageTracker(client, true, nil, nil)
		errCh := make(chan error, 1)
		go func() { errCh <- tracker.Attach(context.Background(), "T1") }()

		<-evalStarted
		if tracker.IsReady("T1") {
			close(releaseEval)
			t.Fatal("target became ready BEFORE Runtime.evaluate installed observer script")
		}
		close(releaseEval)
		if err := <-errCh; err != nil {
			t.Fatalf("Attach: %v", err)
		}
		if !tracker.IsReady("T1") {
			t.Fatal("target must be ready once Attach returns nil")
		}
	})

	t.Run("forget_during_attach_prevents_resurrection", func(t *testing.T) {
		frameStarted := make(chan struct{})
		releaseFrame := make(chan struct{})
		var detaches atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			for {
				var req struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if err := wsjson.Read(r.Context(), conn, &req); err != nil {
					return
				}
				switch req.Method {
				case "Target.attachToTarget":
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "S-RACE"}})
				case "Page.getFrameTree":
					close(frameStarted)
					<-releaseFrame
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
						"frameTree": map[string]any{"frame": map[string]any{"id": "F-RACE"}},
					}})
				case "Target.detachFromTarget":
					detaches.Add(1)
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
				default:
					_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
				}
			}
		}))
		defer srv.Close()

		client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		tracker := newPageTracker(client, false, nil, nil)
		errCh := make(chan error, 1)
		go func() { errCh <- tracker.Attach(context.Background(), "T-RACE") }()

		<-frameStarted
		tracker.Forget("T-RACE")
		close(releaseFrame)

		if err := <-errCh; err == nil {
			t.Fatal("Attach should fail when Forget raced mid-attach")
		}
		if _, ok := tracker.Session("T-RACE"); ok {
			t.Fatal("forgotten target session resurrected")
		}
		if tracker.IsReady("T-RACE") {
			t.Fatal("forgotten target ready flag resurrected")
		}
		if tracker.mainFrameOf("T-RACE") != "" {
			t.Fatal("forgotten target mainFrame resurrected")
		}
		if detaches.Load() == 0 {
			t.Fatal("forgotten target session was not detached")
		}
	})
}

type fakeSyncProcess struct {
	pid       int
	createdAt int64
}

func (p *fakeSyncProcess) PID() int                            { return p.pid }
func (p *fakeSyncProcess) CreatedAt() int64                    { return p.createdAt }
func (p *fakeSyncProcess) Exited() <-chan struct{}             { return nil }
func (p *fakeSyncProcess) ExitCode() int                       { return -1 }
func (p *fakeSyncProcess) CloseGracefully(time.Duration) error { return nil }
func (p *fakeSyncProcess) Close() error                        { return nil }

// TestPR2D_ImmutableFollowerIdentity_DetectsRestart verifies D5-P1-1:
// when a follower restarts with a new PID/CreatedAt, ResumeSync and mirrorOnce
// check w.identity (connect-time snapshot) instead of tautologically re-fetching
// syncRuntimeInfo(w.id).
func TestPR2D_ImmutableFollowerIdentity_DetectsRestart(t *testing.T) {
	instances, _ := testInstanceService(t)
	instances.rtMu.Lock()
	instances.procs["m1"] = &procWatch{proc: &fakeSyncProcess{pid: 1000, createdAt: 100}}
	instances.procs["f1"] = &procWatch{proc: &fakeSyncProcess{pid: 2000, createdAt: 200}}
	instances.rtMu.Unlock()

	svc := NewSyncService(instances)
	w := newFollowerWorker("f1", nil, nil)
	w.identity = SyncRuntimeInfo{
		InstanceID:      "f1",
		Running:         true,
		Verified:        true,
		PID:             2000,
		ProcessCreateAt: 200,
	}
	sess := &syncSession{
		id:       "s-ident",
		masterID: "m1",
		master: SyncRuntimeInfo{
			InstanceID:      "m1",
			Running:         true,
			Verified:        true,
			PID:             1000,
			ProcessCreateAt: 100,
		},
		phase:         syncRunning,
		manualPaused:  true,
		systemPauses:  map[string]bool{},
		dialogs:       map[string]struct{}{},
		followers:     map[string]*followerWorker{},
		followerHWNDs: map[string]followerWinRef{"f1": {hwnd: 500, pid: 2000, createdAt: 200}},
		masterHWND:    400,
	}
	sess.addFollowerIfLive("f1", w)
	svc.sess = sess

	// Simulate follower crashing and restarting with a DIFFERENT PID/CreatedAt.
	instances.rtMu.Lock()
	instances.procs["f1"] = &procWatch{proc: &fakeSyncProcess{pid: 3000, createdAt: 300}}
	instances.rtMu.Unlock()

	// ResumeSync must check w.identity (PID 2000) against procs["f1"] (PID 3000) and fail w.
	if _, err := svc.ResumeSync("op-res"); err != nil {
		t.Fatalf("ResumeSync: %v", err)
	}
	if !w.isFailed() {
		t.Fatal("ResumeSync failed to detect restarted follower identity mismatch")
	}
}

// TestPR2D_AuthoritativeInputLedger verifies D5-P1-2, D5-P2-7, and NEW-3:
//   - Composing keyup for an already-held key still dispatches keyUp with real Key/VK and clears ledger;
//   - Failed CDP keyUp retains key in ledger until confirmed;
//   - releaseTargetInputs sends actual Key + last (x, y) + ClickCount=1;
//   - pointercancel releases held buttons at scaled (x, y) with ClickCount=1.
func TestPR2D_AuthoritativeInputLedger(t *testing.T) {
	type capturedInput struct {
		Method     string
		Type       string
		Key        string
		Code       string
		VK         int
		X          float64
		Y          float64
		Button     string
		ClickCount int
	}
	var (
		mu          sync.Mutex
		captured    []capturedInput
		failKeyUp   atomic.Bool
		failMouseUp atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			switch req.Method {
			case "Input.dispatchKeyEvent":
				var p struct {
					Type string `json:"type"`
					Key  string `json:"key"`
					Code string `json:"code"`
					VK   int    `json:"windowsVirtualKeyCode"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if p.Type == "keyUp" && failKeyUp.Load() {
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"id": req.ID, "error": map[string]any{"code": -1, "message": "transient error"},
					})
					continue
				}
				mu.Lock()
				captured = append(captured, capturedInput{Method: req.Method, Type: p.Type, Key: p.Key, Code: p.Code, VK: p.VK})
				mu.Unlock()
			case "Input.dispatchMouseEvent":
				var p struct {
					Type       string  `json:"type"`
					X          float64 `json:"x"`
					Y          float64 `json:"y"`
					Button     string  `json:"button"`
					ClickCount int     `json:"clickCount"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if p.Type == "mouseReleased" && failMouseUp.Load() {
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"id": req.ID, "error": map[string]any{"code": -1, "message": "transient error"},
					})
					continue
				}
				mu.Lock()
				captured = append(captured, capturedInput{
					Method: req.Method, Type: p.Type, X: p.X, Y: p.Y, Button: p.Button, ClickCount: p.ClickCount,
				})
				mu.Unlock()
			}
			_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
		}
	}))
	defer srv.Close()

	client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	w := newFollowerWorker("f1", client, nil)
	w.pairWith("M1", "FT-1")
	w.track.mu.Lock()
	w.track.sessions["FT-1"] = "S1"
	w.track.bySession["S1"] = "FT-1"
	w.track.mu.Unlock()
	w.setViewports(1000, 1000, 500, 500) // 0.5x scale

	ctx := context.Background()

	// 1. IME composing keyup for an already-held ShiftLeft (D5-P1-2)
	w.dispatchInput(ctx, PageEvent{Kind: "keydown", Source: "M1", Key: "Shift", Code: "ShiftLeft", Composing: false})
	w.dispatchInput(ctx, PageEvent{Kind: "keyup", Source: "M1", Key: "Process", Code: "ShiftLeft", Composing: true})
	mu.Lock()
	if len(captured) != 2 || captured[1].Type != "keyUp" || captured[1].Code != "ShiftLeft" || captured[1].Key != "Shift" || captured[1].VK != 0x10 {
		t.Fatalf("composing keyup for held key failed: %+v", captured)
	}
	captured = nil
	mu.Unlock()

	// 2. Failed CDP keyUp & mouseReleased must NOT clear w.inputs[ft] (NEW-3)
	w.dispatchInput(ctx, PageEvent{Kind: "keydown", Source: "M1", Key: "a", Code: "KeyA"})
	w.dispatchInput(ctx, PageEvent{Kind: "pointerdown", Source: "M1", X: 200, Y: 400, Button: 0, Buttons: 1})
	w.dispatchInput(ctx, PageEvent{Kind: "pointermove", Source: "M1", X: 300, Y: 600, Button: 0, Buttons: 1})
	failKeyUp.Store(true)
	failMouseUp.Store(true)
	w.dispatchInput(ctx, PageEvent{Kind: "keyup", Source: "M1", Key: "a", Code: "KeyA"})
	w.dispatchInput(ctx, PageEvent{Kind: "pointerup", Source: "M1", X: 300, Y: 600, Button: 0, Buttons: 0})

	w.mu.Lock()
	st := w.inputs["FT-1"]
	stillHasKey := st != nil && st.keys["KeyA"].key == "a"
	stillHasBtn := st != nil && (st.buttons&1) != 0
	w.mu.Unlock()
	if !stillHasKey || !stillHasBtn {
		t.Fatalf("failed CDP release prematurely cleared ledger: key=%v btn=%v", stillHasKey, stillHasBtn)
	}

	// 3. releaseTargetInputs sends actual Key + last scaled (x, y)=(150, 300) + ClickCount=1
	failKeyUp.Store(false)
	failMouseUp.Store(false)
	mu.Lock()
	captured = nil
	mu.Unlock()
	w.releaseTargetInputs(ctx, "FT-1")

	mu.Lock()
	var gotKeyUp, gotMouseUp bool
	for _, c := range captured {
		if c.Type == "keyUp" && c.Code == "KeyA" && c.Key == "a" && c.VK == int('A') {
			gotKeyUp = true
		}
		if c.Type == "mouseReleased" && c.Button == "left" && c.X == 150 && c.Y == 300 && c.ClickCount == 1 {
			gotMouseUp = true
		}
	}
	mu.Unlock()
	if !gotKeyUp || !gotMouseUp {
		t.Fatalf("releaseTargetInputs missing Key or last (x,y)/ClickCount=1: %+v", captured)
	}
	w.mu.Lock()
	if len(w.inputs) != 0 {
		w.mu.Unlock()
		t.Fatalf("expected empty inputs after confirmed release, got %+v", w.inputs)
	}
	w.mu.Unlock()

	// 4. pointercancel releases held button at scaled (x, y) with ClickCount=1 (D5-P2-7)
	w.dispatchInput(ctx, PageEvent{Kind: "pointerdown", Source: "M1", X: 100, Y: 200, Button: 0, Buttons: 1})
	mu.Lock()
	captured = nil
	mu.Unlock()
	w.dispatchInput(ctx, PageEvent{Kind: "pointercancel", Source: "M1", X: 400, Y: 500, Button: -1, Buttons: 0})
	mu.Lock()
	if len(captured) != 1 || captured[0].Type != "mouseReleased" || captured[0].Button != "left" || captured[0].X != 200 || captured[0].Y != 250 || captured[0].ClickCount != 1 {
		mu.Unlock()
		t.Fatalf("pointercancel release mismatch: %+v", captured)
	}
	mu.Unlock()
	w.mu.Lock()
	if len(w.inputs) != 0 {
		w.mu.Unlock()
		t.Fatalf("pointercancel left held inputs: %+v", w.inputs)
	}
	w.mu.Unlock()
}

// TestPR2D_FollowerTargetDestroyed_CleansMappingAndInputs verifies D5-P1-3:
// Target.targetDestroyed on a follower removes the reverse mt->ft mapping and
// deletes w.inputs[ft], allowing subsequent offers to recreate cleanly.
func TestPR2D_FollowerTargetDestroyed_CleansMappingAndInputs(t *testing.T) {
	evCh := make(chan map[string]any, 4)
	var creates atomic.Int64
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"webSocketDebuggerUrl": "ws://" + srv.Listener.Addr().String() + "/devtools/browser/follower",
		})
	})
	mux.HandleFunc("/devtools/browser/follower", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		go func() {
			for {
				select {
				case <-r.Context().Done():
					return
				case ev := <-evCh:
					_ = wsjson.Write(r.Context(), conn, ev)
				}
			}
		}()
		for {
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			switch req.Method {
			case "Target.getTargets":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"targetInfos": []any{map[string]any{"targetId": "FT-1", "type": "page", "url": "https://a.test/"}},
				}})
			case "Target.createTarget":
				n := creates.Add(1)
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"targetId": fmt.Sprintf("FT-NEW-%d", n)}})
			case "Target.attachToTarget":
				var p struct {
					TargetID string `json:"targetId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "S-" + p.TargetID}})
			case "Page.getFrameTree":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"frameTree": map[string]any{"frame": map[string]any{"id": "F1"}},
				}})
			default:
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			}
		}
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	// Wire through startFollower using a real fake CDP port via InstanceService.
	instances, cfg := testInstanceService(t)
	inst, err := instances.CreateInstance("", CreateInstanceInput{Name: "F1", BrowserID: testBrowserID(t, cfg)})
	if err != nil {
		t.Fatal(err)
	}
	port := serverPort(t, srv)
	ctx := context.Background()
	if err := instances.store.SetInstanceStatus(ctx, inst.ID, model.StatusRunning); err != nil {
		t.Fatal(err)
	}
	if err := instances.store.UpsertInstanceRuntime(ctx, model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              4242,
		ProcessCreatedAt: 99999,
		Platform:         "windows",
		ExecutablePath:   "chrome.exe",
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	instances.rtMu.Lock()
	instances.procs[inst.ID] = &procWatch{
		proc:    &fakeSyncProcess{pid: 4242, createdAt: 99999},
		cdpPort: port,
	}
	instances.rtMu.Unlock()

	svc := NewSyncService(instances)
	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	sess := &syncSession{
		id:           "s-fdest",
		ctx:          sessCtx,
		cancel:       sessCancel,
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{},
	}
	w, reason := svc.startFollower(sess, inst.ID, []pageTargetInfo{{ID: "M1", URL: "https://a.test/"}}, "M1")
	if w == nil {
		t.Fatalf("startFollower failed: %s", reason)
	}
	defer w.close()

	w.recordKey("FT-1", "a", "KeyA", int('A'), true)
	if ft, ok := w.mappedTarget("M1"); !ok || ft != "FT-1" {
		t.Fatalf("expected M1 -> FT-1, got (%q, %v)", ft, ok)
	}

	evCh <- map[string]any{
		"method": "Target.targetDestroyed",
		"params": map[string]any{"targetId": "FT-1"},
	}
	waitFor(t, "follower targetDestroyed removes mapping and inputs", func() bool {
		_, mapped := w.mappedTarget("M1")
		w.mu.Lock()
		_, hasInputs := w.inputs["FT-1"]
		w.mu.Unlock()
		return !mapped && !hasInputs
	})

	// Subsequent ensureTarget cleanly creates a replacement tab instead of returning dead FT-1.
	newFT, err := w.ensureTarget(ctx, "M1", "https://a.test/")
	if err != nil || newFT != "FT-NEW-1" {
		t.Fatalf("recreate after targetDestroyed = (%q, %v), want FT-NEW-1", newFT, err)
	}
}

// TestPR2D_ReconcileEmptyURLTarget_ResolvesOnInfoChanged verifies D5-P1-5:
// reconcileMasterTargets records empty-URL targets so subsequent
// Target.targetInfoChanged resolves the URL and creates the follower tab.
func TestPR2D_ReconcileEmptyURLTarget_ResolvesOnInfoChanged(t *testing.T) {
	evCh := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		go func() {
			for {
				select {
				case <-r.Context().Done():
					return
				case ev := <-evCh:
					_ = wsjson.Write(r.Context(), conn, ev)
				}
			}
		}()
		for {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			switch req.Method {
			case "Target.getTargets":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"targetInfos": []any{map[string]any{"targetId": "M-EMPTY", "type": "page", "url": ""}},
				}})
			case "Target.attachToTarget":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "S-EMPTY"}})
			case "Page.getFrameTree":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"frameTree": map[string]any{"frame": map[string]any{"id": "F-EMPTY"}},
				}})
			case "Page.createIsolatedWorld":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"executionContextId": 5}})
			default:
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			}
		}
	}))
	defer srv.Close()

	masterClient, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer masterClient.Close()

	fb := newFakeBrowserCDP(t)
	followerClient := dialFake(t, fb)
	w := newFollowerWorker("f1", followerClient, nil)

	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()
	sess := &syncSession{
		id:           "s-reconcile",
		ctx:          sessCtx,
		cancel:       sessCancel,
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{},
		targetURLs:   map[string]string{},
		masterClient: masterClient,
		masterTrack:  newPageTracker(masterClient, true, nil, nil),
	}
	sess.addFollowerIfLive("f1", w)
	w.start(sessCtx)
	defer w.close()

	svc := NewSyncService(nil)
	svc.wireMaster(sess)
	svc.reconcileMasterTargets(sess)

	if !sess.hasTargetURL("M-EMPTY") {
		t.Fatal("reconcileMasterTargets failed to record empty-URL target")
	}

	evCh <- map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{"targetId": "M-EMPTY", "type": "page", "url": "https://resolved.example/"},
		},
	}
	waitFor(t, "follower tab created after URL resolved", func() bool {
		return fb.creates.Load() == 1
	})
	if got := fb.createdURL(0); got != "https://resolved.example/" {
		t.Fatalf("created URL = %q, want https://resolved.example/", got)
	}
}

// TestPR2D_CloseMappedTarget_ChecksErrorAndSuccessFlag verifies D5-P2-5:
// closeMappedTarget keeps mapping & tracker on CDP error or {"success":false},
// and drops them only on {"success":true}.
func TestPR2D_CloseMappedTarget_ChecksErrorAndSuccessFlag(t *testing.T) {
	var mode atomic.Int32 // 0 = error, 1 = success:false, 2 = success:true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			if req.Method == "Target.closeTarget" {
				switch mode.Load() {
				case 0:
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"id": req.ID, "error": map[string]any{"code": -1, "message": "close failed"},
					})
				case 1:
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"id": req.ID, "result": map[string]any{"success": false},
					})
				default:
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"id": req.ID, "result": map[string]any{"success": true},
					})
				}
				continue
			}
			_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
		}
	}))
	defer srv.Close()

	client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	w := newFollowerWorker("f1", client, nil)
	w.pairWith("M1", "FT-1")
	w.track.mu.Lock()
	w.track.sessions["FT-1"] = "S-1"
	w.track.bySession["S-1"] = "FT-1"
	w.track.mu.Unlock()

	ctx := context.Background()
	// Mode 0: CDP error -> keep mapping and session.
	mode.Store(0)
	w.closeMappedTarget(ctx, "M1")
	if _, ok := w.mappedTarget("M1"); !ok {
		t.Fatal("mapping dropped on Target.closeTarget CDP error")
	}
	if _, ok := w.track.Session("FT-1"); !ok {
		t.Fatal("tracker session forgotten on Target.closeTarget CDP error")
	}

	// Mode 1: {"success": false} (beforeunload refusal) -> keep mapping and session.
	mode.Store(1)
	w.closeMappedTarget(ctx, "M1")
	if _, ok := w.mappedTarget("M1"); !ok {
		t.Fatal("mapping dropped when Target.closeTarget returned success=false")
	}
	if _, ok := w.track.Session("FT-1"); !ok {
		t.Fatal("tracker session forgotten when Target.closeTarget returned success=false")
	}

	// Mode 2: {"success": true} -> drop mapping and session.
	mode.Store(2)
	w.closeMappedTarget(ctx, "M1")
	if _, ok := w.mappedTarget("M1"); ok {
		t.Fatal("mapping retained after Target.closeTarget returned success=true")
	}
	if _, ok := w.track.Session("FT-1"); ok {
		t.Fatal("tracker session retained after Target.closeTarget returned success=true")
	}
}

// TestPR2D_DispatchPauseLinearization verifies D5-P2-2: concurrent dispatch and
// PauseSync are strictly linearized so zero events survive in follower queues
// after PauseSync returns.
func TestPR2D_DispatchPauseLinearization(t *testing.T) {
	instances, _ := testInstanceService(t)
	svc := NewSyncService(instances)
	for round := 0; round < 50; round++ {
		w := newFollowerWorker("f1", nil, nil)
		sess := &syncSession{
			id:           fmt.Sprintf("lin-%d", round),
			phase:        syncRunning,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
			followers:    map[string]*followerWorker{},
		}
		sess.addFollowerIfLive("f1", w)
		svc.sess = sess

		stop := make(chan struct{})
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						sess.dispatch(PageEvent{Kind: "keydown", Source: "M1", Code: "KeyA"})
					}
				}
			}()
		}
		time.Sleep(time.Millisecond)
		if _, err := svc.PauseSync(""); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("PauseSync: %v", err)
		}
		// Immediately after PauseSync returns (while dispatchers are still running!),
		// the follower queue MUST be strictly empty.
		if qlen := w.queue.len(); qlen != 0 {
			close(stop)
			wg.Wait()
			t.Fatalf("round %d: found %d leaked events in follower queue after PauseSync", round, qlen)
		}
		close(stop)
		wg.Wait()
		if qlen := w.queue.len(); qlen != 0 {
			t.Fatalf("round %d: post-pause dispatch leaked %d events", round, qlen)
		}
	}

	// Active dispatchLoop epoch-fence check: a pre-pause event popped before
	// PauseSync must be dropped by the monotonic epoch fence instead of dispatching.
	loopWorker := newFollowerWorker("f-loop", nil, nil)
	loopCtx, loopCancel := context.WithCancel(context.Background())
	defer loopCancel()
	loopSess := &syncSession{
		id:           "lin-active-loop",
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{},
	}
	loopSess.addFollowerIfLive("f-loop", loopWorker)
	svc.sess = loopSess
	go loopWorker.dispatchLoop(loopCtx)
	loopSess.dispatch(PageEvent{Kind: "keydown", Source: "M1", Code: "KeyA"})
	if _, err := svc.PauseSync(""); err != nil {
		t.Fatalf("PauseSync active loop: %v", err)
	}
	if !loopWorker.isStaleEvent(PageEvent{Kind: "keydown", Source: "M1", Code: "KeyA", Epoch: 1}) {
		t.Fatal("expected epoch-1 event to be fenced as stale after PauseSync")
	}
	close(loopWorker.stopCh)
	<-loopWorker.loopDone
}

// TestPR2D_EnsureTargetError_PropagatesToWorkerFailure verifies NEW-4:
// w.dispatch does not silently swallow ensureTarget failures.
func TestPR2D_EnsureTargetError_PropagatesToWorkerFailure(t *testing.T) {
	fb := newFakeBrowserCDP(t)
	fb.fail = true
	client := dialFake(t, fb)
	failedCh := make(chan string, 1)
	w := newFollowerWorker("f1", client, func(id, reason string) {
		select {
		case failedCh <- reason:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.start(ctx)
	defer w.close()

	w.enqueue(PageEvent{Kind: "targetcreated", Source: "M-FAIL", Text: "https://fail.example/"})
	select {
	case reason := <-failedCh:
		if reason == "" {
			t.Fatal("expected non-empty failure reason")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ensureTarget error was silently swallowed instead of failing follower")
	}
	if !w.isFailed() {
		t.Fatal("expected follower to be marked failed on ensureTarget error")
	}
}

// TestPR2D_NonDestructiveWindowMirrorAndRecycledHWND verifies D5-P1-6 and NEW-6.
func TestPR2D_NonDestructiveWindowMirrorAndRecycledHWND(t *testing.T) {
	t.Run("mirrorOnce_preserves_tiled_origin_and_NormalRect", func(t *testing.T) {
		const showMax int32 = 3
		instances, _ := testInstanceService(t)
		instances.rtMu.Lock()
		instances.procs["m"] = &procWatch{proc: &fakeSyncProcess{pid: 100, createdAt: 10}}
		instances.procs["f"] = &procWatch{proc: &fakeSyncProcess{pid: 200, createdAt: 20}}
		instances.rtMu.Unlock()

		masterPl := winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 0, Y: 0, Width: 960, Height: 1080}}
		masterScr := winmgr.Rect{X: 0, Y: 0, Width: 960, Height: 1080}
		followerPl := winmgr.Placement{
			ShowCmd:     winmgr.ShowNormal,
			NormalRect:  winmgr.Rect{X: 960, Y: 0, Width: 960, Height: 1080},
			MinPosition: winmgr.Point{X: -1, Y: -1},
			MaxPosition: winmgr.Point{X: -8, Y: -8},
			Flags:       2,
		}
		followerScr := winmgr.Rect{X: 960, Y: 0, Width: 960, Height: 1080}

		var appliedRects []winmgr.Rect
		var appliedPlacements []winmgr.Placement
		svc := NewSyncService(instances)
		svc.windowOwnerPID = func(hwnd uintptr) int {
			if hwnd == 1 {
				return 100
			}
			return 200
		}
		svc.getWindowGeometry = func(hwnd uintptr) (winmgr.Placement, winmgr.Rect, error) {
			if hwnd == 1 {
				return masterPl, masterScr, nil
			}
			return followerPl, followerScr, nil
		}
		svc.setWindowRect = func(_ uintptr, r winmgr.Rect) error {
			appliedRects = append(appliedRects, r)
			followerScr = r
			return nil
		}
		svc.setWindowPlacement = func(_ uintptr, p winmgr.Placement) error {
			appliedPlacements = append(appliedPlacements, p)
			followerPl = p
			return nil
		}

		w := newFollowerWorker("f", nil, nil)
		w.identity = SyncRuntimeInfo{InstanceID: "f", Running: true, Verified: true, PID: 200, ProcessCreateAt: 20}
		initMasterPl, initMasterScr := masterPl, masterScr
		sess := &syncSession{
			id:            "s-win",
			masterID:      "m",
			master:        SyncRuntimeInfo{InstanceID: "m", Running: true, Verified: true, PID: 100, ProcessCreateAt: 10},
			phase:         syncRunning,
			systemPauses:  map[string]bool{},
			dialogs:       map[string]struct{}{},
			followers:     map[string]*followerWorker{},
			masterHWND:    1,
			followerHWNDs: map[string]followerWinRef{"f": {hwnd: 2, pid: 200, createdAt: 20}},
			lastMasterPl:  &initMasterPl,
			lastMasterScr: &initMasterScr,
		}
		sess.addFollowerIfLive("f", w)

		// 1. Master dragged 30px right (same size) -> follower MUST NOT move/stack on master!
		masterScr = winmgr.Rect{X: 30, Y: 0, Width: 960, Height: 1080}
		svc.mirrorOnce(sess)
		if len(appliedRects) != 0 || len(appliedPlacements) != 0 {
			t.Fatalf("move-only master clobbered tiled follower: rects=%+v placements=%+v", appliedRects, appliedPlacements)
		}

		// 2. Master resized to 800x900 -> follower resizes to 800x900 keeping X=960, Y=0!
		masterScr = winmgr.Rect{X: 30, Y: 0, Width: 800, Height: 900}
		svc.mirrorOnce(sess)
		if len(appliedRects) != 1 || appliedRects[0] != (winmgr.Rect{X: 960, Y: 0, Width: 800, Height: 900}) {
			t.Fatalf("resize mirror = %+v, want (960,0,800,900)", appliedRects)
		}

		// 3. Master maximizes -> follower gets ShowCmd=3 keeping its OWN NormalRect/Min/Max/Flags!
		masterPl = winmgr.Placement{ShowCmd: showMax, NormalRect: winmgr.Rect{X: 30, Y: 0, Width: 800, Height: 900}}
		svc.mirrorOnce(sess)
		if len(appliedPlacements) != 1 || appliedPlacements[0].ShowCmd != showMax ||
			appliedPlacements[0].NormalRect != (winmgr.Rect{X: 960, Y: 0, Width: 960, Height: 1080}) ||
			appliedPlacements[0].Flags != 2 {
			t.Fatalf("maximize mirror clobbered follower placement: %+v", appliedPlacements)
		}

		// 4. Stale/recycled follower HWND (PID/CreatedAt mismatch) is skipped!
		sess.mu.Lock()
		sess.followerHWNDs["f"] = followerWinRef{hwnd: 2, pid: 999, createdAt: 99}
		sess.mu.Unlock()
		appliedPlacements = nil
		masterPl = winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 30, Y: 0, Width: 800, Height: 900}}
		svc.mirrorOnce(sess)
		if len(appliedPlacements) != 0 {
			t.Fatalf("recycled follower HWND ref was mirrored: %+v", appliedPlacements)
		}
	})

	t.Run("recycled_HWND_replaces_stale_savedPlacement", func(t *testing.T) {
		stalePl := winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 1, Y: 1, Width: 100, Height: 100}}
		freshPl := winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 500, Y: 200, Width: 700, Height: 500}}
		svc := &SyncService{
			savedPlacements: map[uintptr]savedWindow{
				777: {InstanceID: "old-inst", PID: 111, CreatedAt: 1, Placement: stalePl},
			},
			setWindowRect: func(uintptr, winmgr.Rect) error { return nil },
		}
		wins := []arrangeWinRef{{hwnd: 777, current: freshPl, screen: freshPl.NormalRect}}
		pending := map[uintptr]savedWindow{
			777: {InstanceID: "new-inst", PID: 222, CreatedAt: 2, Placement: freshPl},
		}
		if err := svc.applyArrangePlan(wins, []winmgr.Rect{{X: 0, Y: 0, Width: 960, Height: 1080}}, pending); err != nil {
			t.Fatalf("applyArrangePlan: %v", err)
		}
		got := svc.savedPlacements[777]
		if got.PID != 222 || got.CreatedAt != 2 || got.Placement != freshPl {
			t.Fatalf("recycled HWND kept stale savedPlacement: got %+v, want PID=222 freshPl", got)
		}
	})
}

// TestPR2D_RefreshActiveSingleFlight_ZeroAllocDispatch_ParallelTeardown verifies D5-P2-6 and NEW-8.
func TestPR2D_RefreshActiveSingleFlight_ZeroAllocDispatch_ParallelTeardown(t *testing.T) {
	t.Run("refreshActive_single_flight", func(t *testing.T) {
		var inFlight, maxConcurrent atomic.Int64
		gate := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			for {
				var req struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if err := wsjson.Read(r.Context(), conn, &req); err != nil {
					return
				}
				if req.Method == "Page.getLayoutMetrics" {
					cur := inFlight.Add(1)
					for {
						prev := maxConcurrent.Load()
						if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
							break
						}
					}
					<-gate
					inFlight.Add(-1)
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"id":     req.ID,
						"result": map[string]any{"layoutViewport": map[string]any{"clientWidth": 1000, "clientHeight": 800}},
					})
					continue
				}
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			}
		}))
		defer srv.Close()

		client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()

		track := newPageTracker(client, true, nil, nil)
		track.mu.Lock()
		track.sessions["T1"] = "S1"
		track.sessions["T2"] = "S2"
		track.sessions["T3"] = "S3"
		track.mu.Unlock()

		sessCtx, sessCancel := context.WithCancel(context.Background())
		defer sessCancel()
		sess := &syncSession{
			id:           "s-sf",
			ctx:          sessCtx,
			cancel:       sessCancel,
			phase:        syncRunning,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
			followers:    map[string]*followerWorker{},
			masterClient: client,
			masterTrack:  track,
		}
		for _, tid := range []string{"T1", "T2", "T3"} {
			track.mu.Lock()
			track.visible = map[string]bool{tid: true}
			track.visibleGen++
			track.mu.Unlock()
			sess.refreshActive()
		}
		waitFor(t, "first viewport refresh entered", func() bool { return inFlight.Load() >= 1 })
		close(gate)
		waitFor(t, "viewport refresh settled", func() bool { return !sess.viewportRefreshing.Load() })
		if got := maxConcurrent.Load(); got != 1 {
			t.Fatalf("refreshActive spawned %d concurrent refreshViewports goroutines, want 1", got)
		}
	})

	t.Run("dispatch_zero_alloc_hot_path", func(t *testing.T) {
		sess := &syncSession{
			id:           "s-zero-alloc",
			phase:        syncRunning,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
			followers:    map[string]*followerWorker{},
		}
		w1 := newFollowerWorker("f1", nil, nil)
		w2 := newFollowerWorker("f2", nil, nil)
		sess.addFollowerIfLive("f1", w1)
		sess.addFollowerIfLive("f2", w2)

		ev := PageEvent{Kind: "pointermove", Source: "M1", X: 120, Y: 240}
		allocs := testing.AllocsPerRun(200, func() {
			sess.dispatch(ev)
		})
		if allocs != 0 {
			t.Fatalf("sess.dispatch allocated %.2f allocs/op, want 0", allocs)
		}
	})

	t.Run("teardown_closes_followers_in_parallel", func(t *testing.T) {
		var inClose, maxInClose atomic.Int64
		release := make(chan struct{})
		svc := NewSyncService(nil)
		sessCtx, sessCancel := context.WithCancel(context.Background())
		sess := &syncSession{
			id:           "s-par-close",
			ctx:          sessCtx,
			cancel:       sessCancel,
			phase:        syncRunning,
			systemPauses: map[string]bool{},
			dialogs:      map[string]struct{}{},
			followers:    map[string]*followerWorker{},
		}
		for i := 0; i < 3; i++ {
			f := newFakeBrowserCDP(t)
			w := newFollowerWorker(fmt.Sprintf("f%d", i), dialFake(t, f), nil)
			w.started = true
			go func(worker *followerWorker) {
				<-worker.stopCh
				cur := inClose.Add(1)
				for {
					prev := maxInClose.Load()
					if cur <= prev || maxInClose.CompareAndSwap(prev, cur) {
						break
					}
				}
				<-release
				inClose.Add(-1)
				close(worker.loopDone)
			}(w)
			sess.addFollowerIfLive(w.id, w)
		}
		svc.sess = sess

		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.teardown(sess, "stop")
		}()
		waitFor(t, "all 3 follower closes running concurrently", func() bool {
			return maxInClose.Load() == 3
		})
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("teardown did not finish after releasing parallel follower closes")
		}
	})
}

// TestPR2D_StartSync_MasterIdentityBeforePublishAndWiredBeforeDiscover verifies
// NEW-2 (sess.master populated before s.sess publish -> no race with concurrent
// ResumeSync) and NEW-4 (wireMaster registered before Target.setDiscoverTargets ->
// synchronous targetCreated event during discover is captured).
func TestPR2D_StartSync_MasterIdentityBeforePublishAndWiredBeforeDiscover(t *testing.T) {
	var masterSrv *httptest.Server
	masterMux := http.NewServeMux()
	masterMux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"webSocketDebuggerUrl": "ws://" + masterSrv.Listener.Addr().String() + "/devtools/browser/master",
		})
	})
	masterMux.HandleFunc("/devtools/browser/master", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID        int64           `json:"id"`
				Method    string          `json:"method"`
				SessionID string          `json:"sessionId"`
				Params    json.RawMessage `json:"params"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			switch req.Method {
			case "Target.setDiscoverTargets":
				// Emit targetCreated immediately upon setDiscoverTargets; only a
				// pre-registered wireMaster handler can observe this event.
				_ = wsjson.Write(r.Context(), conn, map[string]any{
					"method": "Target.targetCreated",
					"params": map[string]any{
						"targetInfo": map[string]any{"targetId": "M-EARLY", "type": "page", "url": ""},
					},
				})
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			case "Target.getTargets":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"targetInfos": []any{map[string]any{"targetId": "M-INIT", "type": "page", "url": "https://init.test/"}},
				}})
			case "Target.attachToTarget":
				var p struct {
					TargetID string `json:"targetId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"sessionId": "S-" + p.TargetID}})
			case "Page.getFrameTree":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"frameTree": map[string]any{"frame": map[string]any{"id": "F-" + req.SessionID}},
				}})
			case "Page.createIsolatedWorld":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{"executionContextId": 11}})
			case "Runtime.evaluate":
				if req.SessionID == "S-M-INIT" {
					_ = wsjson.Write(r.Context(), conn, map[string]any{
						"method":    "Runtime.bindingCalled",
						"sessionId": req.SessionID,
						"params": map[string]any{
							"name":               capture.BindingName,
							"executionContextId": 11,
							"payload":            `{"kind":"visibility","visible":true}`,
						},
					})
				}
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			case "Page.getLayoutMetrics":
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{
					"layoutViewport": map[string]any{"clientWidth": 1200, "clientHeight": 800},
				}})
			default:
				_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
			}
		}
	})
	masterSrv = httptest.NewServer(masterMux)
	defer masterSrv.Close()

	followerCDP := newFakeBrowserCDP(t)
	followerCDP.targets = []fakeTargetInfo{{ID: "F-INIT", Type: "page", URL: "https://init.test/"}}

	instances, cfg := testInstanceService(t)
	bid := testBrowserID(t, cfg)
	mInst, err := instances.CreateInstance("", CreateInstanceInput{Name: "Master", BrowserID: bid})
	if err != nil {
		t.Fatal(err)
	}
	fInst, err := instances.CreateInstance("", CreateInstanceInput{Name: "Follower", BrowserID: bid})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, spec := range []struct {
		inst model.Instance
		pid  int
		cat  int64
		port int
	}{
		{mInst, 5001, 11111, serverPort(t, masterSrv)},
		{fInst, 5002, 22222, followerCDP.port},
	} {
		if err := instances.store.SetInstanceStatus(ctx, spec.inst.ID, model.StatusRunning); err != nil {
			t.Fatal(err)
		}
		if err := instances.store.UpsertInstanceRuntime(ctx, model.InstanceRuntime{
			InstanceID:       spec.inst.ID,
			PID:              spec.pid,
			ProcessCreatedAt: spec.cat,
			Platform:         "windows",
			ExecutablePath:   "chrome.exe",
			UserDataDir:      spec.inst.UserDataDir,
			StartedAt:        time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		instances.rtMu.Lock()
		instances.procs[spec.inst.ID] = &procWatch{
			proc:    &fakeSyncProcess{pid: spec.pid, createdAt: spec.cat},
			cdpPort: spec.port,
		}
		instances.rtMu.Unlock()
	}

	svc := NewSyncService(instances)
	stopRacer := make(chan struct{})
	var racerWG sync.WaitGroup
	racerWG.Add(1)
	go func() {
		defer racerWG.Done()
		for {
			select {
			case <-stopRacer:
				return
			default:
				_, _ = svc.ResumeSync("")
			}
		}
	}()

	view, err := svc.StartSync("", mInst.ID, []string{fInst.ID})
	close(stopRacer)
	racerWG.Wait()
	if err != nil {
		t.Fatalf("StartSync failed (concurrent ResumeSync may have aborted startup): %v", err)
	}
	defer svc.StopSync("")
	if view.PhaseCode != syncRunning {
		t.Fatalf("PhaseCode = %q, want %q", view.PhaseCode, syncRunning)
	}
	sess := svc.current()
	if sess == nil {
		t.Fatal("expected active session")
	}
	waitFor(t, "early targetCreated during setDiscoverTargets recorded", func() bool {
		return sess.hasTargetURL("M-EARLY")
	})
}

func serverPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	addr := srv.Listener.Addr().String()
	idx := strings.LastIndex(addr, ":")
	if idx < 0 {
		t.Fatalf("bad addr %q", addr)
	}
	p := 0
	for _, ch := range addr[idx+1:] {
		p = p*10 + int(ch-'0')
	}
	return p
}

// TestSyncWorker_NavigateAndReloadPreserveMappingAndClearInputs verifies that
// in-place Page.navigate and Page.reload clear held input state on the follower
// target WITHOUT dropping the master->follower tab mapping, so subsequent
// clicks/keys/reloads keep syncing to the same tab.
func TestSyncWorker_NavigateAndReloadPreserveMappingAndClearInputs(t *testing.T) {
	var (
		mu      sync.Mutex
		methods []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			mu.Lock()
			methods = append(methods, req.Method)
			mu.Unlock()
			_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
		}
	}))
	defer srv.Close()

	client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	track := newPageTracker(client, false, nil, nil)
	track.mu.Lock()
	track.sessions["F1"] = "S1"
	track.bySession["S1"] = "F1"
	track.mu.Unlock()

	w := &followerWorker{
		id:      "f1",
		client:  client,
		track:   track,
		queue:   newSyncQueue(16),
		mapping: map[string]string{"M1": "F1"},
		inputs: map[string]*targetInputs{
			"F1": {
				keys:    map[string]heldKey{"KeyA": {key: "a", code: "KeyA", vk: 65}},
				buttons: 1,
			},
		},
	}

	ctx := context.Background()
	w.dispatch(ctx, PageEvent{Kind: "navigate", Source: "M1", Text: "https://example.com"})
	if ft, ok := w.mappedTarget("M1"); !ok || ft != "F1" {
		t.Fatalf("after navigate: mapping[M1] = (%q, %v), want (F1, true)", ft, ok)
	}
	w.mu.Lock()
	_, stillHeld := w.inputs["F1"]
	w.mu.Unlock()
	if stillHeld {
		t.Fatal("after navigate: expected follower inputs to be cleared")
	}

	// Re-seed held input and verify reload also clears inputs while preserving mapping.
	w.mu.Lock()
	w.inputs["F1"] = &targetInputs{keys: map[string]heldKey{"KeyB": {key: "b", code: "KeyB", vk: 66}}}
	w.mu.Unlock()

	w.dispatch(ctx, PageEvent{Kind: "reload", Source: "M1"})
	if ft, ok := w.mappedTarget("M1"); !ok || ft != "F1" {
		t.Fatalf("after reload: mapping[M1] = (%q, %v), want (F1, true)", ft, ok)
	}
	w.mu.Lock()
	_, stillHeld = w.inputs["F1"]
	w.mu.Unlock()
	if stillHeld {
		t.Fatal("after reload: expected follower inputs to be cleared")
	}

	// Follow-up input must still dispatch to F1 after navigate + reload.
	w.dispatch(ctx, PageEvent{Kind: "keydown", Source: "M1", Key: "x", Code: "KeyX"})
	mu.Lock()
	got := append([]string(nil), methods...)
	mu.Unlock()
	want := []string{"Page.navigate", "Page.reload", "Input.dispatchKeyEvent"}
	if len(got) != len(want) {
		t.Fatalf("CDP methods = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("CDP method[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}

// TestSyncWorker_CodelessKeyReleaseDoesNotLeakSyntheticCode verifies that
// releasing a held key stored under synthetic ledger key "key:<key>" passes
// hk.code ("") rather than "key:<key>" to Input.dispatchKeyEvent.
func TestSyncWorker_CodelessKeyReleaseDoesNotLeakSyntheticCode(t *testing.T) {
	var (
		mu     sync.Mutex
		params []keyEventParam
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			if req.Method == "Input.dispatchKeyEvent" {
				var p keyEventParam
				if err := json.Unmarshal(req.Params, &p); err == nil {
					mu.Lock()
					params = append(params, p)
					mu.Unlock()
				}
			}
			_ = wsjson.Write(r.Context(), conn, map[string]any{"id": req.ID, "result": map[string]any{}})
		}
	}))
	defer srv.Close()

	client, err := cdp.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	track := newPageTracker(client, false, nil, nil)
	track.mu.Lock()
	track.sessions["F1"] = "S1"
	track.bySession["S1"] = "F1"
	track.mu.Unlock()

	ledgerID := keyLedgerID("Enter", "")
	w := &followerWorker{
		id:      "f1",
		client:  client,
		track:   track,
		queue:   newSyncQueue(16),
		mapping: map[string]string{"M1": "F1"},
		inputs: map[string]*targetInputs{
			"F1": {
				keys: map[string]heldKey{
					ledgerID: {key: "Enter", code: "", vk: 13},
				},
			},
		},
	}

	w.releaseTargetInputs(context.Background(), "F1")

	mu.Lock()
	got := append([]keyEventParam(nil), params...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("dispatched keyUp count = %d, want 1 (%+v)", len(got), got)
	}
	if got[0].Code != "" || got[0].Key != "Enter" || got[0].WindowsVirtualKeyCode != 13 {
		t.Fatalf("dispatched keyUp = %+v, want Key=Enter Code=empty VK=13", got[0])
	}
	w.mu.Lock()
	_, remaining := w.inputs["F1"]
	w.mu.Unlock()
	if remaining {
		t.Fatal("expected w.inputs[F1] to be pruned after release")
	}
}
