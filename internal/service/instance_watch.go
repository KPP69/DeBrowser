package service

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
)

func processExited(p runner.Process) bool {
	select {
	case <-p.Exited():
		return true
	default:
		return false
	}
}

func confirmChildExited(proc runner.Process) bool {
	if processExited(proc) {
		return true
	}
	if err := proc.CloseGracefully(abortCloseTimeout); err == nil {
		return true
	}
	return processExited(proc)
}

// watchSettleHook, when set (tests only), runs inside the watcher's persisted
// cleanup before settling the database.
var watchSettleHook func(instanceID string)

type procWatch struct {
	proc                  runner.Process
	done                  chan struct{}
	cdpPort               int
	exited                bool
	persisted             bool
	stopAsked             bool
	clearUnverifiedOnExit bool
}

// startWatchLocked spawns watchProcess under s.rtMu, rejecting launches once
// shutdown has started so watchWG.Add(1) never races shutdown's watchWG.Wait().
func (s *InstanceService) startWatchLocked(instanceID string, w *procWatch) bool {
	if s.shuttingDown {
		close(w.done)
		return false
	}
	s.watchWG.Add(1)
	lifecycle.SafeGo(s.log, "instance.watchProcess", func() { s.watchProcess(instanceID, w) })
	return true
}

func (s *InstanceService) watchProcess(instanceID string, w *procWatch) {
	// LIFO defer order: recover first -> close(w.done) -> watchWG.Done().
	defer s.watchWG.Done()
	defer close(w.done)
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("instance watcher panic", "instance", instanceID, "panic", r,
				"stack", string(debug.Stack()))
		}
	}()
	if s.shutdownCtx != nil {
		select {
		case <-w.proc.Exited():
		case <-s.shutdownCtx.Done():
			return
		}
	} else {
		<-w.proc.Exited()
	}
	s.rtMu.Lock()
	if s.procs[instanceID] == w {
		delete(s.procs, instanceID)
	}
	w.exited = true
	persisted := w.persisted
	stopAsked := w.stopAsked
	clearUnverified := false
	if persisted {
		// Hold StatusStopping across DB exit cleanup so a concurrent StartInstance
		// cannot persist a fresh running record that this cleanup would then delete.
		s.transient[instanceID] = model.StatusStopping
	} else if w.clearUnverifiedOnExit && s.procs[instanceID] == nil && s.unverified[instanceID] == unverifiedSession {
		delete(s.unverified, instanceID)
		clearUnverified = true
	}
	s.rtMu.Unlock()
	if persisted {
		if watchSettleHook != nil {
			watchSettleHook(instanceID)
		}
		var c context.Context
		var cancel context.CancelFunc
		if s.shutdownCtx != nil {
			if s.shutdownCtx.Err() != nil {
				s.rtMu.Lock()
				delete(s.transient, instanceID)
				s.rtMu.Unlock()
				return
			}
			c, cancel = context.WithTimeout(s.shutdownCtx, 15*time.Second)
		} else {
			c, cancel = ctx()
		}
		defer cancel()
		code := w.proc.ExitCode()
		status, action, recStatus := model.StatusStopped, "浏览器进程已退出", logging.StatusSuccess
		if code != 0 && !stopAsked {
			status, action, recStatus = model.StatusError, "浏览器进程异常退出", logging.StatusFailed
		}
		txErr := s.store.WithTx(c, func(tx *store.Store) error {
			if err := tx.DeleteInstanceRuntime(c, instanceID); err != nil {
				return err
			}
			return tx.SetInstanceStatus(c, instanceID, status)
		})
		if txErr != nil {
			if s.log != nil {
				s.log.Error("failed to persist instance exit status; holding as unknown",
					"instance", instanceID, "pid", w.proc.PID(), "error", txErr)
			}
		}
		if s.Auditor != nil {
			s.Auditor.RecordRuntime("浏览器实例", action, recStatus, map[string]string{
				"instance_id": instanceID,
				"pid":         strconv.Itoa(w.proc.PID()),
				"exit_code":   strconv.Itoa(code),
			})
		}
		s.log.Info("browser process exited", "instance", instanceID, "pid", w.proc.PID(), "exitCode", code)
		s.rtMu.Lock()
		if txErr != nil {
			s.unverified[instanceID] = unverifiedSession
		} else {
			delete(s.unverified, instanceID)
		}
		delete(s.transient, instanceID)
		s.rtMu.Unlock()
		s.notifyStateChange()
	} else if clearUnverified {
		s.notifyStateChange()
	}
}

// detachWatch atomically removes w from s.procs while leaving its watcher
// goroutine running. It returns alreadyExited=true when watchProcess has
// already observed exit (before w.persisted was flipped), telling the caller
// that the watcher will not run persisted cleanup and the caller must clean up
// any runtime hold record itself.
func (s *InstanceService) detachWatch(id string, w *procWatch, persisted bool) bool {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	if s.procs[id] == w {
		delete(s.procs, id)
	}
	if w.exited {
		return true
	}
	if persisted {
		w.persisted = true
	}
	return false
}

// holdUnconfirmedInstance freezes an instance whose browser may still be alive
// in StatusUnknown (unverifiedSession) and writes a durable runtime record so
// the next startup reconciles it instead of assuming stopped. createdAt is 0
// when launch tracking failed (making full re-adoption impossible across restarts);
// a non-nil error means durability failed and only the in-memory hold is active.
func (s *InstanceService) holdUnconfirmedInstance(c context.Context, inst model.Instance, exe string, pid int, createdAt int64) error {
	s.rtMu.Lock()
	s.unverified[inst.ID] = unverifiedSession
	s.rtMu.Unlock()
	if pid <= 0 {
		return fmt.Errorf("没有可保护的进程标识")
	}
	rt := model.InstanceRuntime{
		InstanceID:       inst.ID,
		PID:              pid,
		ProcessCreatedAt: createdAt,
		Platform:         runtime.GOOS,
		ExecutablePath:   exe,
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}
	if err := s.store.WithTx(c, func(tx *store.Store) error {
		if err := tx.UpsertInstanceRuntime(c, rt); err != nil {
			return err
		}
		return tx.SetInstanceStatus(c, inst.ID, model.StatusRunning)
	}); err != nil {
		return fmt.Errorf("运行记录写入失败：%w", err)
	}
	s.log.Warn("instance browser exit unconfirmed; held as unknown", "id", inst.ID, "pid", pid)
	return nil
}

// clearUnverifiedMark lifts the in-memory StatusUnknown hold for id.
func (s *InstanceService) clearUnverifiedMark(id string) {
	s.rtMu.Lock()
	delete(s.unverified, id)
	s.rtMu.Unlock()
}
