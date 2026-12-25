package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
)

func BenchmarkStoreInstancesListAndGet(b *testing.B) {
	db, err := database.Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatalf("database.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		b.Fatalf("Migrate: %v", err)
	}
	s := New(db)
	if _, err := s.CreateExternalBrowser(ctx, model.ExternalBrowser{
		ID:             "kernel-1",
		Name:           "Chromium",
		ExecutablePath: `C:\Browsers\chromium\chrome.exe`,
	}); err != nil {
		b.Fatalf("CreateExternalBrowser: %v", err)
	}

	var ids []string
	for i := 0; i < 50; i++ {
		in, err := s.CreateInstance(ctx, model.Instance{
			Name:          fmt.Sprintf("实例-%03d", i),
			KernelID:      "kernel-1",
			KernelName:    "Chromium",
			KernelVersion: "130.0",
			UserDataDir:   fmt.Sprintf("profiles/inst-%03d", i),
			StartURL:      "https://example.com",
			SortOrder:     i,
		})
		if err != nil {
			b.Fatalf("CreateInstance: %v", err)
		}
		ids = append(ids, in.ID)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		list, err := s.ListInstances(ctx)
		if err != nil || len(list) != 50 {
			b.Fatalf("ListInstances: len=%d err=%v", len(list), err)
		}
		if _, err := s.GetInstance(ctx, ids[i%len(ids)]); err != nil {
			b.Fatalf("GetInstance: %v", err)
		}
	}
}
