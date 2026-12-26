package logging

import (
	"fmt"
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
	if runFiles != 1 {
		t.Fatalf("expected closed rolled-over volume to be deleted immediately; got %d files (%d bytes)", runFiles, sys.TotalBytes())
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
	unixPath := "/home/alice/projects/DeBrowser/data/profiles/instance-01"
	winPath := `C:\Users\alice\AppData\Local\DeBrowser\data\profiles\inst1`

	sys.Logger().Info(
		"received token "+msgToken+" at "+unixPath,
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
	if !strings.Contains(out, unixPath) {
		t.Fatalf("normal unix file path was wrongly redacted:\n%s", out)
	}
	if !strings.Contains(out, "successfully") {
		t.Fatalf("normal short text was wrongly redacted:\n%s", out)
	}
}

func TestGuardScrubsAuthorizationBearerHeader(t *testing.T) {
	got := ScrubErrorText("Authorization: Bearer short123 failed")
	if strings.Contains(got, "short123") {
		t.Fatalf("short bearer token leaked in scrubbed text: %q", got)
	}
	if !strings.Contains(got, "Bearer ***") && !strings.Contains(got, "Authorization=***") {
		t.Fatalf("expected redaction marker in scrubbed text: %q", got)
	}
}

func TestGuardScrubsURLPasswordContainingAtSign(t *testing.T) {
	got := ScrubErrorText("dial socks5://user:p@ss@word123@proxy.example.com:1080/path?x=1 contact bob@example.com")
	for _, leak := range []string{"user:", "p@ss", "word123"} {
		if strings.Contains(got, leak) {
			t.Fatalf("URL credential containing @ leaked %q in %q", leak, got)
		}
	}
	if !strings.Contains(got, "socks5://***@proxy.example.com:1080/path?x=1") {
		t.Fatalf("expected full authority userinfo scrubbed, got %q", got)
	}
	if !strings.Contains(got, "contact bob@example.com") {
		t.Fatalf("trailing text after whitespace should not be swallowed, got %q", got)
	}
}

func TestSanitizeEventScrubsTargetID(t *testing.T) {
	ev := Event{
		TargetID: "https://alice:s3cr@t@sub.example/feed?token=abcdef123456",
	}
	sanitizeEvent(&ev)
	for _, leak := range []string{"alice", "s3cr@t", "abcdef123456"} {
		if strings.Contains(ev.TargetID, leak) {
			t.Fatalf("TargetID leaked credential %q: %q", leak, ev.TargetID)
		}
	}
}
