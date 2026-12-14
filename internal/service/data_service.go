package service

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/version"
)

// DataService backs the data-management page: application/database status,
// unified logging stats/capacity, and per-category record exports.
type DataService struct {
	db   *database.DB
	logs *logging.System
	app  *AppService

	// SavePathPicker asks the user where to save an export ("" = cancelled).
	SavePathPicker func(defaultName string) (string, error)
	// replaceFile atomically replaces dest with the finished temp archive.
	replaceFile func(src, dst string) error

	mu         sync.Mutex
	lastExport *ExportSummary
}

// NewDataService builds the service.
func NewDataService(db *database.DB, logs *logging.System, app *AppService) *DataService {
	return &DataService{db: db, logs: logs, app: app, replaceFile: platformReplaceFile}
}

// CategoryView is the live on-disk view of one log category.
type CategoryView struct {
	Category      string   `json:"category"`
	Files         int      `json:"files"`
	FileNames     []string `json:"fileNames"`
	Bytes         int64    `json:"bytes"`
	RetentionDays int      `json:"retentionDays"`
	CleanupErrors int      `json:"cleanupErrors"`
}

// ExportSummary describes a completed export.
type ExportSummary struct {
	At    string `json:"at"`
	Path  string `json:"path"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// DataView is the snapshot shown on the data-management page.
type DataView struct {
	AppName               string         `json:"appName"`
	AppVersion            string         `json:"appVersion"`
	SchemaVersion         int            `json:"schemaVersion"`
	DatabaseStatus        string         `json:"databaseStatus"`
	UptimeSeconds         int64          `json:"uptimeSeconds"`
	DataDir               string         `json:"dataDir"`
	DatabaseBytes         int64          `json:"databaseBytes"`
	InstanceCount         int            `json:"instanceCount"`
	LogDir                string         `json:"logDir"`
	Categories            []CategoryView `json:"categories"`
	LastExport            *ExportSummary `json:"lastExport"`
	LogCapacityLimitBytes int64          `json:"logCapacityLimitBytes"`
	LogUsedBytes          int64          `json:"logUsedBytes"`
	LogRemainingBytes     int64          `json:"logRemainingBytes"`
	LogWriteErrors        int64          `json:"logWriteErrors"`
}

// GetDataView returns the current data-management snapshot: database status
// and size, instance count, per-category log stats, capacity usage, and last export.
func (s *DataService) GetDataView() (DataView, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	schema, err := s.db.AppliedVersion(ctx)
	if err != nil {
		return DataView{}, fmt.Errorf("读取数据库结构版本失败：%w", err)
	}
	status := s.app.GetStatus()
	view := DataView{
		AppName:        version.Name,
		AppVersion:     version.Version,
		SchemaVersion:  schema,
		DatabaseStatus: status.Database,
		UptimeSeconds:  status.UptimeSeconds,
		DataDir:        s.app.cfg.Layout.Data,
		LogDir:         s.logs.Dir(),
	}
	for _, suffix := range []string{"", "-wal"} {
		if fi, err := os.Stat(s.app.cfg.Layout.DatabaseFile + suffix); err == nil {
			view.DatabaseBytes += fi.Size()
		}
	}
	if n, err := store.New(s.db).CountInstances(ctx); err == nil {
		view.InstanceCount = n
	}
	var usedBytes int64
	for _, st := range s.logs.Stats() {
		usedBytes += st.Bytes
		view.Categories = append(view.Categories, CategoryView{
			Category:      string(st.Category),
			Files:         st.Files,
			FileNames:     st.FileNames,
			Bytes:         st.Bytes,
			RetentionDays: st.Policy.RetentionDays,
			CleanupErrors: st.CleanupErrors,
		})
	}
	limit := s.logs.CapacityLimit()
	view.LogCapacityLimitBytes = limit
	view.LogUsedBytes = usedBytes
	view.LogRemainingBytes = max(limit-usedBytes, 0)
	view.LogWriteErrors = s.logs.WriteErrors()
	s.mu.Lock()
	view.LastExport = s.lastExport
	s.mu.Unlock()
	return view, nil
}

// ExportResult reports the outcome of an export request.
type ExportResult struct {
	Cancelled bool   `json:"cancelled"`
	Path      string `json:"path"`
	Files     int    `json:"files"`
	Bytes     int64  `json:"bytes"`
}

var (
	urlUserinfoScanRe = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s/"']+@`)
	jsonSecretKeyRe   = regexp.MustCompile(`(?i)"(password|passwd|pwd|secret|token)"\s*:`)
	schemeSep         = []byte("://")
)

// ScanForSecrets is the fail-closed second line of defense for exports:
// even though the log pipeline scrubs inputs at write time, any credential-shaped
// content found here aborts the export before it can leave the machine.
func ScanForSecrets(data []byte) error {
	if bytes.IndexByte(data, '@') >= 0 && bytes.Contains(data, schemeSep) && urlUserinfoScanRe.Match(data) {
		return fmt.Errorf("内容包含带凭据的 URL")
	}
	if bytes.IndexByte(data, ':') >= 0 && bytes.IndexByte(data, '"') >= 0 && jsonSecretKeyRe.Match(data) {
		return fmt.Errorf("内容包含凭据字段")
	}
	return nil
}
