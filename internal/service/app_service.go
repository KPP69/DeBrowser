// Package service contains the application services exposed to the
// frontend through Wails bindings. Services are the sole boundary
// between the UI and backend state.
package service

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/settings"
	"github.com/KPP69/DeBrowser/internal/version"
)

// StatusEvent is the typed Wails event carrying Status snapshots.
const StatusEvent = "app:status"

// Status is a point-in-time snapshot of the running foundation.
// All paths come from the portable layout (see internal/paths).
type Status struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	Platform      string `json:"platform"`
	Arch          string `json:"arch"`
	RootDir       string `json:"rootDir"`
	DataDir       string `json:"dataDir"`
	Database      string `json:"database"` // "ok" or a short error description
	DatabasePath  string `json:"databasePath"`
	LogFile       string `json:"logFile"`
	WebView2Dir   string `json:"webView2Dir"`
	SettingsFile  string `json:"settingsFile"`
	UptimeSeconds int64  `json:"uptimeSeconds"`
	CheckedAt     string `json:"checkedAt"`
}

// AppService exposes foundation status and user settings.
type AppService struct {
	cfg       config.Config
	db        *database.DB
	log       *slog.Logger
	startedAt time.Time
	// Auditor, when set, receives structured operation-audit records.
	Auditor *logging.System

	mu       sync.Mutex
	settings settings.Settings
}

// NewAppService builds the service and loads settings from the portable config dir.
func NewAppService(cfg config.Config, db *database.DB, log *slog.Logger) (*AppService, error) {
	current, err := settings.Load(cfg.Layout.SettingsFile)
	if err != nil {
		return nil, err
	}
	return &AppService{
		cfg:       cfg,
		db:        db,
		log:       log,
		startedAt: time.Now(),
		settings:  current,
	}, nil
}

// GetStatus returns a snapshot of the running application's real state.
func (s *AppService) GetStatus() Status {
	dbStatus := "ok"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.db.Health(ctx); err != nil {
		dbStatus = err.Error()
	}
	l := s.cfg.Layout
	return Status{
		Name:          version.Name,
		Version:       version.Version,
		Platform:      runtime.GOOS,
		Arch:          runtime.GOARCH,
		RootDir:       l.Root,
		DataDir:       l.Data,
		Database:      dbStatus,
		DatabasePath:  l.DatabaseFile,
		LogFile:       l.LogFile,
		WebView2Dir:   l.WebView2,
		SettingsFile:  l.SettingsFile,
		UptimeSeconds: int64(time.Since(s.startedAt).Seconds()),
		CheckedAt:     time.Now().Format(time.RFC3339),
	}
}

// GetSettings returns the current user settings.
func (s *AppService) GetSettings() settings.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

// SaveTheme persists a new appearance theme ("dark" | "light" | "warm")
// to the portable settings file and records the operation under operationID.
func (s *AppService) SaveTheme(operationID string, theme string) (settings.Settings, error) {
	op := beginOp(s.Auditor, operationID, "设置", "settings.update_theme", "settings", "")
	out, err := s.updateSettings(func(next *settings.Settings) { next.Theme = theme })
	if err != nil {
		err = fmt.Errorf("save theme: %w", err)
	} else {
		s.log.Info("theme updated", "theme", theme)
	}
	finishOp(op, err)
	return out, err
}

// EffectiveLogCapacityBytes returns the user's persisted log capacity or the default.
func EffectiveLogCapacityBytes(s *AppService) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings.LogCapacityBytes > 0 {
		return s.settings.LogCapacityBytes
	}
	return logging.DefaultCapacityBytes
}

func (s *AppService) saveLogCapacity(bytes int64) error {
	if _, err := s.updateSettings(func(next *settings.Settings) { next.LogCapacityBytes = bytes }); err != nil {
		return fmt.Errorf("保存日志容量设置失败：%w", err)
	}
	return nil
}

func (s *AppService) updateSettings(mutate func(*settings.Settings)) (settings.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.settings
	mutate(&next)
	if err := settings.Save(s.cfg.Layout.SettingsFile, next); err != nil {
		return settings.Settings{}, err
	}
	s.settings = next
	return next, nil
}

// ServiceShutdown is called by Wails during shutdown. It deliberately does
// not close the database: main owns the DB handle and closes it only after
// all background loops have stopped.
func (s *AppService) ServiceShutdown() error {
	s.log.Info("app service shutting down")
	return nil
}
