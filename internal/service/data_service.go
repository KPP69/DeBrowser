package service

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/version"
)

// DataService backs storage, log capacity, export, and managed directory
// actions surfaced on the settings page.
type DataService struct {
	db   *database.DB
	logs *logging.System
	app  *AppService

	// SavePathPicker asks the user where to save an export ("" = cancelled).
	SavePathPicker func(defaultName string) (string, error)
	// replaceFile atomically replaces dest with the finished temp archive.
	replaceFile func(src, dst string) error
	// openDir opens a managed directory in the OS file manager.
	openDir func(dir string) error

	mu         sync.Mutex
	lastExport *ExportSummary
}

// NewDataService builds the service.
func NewDataService(db *database.DB, logs *logging.System, app *AppService) *DataService {
	return &DataService{
		db:          db,
		logs:        logs,
		app:         app,
		replaceFile: platformReplaceFile,
		openDir:     platformOpenDirectory,
	}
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

// DataView is the storage and logging snapshot shown on the settings page.
type DataView struct {
	AppName               string         `json:"appName"`
	AppVersion            string         `json:"appVersion"`
	SchemaVersion         int            `json:"schemaVersion"`
	DatabaseStatus        string         `json:"databaseStatus"`
	UptimeSeconds         int64          `json:"uptimeSeconds"`
	DataDir               string         `json:"dataDir"`
	DatabaseBytes         int64          `json:"databaseBytes"`
	ProfilesBytes         int64          `json:"profilesBytes"`
	InstanceCount         int            `json:"instanceCount"`
	LogDir                string         `json:"logDir"`
	Categories            []CategoryView `json:"categories"`
	LastExport            *ExportSummary `json:"lastExport"`
	LogCapacityLimitBytes int64          `json:"logCapacityLimitBytes"`
	LogUsedBytes          int64          `json:"logUsedBytes"`
	LogRemainingBytes     int64          `json:"logRemainingBytes"`
	LogWriteErrors        int64          `json:"logWriteErrors"`
}

// GetDataView returns the current storage and logging snapshot: database status
// and size, profile storage size, instance count, per-category log stats,
// capacity usage, and last export.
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
		ProfilesBytes:  dirRegularFileBytes(s.app.cfg.Layout.Profiles),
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

// OpenDirectory opens one of the managed portable directories in the OS file
// manager. Only the fixed whitelist ("root", "data", "profiles", "logs") is
// accepted; any other target is rejected.
func (s *DataService) OpenDirectory(target string) error {
	var (
		dir       string
		ensureDir bool
	)
	switch target {
	case "root":
		dir = s.app.cfg.Layout.Root
	case "data":
		dir = s.app.cfg.Layout.Data
		ensureDir = true
	case "profiles":
		dir = s.app.cfg.Layout.Profiles
		ensureDir = true
	case "logs":
		dir = s.app.cfg.Layout.Logs
		ensureDir = true
	default:
		return fmt.Errorf("不支持打开的目录目标：%q", target)
	}
	if dir == "" {
		return fmt.Errorf("目标目录路径为空")
	}
	if ensureDir {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("创建目录失败：%w", err)
		}
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("目录不存在或无法访问：%w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("目标路径不是有效目录")
	}
	opener := s.openDir
	if opener == nil {
		opener = platformOpenDirectory
	}
	return opener(dir)
}

// dirRegularFileBytes sums the sizes of regular files under root without
// following symbolic links.
func dirRegularFileBytes(root string) int64 {
	if root == "" {
		return 0
	}
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if sz := info.Size(); sz > 0 {
			total += sz
		}
		return nil
	})
	return total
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
