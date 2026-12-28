package service

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/KPP69/DeBrowser/internal/store"
)

// ShutdownTargets bundles the services shut down by ShutdownServices in
// deterministic reverse-dependency order. Nil fields are skipped so early
// startup failure defers can safely pass partially initialized sets.
type ShutdownTargets struct {
	Sync                 *SyncService
	Proxy                *ProxyService
	Instance             *InstanceService
	Data                 *DataService
	Bookmark             *BookmarkService
	Browser              *BrowserService
	App                  *AppService
	Store                *store.Store // shared store closed ONCE after all services stop
	CloseInstancesOnExit bool         // true in main.go so service-level fallback closes browsers before store
}

// ShutdownSync stops any active sync session cleanly. Package-level so Wails
// never exposes a shutdown RPC on SyncService.
func ShutdownSync(s *SyncService) error {
	if s == nil {
		return nil
	}
	return s.shutdown()
}

// ShutdownProxy stops the built-in proxy core cleanly. Package-level so Wails
// never exposes a shutdown RPC on ProxyService.
func ShutdownProxy(s *ProxyService) error {
	if s == nil {
		return nil
	}
	return s.shutdown()
}

// ShutdownServices shuts down every non-nil service in strict
// reverse-dependency order (sync -> instance -> proxy -> data -> bookmark ->
// browser -> app). Services use unexported shutdown hooks so Wails v3 never
// auto-invokes unordered LIFO shutdown during Run and never exposes a
// frontend-callable Shutdown RPC binding.
func ShutdownServices(log *slog.Logger, targets ShutdownTargets) error {
	steps := []struct {
		name string
		fn   func() error
	}{
		{"sync", func() error {
			if targets.Sync == nil {
				return nil
			}
			return targets.Sync.shutdown()
		}},
		{"instance", func() error {
			if targets.Instance == nil {
				return nil
			}
			CancelProxyShutdown(targets.Proxy)
			if targets.CloseInstancesOnExit {
				StopAllInstancesForShutdown(targets.Instance, 5*time.Second)
			}
			return targets.Instance.shutdown()
		}},
		{"proxy", func() error {
			if targets.Proxy == nil {
				return nil
			}
			return targets.Proxy.shutdown()
		}},
		{"data", func() error {
			if targets.Data == nil {
				return nil
			}
			return targets.Data.shutdown()
		}},
		{"bookmark", func() error {
			if targets.Bookmark == nil {
				return nil
			}
			return targets.Bookmark.shutdown()
		}},
		{"browser", func() error {
			if targets.Browser == nil {
				return nil
			}
			return targets.Browser.shutdown()
		}},
		{"app", func() error {
			if targets.App == nil {
				return nil
			}
			return targets.App.shutdown()
		}},
		{"shared-store", func() error {
			if targets.Store == nil {
				return nil
			}
			return targets.Store.Close()
		}},
	}

	var errs []error
	for _, step := range steps {
		if err := step.fn(); err != nil {
			if log != nil {
				log.Error("shutdown "+step.name+" service failed", "error", err)
			}
			errs = append(errs, fmt.Errorf("shutdown %s service: %w", step.name, err))
		}
	}
	return errors.Join(errs...)
}
