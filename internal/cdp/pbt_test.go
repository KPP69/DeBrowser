package cdp

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

// INV-19 / BUG-16: ValidateLoopbackWSURL accepts only ws/wss loopback hosts
// matching the requested port and rejects every non-loopback host, wrong port,
// or non-websocket scheme.
func TestPBT_ValidateLoopbackWSURL(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		port := rapid.IntRange(1024, 65535).Draw(rt, "port")
		path := "/devtools/browser/" + rapid.StringMatching(`[a-z0-9-]{4,16}`).Draw(rt, "id")

		goodScheme := rapid.SampledFrom([]string{"ws", "wss"}).Draw(rt, "goodScheme")
		goodHost := rapid.SampledFrom([]string{"127.0.0.1", "[::1]"}).Draw(rt, "goodHost")
		goodURL := fmt.Sprintf("%s://%s:%d%s", goodScheme, goodHost, port, path)
		if err := ValidateLoopbackWSURL(goodURL, port); err != nil {
			rt.Fatalf("expected valid loopback URL %q to pass, got %v", goodURL, err)
		}

		badHost := rapid.SampledFrom([]string{"example.com", "192.168.1.1", "10.0.0.1", "0.0.0.0", "8.8.8.8"}).Draw(rt, "badHost")
		badURL := fmt.Sprintf("ws://%s:%d%s", badHost, port, path)
		if err := ValidateLoopbackWSURL(badURL, port); err == nil {
			rt.Fatalf("expected non-loopback URL %q to be rejected", badURL)
		}

		otherPort := port + 1
		if otherPort > 65535 {
			otherPort = port - 1
		}
		wrongPortURL := fmt.Sprintf("ws://127.0.0.1:%d%s", otherPort, path)
		if err := ValidateLoopbackWSURL(wrongPortURL, port); err == nil {
			rt.Fatalf("expected mismatched port URL %q (want %d) to be rejected", wrongPortURL, port)
		}

		badScheme := rapid.SampledFrom([]string{"http", "https", "file", "ftp"}).Draw(rt, "badScheme")
		badSchemeURL := fmt.Sprintf("%s://127.0.0.1:%d%s", badScheme, port, path)
		if err := ValidateLoopbackWSURL(badSchemeURL, port); err == nil {
			rt.Fatalf("expected non-ws scheme URL %q to be rejected", badSchemeURL)
		}
	})
}
