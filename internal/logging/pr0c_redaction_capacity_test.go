package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPR0C_UnifiedDeniedKeyMatcherAndPassphrase(t *testing.T) {
	// D1-P1-6 & D1-P2-2: sanitizeEvent and guardHandler must share one canonical
	// denied/sensitive key matcher covering all path/identity/blob/secret keys
	// plus passphrase.
	deniedKeys := []string{
		"password", "passwd", "passphrase", "pwd",
		"secret", "secret_ref", "token", "access_token",
		"cookie", "set-cookie", "url", "subscription_url",
		"user", "username", "user_name", "user-name",
		"auth", "authorization", "proxy_auth",
		"credential", "config", "config_json",
		"api_key", "api-key", "vault", "envelope", "blob",
		"dir", "path", "file", "filename", "root",
		"datadir", "data_dir", "profile_dir", "userdatadir", "database",
		"my_passphrase_field", "vault-passphrase",
	}

	meta := map[string]string{
		"safe_attempt": "3",
		"profile":      "inst-01",
	}
	for i, k := range deniedKeys {
		meta[k] = fmt.Sprintf("leaked_meta_val_%02d", i)
	}

	ev := Event{
		EventType: EventTypeRuntime,
		Category:  EventCategoryRuntime,
		Module:    "test",
		Action:    "check",
		Metadata:  meta,
	}
	sanitizeEvent(&ev)

	for i, k := range deniedKeys {
		if _, exists := ev.Metadata[k]; exists {
			t.Errorf("D1-P1-6/D1-P2-2: sanitizeEvent did not drop denied metadata key %q (val=%q)", k, ev.Metadata[k])
		}
		_ = i
	}
	if ev.Metadata["safe_attempt"] != "3" || ev.Metadata["profile"] != "inst-01" {
		t.Errorf("safe metadata keys lost: %+v", ev.Metadata)
	}

	// Same key set must be dropped by guardHandler (slog).
	var buf bytes.Buffer
	logger := slog.New(newGuardHandler(slog.NewJSONHandler(&buf, nil)))
	args := make([]any, 0, len(deniedKeys)*2+4)
	for i, k := range deniedKeys {
		args = append(args, k, fmt.Sprintf("leaked_slog_val_%02d", i))
	}
	args = append(args, "safe_attempt", "3")
	logger.Info("check", args...)
	out := buf.String()
	for i, k := range deniedKeys {
		val := fmt.Sprintf("leaked_slog_val_%02d", i)
		if strings.Contains(out, val) {
			t.Errorf("D1-P2-2: guardHandler leaked attr %q value %q", k, val)
		}
	}
	if !strings.Contains(out, `"safe_attempt":"3"`) {
		t.Errorf("guardHandler dropped safe attr: %s", out)
	}

	// Inline passphrase KV scrubbing.
	for _, tc := range []struct {
		in, secret string
	}{
		{"passphrase=super_secret_phrase_123", "super_secret_phrase_123"},
		{`{"passphrase":"my secret phrase"}`, "my secret phrase"},
		{"passphrase%3Durl_passphrase_456", "url_passphrase_456"},
	} {
		got := ScrubErrorText(tc.in)
		if strings.Contains(got, tc.secret) {
			t.Errorf("D1-P2-2: ScrubErrorText(%q) leaked %q -> %q", tc.in, tc.secret, got)
		}
	}
}

