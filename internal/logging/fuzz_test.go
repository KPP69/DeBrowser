package logging

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"net/url"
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

func isSafeLongToken(s string) bool {
	if len(s) < 48 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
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

		// Encoded-secret assertion path so non-alphanumeric fuzz inputs are
		// actively verified for redaction rather than only falling back to constants.
		if len(rawSecret) >= 6 {
			raw := rawSecret
			if len(raw) > 24 {
				raw = raw[:24]
			}
			b64Secret := base64.StdEncoding.EncodeToString([]byte(raw))
			urlSecret := url.QueryEscape(raw)
			if !strings.Contains(prefix, b64Secret) && !strings.Contains(suffix, b64Secret) &&
				!strings.Contains(prefix, urlSecret) && !strings.Contains(suffix, urlSecret) {
				var encBuf bytes.Buffer
				eh := newGuardHandler(slog.NewJSONHandler(&encBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
				el := slog.New(eh)
				el.InfoContext(context.Background(),
					"Authorization: Basic "+b64Secret+" ?auth="+urlSecret,
					slog.String("hdr", "Cookie: sessionid="+urlSecret+"; ok=1"),
				)
				encOut := encBuf.String()
				if strings.Contains(encOut, b64Secret) {
					t.Fatalf("guardHandler leaked base64 secret %q in output:\n%s", b64Secret, encOut)
				}
				if strings.Contains(encOut, urlSecret) {
					t.Fatalf("guardHandler leaked url-encoded secret %q in output:\n%s", urlSecret, encOut)
				}
			}
		}
	})
}

// FuzzGuardQuotedSecretsAndLongTokens fuzzes quoted secrets containing spaces
// (both single- and double-quoted) and 48+ char tokens in log messages and
// ordinary string/KindAny attributes.
func FuzzGuardQuotedSecretsAndLongTokens(f *testing.F) {
	f.Add("FirstPart123", "SecondPart456", "LongToken_0123456789abcdefghijklmnopqrstuvwxyzABCDEF")
	f.Add("AlphaSecret99", "BetaSecret88", "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9_payload_signature_012345")

	f.Fuzz(func(t *testing.T, partA, partB, rawLong string) {
		_ = scrubCredentials(`password="` + partA + ` ` + partB + `" ` + rawLong)
		_ = scrubCredentials(`token='` + partA + ` ` + partB + `' ` + rawLong)

		if !isSafeSecretToken(partA) {
			partA = "QuotedPartA1234"
		}
		if !isSafeSecretToken(partB) {
			partB = "QuotedPartB5678"
		}
		longTok := rawLong
		if !isSafeLongToken(longTok) {
			longTok = "FuzzLongToken_0123456789abcdefghijklmnopqrstuvwxyzABCDEF"
		}

		var buf bytes.Buffer
		h := newGuardHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		logger := slog.New(h)
		logger.InfoContext(context.Background(),
			`auth password="`+partA+` `+partB+`" tok=`+longTok,
			slog.String("detail", `token='`+partA+` `+partB+`' extra=`+longTok),
			slog.Any("payload", fuzzAnyPayload{Msg: `api_key="` + partA + ` ` + partB + `" ` + longTok}),
		)

		out := buf.String()
		for _, forbidden := range []string{partA, partB, longTok} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("guardHandler leaked %q in output:\n%s", forbidden, out)
			}
		}
	})
}
