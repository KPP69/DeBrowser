package cdp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestCloseReturnsImmediatelyOnHungPeer(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		<-release
		_ = conn.CloseNow()
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	start := time.Now()
	c.Close()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close() took %v on hung peer, want < 2s", elapsed)
	}
	select {
	case <-c.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("Done() did not close after Close()")
	}
	select {
	case <-c.EventsDrained():
	case <-time.After(3 * time.Second):
		t.Fatal("EventsDrained() did not close after Close()")
	}
}

func TestKeepalivePingTimeoutClosesHungPeer(t *testing.T) {
	origInterval, origTimeout := pingInterval, pingTimeout
	pingInterval = 40 * time.Millisecond
	pingTimeout = 80 * time.Millisecond
	t.Cleanup(func() {
		pingInterval = origInterval
		pingTimeout = origTimeout
	})

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		<-release
		_ = conn.CloseNow()
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("keepalive did not close hung connection within 5s")
	}
}

func TestCallWriteFailureTriggersShutdown(t *testing.T) {
	// 1. A cancelled or expired caller ctx must NOT tear down a healthy shared
	//    WebSocket connection (NEW-5).
	f := newFakeCDP(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	wsURL, err := Discover(ctx, f.port)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Dial(ctx, wsURL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	cancelled, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, err := c.Call(cancelled, "", "Target.createTarget", map[string]any{"url": "about:blank"}); err == nil {
		t.Fatal("expected Call error with cancelled context")
	}
	select {
	case <-c.Done():
		t.Fatal("cancelled caller ctx must not shut down healthy shared CDP connection")
	default:
	}
	if id, err := c.CallString(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, "targetId"); err != nil || id != "T-NEW" {
		t.Fatalf("healthy connection broken after cancelled caller ctx: id=%q err=%v", id, err)
	}

	// 2. An actual underlying WebSocket write failure (using a pre-expired
	//    connection write timeout) MUST still trigger shutdown.
	origWriteTimeout := callWriteTimeout
	callWriteTimeout = -time.Second
	t.Cleanup(func() { callWriteTimeout = origWriteTimeout })
	if _, err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}); err == nil {
		t.Fatal("expected Call error when connection write timeout expires")
	}
	select {
	case <-c.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("underlying write failure did not trigger connection shutdown")
	}
}

// TestLossyTelemetryBurstNeverKillsControlPlane verifies D5-P1-4: a massive
// Runtime.bindingCalled burst of pointermove/wheel events while the dispatcher
// is momentarily blocked sheds excess telemetry without closing the master
// WebSocket and preserves control-plane events (Target.targetDestroyed, keydown).
func TestLossyTelemetryBurstNeverKillsControlPlane(t *testing.T) {
	ready := make(chan struct{})
	burstSent := make(chan struct{})
	f := blastServer(t, func(conn *websocket.Conn, ctx context.Context) {
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
		// Trigger a wedge on the dispatcher first.
		_ = wsjson.Write(ctx, conn, map[string]any{
			"method": "Gate.hold",
			"params": map[string]any{},
		})
		// Flood 3x eventQueueSize lossy pointermove & wheel frames.
		for i := 0; i < eventQueueSize*3; i++ {
			payload := `{"kind":"pointermove","x":1,"y":2}`
			if i%2 == 1 {
				payload = `{"kind":"wheel","x":1,"y":2,"deltaY":10}`
			}
			if err := wsjson.Write(ctx, conn, map[string]any{
				"method": "Runtime.bindingCalled",
				"params": map[string]any{
					"name":               "__debrowserSyncReport",
					"payload":            payload,
					"executionContextId": 2,
				},
			}); err != nil {
				return
			}
		}
		// Follow with critical control-plane and discrete input events.
		_ = wsjson.Write(ctx, conn, map[string]any{
			"method": "Target.targetDestroyed",
			"params": map[string]any{"targetId": "T-CTRL"},
		})
		_ = wsjson.Write(ctx, conn, map[string]any{
			"method": "Runtime.bindingCalled",
			"params": map[string]any{
				"name":               "__debrowserSyncReport",
				"payload":            `{"kind":"keydown","code":"KeyA"}`,
				"executionContextId": 2,
			},
		})
		close(burstSent)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsURL, err := Discover(ctx, f.port)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Dial(ctx, wsURL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	gateEntered := make(chan struct{})
	releaseGate := make(chan struct{})
	c.On("Gate.hold", func(Event) {
		close(gateEntered)
		<-releaseGate
	})
	gotDestroy := make(chan struct{}, 1)
	c.On("Target.targetDestroyed", func(Event) {
		select {
		case gotDestroy <- struct{}{}:
		default:
		}
	})
	gotKeyDown := make(chan struct{}, 1)
	c.On("Runtime.bindingCalled", func(ev Event) {
		if strings.Contains(string(ev.Params), `\"keydown\"`) {
			select {
			case gotKeyDown <- struct{}{}:
			default:
			}
		}
	})

	close(ready)
	select {
	case <-gateEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("gate event never arrived")
	}
	select {
	case <-burstSent:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish sending telemetry burst")
	}

	// Wait briefly for readLoop to process the burst while dispatcher is wedged.
	deadline := time.Now().Add(3 * time.Second)
	for c.droppedTelemetry.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if dropped := c.droppedTelemetry.Load(); dropped == 0 {
		t.Fatal("expected lossy telemetry shedding under burst pressure, got 0 dropped")
	}
	select {
	case <-c.Done():
		t.Fatal("lossy telemetry burst closed healthy CDP connection")
	default:
	}

	close(releaseGate)
	select {
	case <-gotDestroy:
	case <-time.After(5 * time.Second):
		t.Fatal("Target.targetDestroyed control-plane event lost after telemetry burst")
	}
	select {
	case <-gotKeyDown:
	case <-time.After(5 * time.Second):
		t.Fatal("discrete keydown event lost after telemetry burst")
	}
	if _, err := c.Call(ctx, "", "Runtime.evaluate", nil); err != nil {
		t.Fatalf("connection unhealthy after telemetry burst: %v", err)
	}
}

func TestDialRefusesRedirects(t *testing.T) {
	var targetHit atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit.Store(true)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(target.Close)

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(redirect.Close)

	wsURL := "ws" + strings.TrimPrefix(redirect.URL, "http") + "/devtools/browser/test"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if c, err := Dial(ctx, wsURL); err == nil {
		c.Close()
		t.Fatal("expected Dial to reject HTTP 302 redirect")
	}
	if targetHit.Load() {
		t.Fatal("Dial followed HTTP 302 redirect to a different endpoint")
	}
}
