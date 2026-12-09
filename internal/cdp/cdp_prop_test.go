package cdp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestCloseReturnsImmediatelyOnHungPeer(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		// Never read or answer close frames until test cleanup.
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
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Close() took %v on hung peer, want < 500ms", elapsed)
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("Done() did not close after Close()")
	}
	select {
	case <-c.EventsDrained():
	case <-time.After(time.Second):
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
		// Never read frames, so Pong is never sent back.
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
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive did not close hung connection within 2s")
	}
}

func TestCallWriteFailureTriggersShutdown(t *testing.T) {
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

	// Call with an already-cancelled context forces wsjson.Write to fail
	// and must immediately tear down the connection.
	cancelled, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, err := c.Call(cancelled, "", "Target.createTarget", map[string]any{"url": "about:blank"}); err == nil {
		t.Fatal("expected Call error with cancelled context")
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("Call write failure did not trigger connection shutdown")
	}
}
