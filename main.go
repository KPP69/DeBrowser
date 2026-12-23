// Command debrowser starts the DeBrowser desktop application.
//
// DeBrowser is portable-first: every persistent file lives under the
// directory that contains the executable (see internal/paths).
// Startup is direct: resolve the configuration and create the
// portable directories (first launch creates and initializes them),
// set up logging, take the single-instance lock, open and migrate
// the SQLite database, load settings and services, then run the
// Wails application. There is no first-launch
// choice and no scanning or migration of data from any external
// location — the Stage 1 Roaming auto-migration was removed in
// Stage 5A. Shutdown is the mirror image: the app drains its
// background loops, then the database, the instance lock and the log
// are closed in that order. Any failure before the window opens
// aborts startup with a clear error — the app never falls back to
// writing data into %APPDATA% or %LOCALAPPDATA%.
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
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/service"
	"github.com/KPP69/DeBrowser/internal/singleinstance"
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
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}

	// Single-instance protection, scoped to this portable folder,
	// runs BEFORE opening the logging system or database so a second
	// launch never opens, writes to, or trims the running instance's
	// active log files.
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

	// The logging system (Stage 5B: run/operation/error categories)
	// is initialized after taking the single-instance lock and before
	// the database and services, and closed after the explicit database
	// close below, preserving the drain → database → log → lock order.
	logSystem, err := logging.NewSystem(cfg)
	if err != nil {
		return err
	}
	logger := logSystem.Logger()
	defer func() { _ = logSystem.Close() }()
	logSystem.RecordLifecycle("应用启动", logging.StatusStarted, nil)
	// failStart records a structured startup-failure error event
	// (in addition to the slog record at each call site) and
	// returns the error unchanged.
	failStart := func(action string, err error) error {
		logSystem.RecordError("应用", action, err, "startup_failed", "startup", err.Error())
		return err
	}

	// The startup record deliberately carries no filesystem paths:
	// log files leave the machine in log exports, and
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

	appService, err := service.NewAppService(cfg, db, logger)
	if err != nil {
		logger.Error("load settings failed", "error", err)
		return failStart("加载设置失败", err)
	}
	// Apply the user's persisted total log capacity (the logging
	// system starts with the 100 MB default). An enforcement
	// failure here is recorded by the logging system and never
	// blocks startup.
	if _, cerr := logSystem.SetCapacityLimit(service.EffectiveLogCapacityBytes(appService)); cerr != nil {
		logger.Warn("apply log capacity failed", "error", cerr)
	}
	instanceService, err := service.NewInstanceService(db, cfg.Layout, logger)
	if err != nil {
		logger.Error("instance service failed", "error", err)
		return failStart("初始化实例服务失败", err)
	}
	instanceShutdown := false
	defer func() {
		if !instanceShutdown {
			_ = instanceService.ServiceShutdown()
		}
	}()
	browserService := service.NewBrowserService(db, cfg.Layout, logger)
	bookmarkService := service.NewBookmarkService(db, instanceService, logger)

	// Operation audit: user-initiated mutations in these
	// services record whitelist entries in the operation log.
	appService.Auditor = logSystem
	instanceService.Auditor = logSystem
	browserService.Auditor = logSystem
	bookmarkService.Auditor = logSystem
	// The instance service reconciled runtime records against
	// live processes in its constructor (before the Auditor could
	// be wired); flush those outcomes into the unified record now.
	service.ReportReconciliation(instanceService)

	dataService := service.NewDataService(db, logSystem, appService)
	syncService := service.NewSyncService(instanceService)
	syncService.Auditor = logSystem

	// Proxy module: one service owns the core, the imported
	// sources/nodes and the instance bindings; the instance
	// service consults it at launch time through WireProxy.
	proxyService := service.NewProxyService(db, cfg.Layout, logger)
	proxyService.Auditor = logSystem
	proxyShutdown := false
	defer func() {
		if !proxyShutdown {
			_ = proxyService.ServiceShutdown()
		}
	}()
	syncShutdown := false
	defer func() {
		if !syncShutdown {
			_ = syncService.ServiceShutdown()
		}
	}()
	service.WireProxy(instanceService, proxyService)

	wailsApp := app.New(cfg, appService, instanceService, dataService, browserService, bookmarkService, syncService, proxyService, logger, assets)
	logSystem.RecordLifecycle("应用初始化完成", logging.StatusSuccess, nil)
	runErr := wailsApp.Run()
	if runErr != nil {
		logSystem.RecordLifecycle("应用异常退出", logging.StatusFailed, nil)
	} else {
		logSystem.RecordLifecycle("应用正常关闭", logging.StatusSuccess, nil)
	}

	// Drain background loops in reverse dependency order before closing
	// the database so shutdown never races with or writes to a closed *sql.DB.
	syncShutdown = true
	if serr := syncService.ServiceShutdown(); serr != nil {
		logger.Error("shutdown sync service failed", "error", serr)
		if runErr == nil {
			runErr = serr
		}
	}
	proxyShutdown = true
	if serr := proxyService.ServiceShutdown(); serr != nil {
		logger.Error("shutdown proxy service failed", "error", serr)
		if runErr == nil {
			runErr = serr
		}
	}
	instanceShutdown = true
	if serr := instanceService.ServiceShutdown(); serr != nil {
		logger.Error("shutdown instance service failed", "error", serr)
		if runErr == nil {
			runErr = serr
		}
	}

	// Release cached prepared statements held by read/CRUD services before closing db.
	for _, closer := range []struct {
		name string
		fn   func() error
	}{
		{"data", dataService.ServiceShutdown},
		{"bookmark", bookmarkService.ServiceShutdown},
		{"browser", browserService.ServiceShutdown},
	} {
		if serr := closer.fn(); serr != nil {
			logger.Error("shutdown "+closer.name+" service failed", "error", serr)
			if runErr == nil {
				runErr = serr
			}
		}
	}

	// The app has fully stopped and its background loops are drained:
	// nothing can touch the database any more, so close it now.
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
