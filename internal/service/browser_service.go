package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/store"
)

// browserCtxTimeout bounds DB calls in BrowserService (a var so tests can shorten it).
var browserCtxTimeout = 10 * time.Second

// BrowserService manages manual browser executable path registrations.
// Pure path registration: no auto-detection, no file probing/signature checks, no launching.
type BrowserService struct {
	store     *store.Store
	ownsStore bool
	// Auditor, when set, receives structured operation records for mutations.
	Auditor *logging.System
	// ExecutablePicker opens the native file picker; injected by app assembly so
	// the service layer stays GUI-free. Nil means manual picking is unavailable.
	ExecutablePicker func() (string, error)
	kernelGuard      func(kernelID string, fn func() error) error
}

// BindBrowserKernelGuard coordinates BrowserService kernel path updates with
// InstanceService in-memory lifecycle states and serializes them against StartInstance.
func BindBrowserKernelGuard(bs *BrowserService, is *InstanceService) {
	if bs == nil || is == nil {
		return
	}
	bs.kernelGuard = is.withKernelIdleLock
}

// BrowserView is the presentation record for one manually registered browser.
type BrowserView struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ExecutablePath string `json:"executablePath"`
	Source         string `json:"source"` // always "manual"
}

// NewBrowserService builds the service owning its own *store.Store.
func NewBrowserService(db *database.DB, layout paths.Layout, log *slog.Logger) *BrowserService {
	s := NewBrowserServiceWithStore(store.New(db), layout, log)
	s.ownsStore = true
	return s
}

// NewBrowserServiceWithStore builds the service backed by a shared *store.Store.
func NewBrowserServiceWithStore(st *store.Store, _ paths.Layout, _ *slog.Logger) *BrowserService {
	return &BrowserService{store: st}
}

func manualBrowserView(b model.ExternalBrowser) BrowserView {
	return BrowserView{ID: b.ID, Name: b.Name, ExecutablePath: b.ExecutablePath, Source: "manual"}
}

func displayNameForPath(path string) string {
	base := filepath.Base(path)
	if ext := filepath.Ext(base); ext != "" {
		if stem := strings.TrimSuffix(base, ext); stem != "" {
			return stem
		}
	}
	return base
}

func (s *BrowserService) pickExecutable() (string, error) {
	if s.ExecutablePicker == nil {
		return "", fmt.Errorf("文件选择器不可用")
	}
	path, err := s.ExecutablePicker()
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", fmt.Errorf("未选择文件")
	}
	return path, nil
}

// AddBrowserManually registers a user-picked browser executable path without
// probing or verifying the file. Registering the same path twice returns the
// existing registration instead of duplicating it.
func (s *BrowserService) AddBrowserManually(operationID string) (out BrowserView, err error) {
	op := beginOp(s.Auditor, operationID, "浏览器内核", "browser.add_manual", "browser", "")
	defer func() { finishOp(op, err) }()

	path, err := s.pickExecutable()
	if err != nil {
		return BrowserView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), browserCtxTimeout)
	defer cancel()
	op.Step("用户选择文件", logging.StatusSuccess, nil)
	op.Step("保存路径登记", logging.StatusInfo, nil)
	reg, err := s.store.EnsureExternalBrowserByPath(ctx, model.ExternalBrowser{
		Name:           displayNameForPath(path),
		ExecutablePath: path,
	})
	if err != nil {
		return BrowserView{}, err
	}
	return manualBrowserView(reg), nil
}

