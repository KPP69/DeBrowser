package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
)

type unverifiedKind uint8

const (
	unverifiedStartup unverifiedKind = 1 // set during startup reconciliation; eligible for lazy re-check
	unverifiedSession unverifiedKind = 2 // set by an in-session safety hold; lifted by its watcher or restart
)

// InstanceService is the browser-instance management service exposed over Wails.
//
// Status semantics: persisted Instance.Status reflects verified process facts
// (launch, observed exit, startup reconciliation). Transient states (starting,
// stopping) and unverified holds (StatusUnknown) live in memory and overlay
// reads, so a crash mid-transition falls back to the last verified state.
//
// Lock order: fileLock -> nameMu -> kernelMu -> rtMu.
type InstanceService struct {
	store     *store.Store
	ownsStore bool
	layout    paths.Layout
	log       *slog.Logger
	launcher  runner.Launcher

	// Runtime state guarded by rtMu: live tracked watchers, in-flight
	// starting/stopping transitions, StatusUnknown safety holds, and shutdown gate.
	kernelMu        sync.RWMutex
	rtMu            sync.Mutex
	shuttingDown    bool
	shutdownStopped bool
	procs           map[string]*procWatch
	transient       map[string]model.InstanceStatus
	unverified      map[string]unverifiedKind

	// fileLock serializes profile-folder operations (start, rename/delete,
	// bookmark R/W) per instance; nameMu serializes instance name uniqueness.
	fileMu   sync.Mutex
	fileLock map[string]*keyedMutex
	nameMu   sync.Mutex

	shutdownCtx     context.Context
	shutdownCancel  context.CancelFunc
	startWG         sync.WaitGroup
	watchWG         sync.WaitGroup
	reconcileMu     sync.Mutex
	reconcileEvents []reconcileEvent

	// Auditor, when set, receives structured operation records for mutations.
	Auditor *logging.System
	// EnsureProxyFor starts the managed proxy core on demand BEFORE startInstance
	// acquires fileLock so a 90s core startup never stalls per-instance file locks.
	EnsureProxyFor func(instanceID string) error
	// ProxyPortFor resolves the loopback proxy port for a starting instance
	// (0 = direct), or returns an error refusing launch if a bound proxy is down.
	ProxyPortFor      func(instanceID string) (int, error)
	onInstanceDeleted func(ctx context.Context, instanceID string)
	onStateChange     atomic.Pointer[func()]
	deleteRecord      func(ctx context.Context, id string) error
}

// NewInstanceService builds the service owning its own *store.Store and
// reconciles persisted statuses against live processes.
func NewInstanceService(db *database.DB, layout paths.Layout, log *slog.Logger) (*InstanceService, error) {
	return newInstanceServiceWithStore(store.New(db), true, layout, log, runner.System())
}

// NewInstanceServiceWithStore builds the service backed by a shared *store.Store.
func NewInstanceServiceWithStore(st *store.Store, layout paths.Layout, log *slog.Logger) (*InstanceService, error) {
	return newInstanceServiceWithStore(st, false, layout, log, runner.System())
}

func newInstanceService(db *database.DB, layout paths.Layout, log *slog.Logger, launcher runner.Launcher) (*InstanceService, error) {
	return newInstanceServiceWithStore(store.New(db), true, layout, log, launcher)
}

func newInstanceServiceWithStore(st *store.Store, ownsStore bool, layout paths.Layout, log *slog.Logger, launcher runner.Launcher) (*InstanceService, error) {
	shutCtx, shutCancel := context.WithCancel(context.Background())
	s := &InstanceService{
		store:          st,
		ownsStore:      ownsStore,
		layout:         layout,
		log:            log,
		launcher:       launcher,
		procs:          map[string]*procWatch{},
		transient:      map[string]model.InstanceStatus{},
		unverified:     map[string]unverifiedKind{},
		fileLock:       map[string]*keyedMutex{},
		shutdownCtx:    shutCtx,
		shutdownCancel: shutCancel,
	}
	s.deleteRecord = s.store.DeleteInstance
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.reconcileRuntimeAtStartup(ctx); err != nil {
		s.shutdownCancel()
		if ownsStore {
			_ = s.store.Close()
		}
		return nil, fmt.Errorf("instance service: %w", err)
	}
	return s, nil
}

