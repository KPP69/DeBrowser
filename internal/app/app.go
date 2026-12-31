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
	"math"
	"sync"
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

const (
	eventFrontendReady  = "app:ready"
	eventCloseRequested = "app:close-requested"
	eventClosePromptAck = "app:close-prompt-ack"
	eventConfirmClose   = "app:confirm-close"

	closePromptAckTimeout = 1500 * time.Millisecond
	closeInstancesTimeout = 5 * time.Second

	closeStateOpen    int32 = 0
	closeStateClosing int32 = 1
	closeStateReady   int32 = 2
)

// App owns the Wails application and its background loops.
type App struct {
	wails            *application.App
	window           *application.WebviewWindow
	cancel           context.CancelFunc
	loops            []<-chan struct{}
	taskMu           sync.Mutex
	tasks            sync.WaitGroup
	shuttingDown     atomic.Bool
	log              *slog.Logger
	frontendReady    atomic.Bool
	closeState       atomic.Int32
	closePromptSeq   atomic.Uint64
	closePromptAcked atomic.Uint64
	syncService      *service.SyncService
	instanceService  *service.InstanceService
	proxyService     *service.ProxyService
}

// New builds the Wails application around the given services. The
// assets filesystem holds the embedded frontend build (frontend/dist).
func New(cfg config.Config, appService *service.AppService, instanceService *service.InstanceService, dataService *service.DataService, browserService *service.BrowserService, bookmarkService *service.BookmarkService, syncService *service.SyncService, proxyService *service.ProxyService, log *slog.Logger, assets fs.FS) *App {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{
		cancel:          cancel,
		log:             log,
		syncService:     syncService,
		instanceService: instanceService,
		proxyService:    proxyService,
	}

	// Manual browser registration picks an executable through the
	// native open-file dialog. Registration is a pure
	// path record: no verification happens anywhere — not in the
	// picker and not in the service.
	service.BindBrowserKernelGuard(browserService, instanceService)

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
			// Gate state emissions and begin draining background work as soon
			// as shutdown starts; Run completes the wait after Wails returns.
			a.beginShutdown()
		},
	})

	a.window = a.wails.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            version.Name,
		Width:            1280,
		Height:           800,
		MinWidth:         1024,
		MinHeight:        640,
		BackgroundColour: application.NewRGB(245, 246, 248),
		URL:              "/",
	})

	// Close-confirmation handshake: once the frontend is ready, intercept window
	// close to show a confirmation modal; fall back to Quit if the frontend never
	// acks within closePromptAckTimeout so the user is never trapped.
	a.wails.Event.On(eventFrontendReady, func(_ *application.CustomEvent) {
		a.frontendReady.Store(true)
	})
	a.wails.Event.On(eventClosePromptAck, func(ev *application.CustomEvent) {
		if ev != nil {
			a.recordClosePromptAck(ev.Data)
		}
	})
	a.wails.Event.On(eventConfirmClose, func(_ *application.CustomEvent) {
		a.beginConfirmedClose()
	})
	a.window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		state := a.closeState.Load()
		if state == closeStateReady || a.shuttingDown.Load() {
			return
		}
		if state == closeStateClosing {
			e.Cancel()
			return
		}
		runningCount := service.ActiveInstanceCount(a.instanceService)
		if !a.frontendReady.Load() || runningCount == 0 {
			e.Cancel()
			a.beginConfirmedClose()
			return
		}
		e.Cancel()
		seq := a.closePromptSeq.Add(1)
		a.wails.Event.Emit(eventCloseRequested, map[string]any{
			"seq":          seq,
			"runningCount": runningCount,
		})
		a.spawnTracked("app:focus-window", a.focusWindow)
		a.spawnTracked("app:close-prompt-fallback", func() {
			timer := time.NewTimer(closePromptAckTimeout)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if a.shuttingDown.Load() || a.closePromptAcked.Load() >= seq || a.closeState.Load() != closeStateOpen {
				return
			}
			a.frontendReady.Store(false)
			a.log.Warn("frontend did not acknowledge close prompt; falling back to quit")
			a.beginConfirmedClose()
		})
	})

	service.SetInstanceOnStateChange(instanceService, func() {
		a.emitLive(func() { a.wails.Event.Emit("instances:changed", nil) })
	})
	service.SetProxyOnStateChange(proxyService, func() {
		a.emitLive(func() { a.wails.Event.Emit("proxy:changed", nil) })
	})
	service.SetSyncOnStateChange(syncService, func() {
		a.emitLive(func() { a.wails.Event.Emit("sync:changed", nil) })
	})

	a.loops = append(a.loops, lifecycle.RunTicker(ctx, 10*time.Second, func() {
		a.emitLive(func() { a.wails.Event.Emit(service.StatusEvent, appService.GetStatus()) })
	}))

	activationFile := cfg.Layout.ActivationFile
	a.loops = append(a.loops, lifecycle.RunTicker(ctx, 500*time.Millisecond, func() {
		a.emitLive(func() {
			if a.closeState.Load() != closeStateOpen {
				return
			}
			pending, err := singleinstance.ConsumeActivation(activationFile)
			if err != nil {
				log.Debug("activation signal check failed", "error", err)
				return
			}
			if pending {
				a.focusWindow()
			}
		})
	}))

	log.Info("background loops started", "loops", len(a.loops))
	log.Info("application assembled", "name", version.Name, "version", version.Version)
	return a
}

