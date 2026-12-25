package logging

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestGuardScrubsCredentialsInMessagesAndNonErrorAttrs(t *testing.T) {
	sys, layout := testSystem(t)

	sys.Logger().Info(
		"request failed with Bearer supersecret12345 and https://alice:hunter2@proxy.example/sub",
		"detail", "api_key=sk-live-abcdef123456",
	)
	_ = sys.Close()

	out := readCategory(t, layout, "run")
	for _, secret := range []string{"supersecret12345", "alice:hunter2", "sk-live-abcdef123456"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked credential %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "Bearer ***") {
		t.Fatalf("expected redacted Bearer token in output:\n%s", out)
	}
}

func TestRolloverTriggersGlobalCapacityEnforcement(t *testing.T) {
	sys, _ := testSystem(t)
	if _, err := sys.SetCapacityLimit(MinCapacityBytes); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("a", 30*1024)
	for i := 0; i < 90; i++ {
		line := fmt.Sprintf(`{"timestamp":"%s","msg":"%s"}`+"\n", time.Now().Format(time.RFC3339), payload)
		if _, err := sys.writers[CategoryRun].Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	var runFiles int
	for _, st := range sys.Stats() {
		if st.Category == CategoryRun {
			runFiles = st.Files
		}
	}
	// With dynamic active roll ceiling min(2MB, limit/4) = 256 KB under 1 MB
	// limit, 90 * 30 KB (~2.7 MB) creates ~11 volumes; rollover enforcement
	// must evict closed volumes immediately so total stays within 1 MB.
	if got := sys.TotalBytes(); got > MinCapacityBytes {
		t.Fatalf("expected rolled-over volumes to be evicted within 1 MB limit; got %d files (%d bytes)", runFiles, got)
	}
	if runFiles >= 8 {
		t.Fatalf("expected closed rolled-over volumes to be deleted on rollover; got %d files (%d bytes)", runFiles, sys.TotalBytes())
	}
}

func TestGuardScrubsQuotedSecretsWithSpaces(t *testing.T) {
	sys, layout := testSystem(t)

	sys.Logger().Info(
		`login failed password="my secret pass" token='abc def ghi'`,
		"detail", `api_key="sk live secret value" passwd='top secret 123'`,
	)
	_ = sys.Close()

	out := readCategory(t, layout, "run")
	for _, secret := range []string{"my secret pass", "secret pass", "abc def ghi", "def ghi", "sk live secret value", "live secret", "top secret 123", "secret 123"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked quoted secret %q:\n%s", secret, out)
		}
	}
}

func TestGuardScrubsLongTokensInMessagesAndStringAttrs(t *testing.T) {
	sys, layout := testSystem(t)

	msgToken := "TokMsg_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	attrToken := "TokAttr_9876543210ZYXWVUTSRQPONMLKJIHGFEDCBAabcdefghijklm"
	anyToken := "TokAny_00112233445566778899aabbccddeeff001122334455667788"
	shortPath := "/usr/local/bin/chrome"
	winPath := `C:\Users\alice\AppData\Local\DeBrowser\data\profiles\inst1`

	sys.Logger().Info(
		"received token "+msgToken+" at "+shortPath,
		"detail", "raw="+attrToken,
		"payload", fuzzAnyPayload{Msg: "blob=" + anyToken},
		"note", "opened "+winPath+" successfully",
	)
	_ = sys.Close()

	out := readCategory(t, layout, "run")
	for _, secret := range []string{msgToken, attrToken, anyToken} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked long token %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, shortPath) {
		t.Fatalf("short path was wrongly redacted:\n%s", out)
	}
	if !strings.Contains(out, "successfully") {
		t.Fatalf("normal short text was wrongly redacted:\n%s", out)
	}
}

func TestGuardScrubsAuthCookieAndBasicHeaders(t *testing.T) {
	sys, layout := testSystem(t)

	sys.Logger().Info(
		"Authorization: Basic dXNlcjpzZWNyZXRwYXNzMTI=",
		"hdr1", "Cookie: sessionid=sess_secret_value_9988; theme=dark",
		"hdr2", "Set-Cookie: sid=setcookie_secret_7766; HttpOnly; Secure",
		"req", "https://example.com/api?auth=query_auth_secret_5544&v=1",
	)
	_ = sys.Close()

	out := readCategory(t, layout, "run")
	for _, secret := range []string{
		"dXNlcjpzZWNyZXRwYXNzMTI=",
		"sess_secret_value_9988",
		"setcookie_secret_7766",
		"query_auth_secret_5544",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaked credential %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "theme=dark") {
		t.Fatalf("non-secret cookie attribute was wrongly dropped:\n%s", out)
	}
}

