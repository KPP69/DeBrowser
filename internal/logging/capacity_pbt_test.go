package logging

import (
	"fmt"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/paths"
	"pgregory.net/rapid"
)

// TestPBT_CapacityAccountingAndConvergence verifies that across real log
// categories (run, operation, error), FastTotalBytes stays consistent with
// TotalBytes after writes and blocking SetCapacityLimit reductions.
func TestPBT_CapacityAccountingAndConvergence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		sys, err := NewSystem(config.Config{
			Layout:   paths.Layout{Logs: dir},
			LogLevel: "info",
		})
		if err != nil {
			rt.Fatalf("NewSystem: %v", err)
		}
		defer sys.Close()

		nWrites := rapid.IntRange(5, 30).Draw(rt, "nWrites")
		payload := strings.Repeat("x", rapid.IntRange(32, 200).Draw(rt, "payloadLen"))
		for i := 0; i < nWrites; i++ {
			cat := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cat-%d", i))
			switch cat {
			case 0:
				sys.Logger().Info("pbt-run", "seq", i, "note", payload)
			case 1:
				sys.RecordEvent(Event{
					EventType: EventTypeOperationResult,
					Category:  EventCategoryOperation,
					Module:    "测试",
					Action:    "pbt.op",
					Status:    StatusSuccess,
				})
			case 2:
				sys.Logger().Error("pbt-err", "seq", i, "note", payload)
			}
		}

		fast := sys.FastTotalBytes()
		disk := sys.TotalBytes()
		if fast != disk {
			rt.Fatalf("FastTotalBytes (%d) != TotalBytes (%d)", fast, disk)
		}

		limitMB := rapid.IntRange(1, 10).Draw(rt, "limitMB")
		used, err := sys.SetCapacityLimit(int64(limitMB) << 20)
		if err != nil {
			rt.Fatalf("SetCapacityLimit(%d MB): %v", limitMB, err)
		}
		if used != sys.TotalBytes() {
			rt.Fatalf("SetCapacityLimit returned used=%d != TotalBytes=%d", used, sys.TotalBytes())
		}
		if sys.FastTotalBytes() != sys.TotalBytes() {
			rt.Fatalf("post-SetCapacityLimit FastTotalBytes (%d) != TotalBytes (%d)", sys.FastTotalBytes(), sys.TotalBytes())
		}
	})
}
