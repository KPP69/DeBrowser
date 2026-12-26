// Package app assembles the Wails v3 application: services, the main
// window and the background loops. It contains no business logic.
//
// Lifecycle: New creates a cancellable application context. Both
// background loops (status events, activation watcher) run under that
// context via internal/lifecycle. Run blocks until the Wails app
// exits, then cancels the context and waits for every loop to drain
// before returning — so when Run returns, no goroutine touches the
// services or the database any more, and main can close resources in
// a deterministic order.
package app

import (
	"context"
	"io/fs"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/service"
	"github.com/KPP69/DeBrowser/internal/singleinstance"
	"github.com/KPP69/DeBrowser/internal/version"
)

// App owns the Wails application and its background loops.
type App struct {
	wails  *application.App
	window *application.WebviewWindow
	cancel context.CancelFunc
	loops  []<-chan struct{}
	log    *slog.Logger
}

// New builds the Wails application around the given services. The
// assets filesystem holds the embedded frontend build (frontend/dist).
func New(cfg config.Config, appService *service.AppService, instanceService *service.InstanceService, dataService *service.DataService, browserService *service.BrowserService, bookmarkService *service.BookmarkService, syncService *service.SyncService, proxyService *service.ProxyService, log *slog.Logger, assets fs.FS) *App {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{cancel: cancel, log: log}

	// Manual browser registration picks an executable through the
	// native open-file dialog. Registration is a pure
	// path record: no verification happens anywhere — not in the
	// picker and not in the service.
	browserService.ExecutablePicker = func() (string, error) {
		dlg := application.Get().Dialog.OpenFile()
		dlg.SetTitle("选择浏览器可执行文件")
		dlg.AddFilter("可执行文件", "*.exe")
		return dlg.PromptForSingleSelection()
	}

	// Local proxy configuration import picks a Clash/Mihomo YAML
	// file through the native open-file dialog.
	proxyService.SourceFilePicker = func() (string, error) {
		dlg := application.Get().Dialog.OpenFile()
		dlg.SetTitle("选择代理配置文件")
		dlg.AddFilter("Clash/Mihomo 配置", "*.yaml;*.yml")
		dlg.AddFilter("全部文件", "*.*")
		return dlg.PromptForSingleSelection()
	}
	a.wails = application.New(application.Options{
		Name:        version.Name,
		Description: "Local-first multi-profile browser manager",
		Services: []application.Service{
			application.NewService(appService),
			application.NewService(instanceService),
			application.NewService(dataService),
			application.NewService(browserService),
			application.NewService(bookmarkService),
			application.NewService(syncService),
			application.NewService(proxyService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Windows: application.WindowsOptions{
			// Portable mode: WebView2 must keep its user data inside the
			// application folder, never in %APPDATA%\<exe>\EBWebView.
			WebviewUserDataPath: cfg.Layout.WebView2,
		},
		OnShutdown: func() {
			// Begin draining background work as soon as shutdown
			// starts; Run completes the wait after Wails returns.
			cancel()
		},
	})

	a.window = a.wails.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            version.Name,
		Width:            1280,
		Height:           800,
		MinWidth:         1024,
		MinHeight:        640,
		BackgroundColour: application.NewRGB(15, 17, 21),
		URL:              "/",
	})

	// Always ask the user to confirm before closing DeBrowser so accidental
	// clicks never tear down active sessions; once confirmed, cleanly shut down
	// window sync, all DeBrowser-managed browser instances, and the built-in
	// proxy core before quitting Wails.
	var closeState atomic.Int32 // 0 = open, 1 = shuttingDown, 2 = readyToQuit
	a.window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		switch closeState.Load() {
		case 0:
			e.Cancel()
			a.wails.Event.Emit("app:close_requested", nil)
		case 1:
			e.Cancel()
		case 2:
			return
		}
	})
	a.wails.Event.On("app:confirm_close", func(_ *application.CustomEvent) {
		if !closeState.CompareAndSwap(0, 1) {
			return
		}
		lifecycle.SafeGo(log, "app.confirmClose", func() {
			defer func() {
				closeState.Store(2)
				a.wails.Quit()
			}()
			log.Info("confirmed app close: shutting down sync, browser instances, and proxy core")
			if err := syncService.ServiceShutdown(); err != nil {
				log.Warn("sync shutdown during app close failed", "error", err)
			}
			service.StopAllInstancesForShutdown(instanceService, 5*time.Second)
			if err := proxyService.ServiceShutdown(); err != nil {
				log.Warn("proxy shutdown during app close failed", "error", err)
			}
		})
	})

	// Push lightweight change signals to the frontend when backend
	// runtime/proxy/sync state changes so pages refresh immediately
	// instead of relying on aggressive polling.
	instanceService.OnStateChange = func() {
		a.wails.Event.Emit("instances:changed", nil)
	}
	proxyService.OnStateChange = func() {
		a.wails.Event.Emit("proxy:changed", nil)
	}
	syncService.OnStateChange = func() {
		a.wails.Event.Emit("sync:changed", nil)
	}

	lifecycle.SetDefaultLogger(log)

	// Emit a fresh status snapshot on the typed event channel every
	// 10 seconds so the frontend status bar stays live without
	// polling. The loop stops with the application context.
	a.loops = append(a.loops, lifecycle.RunTicker(ctx, 10*time.Second, func() {
		a.wails.Event.Emit(service.StatusEvent, appService.GetStatus())
	}))

	// Watch for activation signals from second launches: bring the
	// existing window to the foreground instead of starting a new
	// process (see internal/singleinstance).
	activationFile := cfg.Layout.ActivationFile
	a.loops = append(a.loops, lifecycle.RunTicker(ctx, 500*time.Millisecond, func() {
		pending, err := singleinstance.ConsumeActivation(activationFile)
		if err != nil {
			log.Debug("activation signal check failed", "error", err)
			return
		}
		if pending {
			a.focusWindow()
		}
	}))

	log.Info("background loops started", "loops", len(a.loops))
	log.Info("application assembled", "name", version.Name, "version", version.Version)
	return a
}

// focusWindow restores and focuses the main window (best effort).
func (a *App) focusWindow() {
	if a.window == nil {
		return
	}
	if a.window.IsMinimised() {
		a.window.Restore()
	}
	a.window.Show()
	a.window.Focus()
}

// Run runs the application until it exits, then drains every
// background loop before returning. The drain is UNBOUNDED by
// design: cancelling the context cannot interrupt a loop callback
// that is already running (for example a status snapshot reading
// the database), so returning on a timeout would let main close the
// database underneath a live reader. Instead, Run logs a warning
// every 5 seconds while draining and returns only when every loop
// has provably exited. Both loop callbacks are short, bounded local
// operations (a status read, a file stat), so in practice the drain
// completes in milliseconds. Only after Run returns may the caller
// close the database and other shared resources.
func (a *App) Run() error {
	err := a.wails.Run()
	a.cancel()
	lifecycle.WaitForever(5*time.Second, func() {
		a.log.Warn("background loops still draining after 5s; waiting for them to finish before shutdown continues")
	}, a.loops...)
	a.log.Info("background loops stopped")
	return err
}