func TestSystemNilReceiverSafety(t *testing.T) {
	var nilSys *System

	if l := nilSys.Logger(); l == nil {
		t.Fatal("expected non-nil fallback logger for nil *System")
	}
	if st := nilSys.Stats(); st != nil {
		t.Fatalf("expected nil Stats for nil *System, got %v", st)
	}
	if err := nilSys.Close(); err != nil {
		t.Fatalf("expected nil error from Close on nil *System, got %v", err)
	}
	if n := nilSys.TotalBytes(); n != 0 {
		t.Fatalf("expected 0 TotalBytes for nil *System, got %d", n)
	}
	if n, err := nilSys.SetCapacityLimit(MinCapacityBytes); n != 0 || err != nil {
		t.Fatalf("expected (0, nil) from SetCapacityLimit on nil *System, got (%d, %v)", n, err)
	}
}

func TestGuardWave2ScrubRegressions(t *testing.T) {
	// (a) Nested escaped JSON secrets must be scrubbed.
	for _, tc := range []struct {
		input  string
		secret string
	}{
		{`{"error":"{\"password\":\"hunter2\"}"}`, "hunter2"},
		{`{\"token\":\"abc123def\"}`, "abc123def"},
	} {
		got := scrubCredentials(tc.input)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("scrubCredentials(%q) leaked %q: %q", tc.input, tc.secret, got)
		}
	}

	// (b) Basic prose must NOT be false-positived; real Basic credentials MUST be scrubbed.
	for _, prose := range []string{
		"Basic validation failed for instance",
		"basic authentication required",
		"basic configuration loaded",
	} {
		if got := scrubCredentials(prose); got != prose {
			t.Fatalf("normal prose falsely modified: in=%q out=%q", prose, got)
		}
	}
	for _, tc := range []struct {
		input  string
		secret string
	}{
		{"Authorization: Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"Basic dXNlcjpwYXNzMTIz=", "dXNlcjpwYXNzMTIz="},
	} {
		got := scrubCredentials(tc.input)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("scrubCredentials(%q) leaked Basic secret %q: %q", tc.input, tc.secret, got)
		}
		if !strings.Contains(got, "***") {
			t.Fatalf("scrubCredentials(%q) missing redaction marker: %q", tc.input, got)
		}
	}

	// (c) Query params stop at '&', and oauth:/preauth:/reauth= are untouched.
	q := "https://example.com/cb?token=secret123&next=home"
	qOut := scrubCredentials(q)
	if strings.Contains(qOut, "secret123") {
		t.Fatalf("query param secret leaked: %q", qOut)
	}
	if !strings.Contains(qOut, "token=***&next=home") {
		t.Fatalf("expected &next=home preserved, got: %q", qOut)
	}
	for _, safe := range []string{"oauth: enabled", "preauth: required", "reauth=false"} {
		if got := scrubCredentials(safe); got != safe {
			t.Fatalf("prefix key falsely modified: in=%q out=%q", safe, got)
		}
	}

	// (d) 48+ char opaque token with slashes must be scrubbed fail-closed;
	// short benign paths (<48 chars) and backslash paths remain untouched.
	slashTok := "abcdefghijklmnopqrstuvwxyz/0123456789/ABCDEFGHIJK"
	if got := scrubCredentials(slashTok); strings.Contains(got, slashTok) || got != "***" {
		t.Fatalf("slash-containing opaque token not scrubbed: %q", got)
	}
	for _, p := range []string{
		"/usr/local/bin/chrome",
		"data/profiles/inst-01/cache",
		`C:\Users\alice\AppData\Local\DeBrowser\data\profiles\inst1`,
		`\\server\share\DeBrowser\data\profiles\instance-01\cache`,
	} {
		if got := scrubCredentials(p); got != p {
			t.Fatalf("short/backslash path falsely redacted: in=%q out=%q", p, got)
		}
	}
}

