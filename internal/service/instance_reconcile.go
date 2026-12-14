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

type reconcileEvent struct {
	instanceID, action, status, detail string
}

func (s *InstanceService) noteReconcile(instanceID, action, status, detail string) {
	s.reconcileEvents = append(s.reconcileEvents, reconcileEvent{
		instanceID: instanceID, action: action, status: status, detail: detail,
	})
}

// ReportReconciliation flushes startup reconciliation outcomes into the unified record.
func ReportReconciliation(s *InstanceService) {
	if s.Auditor == nil {
		return
	}
	for _, ev := range s.reconcileEvents {
		meta := map[string]string{"instance_id": ev.instanceID}
		if ev.detail != "" {
			meta["detail"] = ev.detail
		}
		s.Auditor.RecordRuntime("浏览器实例", ev.action, ev.status, meta)
	}
	s.reconcileEvents = nil
}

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

// verifyRecordedProcess checks all 4 signals: PID + CreatedAt + ExecutablePath + exact --user-data-dir.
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

func commandLineUsesDir(commandLine, absDir string) bool {
	value, ok := runner.UserDataDirArg(commandLine)
	return ok && strings.EqualFold(filepath.Clean(value), filepath.Clean(absDir))
}

func (s *InstanceService) reconcileOne(c context.Context, rt model.InstanceRuntime) {
	inst, err := s.store.GetInstance(c, rt.InstanceID)
	if err != nil {
		_ = s.store.DeleteInstanceRuntime(c, rt.InstanceID)
		s.clearUnverifiedMark(rt.InstanceID)
		return
	}
	outcome, proc, cdpPort := s.verifyRecordedProcess(rt)
	switch outcome {
	case verifyConfirmed:
		w := &procWatch{proc: proc, done: make(chan struct{}), cdpPort: cdpPort, persisted: true}
		s.rtMu.Lock()
		delete(s.unverified, inst.ID)
		s.procs[inst.ID] = w
		s.rtMu.Unlock()
		_ = s.store.SetInstanceStatus(c, inst.ID, model.StatusRunning)
		s.startWatch(inst.ID, w)
		s.noteReconcile(inst.ID, "启动时重新识别运行中的实例", logging.StatusSuccess, "")
		s.log.Info("re-attached to running browser instance", "id", inst.ID, "pid", rt.PID, "cdpPort", cdpPort)
	case verifyGone, verifyNotOurs:
		_ = s.store.DeleteInstanceRuntime(c, rt.InstanceID)
		_ = s.store.SetInstanceStatus(c, inst.ID, model.StatusStopped)
		s.clearUnverifiedMark(inst.ID)
		action := "启动时确认实例已关闭"
		if outcome == verifyNotOurs {
			action = "启动时确认原记录进程已不属于该实例"
		}
		s.noteReconcile(inst.ID, action, logging.StatusSuccess, "")
		s.log.Info("instance runtime record cleared at startup", "id", inst.ID, "outcome", int(outcome))
	case verifyUnknown:
		s.rtMu.Lock()
		s.unverified[inst.ID] = unverifiedStartup
		s.rtMu.Unlock()
		s.noteReconcile(inst.ID, "启动时无法确认实例运行状态", logging.StatusFailed, "进程身份无法确认，已进入安全保持状态")
		s.log.Warn("instance process identity unconfirmed at startup", "id", inst.ID, "pid", rt.PID)
	}
}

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
