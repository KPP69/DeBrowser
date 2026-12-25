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
	s = schemeLessUserinfoRe.ReplaceAllString(s, "${1}***@${2}")
	s = scrubAuthHeaders(s)
	s = scrubCookieHeaders(s)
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
	s = scrubKVSecrets(s)
	s = bareKVSecretRe.ReplaceAllString(s, "${1}=***")
	s = jwtRe.ReplaceAllString(s, "${1}***")
	s = longTokenRe.ReplaceAllString(s, "***")
	return s
}

func TestProp_GuardFastPathMatchesRegexOracle(t *testing.T) {
	fragments := []string{
		"plain message ", "https://user:pass@example.com/a/b ", "http://host:8080/ok ",
		"password=hunter2 ", "passphrase=secretphrase ", `{"access_token":"abc123456"} `, `"client_secret":"xyz" `,
		"Authorization: Basic dXNlcjpwYXNzMTIz ", "basic authentication required ",
		"Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig ", "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig ", "Authorization: Token gh_1234567890abcdef ",
		"Authorization: ApiKey sk_live_123456 ", "Authorization: HAWK id=\"1\", mac=\"sec\" ",
		"Bearer tok$secret123 ", "Bearer v1:secret999 ", "map[Authorization:[ApiKey sk-12345]] ",
		"token%3Dsecret123 ", "api_key%3dlower456 ", "pass%3Dbare789 ",
		"api_key=12345 ", "sessionid=deadbeef ", "cookie: sid=123 ",
		"Set-Cookie: a=s1; Expires=Wed, 21 Oct 2015 07:28:00 GMT, b=s2; HttpOnly ",
		"oauth:ok ", "preauth=1 ", "reauth:2 ",
		"/usr/local/bin/chrome ",
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA ",
		"short_key=val ", "time=12:34:56 ", "credential=topsecret ",
		"alice:hunter2@proxy.example:8080 ", "error:alice@example.com ",
		`Authorization: Digest username="Mufasa", nonce="dcd98b", response="6629fae" `,
		"Authorization: AWS4-HMAC-SHA256 Credential=AKIA123, Signature=deadbeef ",
		`Cookie: sid="a;b"; phpsessid=leak99; theme=dark `,
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2Q ",
		"https://api.example.com?key=AIza123&pass=hunter2 ", `{"key":"safe_json_key"} `,
		"alice:sec=ret123@proxy.example:8080 ", "jwt_eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2Q ",
		"deadbeef123/cafebabe456/0123456789ab/fedcba987654 ", "ABCD/efgh/IJKL/mnop/QRST/uvwx/YZAB/cdef/1234/5678 ",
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