func TestGuardWave3ScrubRegressions(t *testing.T) {
	// (a) Compound/prefixed secret keys must be scrubbed while preserving safe prefixes.
	for _, tc := range []struct {
		input  string
		secret string
		keep   string
	}{
		{"access_token=sk-1234567890", "sk-1234567890", "access_token=***"},
		{"refresh_token=rt-1234567890", "rt-1234567890", "refresh_token=***"},
		{"client_secret=cs-1234567890", "cs-1234567890", "client_secret=***"},
		{"proxy_password=hunter2", "hunter2", "proxy_password=***"},
		{"auth_token=abc123def", "abc123def", "auth_token=***"},
		{"accessToken=abc123def", "abc123def", "accessToken=***"},
		{"clientSecret=xyz789", "xyz789", "clientSecret=***"},
		{"https://oauth.example/cb?access_token=SECRET123&next=home", "SECRET123", "access_token=***&next=home"},
		{`{"access_token":"tok12345"}`, "tok12345", "access_token=***"},
		{`{"proxy_password":"mysecret"}`, "mysecret", "proxy_password=***"},
	} {
		got := scrubCredentials(tc.input)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("scrubCredentials(%q) leaked %q: %q", tc.input, tc.secret, got)
		}
		if !strings.Contains(got, tc.keep) {
			t.Fatalf("scrubCredentials(%q) expected %q, got %q", tc.input, tc.keep, got)
		}
	}

	// (b) Non-secret prefixes and prose must NOT be scrubbed.
	for _, safe := range []string{
		"oauth: ok",
		"oauth: redirect",
		"preauth: ok",
		"reauth=true",
		"Basic validation failed",
		"SQLITE_AUTH: authorization denied",
		"get_auth: connection refused",
		"no_auth=true",
		"use_auth: false",
	} {
		if got := scrubCredentials(safe); got != safe {
			t.Fatalf("safe text falsely modified: in=%q out=%q", safe, got)
		}
	}

	// (c) Escaped-quote and escaped-backslash values inside nested JSON must be fully scrubbed.
	for _, tc := range []struct {
		input string
		leaks []string
	}{
		{`{"error":"{\"password\":\"with\\\"quote\"}"}`, []string{"with", "quote"}},
		{`{"error":"{\"password\":\"with\\\\slash\"}"}`, []string{"with", "slash"}},
		{`{"error":"{\"password\":\"end\\\\\"}"}`, []string{"end"}},
		{`{"error":"{\"password\":\"a\\\\\\\"b\"}"}`, []string{`a\\\"b`}},
	} {
		got := scrubCredentials(tc.input)
		for _, leak := range tc.leaks {
			if strings.Contains(got, leak) {
				t.Fatalf("scrubCredentials(%q) leaked %q: %q", tc.input, leak, got)
			}
		}
	}

	// (d) 48+ char slash-containing tokens must be scrubbed fail-closed by
	// scrubLongTokens, while short (<48 char) paths remain intact.
	for _, tok := range []string{
		"/aaaaaaaaaaaaaaa/bbbbbbbbbbbbbbb/ccccccccccccccccccc",
		"/a/b/c/defghijklmnopqrstuvwxyz012345678901234567890",
		"deadbeef123/cafebabe456/0123456789ab/fedcba987654",
	} {
		if got := scrubLongTokens(tok); got != "***" {
			t.Fatalf("scrubLongTokens(%q) = %q, want ***", tok, got)
		}
	}
	for _, p := range []string{
		"/usr/local/bin/chrome",
		"/home/user/app/data/file",
	} {
		if got := scrubLongTokens(p); got != p {
			t.Fatalf("scrubLongTokens(%q) falsely redacted short path: %q", p, got)
		}
	}
}

func TestScrubCredentials_AuthorizationSchemes(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{
			name:   "bearer_jwt",
			input:  "Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4ifQ.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			secret: "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
		},
		{
			name:   "token_scheme",
			input:  "Authorization: Token gh_1234567890abcdef123456",
			secret: "gh_1234567890abcdef123456",
		},
		{
			name:   "digest_scheme",
			input:  "Authorization: Digest c2VjcmV0X2RpZ2VzdF90b2tlbg==",
			secret: "c2VjcmV0X2RpZ2VzdF90b2tlbg==",
		},
		{
			name:   "basic_scheme",
			input:  "Authorization: Basic dXNlcjpwYXNzMTIzNDU2",
			secret: "dXNlcjpwYXNzMTIzNDU2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubErrorText(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret leaked in scrubbed output: %q", got)
			}
		})
	}
}