// UpdateBrowserPath re-points one manual registration at a newly picked path,
// refusing to steal a path already held by another registration.
func (s *BrowserService) UpdateBrowserPath(operationID string, id string) (out BrowserView, err error) {
	op := beginOp(s.Auditor, operationID, "浏览器内核", "browser.update_path", "browser", id)
	defer func() { finishOp(op, err) }()

	if s.ExecutablePicker == nil {
		return BrowserView{}, fmt.Errorf("文件选择器不可用")
	}
	// Use separate DB contexts before and after the native file picker so an
	// arbitrarily long modal dialog never expires the post-pick DB timeout.
	checkCtx, checkCancel := context.WithTimeout(context.Background(), browserCtxTimeout)
	b, gerr := s.store.GetExternalBrowser(checkCtx, id)
	checkCancel()
	if gerr != nil {
		if errors.Is(gerr, store.ErrNotFound) {
			return BrowserView{}, fmt.Errorf("未找到该浏览器登记")
		}
		return BrowserView{}, gerr
	}
	if err := s.ensureKernelIdle(id); err != nil {
		return BrowserView{}, err
	}
	path, err := s.pickExecutable()
	if err != nil {
		return BrowserView{}, err
	}
	op.Step("用户重新选择文件", logging.StatusSuccess, nil)
	name := displayNameForPath(path)
	updateFn := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), browserCtxTimeout)
		defer cancel()
		return s.store.WithTx(ctx, func(tx *store.Store) error {
			if err := ensureKernelIdleDBTx(ctx, tx, id); err != nil {
				return err
			}
			if other, oerr := tx.GetExternalBrowserByPath(ctx, path); oerr == nil && other.ID != id {
				return fmt.Errorf("该路径已登记为其他浏览器")
			} else if oerr != nil && !errors.Is(oerr, store.ErrNotFound) {
				return oerr
			}
			if err := tx.UpdateExternalBrowserPath(ctx, id, name, path); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("浏览器内核记录不存在或已被移除")
				}
				return err
			}
			return nil
		})
	}
	if s.kernelGuard != nil {
		if err := s.kernelGuard(id, updateFn); err != nil {
			return BrowserView{}, err
		}
	} else if err := updateFn(); err != nil {
		return BrowserView{}, err
	}
	b.Name, b.ExecutablePath = name, path
	return manualBrowserView(b), nil
}

func (s *BrowserService) ensureKernelIdle(kernelID string) error {
	if s.kernelGuard != nil {
		return s.kernelGuard(kernelID, nil)
	}
	return s.ensureKernelIdleDB(kernelID)
}

func (s *BrowserService) ensureKernelIdleDB(kernelID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), browserCtxTimeout)
	defer cancel()
	return ensureKernelIdleDBTx(ctx, s.store, kernelID)
}

func ensureKernelIdleDBTx(ctx context.Context, st *store.Store, kernelID string) error {
	instances, err := st.ListInstances(ctx)
	if err != nil {
		return err
	}
	for _, inst := range instances {
		if inst.KernelID != kernelID {
			continue
		}
		if inst.Status != model.StatusStopped && inst.Status != model.StatusError {
			return fmt.Errorf("关联实例 %q 未处于已停止状态，无法修改内核路径", inst.Name)
		}
		if _, rerr := st.GetInstanceRuntime(ctx, inst.ID); rerr == nil {
			return fmt.Errorf("关联实例 %q 仍存在未确认的运行记录，无法修改内核路径", inst.Name)
		} else if !errors.Is(rerr, store.ErrNotFound) {
			return rerr
		}
	}
	return nil
}

// RemoveBrowserRegistration deletes only the database record (never the
// executable on disk) and refuses while any instance still references it.
func (s *BrowserService) RemoveBrowserRegistration(operationID string, id string) (err error) {
	op := beginOp(s.Auditor, operationID, "浏览器内核", "browser.remove_registration", "browser", id)
	defer func() { finishOp(op, err) }()

	ctx, cancel := context.WithTimeout(context.Background(), browserCtxTimeout)
	defer cancel()
	return s.store.WithTx(ctx, func(tx *store.Store) error {
		if n, cerr := tx.CountInstancesByKernelID(ctx, id); cerr != nil {
			return cerr
		} else if n > 0 {
			return fmt.Errorf("该内核正被 %d 个浏览器实例使用，无法移除登记。请先在这些实例中取消内核关联。", n)
		}
		if derr := tx.DeleteExternalBrowser(ctx, id); derr != nil {
			if errors.Is(derr, store.ErrNotFound) {
				return fmt.Errorf("未找到该浏览器登记")
			}
			return derr
		}
		return nil
	})
}

// ListBrowsers returns all persisted manual registrations.
func (s *BrowserService) ListBrowsers() ([]BrowserView, error) {
	ctx, cancel := context.WithTimeout(context.Background(), browserCtxTimeout)
	defer cancel()
	bs, err := s.store.ListExternalBrowsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取浏览器登记失败：%w", err)
	}
	out := make([]BrowserView, 0, len(bs))
	for _, b := range bs {
		out = append(out, manualBrowserView(b))
	}
	return out, nil
}

// shutdown releases cached SQLite prepared statements held by BrowserService.
func (s *BrowserService) shutdown() error {
	if s.ownsStore && s.store != nil {
		return s.store.Close()
	}
	return nil
}
