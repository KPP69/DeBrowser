package service

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/KPP69/DeBrowser/internal/store"
)

// ShutdownTargets bundles the services shut down by ShutdownServices in
// deterministic reverse-dependency order. Nil fields are skipped so early
// startup failure defers can safely pass partially initialized sets.
type ShutdownTargets struct {
	Sync     *SyncService
	Proxy    *ProxyService
	Instance *InstanceService
	Data     *DataService
	Bookmark *BookmarkService
	Browser  *BrowserService
	App      *AppService
	Store    *store.Store // shared store closed ONCE after all services stop
}

// ShutdownServices shuts down every non-nil service in strict
// reverse-dependency order (sync -> proxy -> instance -> data -> bookmark ->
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
		{"proxy", func() error {
			if targets.Proxy == nil {
				return nil
			}
			return targets.Proxy.shutdown()
		}},
		{"instance", func() error {
			if targets.Instance == nil {
				return nil
			}
			return targets.Instance.shutdown()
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
