package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

const maxReconcileEvents = 256

type reconcileEvent struct {
	instanceID, action, status, detail string
}

func (s *InstanceService) noteReconcile(instanceID, action, status, detail string) {
	ev := reconcileEvent{
		instanceID: instanceID, action: action, status: status, detail: detail,
	}
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	if len(s.reconcileEvents) >= maxReconcileEvents {
		copy(s.reconcileEvents, s.reconcileEvents[1:])
		s.reconcileEvents[len(s.reconcileEvents)-1] = ev
		return
	}
	s.reconcileEvents = append(s.reconcileEvents, ev)
}

// ReportReconciliation flushes startup reconciliation outcomes buffered during
// NewInstanceService (before Auditor is wired) into the unified record.
func ReportReconciliation(s *InstanceService) {
	if s.Auditor == nil {
		return
	}
	s.reconcileMu.Lock()
	events := s.reconcileEvents
	s.reconcileEvents = nil
	s.reconcileMu.Unlock()
	for _, ev := range events {
		meta := map[string]string{"instance_id": ev.instanceID}
		if ev.detail != "" {
			meta["detail"] = ev.detail
		}
		s.Auditor.RecordRuntime("浏览器实例", ev.action, ev.status, meta)
	}
}

// reconcileRuntimeAtStartup resets stale "running" rows that have no runtime
// record to "stopped", then verifies each persisted runtime record against the
// live OS process: confirmed processes are re-attached, disproved ones are
// cleared, and unverifiable ones enter the StatusUnknown safety hold.
func (s *InstanceService) reconcileRuntimeAtStartup(c context.Context) error {
	s.sweepQuarantineDirs()
	if n, err := s.store.ReconcileInstanceStatuses(c); err != nil {
		return err
	} else if n > 0 {
		s.log.Info("reconciled stale running instances to stopped", "count", n)
	}
	records, err := s.store.ListInstanceRuntimes(c)
	if err != nil {
		return err
	}
	for _, rt := range records {
		s.reconcileOne(c, rt)
	}
	return nil
}

const quarantineDirPrefix = ".debrowser-quarantine-"

func (s *InstanceService) sweepQuarantineDirs() {
	if s.layout.Profiles == "" {
		return
	}
	entries, err := os.ReadDir(s.layout.Profiles)
	if err != nil {
		return
	}
	resolvedProfiles, err := winfs.ResolveFinalPath(s.layout.Profiles)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, quarantineDirPrefix) {
			continue
		}
		full := filepath.Join(s.layout.Profiles, name)
		info, lerr := os.Lstat(full)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if reparse, rerr := winfs.IsReparsePoint(full); rerr != nil || reparse {
			continue
		}
		resolvedFull, rerr := winfs.ResolveFinalPath(full)
		if rerr != nil || winfs.SamePath(resolvedFull, resolvedProfiles) || !winfs.WithinDir(resolvedProfiles, resolvedFull) {
			continue
		}
		if rerr := removeAllWritable(resolvedFull); rerr != nil && s.log != nil {
			s.log.Warn("failed to sweep residual quarantine directory", "name", name, "err", rerr)
		}
	}
}

type verifyOutcome int

const (
	verifyGone      verifyOutcome = iota // provably not running anymore
	verifyNotOurs                        // live process exists but is provably NOT this instance's browser
	verifyConfirmed                      // identity fully verified
	verifyUnknown                        // exists (or may exist) but cannot be confirmed
)

