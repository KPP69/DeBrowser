package service

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/paths"
)

func BenchmarkLogExportFilterAndStream(b *testing.B) {
	layout, err := paths.Resolve(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	if err := layout.Ensure(); err != nil {
		b.Fatal(err)
	}
	cfg := config.Config{Layout: layout, LogLevel: "info"}
	db, err := database.Open(layout.DatabaseFile)
	if err != nil {
		b.Fatalf("database.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(context.Background()); err != nil {
		b.Fatalf("Migrate: %v", err)
	}
	logs, err := logging.NewSystem(cfg)
	if err != nil {
		b.Fatalf("NewSystem: %v", err)
	}
	defer func() { _ = logs.Close() }()
	appSvc, err := NewAppService(cfg, db, logs.Logger())
	if err != nil {
		b.Fatalf("NewAppService: %v", err)
	}
	svc := NewDataService(db, logs, appSvc)

	// Seed 150 operations (50 failing with error records, 100 succeeding) + 50 runtime events.
	for i := 0; i < 150; i++ {
		opID := fmt.Sprintf("op-bench-%04d", i)
		op := logs.BeginOperation(opID, "浏览器实例", "instance.start", "instance", fmt.Sprintf("inst-%04d", i), "user")
		op.Step("校验配置", logging.StatusSuccess, map[string]string{"step": "validate"})
		if i%3 == 0 {
			op.Fail(errString("启动失败：无法连接到目标路径 C:\\Users\\alice\\AppData\\Local\\Temp\\x"), "start_failed", "runtime", "启动失败，请检查配置")
		} else {
			op.Succeed(map[string]string{"result": "ok"})
		}
	}
	for i := 0; i < 50; i++ {
		logs.RecordRuntime("应用", "heartbeat", logging.StatusInfo, map[string]string{"seq": fmt.Sprintf("%d", i)})
	}

	outDir := b.TempDir()
	dest := filepath.Join(outDir, "export.zip")
	svc.SavePathPicker = func(string) (string, error) { return dest, nil }

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := svc.ExportRecords("", "error", "", ""); err != nil {
			b.Fatalf("ExportRecords: %v", err)
		}
	}
}
