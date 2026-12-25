package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

type atRestState uint8

const (
	atRestOK atRestState = iota
	atRestRunning
	atRestUnknown
	atRestLocked
)

// checkInstanceAtRest is the single authoritative at-rest gate shared by
// deletion, profile/kernel mutation, bookmark access, kernel idle lock, and
// proxy binding/source mutations. An instance is at rest ONLY when:
//   - effectiveStatus ∈ {Stopped, Error} (proc == nil, transient == "", unverified == 0)
//   - no persisted instance_runtime row exists
//   - the resolved profile directory is not locked by an untracked browser
func (s *InstanceService) checkInstanceAtRest(c context.Context, inst model.Instance) (atRestState, error) {
	s.rtMu.Lock()
	eff := s.effectiveStatusLocked(inst)
	hasProc := s.procs[inst.ID] != nil
	hasTransient := s.transient[inst.ID] != ""
	hasUnverified := s.unverified[inst.ID] != 0
	s.rtMu.Unlock()

	if hasProc || hasTransient || eff == model.StatusRunning || eff == model.StatusStarting || eff == model.StatusStopping {
		return atRestRunning, nil
	}
	if hasUnverified || (eff != model.StatusStopped && eff != model.StatusError) {
		return atRestUnknown, nil
	}
	if _, rerr := s.store.GetInstanceRuntime(c, inst.ID); rerr == nil {
		return atRestUnknown, nil
	} else if !errors.Is(rerr, store.ErrNotFound) {
		return atRestUnknown, rerr
	}

	if dir := s.resolvedProfileDir(inst.UserDataDir); dir != "" && winfs.ProfileLocked(dir) {
		return atRestLocked, nil
	}
	return atRestOK, nil
}

func (s *InstanceService) resolvedProfileDir(stored string) string {
	if folder := profileFolder(stored); folder != "" {
		dir := filepath.Join(s.layout.Profiles, folder)
		if resolved, err := winfs.ResolveFinalPath(dir); err == nil {
			return resolved
		}
		return dir
	}
	if stored == "" {
		return ""
	}
	dir := filepath.Join(s.layout.Data, filepath.FromSlash(stored))
	if resolved, err := winfs.ResolveFinalPath(dir); err == nil {
		return resolved
	}
	return dir
}

// requireInstanceAtRest enforces the authoritative at-rest gate for destructive
// and rebinding operations.
func (s *InstanceService) requireInstanceAtRest(c context.Context, inst model.Instance, action string) error {
	state, err := s.checkInstanceAtRest(c, inst)
	if err != nil {
		return err
	}
	switch state {
	case atRestOK:
		return nil
	case atRestRunning:
		return fmt.Errorf("实例正在运行，不能%s", action)
	case atRestLocked:
		return fmt.Errorf("实例文件正被浏览器占用（可能是浏览器自行重启），请先关闭该实例的浏览器")
	default:
		return fmt.Errorf("实例运行状态无法确认，不能%s", action)
	}
}

// withInstanceAtRest acquires fileLock(id), verifies the instance is at rest,
// and executes fn while holding fileLock(id). Callers such as ProxyService may
// acquire their own mutex inside fn without violating the global lock DAG
// (fileLock -> ProxyService.mu).
func (s *InstanceService) withInstanceAtRest(c context.Context, id, action string, fn func(model.Instance) error) error {
	unlock := s.lockInstanceFiles(id)
	defer unlock()
	inst, err := s.loadInstance(c, id)
	if err != nil {
		return err
	}
	if err := s.requireInstanceAtRest(c, inst, action); err != nil {
		return err
	}
	if fn != nil {
		return fn(inst)
	}
	return nil
}

// withInstancesAtRest deduplicates and sorts ids, acquires each fileLock in
// ascending ID order (preventing AB-BA deadlocks), verifies every existing
// instance is at rest, and runs fn while holding all locks.
func (s *InstanceService) withInstancesAtRest(c context.Context, ids []string, action string, fn func([]model.Instance) error) error {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	sort.Strings(unique)

	unlocks := make([]func(), 0, len(unique))
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, id := range unique {
		unlocks = append(unlocks, s.lockInstanceFiles(id))
	}

	checked := make([]model.Instance, 0, len(unique))
	for _, id := range unique {
		inst, err := s.store.GetInstance(c, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if err := s.requireInstanceAtRest(c, inst, action); err != nil {
			return err
		}
		checked = append(checked, inst)
	}
	if fn != nil {
		return fn(checked)
	}
	return nil
}