func TestPR0C_SanitizeEventScrubsAndCapsAllStringFields(t *testing.T) {
	// NEW-1: ALL string fields on Event must be scrubbed of credentials,
	// stripped of control chars, and length-capped while preserving benign IDs.
	longStr := strings.Repeat("a", 300)
	ev := Event{
		EventID:       "id-1\r\nAuthorization: ApiKey sec_evid_01",
		Timestamp:     "2026-12-25T10:00:00Z\x00token=sec_ts_02",
		EventType:     "client Bearer sec_evtype_03\x1b[31m",
		Category:      EventCategoryOperation,
		Module:        "mod https://u:sec_mod_04@proxy.test/x",
		Action:        "act password=sec_act_05 " + longStr,
		TargetType:    "inst Cookie: sid=sec_tt_06",
		TargetID:      "tid Set-Cookie: s=sec_tid_07; HttpOnly",
		OperationID:   "op api_key%3Dsec_opid_08",
		ParentEventID: "pe passphrase=sec_peid_09",
		Trigger:       "user Bearer tok$sec_trig_10",
		Status:        "ok token=sec_stat_11",
		ErrorCode:     "E1 secret=sec_ec_12",
		ErrorCategory: "cat pwd=sec_ecat_13",
		ErrorDetail:   "detail Bearer v1:sec_det_14",
		UserMessage:   "msg Authorization: HAWK id=\"1\", mac=\"sec_umsg_15\"",
	}
	sanitizeEvent(&ev)

	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, secret := range []string{
		"sec_evid_01", "sec_ts_02", "sec_evtype_03", "sec_mod_04",
		"sec_act_05", "sec_tt_06", "sec_tid_07", "sec_opid_08",
		"sec_peid_09", "sec_trig_10", "sec_stat_11", "sec_ec_12",
		"sec_ecat_13", "sec_det_14", "sec_umsg_15",
	} {
		if strings.Contains(s, secret) {
			t.Errorf("NEW-1: sanitizeEvent leaked %q in %s", secret, s)
		}
	}
	// Control characters must be stripped from identifier fields.
	for name, val := range map[string]string{
		"EventID":   ev.EventID,
		"Timestamp": ev.Timestamp,
		"EventType": ev.EventType,
	} {
		for i := 0; i < len(val); i++ {
			if val[i] < 0x20 || val[i] == 0x7f {
				t.Errorf("NEW-1: field %s retained control byte 0x%02x in %q", name, val[i], val)
			}
		}
	}
	// Oversized identifier field must be capped.
	if len(ev.Action) > 140 {
		t.Errorf("NEW-1: Event.Action not length-capped: len=%d", len(ev.Action))
	}

	// Benign identifiers must remain completely untouched.
	benign := Event{
		EventID:       "550e8400-e29b-41d4-a716-446655440000",
		Timestamp:     "2026-12-25T10:01:20.123456789Z",
		EventType:     "client_result",
		Category:      EventCategoryOperation,
		Module:        "浏览器实例",
		Action:        "instance.start",
		TargetType:    "instance",
		TargetID:      "inst-0001",
		OperationID:   "op-550e8400-e29b-41d4-a716-446655440000",
		ParentEventID: "evt-123456",
		Trigger:       "user",
		Status:        "success",
		ErrorCode:     "operation_failed",
		ErrorCategory: "failed",
	}
	want := benign
	sanitizeEvent(&benign)
	if benign.EventID != want.EventID || benign.EventType != want.EventType ||
		benign.Module != want.Module || benign.Action != want.Action ||
		benign.TargetType != want.TargetType || benign.TargetID != want.TargetID ||
		benign.OperationID != want.OperationID || benign.ParentEventID != want.ParentEventID ||
		benign.Trigger != want.Trigger || benign.Status != want.Status ||
		benign.ErrorCode != want.ErrorCode || benign.ErrorCategory != want.ErrorCategory {
		t.Errorf("benign event fields modified:\ngot:  %+v\nwant: %+v", benign, want)
	}
}

func TestPR0C_GuardWithGroupSanitization(t *testing.T) {
	// NEW-1: guardHandler.WithGroup must reject denied group names (dropping
	// child attrs) and scrub credentials/control chars from non-denied names.
	var buf bytes.Buffer
	base := slog.New(newGuardHandler(slog.NewJSONHandler(&buf, nil)))

	// 1. Denied group name must drop group and its child attrs.
	base.WithGroup("password").Info("denied-group", "value", "secret_child_111")
	base.WithGroup("api_key").With("nested", "secret_child_222").Info("denied-group-2")
	base.WithGroup("path").Info("denied-group-3", "dir_val", "secret_child_333")
	base.WithGroup("passphrase").Info("denied-group-4", "raw", "secret_child_444")

	// 2. Non-denied group name with embedded credential must be scrubbed.
	base.WithGroup("req Bearer supersecret_grp_555").Info("scrubbed-group", "ok", "yes")
	base.WithGroup("https://alice:grp_pass_666@proxy.test").Info("scrubbed-url-group", "ok", "yes")

	out := buf.String()
	for _, forbidden := range []string{
		"secret_child_111", "secret_child_222", "secret_child_333", "secret_child_444",
		"supersecret_grp_555", "grp_pass_666",
		`"password":{`, `"api_key":{`, `"path":{`, `"passphrase":{`,
	} {
		if strings.Contains(out, forbidden) {
			t.Errorf("NEW-1: WithGroup leaked %q in:\n%s", forbidden, out)
		}
	}
	if !strings.Contains(out, `"ok":"yes"`) {
		t.Errorf("benign child attr in scrubbed non-denied group was lost:\n%s", out)
	}
}

