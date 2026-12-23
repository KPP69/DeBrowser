package logging

import (
	"math/rand"
	"strings"
	"testing"
)

// referenceScrubCredentials runs all regexes unconditionally (without fast-path pre-gates)
// as a strong differential oracle for scrubCredentials.
func referenceScrubCredentials(s string) string {
	if s == "" {
		return ""
	}
	s = urlUserinfoRe.ReplaceAllString(s, "$1***@")
	s = authSchemeHeaderRe.ReplaceAllString(s, "${1}***")
	s = bearerRe.ReplaceAllString(s, "${1}***")
	s = basicRe.ReplaceAllStringFunc(s, func(m string) string {
		idx := strings.LastIndexAny(m, " \t\r\n")
		if idx < 0 {
			return m
		}
		if isLikelyBasicCredential(m[idx+1:]) {
			return m[:idx+1] + "***"
		}
		return m
	})
	s = kvSecretRe.ReplaceAllString(s, "${1}=***")
	s = longTokenRe.ReplaceAllStringFunc(s, func(tok string) string {
		if isPathLike(tok) {
			return tok
		}
		return "***"
	})
	return s
}

func TestProp_GuardFastPathMatchesRegexOracle(t *testing.T) {
	fragments := []string{
		"plain message ", "https://user:pass@example.com/a/b ", "http://host:8080/ok ",
		"password=hunter2 ", `{"access_token":"abc123456"} `, `"client_secret":"xyz" `,
		"Authorization: Basic dXNlcjpwYXNzMTIz ", "basic authentication required ",
		"Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig ", "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig ", "Authorization: Token gh_1234567890abcdef ",
		"api_key=12345 ", "sessionid=deadbeef ", "cookie: sid=123 ",
		"oauth:ok ", "preauth=1 ", "reauth:2 ",
		"/home/user/projects/DeBrowser/data/profiles/inst1 ",
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA ",
		"short_key=val ", "time=12:34:56 ", "credential=topsecret ",
	}
	for seed := int64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for i := 0; i < 80; i++ {
			var b strings.Builder
			parts := 1 + rng.Intn(6)
			for p := 0; p < parts; p++ {
				b.WriteString(fragments[rng.Intn(len(fragments))])
			}
			in := b.String()
			got := scrubCredentials(in)
			want := referenceScrubCredentials(in)
			if got != want {
				t.Fatalf("seed=%d iter=%d mismatch\nin:   %q\ngot:  %q\nwant: %q", seed, i, in, got, want)
			}
		}
	}
}
