package service

import (
	"encoding/json"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/logging"
)

// TestLogExportInfoRangeMatchesExportAcrossTimezonesProp samples 5 seeds × 20
// randomized (timezone offset -12..+14, UTC timestamp) pairs (100 samples) and
// verifies that exporting the exact [EarliestDate, LatestDate] reported by
// GetLogExportInfo always includes all reported records.
func TestLogExportInfoRangeMatchesExportAcrossTimezonesProp(t *testing.T) {
	origLocal := time.Local
	defer func() { time.Local = origLocal }()

	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for seed := uint64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*1009+7))
		for sample := range 20 {
			offHours := -12 + rng.IntN(27) // [-12, +14]
			time.Local = time.FixedZone("TZ", offHours*3600)
			ts := baseTime.Add(time.Duration(rng.IntN(365*24*60)) * time.Minute).Format(time.RFC3339)

			f := newDiagFixture(t)
			f.logs.RecordEvent(logging.Event{
				EventType: logging.EventTypeRuntime,
				Category:  logging.EventCategoryRuntime,
				Timestamp: ts,
				Module:    "test",
				Action:    "tz_prop",
				Status:    logging.StatusSuccess,
			})
			info, err := f.svc.GetLogExportInfo("runtime")
			if err != nil || !info.HasRecords || info.RecordCount != 1 {
				t.Fatalf("seed=%d sample=%d off=%d ts=%s GetLogExportInfo = %+v, %v", seed, sample, offHours, ts, info, err)
			}
			dest := filepath.Join(t.TempDir(), "tz.zip")
			f.svc.SavePathPicker = func(string) (string, error) { return dest, nil }
			if _, err := f.svc.ExportRecords("", "runtime", info.EarliestDate, info.LatestDate); err != nil {
				t.Fatalf("seed=%d sample=%d off=%d ts=%s ExportRecords: %v", seed, sample, offHours, ts, err)
			}
			files := openZip(t, dest)
			var m struct {
				TotalRecords int `json:"totalRecords"`
			}
			if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
				t.Fatal(err)
			}
			if m.TotalRecords < 1 {
				t.Fatalf("seed=%d sample=%d off=%d ts=%s: GetLogExportInfo=[%s,%s] exported 0 records",
					seed, sample, offHours, ts, info.EarliestDate, info.LatestDate)
			}
		}
	}
}