func TestPR0C_SchemeAgnosticAuthAndBearerDelimiters(t *testing.T) {
	// D1-P1-4, D1-P1-5, NEW-3: Any Authorization / Proxy-Authorization scheme,
	// special chars in tokens, Go fmt.Sprint(http.Header), and standalone Bearer.
	hdr := http.Header{
		"Authorization":       {"ApiKey sk-hdr-secret-999"},
		"Proxy-Authorization": {"Custom user$pass:123!#|@tok"},
		"X-Safe":              {"keep-me"},
	}
	cases := []struct {
		name   string
		input  string
		secret string
		keep   string
	}{
		{"apikey_scheme", "Authorization: ApiKey sk_live_123456", "sk_live_123456", ""},
		{"oauth_scheme", `Authorization: OAuth oauth_consumer_key="abc", oauth_token="oauth_tok_777", oauth_signature="sig_888=="`, "oauth_tok_777", ""},
		{"oauth_sig", `Authorization: OAuth oauth_consumer_key="abc", oauth_token="oauth_tok_777", oauth_signature="sig_888=="`, "sig_888", ""},
		{"dpop_scheme", "Authorization: DPOP eyJhbGciOiJIUzI1NiJ9.dpop_payload_111.sig222", "dpop_payload_111", ""},
		{"hawk_scheme", `Authorization: HAWK id="dh37fgj492je", ts="1353832234", mac="hawk_mac_secret_333"`, "hawk_mac_secret_333", ""},
		{"bot_scheme", "Authorization: Bot MTIzNDU2.bot_secret_444.xyz", "bot_secret_444", ""},
		{"ssws_scheme", "Authorization: SSWS 00ssws_secret_555", "00ssws_secret_555", ""},
		{"proxy_auth_custom", "Proxy-Authorization: CustomRealm my$secret@host:999!#|%3D", "secret", ""},
		{"bearer_dollar", "Authorization: Bearer tok$secret123", "secret123", "Authorization: Bearer ***"},
		{"bearer_colon_short_prefix", "Bearer v1:secret999", "secret999", "Bearer ***"},
		{"bearer_percent", "Authorization: Bearer tok%3Dsecret999", "secret999", "Authorization: Bearer ***"},
		{"bearer_special_chars", "Bearer user@dom:pass!#|sec888", "sec888", "Bearer ***"},
		{"http_header_sprint_auth", fmt.Sprint(hdr), "sk-hdr-secret-999", "X-Safe:[keep-me]"},
		{"http_header_sprint_proxy", fmt.Sprint(hdr), "pass:123", "X-Safe:[keep-me]"},
		{"json_embedded_apikey", `{"hdr":"Authorization: ApiKey sk_json_secret_111","ok":true}`, "sk_json_secret_111", `"ok":true`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubErrorText(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Errorf("leaked %q in ScrubErrorText(%q) -> %q", tc.secret, tc.input, got)
			}
			if tc.keep != "" && !strings.Contains(got, tc.keep) {
				t.Errorf("expected %q preserved in %q -> %q", tc.keep, tc.input, got)
			}
		})
	}
}

