package logging

import (
	"testing"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/paths"
)

func BenchmarkLoggingTotalBytesVsFastPath(b *testing.B) {
	sys, err := NewSystem(config.Config{Layout: paths.Layout{Logs: b.TempDir()}})
	if err != nil {
		b.Fatalf("NewSystem: %v", err)
	}
	defer sys.Close()
	for i := 0; i < 64; i++ {
		sys.RecordLifecycle("bench event", StatusSuccess, nil)
	}

	b.Run("DiskTotalBytes", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = sys.TotalBytes()
		}
	})

	b.Run("FastTotalBytes", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = sys.FastTotalBytes()
		}
	})

	b.Run("EnforceThrottledUnderLimit", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			sys.enforceThrottled()
		}
	})
}
