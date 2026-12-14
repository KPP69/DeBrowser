package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/KPP69/DeBrowser/internal/cdp"
)

func BenchmarkSyncEventDispatch(b *testing.B) {
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"webSocketDebuggerUrl": "ws://" + srv.Listener.Addr().String() + "/devtools/browser/bench",
		})
	})
	mux.HandleFunc("/devtools/browser/bench", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		for {
			var msg struct {
				ID int64 `json:"id"`
			}
			if err := wsjson.Read(r.Context(), conn, &msg); err != nil {
				return
			}
			_ = wsjson.Write(r.Context(), conn, map[string]any{"id": msg.ID, "result": map[string]any{}})
		}
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	ctx := context.Background()
	wsURL := "ws://" + srv.Listener.Addr().String() + "/devtools/browser/bench"
	client, err := cdp.Dial(ctx, wsURL)
	if err != nil {
		b.Fatalf("dial cdp: %v", err)
	}
	defer client.Close()

	w := newFollowerWorker("f1", client, nil)
	w.track.mu.Lock()
	w.track.sessions["ft-1"] = "sid-1"
	w.track.bySession["sid-1"] = "ft-1"
	w.track.ready["ft-1"] = true
	w.track.mu.Unlock()
	w.pairWith("mt-1", "ft-1")
	w.setViewports(1920, 1080, 1280, 720)

	events := []PageEvent{
		{Kind: "pointermove", Source: "mt-1", X: 100, Y: 200},
		{Kind: "pointerdown", Source: "mt-1", X: 100, Y: 200, Button: 0, Buttons: 1},
		{Kind: "pointerup", Source: "mt-1", X: 100, Y: 200, Button: 0, Buttons: 0},
		{Kind: "keydown", Source: "mt-1", Key: "a", Code: "KeyA"},
		{Kind: "keyup", Source: "mt-1", Key: "a", Code: "KeyA"},
		{Kind: "wheel", Source: "mt-1", X: 120, Y: 240, DeltaX: 0, DeltaY: 120},
		{Kind: "input", Source: "mt-1", Text: "hello"},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ev := events[i%len(events)]
		w.queue.push(ev)
		popped, ok := w.queue.tryPop()
		if !ok {
			b.Fatal("expected queued event")
		}
		w.dispatch(ctx, popped)
	}
}

func BenchmarkProxyParseNodes(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("proxies:\n")
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "  - name: \"Node %03d\"\n", i)
		fmt.Fprintf(&sb, "    type: vless\n")
		fmt.Fprintf(&sb, "    server: proxy-%03d.example.com\n", i)
		fmt.Fprintf(&sb, "    port: %d\n", 443+(i%10))
		fmt.Fprintf(&sb, "    uuid: 00000000-0000-4000-8000-%012d\n", i)
		fmt.Fprintf(&sb, "    tls: true\n")
		fmt.Fprintf(&sb, "    udp: true\n")
		fmt.Fprintf(&sb, "    ws-opts:\n")
		fmt.Fprintf(&sb, "      path: /ws/%03d\n", i)
		fmt.Fprintf(&sb, "      headers:\n")
		fmt.Fprintf(&sb, "        Host: cdn-%03d.example.com\n", i)
	}
	data := []byte(sb.String())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nodes, err := parseProxyNodes(data)
		if err != nil {
			b.Fatalf("parseProxyNodes: %v", err)
		}
		if len(nodes) != 200 {
			b.Fatalf("got %d nodes, want 200", len(nodes))
		}
	}
}
