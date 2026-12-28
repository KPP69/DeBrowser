package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/version"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

const maxClientEventMetadataEntries = 32

// DataService backs storage stats, log capacity settings, client event
// recording, and managed directory actions surfaced on the settings page.
type DataService struct {
	db        *database.DB
	store     *store.Store
	ownsStore bool
	logs      *logging.System
	app       *AppService
	capMu     sync.Mutex

	// openDir opens a managed directory in the OS file manager.
	openDir func(dir string) error
}

// NewDataService builds the service owning its own *store.Store.
func NewDataService(db *database.DB, logs *logging.System, app *AppService) *DataService {
	var st *store.Store
	if db != nil {
		st = store.New(db)
	}
	s := NewDataServiceWithStore(db, st, logs, app)
	s.ownsStore = st != nil
	return s
}

// NewDataServiceWithStore builds the service backed by a shared *store.Store.
func NewDataServiceWithStore(db *database.DB, st *store.Store, logs *logging.System, app *AppService) *DataService {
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
	if s == nil || s.app == nil {
		return DataView{}, fmt.Errorf("应用服务未初始化")
	}
	if s.logs == nil {
		return DataView{}, fmt.Errorf("日志系统未初始化")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status := s.app.GetStatus()
	view := DataView{
		AppName:        version.Name,
		AppVersion:     version.Version,
		DatabaseStatus: status.Database,
		ProfilesBytes:  dirRegularFileBytes(s.app.cfg.Layout.Profiles),
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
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
		n, err := st.CountInstances(ctx)
		if err != nil {
			return DataView{}, fmt.Errorf("统计实例数量失败：%w", err)
		}
		view.InstanceCount = n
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
	// Calls are serialized and atomic across disk settings and runtime logging
	// state: if enforcement or persistence fails, the prior limit stays intact.
	if s == nil || s.app == nil {
		return fmt.Errorf("应用服务未初始化")
	}
	if s.logs == nil {
		return fmt.Errorf("日志系统未初始化")
	}
	s.capMu.Lock()
	defer s.capMu.Unlock()

	op := beginOp(s.logs, operationID, "系统设置", "logs.set_capacity", "settings", "")
	if bytes < logging.MinCapacityBytes || bytes > logging.MaxCapacityBytes {
		err := fmt.Errorf("日志容量必须在 %d MB 到 %d GB 之间", logging.MinCapacityBytes>>20, logging.MaxCapacityBytes>>30)
		finishOp(op, err)
		return err
	}
	prevLimit := s.logs.CapacityLimit()
	if err := s.app.saveLogCapacity(bytes); err != nil {
		op.Step("保存容量设置", logging.StatusFailed, nil)
		finishOp(op, err)
		return err
	}
	op.Step("保存容量设置", logging.StatusSuccess, nil)
	if _, err := s.logs.SetCapacityLimit(bytes); err != nil {
		if rerr := s.app.saveLogCapacity(prevLimit); rerr != nil {
			op.Step("回滚容量设置", logging.StatusFailed, map[string]string{"error": logging.ScrubErrorText(rerr.Error())})
		}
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
	if s == nil || s.logs == nil {
		return fmt.Errorf("日志系统未初始化")
	}
	switch input.Category {
	case logging.EventCategoryOperation, logging.EventCategoryError, logging.EventCategoryRuntime:
	default:
		return fmt.Errorf("未知的记录类别：%s", input.Category)
	}
	eventType := input.EventType
	switch eventType {
	case "":
		eventType = logging.EventTypeClient
	case logging.EventTypeClient, "client_result":
	default:
		return fmt.Errorf("不支持的客户端事件类型：%q", eventType)
	}
	if len(input.Metadata) > maxClientEventMetadataEntries {
		return fmt.Errorf("事件元数据条目过多（最多 %d 项）", maxClientEventMetadataEntries)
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
	if s == nil || s.app == nil {
		return fmt.Errorf("应用服务未初始化")
	}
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
	rootDir := s.app.cfg.Layout.Root
	verifiedDir, err := winfs.VerifyDirNoReparseUnder(rootDir, dir)
	if err != nil {
		return wrapOpenDirErr(err)
	}
	if ensureDir {
		if err := os.MkdirAll(verifiedDir, 0o750); err != nil {
			return fmt.Errorf("创建目录失败：%w", err)
		}
		verifiedDir, err = winfs.VerifyDirNoReparseUnder(rootDir, verifiedDir)
		if err != nil {
			return wrapOpenDirErr(err)
		}
	}
	fi, err := os.Lstat(verifiedDir)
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
	return opener(verifiedDir)
}

func wrapOpenDirErr(err error) error {
	switch {
	case errors.Is(err, winfs.ErrReparsePoint):
		return fmt.Errorf("拒绝打开：目标或其上级目录包含符号链接：%w", err)
	case errors.Is(err, winfs.ErrPathEscape):
		return fmt.Errorf("拒绝打开：目标目录超出应用根目录：%w", err)
	case errors.Is(err, winfs.ErrNotDirectory):
		return fmt.Errorf("目标路径不是有效目录：%w", err)
	default:
		return fmt.Errorf("目录校验失败：%w", err)
	}
}

// dirRegularFileBytes sums the sizes of regular files under root without
// following symbolic links or counting deleted-profile quarantine directories.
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
		if d.IsDir() && strings.HasPrefix(d.Name(), ".debrowser-quarantine-") {
			return fs.SkipDir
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

// shutdown releases cached SQLite prepared statements held by DataService.
func (s *DataService) shutdown() error {
	if s.ownsStore && s.store != nil {
		return s.store.Close()
	}
	return nil
}