// shutdown stops all background process-watcher goroutines cleanly.
// Managed browsers are closed beforehand via StopAllInstancesForShutdown on confirmed exit.
func (s *InstanceService) shutdown() error {
	s.rtMu.Lock()
	s.shuttingDown = true
	s.rtMu.Unlock()
	if s.shutdownCancel != nil {
		s.shutdownCancel()
	}
	done := make(chan struct{})
	lifecycle.SafeGo(s.log, "instance.shutdownWait", func() {
		s.startWG.Wait()
		s.watchWG.Wait()
		close(done)
	})
	lifecycle.WaitForever(5*time.Second, func() {
		if s.log != nil {
			s.log.Warn("instance service shutdown still waiting for watchers to drain")
		}
	}, done)
	if s.ownsStore && s.store != nil {
		return s.store.Close()
	}
	return nil
}

// CreateInstanceInput carries the user-editable fields for instance creation.
type CreateInstanceInput struct {
	Name        string `json:"name"`
	BrowserID   string `json:"browserId"`
	ProfileMode string `json:"profileMode"`
	ProfileName string `json:"profileName"`
}

// UpdateInstanceInput carries the editable fields of one instance.
type UpdateInstanceInput struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	BrowserID     string `json:"browserId"`
	SortOrder     int    `json:"sortOrder"`
	ProfileAction string `json:"profileAction"`
	ProfileName   string `json:"profileName"`
}

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

func (s *InstanceService) loadInstance(c context.Context, id string) (model.Instance, error) {
	in, err := s.store.GetInstance(c, id)
	if errors.Is(err, store.ErrNotFound) {
		return model.Instance{}, fmt.Errorf("实例不存在")
	}
	return in, err
}

func (s *InstanceService) hydrateInstance(c context.Context, in model.Instance) model.Instance {
	one := []model.Instance{in}
	s.resolveKernelPaths(c, one)
	s.applyEffectiveStatuses(one)
	return one[0]
}

// ListInstances returns all instances in display order with resolved kernel
// paths and effective runtime statuses overlaid.
func (s *InstanceService) ListInstances() ([]model.Instance, error) {
	c, cancel := ctx()
	defer cancel()
	list, err := s.store.ListInstances(c)
	if err != nil {
		return nil, err
	}
	s.resolveKernelPaths(c, list)
	s.applyEffectiveStatuses(list)
	return list, nil
}

func (s *InstanceService) kernelAssociation(c context.Context, browserID string) (id, name string, err error) {
	browserID = strings.TrimSpace(browserID)
	if browserID == "" {
		return "", "", nil
	}
	b, err := s.store.GetExternalBrowser(c, browserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", "", fmt.Errorf("所选浏览器内核登记不存在")
		}
		return "", "", err
	}
	return b.ID, b.Name, nil
}

func (s *InstanceService) resolveKernelPaths(c context.Context, list []model.Instance) {
	seen := map[string]string{}
	for i := range list {
		kid := list[i].KernelID
		if kid == "" {
			continue
		}
		p, ok := seen[kid]
		if !ok {
			if b, err := s.store.GetExternalBrowser(c, kid); err == nil {
				p = b.ExecutablePath
			}
			seen[kid] = p
		}
		list[i].KernelExecutablePath = p
	}
}

// CreateInstance validates input, allocates/binds the profile directory, and
// persists a new instance record (rolling back any newly created dir on failure).
func (s *InstanceService) CreateInstance(operationID string, input CreateInstanceInput) (model.Instance, error) {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.create", "instance", "")
	inst, err := s.createInstance(input, op)
	if err != nil {
		finishOp(op, err)
		return inst, err
	}
	op.Succeed(map[string]string{"created_id": inst.ID})
	s.notifyStateChange()
	return inst, nil
}