func parseClosePromptAck(data any, maxSeq uint64) (uint64, bool) {
	if maxSeq == 0 || data == nil {
		return 0, false
	}
	var seq uint64
	switch v := data.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v || v < 1 || v > float64(uint64(1)<<53) {
			return 0, false
		}
		seq = uint64(v)
	case int:
		if v < 1 {
			return 0, false
		}
		seq = uint64(v)
	case int64:
		if v < 1 {
			return 0, false
		}
		seq = uint64(v)
	case uint64:
		if v < 1 {
			return 0, false
		}
		seq = v
	default:
		return 0, false
	}
	if seq > maxSeq {
		return 0, false
	}
	return seq, true
}

func (a *App) recordClosePromptAck(data any) bool {
	ackSeq, ok := parseClosePromptAck(data, a.closePromptSeq.Load())
	if !ok {
		return false
	}
	for {
		cur := a.closePromptAcked.Load()
		if ackSeq <= cur {
			return false
		}
		if a.closePromptAcked.CompareAndSwap(cur, ackSeq) {
			return true
		}
	}
}

// beginConfirmedClose orchestrates full exit once the user confirms closing
// (or on close-prompt fallback): sync -> managed browsers -> proxy core -> Quit.
func (a *App) beginConfirmedClose() {
	if !a.closeState.CompareAndSwap(closeStateOpen, closeStateClosing) {
		return
	}
	run := func() {
		if err := service.ShutdownSync(a.syncService); err != nil && a.log != nil {
			a.log.Warn("shutdown sync during app close failed", "error", err)
		}
		service.CancelProxyShutdown(a.proxyService)
		service.StopAllInstancesForShutdown(a.instanceService, closeInstancesTimeout)
		if err := service.ShutdownProxy(a.proxyService); err != nil && a.log != nil {
			a.log.Warn("shutdown proxy during app close failed", "error", err)
		}
		a.closeState.Store(closeStateReady)
		if a.wails != nil {
			a.wails.Quit()
		}
	}
	if !a.spawnTracked("app:confirmed-close", run) {
		a.closeState.Store(closeStateReady)
		if a.wails != nil {
			a.wails.Quit()
		}
	}
}

func (a *App) emitLive(fn func()) bool {
	if a.shuttingDown.Load() || fn == nil {
		return false
	}
	fn()
	return true
}

func (a *App) spawnTracked(name string, fn func()) bool {
	a.taskMu.Lock()
	if a.shuttingDown.Load() {
		a.taskMu.Unlock()
		return false
	}
	a.tasks.Add(1)
	a.taskMu.Unlock()
	lifecycle.SafeGo(a.log, name, func() {
		defer a.tasks.Done()
		fn()
	})
	return true
}

func (a *App) beginShutdown() {
	a.taskMu.Lock()
	a.shuttingDown.Store(true)
	a.taskMu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

func (a *App) drainBackground() {
	tasksDone := make(chan struct{})
	lifecycle.SafeGo(a.log, "app:drain-tasks", func() {
		a.tasks.Wait()
		close(tasksDone)
	})
	dones := make([]<-chan struct{}, 0, len(a.loops)+1)
	dones = append(dones, a.loops...)
	dones = append(dones, tasksDone)
	lifecycle.WaitForever(5*time.Second, func() {
		if a.log != nil {
			a.log.Warn("background loops still draining after 5s; waiting for them to finish before shutdown continues")
		}
	}, dones...)
}

// focusWindow restores and focuses the main window (best effort).
func (a *App) focusWindow() {
	a.emitLive(func() {
		if a.window == nil {
			return
		}
		if a.window.IsMinimised() {
			a.window.Restore()
		}
		a.window.Show()
		a.window.Focus()
	})
}

// Run runs the application until it exits, then drains every background loop
// and tracked task before returning so main can shut down services and close
// the database in deterministic order.
func (a *App) Run() error {
	err := a.wails.Run()
	a.beginShutdown()
	a.drainBackground()
	a.log.Info("background loops stopped")
	return err
}