// verifyRecordedProcess checks all 4 identity signals: PID, CreatedAt,
// ExecutablePath, and exact --user-data-dir. A signal that disproves ownership
// returns verifyNotOurs; any signal that cannot be read caps the result at
// verifyUnknown (never adopted, never closed).
func (s *InstanceService) verifyRecordedProcess(rt model.InstanceRuntime) (verifyOutcome, runner.Process, int) {
	if rt.Platform != "" && rt.Platform != runtime.GOOS {
		return verifyUnknown, nil, 0
	}
	info, err := s.launcher.Inspect(rt.PID)
	if err != nil {
		if errors.Is(err, runner.ErrProcessGone) {
			return verifyGone, nil, 0
		}
		return verifyUnknown, nil, 0
	}
	unprovable := false
	if rt.ProcessCreatedAt <= 0 {
		// Creation time was never captured (launch tracking failed): PID reuse
		// cannot be ruled out, so the process can be disproved below but never confirmed.
		unprovable = true
	} else if info.CreatedAt != rt.ProcessCreatedAt {
		return verifyNotOurs, nil, 0
	}
	if rt.ExecutablePath == "" || info.ExecutablePath == "" {
		return verifyUnknown, nil, 0
	}
	if !sameExecutablePath(info.ExecutablePath, rt.ExecutablePath) {
		return verifyNotOurs, nil, 0
	}
	if !info.HasCommandLine {
		return verifyUnknown, nil, 0
	}
	absDir := filepath.Join(s.layout.Data, filepath.FromSlash(rt.UserDataDir))
	uses := commandLineUsesDir(info.CommandLine, absDir)
	if !uses {
		if resolved, rerr := winfs.ResolveFinalPath(absDir); rerr == nil && !winfs.SamePath(resolved, absDir) {
			uses = commandLineUsesDir(info.CommandLine, resolved)
		}
	}
	if !uses {
		return verifyNotOurs, nil, 0
	}
	if unprovable {
		return verifyUnknown, nil, 0
	}
	proc, err := s.launcher.Open(rt.PID, rt.ProcessCreatedAt)
	if err != nil {
		return verifyUnknown, nil, 0
	}
	if setter, ok := proc.(interface {
		SetForceCloseIdentity(executablePath, absUserDataDir string)
	}); ok {
		setter.SetForceCloseIdentity(info.ExecutablePath, absDir)
	}
	return verifyConfirmed, proc, runner.RemoteDebuggingPortArg(info.CommandLine)
}

// commandLineUsesDir checks exact equality on the parsed --user-data-dir value
// (never substring matching, so P-10 never matches P-1).
func commandLineUsesDir(commandLine, absDir string) bool {
	value, ok := runner.UserDataDirArg(commandLine)
	return ok && winfs.SamePath(value, absDir)
}

func sameExecutablePath(a, b string) bool {
	if winfs.SamePath(a, b) {
		return true
	}
	ra, errA := winfs.ResolveFinalPath(a)
	rb, errB := winfs.ResolveFinalPath(b)
	if errA == nil && errB == nil {
		return winfs.SamePath(ra, rb)
	}
	if errA == nil && winfs.SamePath(ra, b) {
		return true
	}
	if errB == nil && winfs.SamePath(a, rb) {
		return true
	}
	return false
}