func (s *InstanceService) createInstance(input CreateInstanceInput, op *logging.Operation) (model.Instance, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return model.Instance{}, fmt.Errorf("实例名称不能为空")
	}
	s.nameMu.Lock()
	defer s.nameMu.Unlock()
	c, cancel := ctx()
	defer cancel()
	if n, err := s.store.CountInstancesByName(c, name, ""); err != nil {
		return model.Instance{}, err
	} else if n > 0 {
		return model.Instance{}, fmt.Errorf("实例名称已存在，请使用其他名称")
	}
	if strings.TrimSpace(input.BrowserID) == "" {
		return model.Instance{}, fmt.Errorf("请选择实例内核")
	}
	kernelID, kernelName, err := s.kernelAssociation(c, input.BrowserID)
	if err != nil {
		return model.Instance{}, err
	}
	var dirRel, createdDir string
	switch strings.TrimSpace(input.ProfileMode) {
	case "", ProfileModeDefault:
		folder, abs, err := s.allocateDefaultProfile(c)
		if err != nil {
			return model.Instance{}, err
		}
		dirRel, createdDir = "profiles/"+folder, abs
		op.Step("分配默认实例文件", logging.StatusSuccess, map[string]string{"profile": folder})
	case ProfileModeCustom:
		folder := input.ProfileName
		if err := s.validateProfileName(folder); err != nil {
			return model.Instance{}, err
		}
		abs, err := s.createProfileDir(c, folder)
		if err != nil {
			return model.Instance{}, err
		}
		dirRel, createdDir = "profiles/"+folder, abs
		op.Step("创建自定义实例文件", logging.StatusSuccess, map[string]string{"profile": folder})
	case ProfileModeExisting:
		canonical, err := s.requireAvailableProfile(c, strings.TrimSpace(input.ProfileName))
		if err != nil {
			return model.Instance{}, err
		}
		dirRel = "profiles/" + canonical
		op.Step("选择已有实例文件", logging.StatusSuccess, map[string]string{"profile": canonical})
	default:
		return model.Instance{}, fmt.Errorf("实例文件方式无效")
	}
	id, err := store.NewID()
	if err != nil {
		s.rollbackCreatedDir(createdDir)
		return model.Instance{}, err
	}
	var created model.Instance
	err = s.store.WithTx(c, func(tx *store.Store) error {
		if kernelID != "" {
			b, kerr := tx.GetExternalBrowser(c, kernelID)
			if kerr != nil {
				if errors.Is(kerr, store.ErrNotFound) {
					return fmt.Errorf("所选浏览器内核登记不存在")
				}
				return kerr
			}
			kernelName = b.Name
		}
		var cerr error
		created, cerr = tx.CreateInstance(c, model.Instance{
			ID: id, Name: name, UserDataDir: dirRel,
			KernelID: kernelID, KernelName: kernelName,
		})
		return cerr
	})
	if err != nil {
		s.rollbackCreatedDir(createdDir)
		return model.Instance{}, mapConstraintError(err)
	}
	one := []model.Instance{created}
	s.resolveKernelPaths(c, one)
	created = one[0]
	s.log.Info("instance created", "id", created.ID, "name", created.Name, "dir", dirRel)
	return created, nil
}

// UpdateInstance updates an instance's metadata, kernel association, and
// optional profile rename/swap (requiring the instance to be at rest for
// profile changes and rolling back a rename if the DB update fails).
func (s *InstanceService) UpdateInstance(operationID string, input UpdateInstanceInput) (model.Instance, error) {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.update", "instance", input.ID)
	inst, err := s.updateInstance(input, op)
	finishOp(op, err)
	if err == nil {
		s.notifyStateChange()
	}
	return inst, err
}

