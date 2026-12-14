package logging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/paths"
)

func BenchmarkLoggingWrite(b *testing.B) {
	layout, err := paths.Resolve(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	if err := layout.Ensure(); err != nil {
		b.Fatal(err)
	}
	sys, err := NewSystem(config.Config{Layout: layout, LogLevel: "info"})
	if err != nil {
		b.Fatalf("NewSystem: %v", err)
	}
	defer func() { _ = sys.Close() }()

	ev := Event{
		EventType:   EventTypeOperationResult,
		Category:    EventCategoryOperation,
		Module:      "浏览器实例",
		Action:      "instance.start",
		TargetType:  "instance",
		TargetID:    "inst-0001",
		OperationID: "op-bench-0001",
		Trigger:     "user",
		Status:      StatusSuccess,
		DurationMs:  42,
		Metadata: map[string]string{
			"kernel":   "chromium-130",
			"headless": "false",
			"attempt":  "1",
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sys.RecordEvent(ev)
	}
}

func BenchmarkLoggingGuard(b *testing.B) {
	base := slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{
		Level:       slog.LevelInfo,
		ReplaceAttr: renameAttr,
	})
	h := newGuardHandler(base)
	ctx := context.Background()
	now := time.Now()
	sampleErr := errors.New("dial tcp https://user:secretpass@example.com/sub?token=abcdef123456 failed: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := slog.NewRecord(now, slog.LevelError, "operation failed for https://u:p@host.local/path", 0)
		rec.AddAttrs(
			slog.String("module", "instance"),
			slog.String("action", "start"),
			slog.String("password", "hunter2"),
			slog.String("api_key", "sk-1234567890"),
			slog.String("instance_id", "inst-12345"),
			slog.Any("error", sampleErr),
		)
		if err := h.Handle(ctx, rec); err != nil {
			b.Fatal(err)
		}
	}
}