func TestPR0C_URLEncodedKVDelimiter(t *testing.T) {
	// D1-P1-5: URL-encoded %3D / %3d KV delimiters must be scrubbed even when
	// no literal ':' or '=' is present in the string.
	cases := []struct {
		input  string
		secret string
	}{
		{"token%3Dsecret_upper_111", "secret_upper_111"},
		{"api_key%3dsecret_lower_222", "secret_lower_222"},
		{"password%3Dhunter2_333", "hunter2_333"},
		{"passphrase%3Dmy_phrase_444", "my_phrase_444"},
		{"pass%3Dbare_pass_555", "bare_pass_555"},
		{"key%3DAIzaSecret666", "AIzaSecret666"},
		{"https://example.com/?r=http%3A%2F%2Ffoo%3Ftoken%3Dnested_777%26ok%3D1", "nested_777"},
		{"foo%26auth%3Dencoded_auth_888", "encoded_auth_888"},
	}
	for _, tc := range cases {
		got := ScrubErrorText(tc.input)
		if strings.Contains(got, tc.secret) {
			t.Errorf("D1-P1-5: ScrubErrorText(%q) leaked %q -> %q", tc.input, tc.secret, got)
		}
	}
}

func TestPR0C_RFC6265CommaFoldedSetCookie(t *testing.T) {
	// D1-P1-2: Comma-folded Set-Cookie headers (including Expires=Wed, 21 Oct ...)
	// must redact every non-RFC-6265-attribute name=value pair.
	cases := []struct {
		name    string
		input   string
		secrets []string
		keep    []string
	}{
		{
			name:    "two_cookies_comma_folded",
			input:   "Set-Cookie: a=secret_cookie_1; Path=/; HttpOnly, b=secret_cookie_2; Path=/; Secure",
			secrets: []string{"secret_cookie_1", "secret_cookie_2"},
			keep:    []string{"Path=/", "HttpOnly", "Secure"},
		},
		{
			name:    "expires_with_comma_then_second_cookie",
			input:   "Set-Cookie: sid=secret_sid_1; Expires=Wed, 21 Oct 2015 07:28:00 GMT; Path=/; SameSite=Lax, csrf=secret_csrf_2; Max-Age=3600; Domain=.example.com; Priority=High; Partitioned",
			secrets: []string{"secret_sid_1", "secret_csrf_2"},
			keep:    []string{"Expires=Wed, 21 Oct 2015 07:28:00 GMT", "Path=/", "SameSite=Lax", "Max-Age=3600", "Domain=.example.com", "Priority=High", "Partitioned"},
		},
		{
			name:    "expires_directly_followed_by_comma_cookie",
			input:   "Set-Cookie: sid=secret_a1; Expires=Wed, 21 Oct 2015 07:28:00 GMT, second=secret_b2; HttpOnly",
			secrets: []string{"secret_a1", "secret_b2"},
			keep:    []string{"Expires=Wed, 21 Oct 2015 07:28:00 GMT", "HttpOnly"},
		},
		{
			name:    "quoted_value_with_comma_and_semicolon",
			input:   `Set-Cookie: a="sec,1;val"; HttpOnly, b="sec,2;val"; Secure, c=secret_c3`,
			secrets: []string{"sec,1;val", "sec,2;val", "secret_c3"},
			keep:    []string{"HttpOnly", "Secure"},
		},
		{
			name:    "http_header_sprint_set_cookie",
			input:   fmt.Sprint(http.Header{"Set-Cookie": {"a=hdr_sec_1; Path=/", "b=hdr_sec_2; HttpOnly"}}),
			secrets: []string{"hdr_sec_1", "hdr_sec_2"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubErrorText(tc.input)
			for _, sec := range tc.secrets {
				if strings.Contains(got, sec) {
					t.Errorf("D1-P1-2: leaked %q in %q -> %q", sec, tc.input, got)
				}
			}
			for _, k := range tc.keep {
				if !strings.Contains(got, k) {
					t.Errorf("D1-P1-2: dropped RFC 6265 attribute %q in %q -> %q", k, tc.input, got)
				}
			}
		})
	}
}