func TestGuardAndEventRedaction_HyphenatedAndPrefixedKeys(t *testing.T) {
	ev := Event{
		EventType: EventTypeRuntime,
		Metadata: map[string]string{
			"x-api-key":   "sk-hyphen-12345",
			"X-API-Key":   "sk-upper-67890",
			"api-key":     "sk-plain-11111",
			"api.key":     "sk-dot-meta-11111",
			"private_key": "pk-secret-22222",
			"access_key":  "ak-secret-33333",
			"config_json": `{"secret":"cfg-44444"}`,
			"safe_field":  "visible",
		},
	}
	sanitizeEvent(&ev)
	for _, k := range []string{"x-api-key", "X-API-Key", "api-key", "api.key", "private_key", "access_key", "config_json"} {
		if _, exists := ev.Metadata[k]; exists {
			t.Fatalf("sanitizeEvent did not strip sensitive key %q: got %q", k, ev.Metadata[k])
		}
	}
	if ev.Metadata["safe_field"] != "visible" {
		t.Fatalf("safe_field modified: %q", ev.Metadata["safe_field"])
	}

	var buf bytes.Buffer
	h := newGuardHandler(slog.NewJSONHandler(&buf, nil))
	logger := slog.New(h)
	logger.Info("headers",
		"x-api-key", "sk-slog-123",
		"private_key", "pk-slog-456",
		"access_key", "ak-slog-789",
		"config_json", `{"token":"cfg-slog-000"}`,
	)
	out := buf.String()
	for _, leaked := range []string{"sk-slog-123", "pk-slog-456", "ak-slog-789", "cfg-slog-000"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("guardHandler leaked %q in %s", leaked, out)
		}
	}

	for _, tc := range []struct {
		input  string
		secret string
	}{
		{"private_key=pk-inline-9999", "pk-inline-9999"},
		{"access_key=ak-inline-8888", "ak-inline-8888"},
		{"api-key=sk-inline-7777", "sk-inline-7777"},
		{"proxy_authorization=rawsecretvalue123", "rawsecretvalue123"},
		{"proxy_auth=user:pass1234", "pass1234"},
		{"api.key=sk-dot-12345", "sk-dot-12345"},
		{"secret_key=sk-secret-55555", "sk-secret-55555"},
		{"session_id=sess-66666", "sess-66666"},
		{"proxy-auth: Digest abcd1234", "abcd1234"},
		{"proxy_auth: Basic dXNlcjph", "dXNlcjph"},
		{"proxy-auth: Token abcd1234", "abcd1234"},
		{"auth: Digest abcd1234", "abcd1234"},
		{"x_proxy_auth=mysecret999", "mysecret999"},
		{"Authorization: NTLM TlRMTVNTUAABAAAAB4IIog", "TlRMTVNTUAABAAAAB4IIog"},
		{"authorization: Bearer short7", "short7"},
	} {
		got := ScrubErrorText(tc.input)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("ScrubErrorText(%q) leaked %q: %q", tc.input, tc.secret, got)
		}
	}
}

