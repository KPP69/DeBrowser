package cdp

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// TestProp_CallString_RejectsNullMissingAndNonString verifies across multiple
// random seeds (150+ randomized CDP responses) that CallString accepts only
// JSON string values for the requested key and rejects null, missing, number,
// bool, array, and object values.
func TestProp_CallString_RejectsNullMissingAndNonString(t *testing.T) {
	var (
		mu       sync.Mutex
		nextResp map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var req map[string]any
			if err := wsjson.Read(r.Context(), conn, &req); err != nil {
				return
			}
			mu.Lock()
			res := nextResp
			mu.Unlock()
			if err := wsjson.Write(r.Context(), conn, map[string]any{"id": req["id"], "result": res}); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, wsURL)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()

	for seed := int64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewSource(seed * 7919))
		for step := 0; step < 30; step++ {
			kind := rng.Intn(7)
			var wantErr bool
			var wantVal string
			var payload map[string]any
			switch kind {
			case 0: // null
				payload = map[string]any{"targetId": nil}
				wantErr = true
			case 1: // missing key
				payload = map[string]any{"otherKey": fmt.Sprintf("v-%d", rng.Intn(1000))}
				wantErr = true
			case 2: // number
				payload = map[string]any{"targetId": rng.Intn(100000)}
				wantErr = true
			case 3: // bool
				payload = map[string]any{"targetId": rng.Intn(2) == 0}
				wantErr = true
			case 4: // array
				payload = map[string]any{"targetId": []any{"a", rng.Intn(10)}}
				wantErr = true
			case 5: // object
				payload = map[string]any{"targetId": map[string]any{"nested": "x"}}
				wantErr = true
			case 6: // valid string (including empty)
				if rng.Intn(5) == 0 {
					wantVal = ""
				} else {
					wantVal = fmt.Sprintf("T-%d-%d-%x", seed, step, rng.Uint32())
				}
				payload = map[string]any{"targetId": wantVal}
				wantErr = false
			}

			mu.Lock()
			nextResp = payload
			mu.Unlock()

			got, err := c.CallString(ctx, "", "Target.createTarget", nil, "targetId")
			if wantErr && err == nil {
				t.Fatalf("seed=%d step=%d kind=%d: expected error for %#v, got (%q, nil)", seed, step, kind, payload, got)
			}
			if !wantErr && (err != nil || got != wantVal) {
				t.Fatalf("seed=%d step=%d: CallString = (%q, %v), want (%q, nil)", seed, step, got, err, wantVal)
			}
		}
	}
}