func (s *InstanceService) updateInstance(input UpdateInstanceInput, op *logging.Operation) (model.Instance, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return model.Instance{}, fmt.Errorf("实例名称不能为空")
	}
	// Lock order: fileLock -> nameMu -> kernelMu -> rtMu.
	unlock := s.lockInstanceFiles(input.ID)
	defer unlock()
	s.nameMu.Lock()
	defer s.nameMu.Unlock()
	c, cancel := ctx()
	defer cancel()
	current, err := s.loadInstance(c, input.ID)
	if err != nil {
		return model.Instance{}, err
	}
	if n, err := s.store.CountInstancesByName(c, name, input.ID); err != nil {
		return model.Instance{}, err
	} else if n > 0 {
		return model.Instance{}, fmt.Errorf("实例名称已存在，请使用其他名称")
	}

	browserID := strings.TrimSpace(input.BrowserID)
	profileAction := strings.TrimSpace(input.ProfileAction)
	if profileAction != ProfileActionNone && profileAction != ProfileActionRename && profileAction != ProfileActionSwap {
		return model.Instance{}, fmt.Errorf("实例文件操作无效")
	}
	if profileAction != ProfileActionNone {
		if err := s.requireInstanceAtRest(c, current, "更换实例文件"); err != nil {
			return model.Instance{}, err
		}
	}
	kernelChanged := browserID != current.KernelID
	if kernelChanged {
		// Lock order: fileLock -> nameMu -> kernelMu -> rtMu.
		s.kernelMu.RLock()
		defer s.kernelMu.RUnlock()
		state, aerr := s.checkInstanceAtRest(c, current)
		if aerr != nil {
			return model.Instance{}, aerr
		}
		switch state {
		case atRestRunning:
			return model.Instance{}, fmt.Errorf("实例正在运行，不能更换内核")
		case atRestUnknown:
			return model.Instance{}, fmt.Errorf("实例运行状态无法确认，不能更换内核")
		case atRestLocked:
			return model.Instance{}, fmt.Errorf("实例文件正被浏览器占用（可能是浏览器自行重启），请先关闭该实例的浏览器")
		}
	}

	updated := current
	updated.Name = name
	updated.SortOrder = input.SortOrder
	switch {
	case browserID != "":
		kernelID, kernelName, kerr := s.kernelAssociation(c, browserID)
		if kerr != nil {
			return model.Instance{}, kerr
		}
		updated.KernelID, updated.KernelName, updated.KernelVersion = kernelID, kernelName, ""
	case current.KernelID != "":
		updated.KernelID, updated.KernelName, updated.KernelVersion = "", "", ""
	}

	var rollback func() error
	switch profileAction {
	case ProfileActionRename:
		newDir, rb, rerr := s.renameProfileDirLocked(c, current, input.ProfileName)
		if rerr != nil {
			return model.Instance{}, rerr
		}
		updated.UserDataDir, rollback = newDir, rb
		op.Step("重命名实例文件", logging.StatusSuccess, map[string]string{
			"from": profileFolder(current.UserDataDir), "to": profileFolder(newDir),
		})
	case ProfileActionSwap:
		canonical, serr := s.requireAvailableProfile(c, strings.TrimSpace(input.ProfileName))
		if serr != nil {
			return model.Instance{}, serr
		}
		updated.UserDataDir = "profiles/" + canonical
		op.Step("更换实例文件", logging.StatusSuccess, map[string]string{
			"from": profileFolder(current.UserDataDir), "to": canonical,
		})
	}

	var saved model.Instance
	err = s.store.WithTx(c, func(tx *store.Store) error {
		if updated.KernelID != "" {
			b, kerr := tx.GetExternalBrowser(c, updated.KernelID)
			if kerr != nil {
				if errors.Is(kerr, store.ErrNotFound) {
					return fmt.Errorf("所选浏览器内核登记不存在")
				}
				return kerr
			}
			updated.KernelName = b.Name
		}
		var uerr error
		saved, uerr = tx.UpdateInstanceMetadata(c, updated)
		return uerr
	})
	if err != nil {
		if rollback != nil {
			if rerr := rollback(); rerr != nil {
				errCtx, errCancel := context.WithTimeout(context.Background(), 3*time.Second)
				serr := s.store.SetInstanceStatus(errCtx, current.ID, model.StatusError)
				errCancel()
				if serr != nil && s.log != nil {
					s.log.Warn("instance: mark status error after rollback failure failed", "instance_id", current.ID, "error", serr)
				}
				return model.Instance{}, fmt.Errorf("保存实例失败，且实例文件恢复失败（记录与文件夹可能不一致，请勿启动该实例）：%w；恢复错误：%v", err, rerr)
			}
		}
		return model.Instance{}, mapConstraintError(err)
	}
	return s.hydrateInstance(c, saved), nil
}

func mapConstraintError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "UNIQUE constraint failed: browser_instances.name"):
		return fmt.Errorf("实例名称已存在，请换一个名称")
	case strings.Contains(msg, "UNIQUE constraint failed: browser_instances.user_data_dir"):
		return fmt.Errorf("该数据目录已被其他实例占用")
	case strings.Contains(msg, "FOREIGN KEY constraint failed"):
		return fmt.Errorf("关联数据不存在或已被删除")
	default:
		return err
	}
}

// SetInstanceOnStateChange registers a race-free state change callback without
// exporting internal setter methods into Wails bindings.
func SetInstanceOnStateChange(s *InstanceService, fn func()) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onStateChange.Store(nil)
		return
	}
	s.onStateChange.Store(&fn)
}

func (s *InstanceService) notifyStateChange() {
	if fn := s.onStateChange.Load(); fn != nil && *fn != nil {
		(*fn)()
	}
}

// withKernelIdleLock serializes kernel path updates against StartInstance and
// verifies both in-memory lifecycle states (StatusStarting, StatusStopping,
// in-memory StatusUnknown holds) and persisted runtime rows before executing fn.
// Lock order: kernelMu -> rtMu (never acquires fileLock).
func (s *InstanceService) withKernelIdleLock(kernelID string, fn func() error) error {
	s.kernelMu.Lock()
	defer s.kernelMu.Unlock()

	c, cancel := ctx()
	defer cancel()
	instances, err := s.store.ListInstances(c)
	if err != nil {
		return err
	}
	for _, inst := range instances {
		if inst.KernelID != kernelID {
			continue
		}
		state, aerr := s.checkInstanceAtRest(c, inst)
		if aerr != nil {
			return aerr
		}
		switch state {
		case atRestOK:
		case atRestRunning:
			return fmt.Errorf("关联实例 %q 未处于已停止状态，无法修改内核路径", inst.Name)
		case atRestLocked:
			return fmt.Errorf("关联实例 %q 的实例文件正被浏览器占用，无法修改内核路径", inst.Name)
		default:
			return fmt.Errorf("关联实例 %q 仍存在未确认的运行状态，无法修改内核路径", inst.Name)
		}
	}
	if fn != nil {
		return fn()
	}
	return nil
}
