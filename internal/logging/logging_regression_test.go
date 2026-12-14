package logging

import (
	"errors"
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

func TestStreamLinesEarlyAbortStopsScanning(t *testing.T) {
	sys, _ := testSystem(t)

	for i := range 5 {
		sys.RecordEvent(Event{
			EventType: EventTypeRuntime,
			Category:  EventCategoryRuntime,
			Module:    "test",
			Action:    "step",
			TargetID:  string(rune('a' + i)),
			Timestamp: time.Now().Add(time.Duration(i) * time.Second).Format(time.RFC3339),
		})
	}

	stopErr := errors.New("abort on second line")
	seen := 0
	_, err := sys.StreamLines(EventCategoryRuntime, time.Time{}, time.Time{}, func(_ []byte, _ RecordRef) error {
		seen++
		if seen == 2 {
			return stopErr
		}
		return nil
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("err = %v, want %v", err, stopErr)
	}
	if seen != 2 {
		t.Fatalf("seen = %d, want 2 (early abort)", seen)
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
	files := sys.Files(CategoryRun)
	if len(files) != 1 {
		t.Fatalf("expected closed rolled-over volume to be deleted immediately; got %d files (%d bytes)", len(files), sys.TotalBytes())
	}
}
