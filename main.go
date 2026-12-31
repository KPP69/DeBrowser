// Command debrowser starts the DeBrowser desktop application.
//
// DeBrowser is portable-first: every persistent file lives under the
// directory that contains the executable (see internal/paths).
// Startup order is strictly zero-side-effect before locking:
// config.Parse (pure, no FS writes) -> singleinstance.Acquire ->
// cfg.Layout.Ensure (creates/probes portable directories only after
// winning the lock) -> logging + lifecycle.SetDefaultLogger ->
// SQLite open & migrate -> services -> Wails application run.
// Shutdown is the deterministic mirror image: App.Run drains all
// background loops and tracked tasks, service.ShutdownServices stops
// all services once in reverse-dependency order, then the database,
// logger, and single-instance lock are closed in that order. Any
// failure before the window opens aborts startup with a clear error —
// the app never falls back to %APPDATA% or %LOCALAPPDATA%.
//
// main is a thin wrapper over run: run returns errors instead of
// calling log.Fatalf, so every deferred cleanup always executes.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/KPP69/DeBrowser/internal/app"
	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/service"
	"github.com/KPP69/DeBrowser/internal/singleinstance"
	"github.com/KPP69/DeBrowser/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

func init() {
	application.RegisterEvent[service.Status](service.StatusEvent)
}

func main() {
	if err := run(); err != nil {
		// The release build has no console (-H windowsgui), so a bare
		// stderr write would be invisible to the user. Surface the
		// failure in a native message box as well.
		showStartupError(err)
		fmt.Fprintf(os.Stderr, "debrowser: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// Parse configuration purely (zero filesystem side effects) before taking
	// the single-instance lock so a secondary launch never creates directories
	// or writes probe files into a live installation.
	cfg, err := config.Parse(os.Getenv)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}

	lock, err := singleinstance.Acquire(cfg.Layout.InstanceLock)
	if err != nil {
		var already *singleinstance.AlreadyRunningError
		if errors.As(err, &already) {
			if serr := singleinstance.SignalActivation(cfg.Layout.ActivationFile); serr != nil {
				fmt.Fprintf(os.Stderr, "debrowser: signal activation failed: %v\n", serr)
			}
			fmt.Fprintf(os.Stderr, "DeBrowser 已在运行（进程 %d），已尝试唤起现有窗口。\n", already.PID)
			return nil
		}
		return err
	}
	defer func() {
		_ = lock.Release()
	}()
	// Clear any stale activation signal left over from a crashed prior session.
	_, _ = singleinstance.ConsumeActivation(cfg.Layout.ActivationFile)

	if err := cfg.Layout.Ensure(); err != nil {
		return fmt.Errorf("configuration: %w", err)
	}

	logSystem, err := logging.NewSystem(cfg)
	if err != nil {
		return err
	}
	logger := logSystem.Logger()
	defer func() { _ = logSystem.Close() }()
	lifecycle.SetDefaultLogger(logger)
	defer lifecycle.SetDefaultLogger(nil)
	logSystem.RecordLifecycle("应用启动", logging.StatusStarted, nil)
	// failStart records a structured startup-failure error event
	// (in addition to the slog record at each call site) and
	// returns the error unchanged.
	failStart := func(action string, err error) error {
		logSystem.RecordError("应用", action, err, "startup_failed", "startup", logging.ScrubErrorText(err.Error()))
		return err
	}

	// The startup record deliberately carries no filesystem paths:
	// log files may be shared for diagnostics, and
	// absolute paths disclose the user's directory layout.
	logger.Info("starting debrowser")

	db, err := database.OpenWithOptions(cfg.Layout.DatabaseFile, database.Options{
		BackupDir: cfg.Layout.Backups,
	})
	if err != nil {
		logger.Error("open database failed", "error", err)
		return failStart("打开数据库失败", err)
	}
	logSystem.RecordLifecycle("数据库已打开", logging.StatusSuccess, nil)
	// The database is closed explicitly after the application stops
	// (below); this deferred guard covers the early-return paths in
	// between, and runs exactly once thanks to the flag.
	dbClosed := false
	defer func() {
		if !dbClosed {
			_ = db.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = db.Migrate(ctx)
	cancel()
	if err != nil {
		logger.Error("database migration failed", "error", err)
		return failStart("数据库迁移失败", err)
	}
	logSystem.RecordLifecycle("数据库迁移完成", logging.StatusSuccess, nil)

	sharedStore := store.New(db)
	var shutdownTargets service.ShutdownTargets
	shutdownTargets.Store = sharedStore
	servicesShutDown := false
	defer func() {
		if !servicesShutDown {
			_ = service.ShutdownServices(logger, shutdownTargets)
		}
	}()

	appService, err := service.NewAppService(cfg, db, logger)
	if err != nil {
		logger.Error("load settings failed", "error", err)
		return failStart("加载设置失败", err)
	}
	shutdownTargets.App = appService
	if _, cerr := logSystem.SetCapacityLimit(service.EffectiveLogCapacityBytes(appService)); cerr != nil {
		logger.Warn("apply log capacity failed", "error", cerr)
	}
	instanceService, err := service.NewInstanceServiceWithStore(sharedStore, cfg.Layout, logger)
	if err != nil {
		logger.Error("instance service failed", "error", err)
		return failStart("初始化实例服务失败", err)
	}
	shutdownTargets.Instance = instanceService
	browserService := service.NewBrowserServiceWithStore(sharedStore, cfg.Layout, logger)
	shutdownTargets.Browser = browserService
	bookmarkService := service.NewBookmarkServiceWithStore(sharedStore, instanceService, logger)
	shutdownTargets.Bookmark = bookmarkService

	appService.Auditor = logSystem
	instanceService.Auditor = logSystem
	browserService.Auditor = logSystem
	bookmarkService.Auditor = logSystem
	service.ReportReconciliation(instanceService)

	dataService := service.NewDataServiceWithStore(db, sharedStore, logSystem, appService)
	shutdownTargets.Data = dataService
	syncService := service.NewSyncService(instanceService)
	syncService.Auditor = logSystem
	shutdownTargets.Sync = syncService

	proxyService := service.NewProxyServiceWithStore(sharedStore, cfg.Layout, logger)
	proxyService.Auditor = logSystem
	shutdownTargets.Proxy = proxyService
	service.WireProxy(instanceService, proxyService)

	wailsApp := app.New(cfg, appService, instanceService, dataService, browserService, bookmarkService, syncService, proxyService, logger, assets)
	service.StartRecoveredCore(instanceService, proxyService)
	logSystem.RecordLifecycle("应用初始化完成", logging.StatusSuccess, nil)
	runErr := wailsApp.Run()
	if runErr != nil {
		logSystem.RecordLifecycle("应用异常退出", logging.StatusFailed, nil)
	} else {
		logSystem.RecordLifecycle("应用正常关闭", logging.StatusSuccess, nil)
	}

	// Shut down every service ONCE in strict reverse-dependency order after
	// wailsApp.Run() has drained all background loops and tracked tasks.
	servicesShutDown = true
	shutdownTargets.CloseInstancesOnExit = true
	if serr := service.ShutdownServices(logger, shutdownTargets); serr != nil && runErr == nil {
		runErr = serr
	}

	// The app has fully stopped and its background loops and services are
	// drained: nothing can touch the database any more, so close it now.
	dbClosed = true
	if cerr := db.Close(); cerr != nil {
		logger.Error("close database failed", "error", cerr)
		if runErr == nil {
			runErr = cerr
		}
	}
	if runErr != nil {
		logger.Error("application exited with error", "error", runErr)
	}
	return runErr
}
