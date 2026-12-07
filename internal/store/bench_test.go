package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
)

func BenchmarkStoreConcurrentReads(b *testing.B) {
	dir := b.TempDir()
	db, err := database.OpenWithOptions(filepath.Join(dir, "bench.db"), database.Options{})
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		b.Fatalf("migrate: %v", err)
	}
	st := New(db)
	for i := 0; i < 100; i++ {
		if _, err := st.CreateInstance(ctx, model.Instance{
			ID:          fmt.Sprintf("inst-%03d", i),
			Name:        fmt.Sprintf("Instance %03d", i),
			KernelID:    "k-1",
			UserDataDir: filepath.Join(dir, fmt.Sprintf("p-%03d", i)),
			Status:      model.StatusStopped,
			SortOrder:   i,
		}); err != nil {
			b.Fatalf("create: %v", err)
		}
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := st.ListInstances(ctx); err != nil {
				b.Errorf("ListInstances: %v", err)
			}
		}
	})
}
