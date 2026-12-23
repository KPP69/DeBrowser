package service

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/version"
)

// DataService backs storage stats, log capacity settings, client event
// recording, and managed directory actions surfaced on the settings page.
type DataService struct {
	db    *database.DB
	store *store.Store
	logs  *logging.System
	app   *AppService

	// openDir opens a managed directory in the OS file manager.
	openDir func(dir string) error
}

// NewDataService builds the service.
func NewDataService(db *database.DB, logs *logging.System, app *AppService) *DataService {
	var st *store.Store
	if db != nil {
		st = store.New(db)
	}
	return &DataService{
		db:      db,
		store:   st,
		logs:    logs,
		app:     app,
		openDir: platformOpenDirectory,
	}
}

// DataView is the storage and logging snapshot shown on the settings page.
type DataView struct {
	AppName               string `json:"appName"`
	AppVersion            string `json:"appVersion"`
	DatabaseStatus        string `json:"databaseStatus"`
	DatabaseBytes         int64  `json:"databaseBytes"`
	ProfilesBytes         int64  `json:"profilesBytes"`
	InstanceCount         int    `json:"instanceCount"`
	LogCapacityLimitBytes int64  `json:"logCapacityLimitBytes"`
	LogUsedBytes          int64  `json:"logUsedBytes"`
	LogRemainingBytes     int64  `json:"logRemainingBytes"`
	LogWriteErrors        int64  `json:"logWriteErrors"`
	LogHasCleanupErrors   bool   `json:"logHasCleanupErrors"`
}

// ClientEventInput is one client-side record sent by the frontend.
type ClientEventInput struct {
	Category    string            `json:"category"`
	EventType   string            `json:"eventType"`
	Module      string            `json:"module"`
	Action      string            `json:"action"`
	TargetType  string            `json:"targetType"`
	TargetID    string            `json:"targetId"`
	OperationID string            `json:"operationId"`
	Status      string            `json:"status"`
	UserMessage string            `json:"userMessage"`
	Metadata    map[string]string `json:"metadata"`
}

// GetDataView returns the current storage and logging snapshot: database status
// and size, profile storage size, instance count, and log capacity usage.
func (s *DataService) GetDataView() (DataView, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status := s.app.GetStatus()
	view := DataView{
		AppName:        version.Name,
		AppVersion:     version.Version,
		DatabaseStatus: status.Database,
		ProfilesBytes:  dirRegularFileBytes(s.app.cfg.Layout.Profiles),
	}
	for _, suffix := range []string{"", "-wal"} {
		if fi, err := os.Stat(s.app.cfg.Layout.DatabaseFile + suffix); err == nil {
			view.DatabaseBytes += fi.Size()
		}
	}
	st := s.store
	if st == nil && s.db != nil {
		st = store.New(s.db)
		defer func() { _ = st.Close() }()
	}
	if st != nil {
		if n, err := st.CountInstances(ctx); err == nil {
			view.InstanceCount = n
		}
	}
	var usedBytes int64
	for _, st := range s.logs.Stats() {
		usedBytes += st.Bytes
		if st.CleanupErrors > 0 {
			view.LogHasCleanupErrors = true
		}
	}
	limit := s.logs.CapacityLimit()
	view.LogCapacityLimitBytes = limit
	view.LogUsedBytes = usedBytes
	view.LogRemainingBytes = max(limit-usedBytes, 0)
	view.LogWriteErrors = s.logs.WriteErrors()
	return view, nil
}

// SetLogCapacity persists a new total log capacity (so it survives restarts)
// and enforces it immediately, removing the oldest records if current usage
// exceeds the new limit and surfacing any cleanup failure.
func (s *DataService) SetLogCapacity(operationID string, bytes int64) error {
	op := beginOp(s.logs, operationID, "系统设置", "logs.set_capacity", "settings", "")
	if bytes < logging.MinCapacityBytes || bytes > logging.MaxCapacityBytes {
		err := fmt.Errorf("日志容量必须在 %d MB 到 %d GB 之间", logging.MinCapacityBytes>>20, logging.MaxCapacityBytes>>30)
		finishOp(op, err)
		return err
	}
	if err := s.app.saveLogCapacity(bytes); err != nil {
		finishOp(op, err)
		return err
	}
	op.Step("保存容量设置", logging.StatusSuccess, nil)
	if _, err := s.logs.SetCapacityLimit(bytes); err != nil {
		op.Step("执行容量清理", logging.StatusFailed, nil)
		finishOp(op, err)
		return err
	}
	op.Step("执行容量清理", logging.StatusSuccess, nil)
	finishOp(op, nil)
	return nil
}

// RecordClientEvent records one frontend-originated event. Only an unknown
// category returns an error; write failures are counted via WriteErrors.
func (s *DataService) RecordClientEvent(input ClientEventInput) error {
	switch input.Category {
	case logging.EventCategoryOperation, logging.EventCategoryError, logging.EventCategoryRuntime:
	default:
		return fmt.Errorf("未知的记录类别：%s", input.Category)
	}
	eventType := input.EventType
	if eventType == "" {
		eventType = logging.EventTypeClient
	}
	s.logs.RecordEvent(logging.Event{
		EventType:   eventType,
		Category:    input.Category,
		Module:      input.Module,
		Action:      input.Action,
		TargetType:  input.TargetType,
		TargetID:    input.TargetID,
		OperationID: input.OperationID,
		Trigger:     "user",
		Status:      input.Status,
		UserMessage: input.UserMessage,
		Metadata:    input.Metadata,
	})
	return nil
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
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("目录不存在或无法访问：%w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || isReparsePoint(dir) {
		return fmt.Errorf("拒绝打开：目标目录是符号链接")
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

// ServiceShutdown releases cached SQLite prepared statements held by DataService.
func (s *DataService) ServiceShutdown() error {
	if s.store != nil {
		return s.store.Close()
	}
	return nil
}
