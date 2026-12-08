package service

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPBT_RedactPathsPreservesValidJSON verifies that redactPaths always
// outputs 100% valid JSON Lines for arbitrary strings containing quotes,
// Chinese punctuation, Windows/UNC/Unix paths, and never leaks raw paths.
func TestPBT_RedactPathsPreservesValidJSON(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[A-Za-z0-9_]{3,10}`).Draw(rt, "user")
		file := rapid.StringMatching(`[A-Za-z0-9_.-]{3,12}`).Draw(rt, "file")
		prefix := rapid.SampledFrom([]string{"打开失败：", "读取错误 ", `path="`, ""}).Draw(rt, "prefix")
		winPath := `C:\Users\` + user + `\AppData\Local\` + file
		uncPath := `\\fileserver\share\` + user + `\` + file

		rec := map[string]any{
			"event":   prefix + winPath + "；详情：" + uncPath,
			"nested":  map[string]any{"err": `failed at "` + winPath + `"`},
			"url":     "https://example.com/path/ok",
			"safeNum": 42,
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			rt.Fatal(err)
		}

		out := redactPaths(raw)
		if !json.Valid(out) {
			rt.Fatalf("redactPaths corrupted JSON:\nin:  %s\nout: %s", raw, out)
		}
		if err := validateJSONLines(out); err != nil {
			rt.Fatalf("validateJSONLines failed: %v", err)
		}
		s := string(out)
		if strings.Contains(s, user) {
			rt.Fatalf("user path segment %q leaked in redacted output: %s", user, s)
		}
		if !strings.Contains(s, "https://example.com/path/ok") {
			rt.Fatalf("safe URL was corrupted: %s", s)
		}
	})
}

// TestPBT_ScanForSecretsDetectsLeaks verifies ScanForSecrets flags unredacted
// credentials while allowing already-redacted placeholders.
func TestPBT_ScanForSecretsDetectsLeaks(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		secret := rapid.StringMatching(`[A-Za-z0-9]{12,24}`).Draw(rt, "secret")
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")
		var sample string
		switch kind {
		case 0:
			sample = `{"msg":"Bearer ` + secret + `"}`
		case 1:
			sample = `{"api_key":"` + secret + `"}`
		case 2:
			sample = `{"msg":"https://example.com/sub?token=` + secret + `"}`
		case 3:
			sample = `{"msg":"http://admin:` + secret + `@proxy.example.com:8080"}`
		}
		if err := ScanForSecrets([]byte(sample)); err == nil {
			rt.Fatalf("ScanForSecrets missed credential in %s", sample)
		}
		redacted := `{"api_key":"[REDACTED]","token":"***"}`
		if err := ScanForSecrets([]byte(redacted)); err != nil {
			rt.Fatalf("ScanForSecrets rejected redacted placeholder: %v", err)
		}
	})
}
