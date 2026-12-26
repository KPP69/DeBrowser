package service

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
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
	if !strings.EqualFold(filepath.Clean(info.ExecutablePath), filepath.Clean(rt.ExecutablePath)) {
		return verifyNotOurs, nil, 0
	}
	if !info.HasCommandLine {
		return verifyUnknown, nil, 0
	}
	absDir := filepath.Join(s.layout.Data, filepath.FromSlash(rt.UserDataDir))
	uses := commandLineUsesDir(info.CommandLine, absDir)
	if !uses {
		if resolved, rerr := resolveFinalPath(absDir); rerr == nil && resolved != absDir {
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
	return verifyConfirmed, proc, runner.RemoteDebuggingPortArg(info.CommandLine)
}

// commandLineUsesDir checks exact equality on the parsed --user-data-dir value
// (never substring matching, so P-10 never matches P-1).
func commandLineUsesDir(commandLine, absDir string) bool {
	value, ok := runner.UserDataDirArg(commandLine)
	return ok && strings.EqualFold(filepath.Clean(value), filepath.Clean(absDir))
}

func (s *InstanceService) reconcileOne(c context.Context, rt model.InstanceRuntime) {
	inst, err := s.store.GetInstance(c, rt.InstanceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			_ = s.store.DeleteInstanceRuntime(c, rt.InstanceID)
			s.clearUnverifiedMark(rt.InstanceID)
		} else {
			s.log.Warn("instance lookup failed during reconcile; retaining hold", "id", rt.InstanceID, "error", err)
		}
		return
	}
	outcome, proc, cdpPort := s.verifyRecordedProcess(rt)
	switch outcome {
	case verifyConfirmed:
		w := &procWatch{proc: proc, done: make(chan struct{}), cdpPort: cdpPort, persisted: true}
		s.rtMu.Lock()
		if s.shuttingDown || s.transient[inst.ID] != "" {
			s.rtMu.Unlock()
			return
		}
		if _, exists := s.procs[inst.ID]; exists {
			delete(s.unverified, inst.ID)
			s.rtMu.Unlock()
			return
		}
		delete(s.unverified, inst.ID)
		s.procs[inst.ID] = w
		s.rtMu.Unlock()
		_ = s.store.SetInstanceStatus(c, inst.ID, model.StatusRunning)
		s.startWatch(inst.ID, w)
		s.noteReconcile(inst.ID, "启动时重新识别运行中的实例", logging.StatusSuccess, "")
		s.log.Info("re-attached to running browser instance", "id", inst.ID, "pid", rt.PID, "cdpPort", cdpPort)
	case verifyGone, verifyNotOurs:
		s.rtMu.Lock()
		if s.shuttingDown || s.procs[inst.ID] != nil || s.transient[inst.ID] != "" {
			s.rtMu.Unlock()
			return
		}
		delErr := s.store.DeleteInstanceRuntime(c, rt.InstanceID)
		setErr := s.store.SetInstanceStatus(c, inst.ID, model.StatusStopped)
		if delErr != nil || setErr != nil {
			s.unverified[inst.ID] = unverifiedStartup
			s.rtMu.Unlock()
			s.log.Warn("reconcile DB cleanup failed; retaining unverified hold",
				"id", inst.ID, "deleteRuntimeErr", delErr, "setStatusErr", setErr)
			s.noteReconcile(inst.ID, "清理实例旧运行记录失败", logging.StatusFailed, "数据库更新失败，已保留安全保持状态")
			return
		}
		delete(s.unverified, inst.ID)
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
		if s.shuttingDown || s.procs[inst.ID] != nil || s.transient[inst.ID] != "" {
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
func (s *InstanceService) effectiveStatus(inst model.Instance) model.InstanceStatus {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	if t, ok := s.transient[inst.ID]; ok {
		return t
	}
	if _, ok := s.procs[inst.ID]; ok {
		return model.StatusRunning
	}
	if s.unverified[inst.ID] != 0 {
		return model.StatusUnknown
	}
	return inst.Status
}

func (s *InstanceService) applyEffectiveStatuses(list []model.Instance) {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	for i := range list {
		id := list[i].ID
		switch {
		case s.transient[id] != "":
			list[i].Status = s.transient[id]
		case s.procs[id] != nil:
			list[i].Status = model.StatusRunning
		case s.unverified[id] != 0:
			list[i].Status = model.StatusUnknown
		}
	}
}