func TestPR0C_NoIsPathLikeHighEntropyEscape(t *testing.T) {
	// D1-P2-1: 48+ char slash-separated high-entropy tokens must never escape
	// longTokenRe via path heuristics.
	tokens := []string{
		"deadbeef123/cafebabe456/0123456789ab/fedcba987654",
		"deadbeef123/cafebabe456/aabbccdd789/eeff00112233",
		"sklive123/token456/secret789/abcdef012/ghijkl345",
		"x9k2m7p4/q8w3e6r1/t5y0u2i8/o4p7a3s9/d6f1g8h2/z3c5v7b9",
	}
	for _, tok := range tokens {
		got := ScrubErrorText(tok)
		if got != "***" {
			t.Errorf("D1-P2-1: 48+ char slashed token escaped redaction: ScrubErrorText(%q) = %q, want ***", tok, got)
		}
	}
}

func TestPR0C_CapacityEvictionPriorityRunOpError(t *testing.T) {
	// D1-P2-7: Eviction must delete run FIRST, operation SECOND, error LAST,
	// regardless of alphabetical category names or error having an older date.
	sys, layout := testSystem(t)
	defer func() { _ = sys.Close() }()

	// Make error OLDEST, operation MIDDLE, run NEWEST — each ~1 MB.
	sErr := seedClosedFile(t, layout.Logs, "error-2025-12-01.log", 5000, 200)
	sOp := seedClosedFile(t, layout.Logs, "operation-2025-12-15.log", 5000, 200)
	sRun := seedClosedFile(t, layout.Logs, "run-2026-01-10.log", 5000, 200)

	// Step 1: Shrink so only 1 file needs eviction -> MUST evict run first!
	limit1 := sErr + sOp + (200 << 10)
	if _, err := sys.SetCapacityLimit(limit1); err != nil {
		t.Fatalf("SetCapacityLimit(limit1): %v", err)
	}
	if _, err := os.Stat(filepath.Join(layout.Logs, "run-2026-01-10.log")); !os.IsNotExist(err) {
		t.Fatalf("D1-P2-7: expected run file evicted first, still exists")
	}
	if _, err := os.Stat(filepath.Join(layout.Logs, "operation-2025-12-15.log")); err != nil {
		t.Fatalf("D1-P2-7: operation file evicted before run")
	}
	if _, err := os.Stat(filepath.Join(layout.Logs, "error-2025-12-01.log")); err != nil {
		t.Fatalf("D1-P2-7: error file evicted before run")
	}

	// Step 2: Shrink so 1 more file needs eviction -> MUST evict operation second, keep error!
	limit2 := sErr + (200 << 10)
	if limit2 < MinCapacityBytes {
		limit2 = MinCapacityBytes
	}
	// Ensure total > limit2 by checking actual size.
	_ = sRun
	if _, err := sys.SetCapacityLimit(limit2); err != nil {
		t.Fatalf("SetCapacityLimit(limit2): %v", err)
	}
	if _, err := os.Stat(filepath.Join(layout.Logs, "operation-2025-12-15.log")); !os.IsNotExist(err) {
		t.Fatalf("D1-P2-7: expected operation file evicted second, still exists")
	}
	if _, err := os.Stat(filepath.Join(layout.Logs, "error-2025-12-01.log")); err != nil {
		t.Fatalf("D1-P2-7: error file should survive until last")
	}
}

func TestPR0C_DynamicActiveRollCeilingEnforcesMinCapacity(t *testing.T) {
	// D1-P2-3: With 1 MB MinCapacityBytes, dynamic active roll ceiling
	// min(2MB, limit/4) = 256 KB ensures 3 active files stay <= 768 KB <= 1 MB.
	sys, _ := testSystem(t)
	defer func() { _ = sys.Close() }()

	if _, err := sys.SetCapacityLimit(MinCapacityBytes); err != nil {
		t.Fatalf("SetCapacityLimit(1MB): %v", err)
	}

	payload := strings.Repeat("z", 16*1024) + "\n"
	for _, cat := range []Category{CategoryRun, CategoryOperation, CategoryError} {
		// Write ~600 KB to EACH of the 3 categories (1.8 MB total > 1 MB).
		for i := 0; i < 38; i++ {
			if _, err := sys.writers[cat].Write([]byte(payload)); err != nil {
				t.Fatalf("write %s: %v", cat, err)
			}
		}
	}
	if err := sys.EnforceCapacity(); err != nil {
		t.Fatalf("EnforceCapacity: %v", err)
	}
	if got := sys.TotalBytes(); got > MinCapacityBytes {
		t.Fatalf("D1-P2-3: 3 active streams under 1MB limit could not be enforced: TotalBytes=%d > %d", got, MinCapacityBytes)
	}
}