func TestGuardWave4ScrubRegressions(t *testing.T) {
	// #1: Multi-parameter Digest and AWS4-HMAC-SHA256 headers without swallowing trailing JSON fields.
	digestJSON := `{"hdr":"Authorization: Digest username=\"Mufasa\", realm=\"testrealm\", nonce=\"dcd98b7102dd2f0e\", response=\"6629fae49393a053\"","ok":true}`
	gotDigest := ScrubErrorText(digestJSON)
	for _, secret := range []string{"Mufasa", "dcd98b7102dd2f0e", "6629fae49393a053"} {
		if strings.Contains(gotDigest, secret) {
			t.Fatalf("Digest header leaked %q: %q", secret, gotDigest)
		}
	}
	if !strings.Contains(gotDigest, `"ok":true`) {
		t.Fatalf("Digest scrubbing swallowed trailing JSON field: %q", gotDigest)
	}

	aws4 := `Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20261224/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=fe5f80f77d5fa3beca038a248ff027d0445342fe2855ddc963176630326f1024`
	gotAWS4 := ScrubErrorText(aws4)
	for _, secret := range []string{"AKIAIOSFODNN7EXAMPLE", "fe5f80f77d5fa3beca038a248ff027d0445342fe2855ddc963176630326f1024"} {
		if strings.Contains(gotAWS4, secret) {
			t.Fatalf("AWS4 header leaked %q: %q", secret, gotAWS4)
		}
	}

	// #2: Multi-value Cookie headers & quoted cookie values preserve benign theme=dark and trailing JSON.
	cookieJSON := `{"hdr":"Cookie: sid=\"sec;ret1\"; phpsessid=leak_cookie_2; theme=dark","ok":true}`
	gotCookie := ScrubErrorText(cookieJSON)
	for _, secret := range []string{"sec;ret1", "leak_cookie_2"} {
		if strings.Contains(gotCookie, secret) {
			t.Fatalf("Cookie header leaked %q: %q", secret, gotCookie)
		}
	}
	if !strings.Contains(gotCookie, "theme=dark") || !strings.Contains(gotCookie, `"ok":true`) {
		t.Fatalf("Cookie scrubbing over-redacted safe text: %q", gotCookie)
	}

	setCookie := `Set-Cookie: sid="quoted;secret_val"; HttpOnly; Secure`
	gotSetCookie := ScrubErrorText(setCookie)
	if strings.Contains(gotSetCookie, "quoted;secret_val") {
		t.Fatalf("Set-Cookie leaked quoted value: %q", gotSetCookie)
	}
	if !strings.Contains(gotSetCookie, "HttpOnly; Secure") {
		t.Fatalf("Set-Cookie dropped safe flags: %q", gotSetCookie)
	}

	// #3: Scheme-less proxy credentials with :port (incl. %3A), without false-positiving emails.
	for _, tc := range []struct {
		in, secret string
	}{
		{"dial tcp alice:hunter2@1.2.3.4:1080 failed", "hunter2"},
		{"dial tcp alice%3Ahunter2@proxy.example:8080 failed", "hunter2"},
		{"dial tcp u:p@[::1]:8080 failed", "u:p"},
	} {
		got := ScrubErrorText(tc.in)
		if strings.Contains(got, tc.secret) {
			t.Fatalf("scheme-less proxy leaked %q: %q", tc.secret, got)
		}
	}
	for _, safe := range []string{"error:alice@example.com", "mailto:bob@domain.org", "from:carol@company.io"} {
		if got := ScrubErrorText(safe); got != safe {
			t.Fatalf("safe email string was falsely redacted: %q -> %q", safe, got)
		}
	}

	// #4: Bare 3-segment JWTs.
	bareJWT := "invalid token eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4ifQ.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	if got := ScrubErrorText(bareJWT); strings.Contains(got, "eyJhbGci") || strings.Contains(got, "SflKxw") {
		t.Fatalf("bare JWT leaked: %q", got)
	}

	// #5: Bare key= and pass= with '=' only (never ':' JSON fields or prose).
	gotQuery := ScrubErrorText("https://api.example.com/v1?key=AIzaSySecret12345&pass=hunter2&v=1")
	for _, secret := range []string{"AIzaSySecret12345", "hunter2"} {
		if strings.Contains(gotQuery, secret) {
			t.Fatalf("bare query secret leaked %q: %q", secret, gotQuery)
		}
	}
	for _, safe := range []string{`{"key":"bookmark_node_1"}`, `key: instance_id`, `pass: true`} {
		if got := ScrubErrorText(safe); got != safe {
			t.Fatalf("safe colon KV was falsely redacted: %q -> %q", safe, got)
		}
	}

	// #6: 48+ char base64 / hex / alternating-case / slash-separated tokens
	// must all be scrubbed fail-closed (no isPathLike escape), while short
	// benign paths (<48 chars) stay intact.
	for _, tok := range []string{
		"AbCd/eFgH1234/iJkLmNoP/qRsTuVwXyZ01/23456789aBcD",
		"abcdef012345/abcdef012345/abcdef012345/abcdef012345",
		"ABCD/efgh/IJKL/mnop/QRST/uvwx/YZAB/cdef/1234/5678",
		"deadbeef123/cafebabe456/0123456789ab/fedcba987654",
	} {
		if got := ScrubErrorText(tok); strings.Contains(got, tok[:12]) {
			t.Fatalf("base64-like slashed token leaked: %q -> %q", tok, got)
		}
	}
	for _, shortPath := range []string{
		"/app/DeBrowser/profiles/inst1",
		"profiles/inst1/Default/Bookmarks",
	} {
		if got := ScrubErrorText(shortPath); got != shortPath {
			t.Fatalf("short path falsely redacted: %q -> %q", shortPath, got)
		}
	}
	// Scheme-less passwords containing '=' or ',' and underscore-prefixed JWTs must be scrubbed.
	for _, tc := range []struct {
		in, secret string
	}{
		{"dial tcp alice:sec=ret123@proxy.example:8080 failed", "sec=ret123"},
		{"dial tcp alice:sec,ret123@proxy.example:8080 failed", "sec,ret123"},
		{"jwt_eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2Q", "eyJhbGciOiJIUzI1NiJ9"},
	} {
		if got := ScrubErrorText(tc.in); strings.Contains(got, tc.secret) {
			t.Fatalf("credential leaked: %q -> %q", tc.in, got)
		}
	}
	// #1/#2: passwords containing "@", "\\", "/", "?", or "#" must be scrubbed
	// while preserving query emails and no-port email addresses.
	for _, tc := range []struct {
		in, secret, keep string
	}{
		{"http://admin:p@ssword123@proxy.example.com:8080/sub", "ssword123", "proxy.example.com:8080/sub"},
		{"http://admin:p\\ass@proxy.example.com:8080/sub", "p\\ass", "proxy.example.com:8080/sub"},
		{"https://u:p@host1?email=foo@bar.com", ":p@", "email=foo@bar.com"},
		{"dial tcp user:p@ss123@proxy.example.com:1080 failed", "ss123", "proxy.example.com:1080"},
		{"dial tcp user:p/a?s#s@proxy.example.com:1080 failed", "p/a?s#s", "proxy.example.com:1080"},
		{"error:alice@example.com", "", "error:alice@example.com"},
	} {
		got := ScrubErrorText(tc.in)
		if tc.secret != "" && strings.Contains(got, tc.secret) {
			t.Fatalf("credential leaked: %q -> %q", tc.in, got)
		}
		if tc.keep != "" && !strings.Contains(got, tc.keep) {
			t.Fatalf("expected %q preserved in %q -> %q", tc.keep, tc.in, got)
		}
	}
	// #3 (+ sibling): preserve header prefixes already sanitized by scrubCookieHeaders / authSchemeHeaderRe
	// while still redacting bare quoted Cookie values and KV/JSON cookie secrets.
	for _, tc := range []struct {
		in, secret, keep string
	}{
		{"Cookie: theme=dark; sid=secret123", "secret123", "Cookie: theme=dark; sid=***"},
		{"Set-Cookie: sid=secret123; HttpOnly; Secure", "secret123", "Set-Cookie: sid=***; HttpOnly; Secure"},
		{"Cookie: \"raw_secret_no_eq\"", "raw_secret_no_eq", ""},
		{"{\"cookie\":\"secret123\"}", "secret123", ""},
		{"Authorization: Digest username=\"Mufasa\", response=\"6629fae\"", "6629fae", "Authorization: Digest ***"},
		{"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig", "payload", "Authorization: Bearer ***"},
		{"Proxy-Authorization: Digest realm=\"x\", response=\"abc\"", "abc", "Proxy-Authorization: Digest ***"},
		{"Authorization: Bearer ***supersecret", "supersecret", "Authorization: Bearer ***"},
		{"Authorization: Digest ***supersecret", "supersecret", "Authorization: Digest ***"},
		{"x_auth: Digest response=\"abc\"", "abc", "x_auth: Digest ***"},
		{"proxy_auth: Digest realm=\"x\", response=\"abc\"", "abc", "proxy_auth: Digest ***"},
		{"proxy_authorization: Bearer abcdef123456", "abcdef123456", "proxy_authorization: Bearer ***"},
		{"proxy.authorization: Bearer abcdef123456", "abcdef123456", "proxy.authorization: Bearer ***"},
		{"proxy auth: Bearer abcdef123456", "abcdef123456", "proxy auth: Bearer ***"},
	} {
		got := ScrubErrorText(tc.in)
		if tc.secret != "" && strings.Contains(got, tc.secret) {
			t.Fatalf("header secret leaked: %q -> %q", tc.in, got)
		}
		if tc.keep != "" && !strings.Contains(got, tc.keep) {
			t.Fatalf("header prefix clobbered: %q -> %q (want %q)", tc.in, got, tc.keep)
		}
	}
}
