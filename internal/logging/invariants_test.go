package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// TestGuardHandlerScrubsMessageAndAllStringAttrs verifies INV-24:
// guardHandler must scrub sensitive tokens/credentials from r.Message
// and from every string attribute regardless of key name.
func TestGuardHandlerScrubsMessageAndAllStringAttrs(t *testing.T) {
	var buf bytes.Buffer
	h := newGuardHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logger := slog.New(h)

	logger.Info("failed fetching https://alice:s3cr3t@example.com/sub?token=xyz",
		"detail", "proxy=http://bob:p4ss@10.0.0.1:7890",
		"note", "Authorization: Bearer super_secret_token_12345",
	)

	out := buf.String()
	for _, forbidden := range []string{"s3cr3t", "p4ss", "alice:s3cr3t", "bob:p4ss", "super_secret_token_12345"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("INV-24 violated: secret %q leaked into log output: %s", forbidden, out)
		}
	}
}

// TestWriterPatternMatchesOver999Volumes verifies INV-12:
// volume numbers >= 1000 must still match categoryWriter.pattern.
func TestWriterPatternMatchesOver999Volumes(t *testing.T) {
	w, err := newCategoryWriter(t.TempDir(), "run", Policy{RetentionDays: 30, CapBytes: 2 << 20})
	if err != nil {
		t.Fatalf("newCategoryWriter: %v", err)
	}
	defer func() { _ = w.Close() }()

	for _, name := range []string{
		"run-2026-12-08.log",
		"run-2026-12-08.001.log",
		"run-2026-12-08.999.log",
		"run-2026-12-08.1000.log",
		"run-2026-12-08.12345.log",
	} {
		if !w.pattern.MatchString(name) {
			t.Fatalf("INV-12 violated: pattern failed to match %q", name)
		}
	}
	_ = context.Background()
}
