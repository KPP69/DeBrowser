package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
)

// TestProp_RedactorFamily1_UnifiedFailClosed exercises 300 randomized trials
// across all PR-0C secret/redaction surfaces: arbitrary Authorization schemes,
// special delimiter characters ($@:%!#|), %3D/%3d URL-encoded KVs, comma-folded
// Set-Cookie with Expires weekday commas, passphrase, 48+ char slashed tokens,
// all 16 Event fields, Event.Metadata denied keys, and guardHandler.WithGroup.
func TestProp_RedactorFamily1_UnifiedFailClosed(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261225, 40401))

	schemes := []string{"Bearer", "Basic", "Token", "Digest", "ApiKey", "OAuth", "DPOP", "HAWK", "Bot", "SSWS", "CustomX"}
	delims := []string{"$", "@", ":", "%3D", "!", "#", "|"}
	kvKeys := []string{"password", "passwd", "passphrase", "token", "api_key", "secret", "auth"}
	deniedKeys := []string{"path", "dir", "file", "username", "config", "envelope", "blob", "passphrase", "api-key", "profile_dir", "database"}
	pctEq := []string{"%3D", "%3d"}

	for trial := range 300 {
		canary := fmt.Sprintf("CNRY%03d%08x", trial, rng.Uint32())
		scheme := schemes[rng.IntN(len(schemes))]
		delim := delims[rng.IntN(len(delims))]
		kvKey := kvKeys[rng.IntN(len(kvKeys))]
		deniedKey := deniedKeys[rng.IntN(len(deniedKeys))]
		eq := pctEq[rng.IntN(len(pctEq))]

		// 1. Free-text ScrubErrorText surfaces
		samples := []string{
			fmt.Sprintf("Authorization: %s tok%s%s", scheme, delim, canary),
			fmt.Sprintf("Proxy-Authorization: %s id=\"1\", mac=\"%s\"", scheme, canary),
			fmt.Sprintf("Bearer v1%s%s", delim, canary),
			fmt.Sprintf("%s%s%s", kvKey, eq, canary),
			fmt.Sprintf("Set-Cookie: a=1; Expires=Wed, 21 Oct 2015 07:28:00 GMT; Path=/, b=%s; HttpOnly", canary),
			fmt.Sprintf("deadbeef123/cafebabe456/%s/0123456789abcdef", canary),
			fmt.Sprint(http.Header{"Authorization": {scheme + " " + canary}}),
			fmt.Sprint(http.Header{"Set-Cookie": {"a=1; Path=/", "b=" + canary + "; Secure"}}),
		}
		for _, sample := range samples {
			if got := ScrubErrorText(sample); strings.Contains(got, canary) {
				t.Fatalf("trial=%d ScrubErrorText leaked canary %q\nin:  %q\nout: %q", trial, canary, sample, got)
			}
		}

		// 2. Unified Event field + Metadata sanitization
		ev := Event{
			EventID:     "ev-" + fmt.Sprintf("Bearer tok%s%s", delim, canary),
			EventType:   "client",
			Category:    EventCategoryOperation,
			Module:      fmt.Sprintf("mod %s%s%s", kvKey, eq, canary),
			Action:      fmt.Sprintf("act Authorization: %s %s", scheme, canary),
			TargetType:  "instance",
			TargetID:    fmt.Sprintf("tid Set-Cookie: a=1; Path=/, b=%s", canary),
			OperationID: fmt.Sprintf("op passphrase=%s", canary),
			Status:      "failed",
			ErrorDetail: fmt.Sprintf("https://u:%s@host.test/p", canary),
			UserMessage: fmt.Sprintf("Cookie: theme=dark; sid=%s", canary),
			Metadata: map[string]string{
				deniedKey: canary,
				"safe":    "ok",
			},
		}
		sanitizeEvent(&ev)
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), canary) {
			t.Fatalf("trial=%d sanitizeEvent leaked canary %q in %s", trial, canary, raw)
		}
		if ev.Metadata["safe"] != "ok" {
			t.Fatalf("trial=%d safe metadata lost: %+v", trial, ev.Metadata)
		}

		// 3. guardHandler WithGroup (denied group & credential-bearing group name)
		var buf bytes.Buffer
		logger := slog.New(newGuardHandler(slog.NewJSONHandler(&buf, nil)))
		logger.WithGroup(deniedKey).Info("grp-denied", "v", canary)
		logger.WithGroup("req Bearer "+canary).Info("grp-scrub", "ok", "yes")
		if strings.Contains(buf.String(), canary) {
			t.Fatalf("trial=%d guardHandler.WithGroup leaked canary %q in %s", trial, canary, buf.String())
		}
	}
}