func (s *InstanceService) reconcileOne(c context.Context, rt model.InstanceRuntime) {
	inst, err := s.store.GetInstance(c, rt.InstanceID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("failed to load instance during reconciliation", "id", rt.InstanceID, "err", err)
			return
		}
		s.rtMu.Lock()
		skip := s.shuttingDown || s.procs[rt.InstanceID] != nil || s.transient[rt.InstanceID] != "" || s.unverified[rt.InstanceID] == unverifiedSession
		s.rtMu.Unlock()
		if skip {
			return
		}
		if err := s.store.DeleteInstanceRuntime(c, rt.InstanceID); err != nil {
			s.log.Warn("failed to delete orphan instance runtime", "id", rt.InstanceID, "err", err)
			return
		}
		s.rtMu.Lock()
		if s.unverified[rt.InstanceID] == unverifiedStartup {
			delete(s.unverified, rt.InstanceID)
		}
		s.rtMu.Unlock()
		return
	}
	s.rtMu.Lock()
	alreadyActive := s.procs[inst.ID] != nil || s.transient[inst.ID] != ""
	s.rtMu.Unlock()
	if alreadyActive {
		return
	}
	outcome, proc, cdpPort := s.verifyRecordedProcess(rt)
	switch outcome {
	case verifyConfirmed:
		s.rtMu.Lock()
		canAdopt := !s.shuttingDown && s.procs[inst.ID] == nil && s.transient[inst.ID] == ""
		s.rtMu.Unlock()
		if !canAdopt {
			_ = proc.Close()
			return
		}
		if err := s.store.SetInstanceStatus(c, inst.ID, model.StatusRunning); err != nil {
			s.log.Warn("failed to persist running status during reconciliation", "id", inst.ID, "err", err)
		}
		w := &procWatch{proc: proc, done: make(chan struct{}), cdpPort: cdpPort, persisted: true}
		s.rtMu.Lock()
		if s.shuttingDown || s.procs[inst.ID] != nil || s.transient[inst.ID] != "" || !s.startWatchLocked(inst.ID, w) {
			s.rtMu.Unlock()
			_ = proc.Close()
			return
		}
		delete(s.unverified, inst.ID)
		s.procs[inst.ID] = w
		s.rtMu.Unlock()
		s.noteReconcile(inst.ID, "启动时重新识别运行中的实例", logging.StatusSuccess, "")
		s.log.Info("re-attached to running browser instance", "id", inst.ID, "pid", rt.PID, "cdpPort", cdpPort)
	case verifyGone, verifyNotOurs:
		s.rtMu.Lock()
		skip := s.shuttingDown || s.procs[inst.ID] != nil || s.transient[inst.ID] != "" || s.unverified[inst.ID] == unverifiedSession
		s.rtMu.Unlock()
		if skip {
			return
		}
		if err := s.store.WithTx(c, func(tx *store.Store) error {
			if err := tx.DeleteInstanceRuntime(c, rt.InstanceID); err != nil {
				return err
			}
			return tx.SetInstanceStatus(c, inst.ID, model.StatusStopped)
		}); err != nil {
			s.log.Warn("failed to clear instance runtime during reconciliation", "id", inst.ID, "err", err)
			return
		}
		s.rtMu.Lock()
		if s.unverified[inst.ID] == unverifiedStartup {
			delete(s.unverified, inst.ID)
		}
		s.rtMu.Unlock()
		action := "启动时确认实例已关闭"
		if outcome == verifyNotOurs {
			action = "启动时确认原记录进程已不属于该实例"
		}
		s.noteReconcile(inst.ID, action, logging.StatusSuccess, "")
		s.log.Info("instance runtime record cleared at startup", "id", inst.ID, "outcome", int(outcome))
	case verifyUnknown:
		// Keep runtime record and persisted status intact; mark unverifiedStartup so
		// effective status is StatusUnknown until lazy recovery or next startup.
		s.rtMu.Lock()
		if s.shuttingDown || s.procs[inst.ID] != nil || s.transient[inst.ID] != "" || s.unverified[inst.ID] == unverifiedSession {
			s.rtMu.Unlock()
			return
		}
		s.unverified[inst.ID] = unverifiedStartup
		s.rtMu.Unlock()
		s.noteReconcile(inst.ID, "启动时无法确认实例运行状态", logging.StatusFailed, "进程身份无法确认，已进入安全保持状态")
		s.log.Warn("instance process identity unconfirmed at startup", "id", inst.ID, "pid", rt.PID)
	}
}

// tryRecoverUnverified lazily re-runs reconciliation for an unverifiedStartup
// instance so it can recover without restarting DeBrowser once the process
// exits or becomes verifiable.
func (s *InstanceService) tryRecoverUnverified(c context.Context, id string) {
	rt, err := s.store.GetInstanceRuntime(c, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.clearUnverifiedMark(id)
		}
		return
	}
	s.reconcileOne(c, rt)
}

// effectiveStatus overlays in-memory runtime truth (transient -> procs -> unverified)
// onto the persisted status.
func (s *InstanceService) effectiveStatusLocked(inst model.Instance) model.InstanceStatus {
	if t := s.transient[inst.ID]; t != "" {
		return t
	}
	if s.procs[inst.ID] != nil {
		return model.StatusRunning
	}
	if s.unverified[inst.ID] != 0 {
		return model.StatusUnknown
	}
	return inst.Status
}

func (s *InstanceService) effectiveStatus(inst model.Instance) model.InstanceStatus {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	return s.effectiveStatusLocked(inst)
}

func (s *InstanceService) applyEffectiveStatuses(list []model.Instance) {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	for i := range list {
		list[i].Status = s.effectiveStatusLocked(list[i])
	}
}