func TestPR0C_SetCapacityLimitRollbackOnError(t *testing.T) {
	// SetCapacityLimit must not permanently mutate capacityLimit when cleanup fails.
	sys, layout := testSystem(t)
	defer func() { _ = sys.Close() }()

	if _, err := sys.SetCapacityLimit(20 << 20); err != nil {
		t.Fatal(err)
	}
	seedClosedFile(t, layout.Logs, "run-2026-01-01.log", 7000, 200) // ~1.4 MB

	origRemove := removeLogFile
	t.Cleanup(func() { removeLogFile = origRemove })
	removeLogFile = func(string) error {
		return errors.New("permission denied")
	}

	if _, err := sys.SetCapacityLimit(MinCapacityBytes); err == nil {
		t.Fatal("expected SetCapacityLimit error when remove fails")
	}
	if got := sys.CapacityLimit(); got != 20<<20 {
		t.Fatalf("SetCapacityLimit mutated limit on failure: got %d, want %d", got, 20<<20)
	}
}

func TestPR0C_SinglePassEnforceCapacityScan(t *testing.T) {
	// enforceCapacity must compute totalBytes and collect closed-file eviction
	// candidates in ONE directory scan per category (3 ReadDir calls, not 6).
	sys, layout := testSystem(t)
	defer func() { _ = sys.Close() }()

	seedClosedFile(t, layout.Logs, "run-2026-01-01.log", 7000, 200) // ~1.4 MB

	var scanCount int
	origReadDir := readLogDir
	t.Cleanup(func() { readLogDir = origReadDir })
	readLogDir = func(name string) ([]os.DirEntry, error) {
		scanCount++
		return origReadDir(name)
	}

	if _, err := sys.SetCapacityLimit(MinCapacityBytes); err != nil {
		t.Fatalf("SetCapacityLimit: %v", err)
	}
	if scanCount != 3 {
		t.Fatalf("SetCapacityLimit over-capacity performed %d ReadDir calls, want 3 (single pass across 3 categories)", scanCount)
	}

	// Seed again and test EnforceCapacity directly.
	seedClosedFile(t, layout.Logs, "operation-2026-01-01.log", 7000, 200)
	scanCount = 0
	if err := sys.EnforceCapacity(); err != nil {
		t.Fatalf("EnforceCapacity: %v", err)
	}
	if scanCount != 3 {
		t.Fatalf("EnforceCapacity over-capacity performed %d ReadDir calls, want 3 (single pass across 3 categories)", scanCount)
	}
}

func TestPR0C_DynamicActiveRollShrinksOversizedActiveFile(t *testing.T) {
	// When capacity shrinks from default (100 MB) to MinCapacityBytes (1 MB)
	// while an active file is already 1.5 MB (> 256 KB new roll ceiling),
	// SetCapacityLimit rolls and evicts the oversized volume immediately.
	sys, _ := testSystem(t)
	defer func() { _ = sys.Close() }()

	payload := strings.Repeat("m", 32*1024) + "\n"
	for i := 0; i < 48; i++ { // ~1.5 MB in active run file
		if _, err := sys.writers[CategoryRun].Write([]byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if sys.TotalBytes() <= MinCapacityBytes {
		t.Fatalf("precondition failed: TotalBytes=%d <= 1MB", sys.TotalBytes())
	}
	used, err := sys.SetCapacityLimit(MinCapacityBytes)
	if err != nil {
		t.Fatalf("SetCapacityLimit(1MB): %v", err)
	}
	if used > MinCapacityBytes || sys.TotalBytes() > MinCapacityBytes {
		t.Fatalf("oversized active file not rolled/evicted on shrink: used=%d total=%d limit=%d", used, sys.TotalBytes(), MinCapacityBytes)
	}
}
