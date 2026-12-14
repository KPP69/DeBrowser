package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

type fuzzAnyPayload struct {
	Msg string
}

func (p fuzzAnyPayload) String() string { return p.Msg }

func isSafeSecretToken(s string) bool {
	if len(s) < 10 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// FuzzGuardScrub fuzzes guardHandler, scrubCredentials, ScrubErrorText, and
// KindAny attribute sanitization against arbitrary URL credentials, Bearer
// tokens, password/token key-value pairs, and control characters.
// Invariants:
//  1. Never panics on arbitrary inputs.
//  2. Injected alphanumeric secrets in URL userinfo, Bearer headers, kv pairs,
//     and KindAny attributes never survive into emitted JSONL logs.
func FuzzGuardScrub(f *testing.F) {
	f.Add("SecretPass1234", "BearerTok987654", "prefix ", " suffix")
	f.Add("AaBbCcDdEeFf11", "ZzYyXxWwVvUu22", "\n\r\t", "\x00\x1f")
	f.Add("MyPass99887766", "TokAbCdEfGhIjKl", "err=", "; next=ok")

	f.Fuzz(func(t *testing.T, rawSecret, rawBearer, prefix, suffix string) {
		// Always exercise raw scrubbers on arbitrary fuzzer strings for panic safety.
		_ = scrubCredentials(prefix + rawSecret + suffix)
		_ = ScrubErrorText(prefix + rawBearer + suffix)

		secret := rawSecret
		if !isSafeSecretToken(secret) {
			secret = "FuzzSecret123456"
		}
		bearer := rawBearer
		if !isSafeSecretToken(bearer) {
			bearer = "FuzzBearerToken987654"
		}
		// Avoid false positives when the fuzzer places the exact secret text
		// inside the unlabelled prefix/suffix context itself.
		if strings.Contains(prefix, secret) || strings.Contains(suffix, secret) ||
			strings.Contains(prefix, bearer) || strings.Contains(suffix, bearer) {
			return
		}

		msg := prefix + " https://user:" + secret + "@sub.example.com/a password=" + secret + " Bearer " + bearer + " " + suffix
		var buf bytes.Buffer
		h := newGuardHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		logger := slog.New(h)
		logger.InfoContext(context.Background(), msg,
			slog.Any("payload", fuzzAnyPayload{Msg: "token=" + secret + " Bearer " + bearer}),
			slog.String("api_token", secret),
			slog.String("note", "https://u:"+secret+"@host.test/p"),
		)

		out := buf.String()
		if strings.Contains(out, secret) {
			t.Fatalf("guardHandler leaked secret %q in output:\n%s", secret, out)
		}
		if strings.Contains(out, bearer) {
			t.Fatalf("guardHandler leaked bearer %q in output:\n%s", bearer, out)
		}
	})
}
