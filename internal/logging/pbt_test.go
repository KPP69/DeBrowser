package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// EXT-06 / INV-12: For all volume indices n in [1, 5000], nameFor(date, n)
// matches categoryWriter.pattern and round-trips the date and volume index.
func TestPBT_VolumeNamingBijection(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"app", "audit", "error"}).Draw(rt, "prefix")
		w, err := newCategoryWriter(dir, prefix, Policy{RetentionDays: 30, CapBytes: 10 << 20})
		if err != nil {
			rt.Fatalf("newCategoryWriter: %v", err)
		}
		defer w.Close()

		year := rapid.IntRange(2020, 2035).Draw(rt, "year")
		month := time.Month(rapid.IntRange(1, 12).Draw(rt, "month"))
		day := rapid.IntRange(1, 28).Draw(rt, "day")
		vol := rapid.IntRange(1, 5000).Draw(rt, "vol")

		date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
		name := w.nameFor(date, vol)
		m := w.pattern.FindStringSubmatch(name)
		if m == nil {
			rt.Fatalf("nameFor(%v, %d) = %q did not match pattern %q", date, vol, name, w.pattern.String())
		}
		if m[1] != date.Format("2006-01-02") {
			rt.Fatalf("date mismatch: got %q want %q", m[1], date.Format("2006-01-02"))
		}
		if vol == 1 {
			if m[2] != "" {
				rt.Fatalf("vol=1 should have empty volume suffix, got %q", m[2])
			}
		} else {
			gotVol, err := strconv.Atoi(m[2])
			if err != nil || gotVol != vol {
				rt.Fatalf("vol=%d round-trip mismatch: suffix=%q err=%v", vol, m[2], err)
			}
		}
	})
}

// EXT-09 / INV-24: Random credentials injected into slog.Record.Message or
// arbitrary non-error string attributes are always scrubbed by guardHandler.
func TestPBT_GuardHandlerScrubsAllCredentials(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var buf bytes.Buffer
		h := newGuardHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		logger := slog.New(h)

		secret := rapid.StringMatching(`[A-Za-z0-9]{12,24}`).Draw(rt, "secret")
		key := rapid.SampledFrom([]string{"detail", "note", "target", "url", "auth_header", "raw"}).Draw(rt, "key")
		kind := rapid.IntRange(0, 2).Draw(rt, "kind")

		var payload string
		switch kind {
		case 0:
			payload = "https://user:" + secret + "@proxy.example.com/sub"
		case 1:
			payload = "Authorization Bearer " + secret + ".jwt.sig"
		default:
			payload = "password=" + secret + " ok"
		}

		logger.InfoContext(context.Background(), "msg "+payload, slog.String(key, payload))
		out := buf.String()
		if strings.Contains(out, secret) {
			rt.Fatalf("secret %q leaked into scrubbed log output: %s", secret, out)
		}
		if !utf8.ValidString(out) {
			rt.Fatalf("scrubbed output is not valid UTF-8")
		}
	})
}

// BUG-32: ScrubErrorText always produces valid UTF-8 and respects the 512-byte
// truncation bound (plus the 3-byte ellipsis rune).
func TestPBT_ScrubErrorTextValidUTF8AndBounded(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		input := rapid.String().Draw(rt, "input")
		out := ScrubErrorText(input)
		if !utf8.ValidString(out) {
			rt.Fatalf("ScrubErrorText produced invalid UTF-8 for input len=%d", len(input))
		}
		if len(out) > 512+len("…") {
			rt.Fatalf("ScrubErrorText exceeded max length: %d", len(out))
		}
	})
}
