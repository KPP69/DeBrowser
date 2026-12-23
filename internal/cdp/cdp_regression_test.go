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
	case <-time.After(3 * time.Second):
		t.Fatal("Call write failure did not trigger connection shutdown")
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
