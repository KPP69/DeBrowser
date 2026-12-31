package service

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

type forceCloser interface {
	ForceClose(timeout time.Duration) error
}

// Runtime timing bounds (vars so tests can shorten them).
var (
	abortCloseTimeout  = 3 * time.Second
	startSettleDelay   = 300 * time.Millisecond
	closeTimeout       = 20 * time.Second
	stopConfirmTimeout = 2 * time.Second
)

// StartInstance launches the instance's browser with its isolated profile dir,
// verifies its identity after startSettleDelay, and persists runtime tracking.
func (s *InstanceService) StartInstance(operationID string, id string) error {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.start", "instance", id)
	err := s.startInstance(id, op)
	finishOp(op, err)
	return err
}

func (s *InstanceService) startInstance(id string, op *logging.Operation) error {
	// Step 1: Run lazy recovery for startup-unverified instances BEFORE marking
	// StatusStarting (reconcileOne skips whenever transient[id] != ""). Release
	// fileLock immediately after recovery so a 90s EnsureProxyFor never holds it.
	s.rtMu.Lock()
	needRecover := !s.shuttingDown && s.transient[id] == "" && s.procs[id] == nil && s.unverified[id] == unverifiedStartup
	s.rtMu.Unlock()
	if needRecover {
		rc, rcancel := ctx()
		unlockRec := s.lockInstanceFiles(id)
		s.tryRecoverUnverified(rc, id)
		unlockRec()
		rcancel()
	}

	// Step 2: Atomically re-check procs/unverified/shuttingDown and claim
	// StatusStarting + startWG under the same rtMu lock.
	s.rtMu.Lock()
	if s.shuttingDown {
		s.rtMu.Unlock()
		return fmt.Errorf("应用正在关闭，无法启动实例")
	}
	if t, busy := s.transient[id]; busy {
		s.rtMu.Unlock()
		if t == model.StatusStarting {
			return fmt.Errorf("实例正在启动中")
		}
		return fmt.Errorf("实例正在关闭中")
	}
	if _, running := s.procs[id]; running {
		s.rtMu.Unlock()
		return nil
	}
	if s.unverified[id] != 0 {
		s.rtMu.Unlock()
		return fmt.Errorf("实例运行状态无法确认，不能启动")
	}
	s.transient[id] = model.StatusStarting
	s.startWG.Add(1)
	s.rtMu.Unlock()
	defer s.startWG.Done()

	clearTransient := true
	defer func() {
		if clearTransient {
			s.rtMu.Lock()
			if s.transient[id] == model.StatusStarting {
				delete(s.transient, id)
			}
			s.rtMu.Unlock()
		}
	}()
	fail := func(err error) error {
		clearTransient = false
		s.rtMu.Lock()
		if s.transient[id] == model.StatusStarting {
			delete(s.transient, id)
		}
		s.rtMu.Unlock()
		return err
	}

	// Step 3: Start the proxy core outside fileLock while StatusStarting + startWG
	// guard the instance against destructive mutations and premature shutdown.
	if s.EnsureProxyFor != nil {
		if perr := s.EnsureProxyFor(id); perr != nil {
			return fail(perr)
		}
	}

	// Step 4: Re-acquire fileLock, reload fresh instance metadata from DB, and
	// re-verify runtime invariants before launching the browser process.
	c, cancel := ctx()
	defer cancel()
	// Serialize with bookmark R/W and profile rename/delete (lock order: fileLock -> rtMu).
	unlock := s.lockInstanceFiles(id)
	defer unlock()
	inst, err := s.loadInstance(c, id)
	if err != nil {
		return fail(err)
	}
	s.kernelMu.RLock()
	s.rtMu.Lock()
	if s.shuttingDown {
		s.rtMu.Unlock()
		s.kernelMu.RUnlock()
		return fail(fmt.Errorf("应用正在关闭，无法启动实例"))
	}
	if _, running := s.procs[id]; running {
		s.rtMu.Unlock()
		s.kernelMu.RUnlock()
		return fail(nil)
	}
	if s.unverified[id] != 0 {
		s.rtMu.Unlock()
		s.kernelMu.RUnlock()
		return fail(fmt.Errorf("实例运行状态无法确认，不能启动"))
	}
	if s.transient[id] != model.StatusStarting {
		s.rtMu.Unlock()
		s.kernelMu.RUnlock()
		return fail(fmt.Errorf("实例状态已变更，无法启动"))
	}
	s.rtMu.Unlock()
	clearTransient = false

	if inst.KernelID == "" {
		s.kernelMu.RUnlock()
		return fail(fmt.Errorf("实例尚未关联浏览器内核，无法启动"))
	}
	reg, err := s.store.GetExternalBrowser(c, inst.KernelID)
	s.kernelMu.RUnlock()
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fail(fmt.Errorf("实例关联的浏览器内核登记不存在，无法启动"))
		}
		return fail(err)
	}
	exe := reg.ExecutablePath
	op.Step("解析浏览器内核", logging.StatusSuccess, map[string]string{"kernel_id": reg.ID})

	folder := profileFolder(inst.UserDataDir)
	if folder == "" {
		return fail(fmt.Errorf("实例文件路径异常，无法启动"))
	}
	absDir := filepath.Join(s.layout.Profiles, folder)
	launchDir := absDir
	if _, lerr := os.Lstat(absDir); lerr == nil {
		resolved, verr := s.verifiedProfileTarget(inst.UserDataDir)
		if verr != nil {
			return fail(fmt.Errorf("实例文件无法安全访问：%w", verr))
		}
		if resolved != "" {
			launchDir = resolved
		}
	} else if errors.Is(lerr, os.ErrNotExist) {
		if err := os.MkdirAll(absDir, 0o755); err != nil {
			return fail(fmt.Errorf("创建实例文件目录失败：%w", err))
		}
		op.Step("创建实例文件目录", logging.StatusSuccess, map[string]string{"profile": folder})
	} else {
		return fail(fmt.Errorf("实例文件无法访问：%w", lerr))
	}
	// Catch untracked browsers (e.g. self-restarted after an update) so we never
	// launch a second browser against an already-occupied profile.
	if winfs.ProfileLocked(launchDir) {
		return fail(fmt.Errorf("实例文件正被浏览器占用（可能是浏览器自行重启），请先关闭该浏览器"))
	}

	args := []string{
		"--user-data-dir=" + launchDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--hide-crash-restore-bubble",
	}
	// Bound instances must route through their dedicated loopback listener and
	// never silently fall back to a direct connection.
	if s.ProxyPortFor != nil {
		port, perr := s.ProxyPortFor(id)
		if perr != nil {
			return fail(perr)
		}
		if port > 0 {
			args = append(args,
				"--proxy-server=http://127.0.0.1:"+strconv.Itoa(port),
				"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
				"--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1",
				"--disable-quic",
			)
		}
	}
	// Request a loopback-only CDP port for multi-instance sync; allocation failure
	// degrades sync capability without failing the browser launch.
	cdpPort := allocateCDPPort()
	if cdpPort > 0 {
		args = append(args,
			"--remote-debugging-address=127.0.0.1",
			"--remote-debugging-port="+strconv.Itoa(cdpPort))
	}
	if u := safeStartURL(inst.StartURL); u != "" {
		args = append(args, u)
	}
	proc, err := s.launcher.Launch(exe, args...)
	if err != nil {
		op.Step("启动浏览器进程", logging.StatusFailed, nil)
		var untracked *runner.UntrackedChildError
		if errors.As(err, &untracked) && !untracked.ChildExited {
			holdCtx, holdCancel := ctx()
			herr := s.holdUnconfirmedInstance(holdCtx, inst, exe, untracked.PID, 0)
			holdCancel()
			if herr != nil {
				op.Step("写入运行记录", logging.StatusFailed, nil)
				return fail(fmt.Errorf("严重错误：浏览器进程可能已启动但无法建立进程跟踪，且运行记录写入失败，重启后可能无法恢复该实例的保护状态：%w", herr))
			}
			return fail(fmt.Errorf("浏览器进程可能已启动，但无法建立进程跟踪，实例已进入无法确认状态：%w", err))
		}
		return fail(fmt.Errorf("浏览器启动失败：%w", err))
	}
	op.Step("启动浏览器进程", logging.StatusSuccess, map[string]string{"pid": strconv.Itoa(proc.PID())})

	w := &procWatch{proc: proc, done: make(chan struct{}), cdpPort: cdpPort}
	s.rtMu.Lock()
	if !s.startWatchLocked(id, w) {
		s.rtMu.Unlock()
		exited := confirmChildExited(proc)
		if !exited {
			if fc, ok := proc.(forceCloser); ok {
				ferr := fc.ForceClose(2 * time.Second)
				exited = ferr == nil || processExited(proc)
			}
		}
		if !exited {
			holdCtx, holdCancel := ctx()
			_ = s.holdUnconfirmedInstance(holdCtx, inst, exe, proc.PID(), proc.CreatedAt())
			holdCancel()
		}
		_ = proc.Close()
		return fail(fmt.Errorf("应用正在关闭，无法启动实例"))
	}
	s.procs[id] = w
	s.rtMu.Unlock()

	abort := func(err error) error {
		op.Step("确认浏览器运行", logging.StatusFailed, nil)
		if confirmChildExited(proc) {
			s.detachWatch(id, w, false)
			op.Step("清理未核验的浏览器进程", logging.StatusSuccess, nil)
			return fail(err)
		}
		op.Step("清理未核验的浏览器进程", logging.StatusFailed, nil)
		holdCtx, holdCancel := ctx()
		herr := s.holdUnconfirmedInstance(holdCtx, inst, exe, proc.PID(), proc.CreatedAt())
		holdCancel()
		if herr != nil {
			op.Step("写入运行记录", logging.StatusFailed, nil)
			if confirmChildExited(proc) {
				s.clearUnverifiedMark(inst.ID)
				s.detachWatch(id, w, false)
				op.Step("清理未核验的浏览器进程", logging.StatusSuccess, nil)
				return fail(err)
			}
			s.rtMu.Lock()
			if s.procs[id] == w {
				delete(s.procs, id)
			}
			alreadyExited := w.exited
			if s.unverified[id] == unverifiedSession {
				if alreadyExited {
					delete(s.unverified, id)
				} else {
					w.clearUnverifiedOnExit = true
				}
			}
			s.rtMu.Unlock()
			if alreadyExited {
				op.Step("清理未核验的浏览器进程", logging.StatusSuccess, nil)
				return fail(err)
			}
			return fail(fmt.Errorf("严重错误：无法确认浏览器进程是否已退出，且运行记录写入失败，重启后可能无法恢复该实例的保护状态：%w", herr))
		}
		// If detachWatch reports alreadyExited, the watcher observed the exit before
		// w.persisted was set and skipped DB cleanup; clear the just-written hold here.
		if s.detachWatch(id, w, true) {
			rbCtx, rbCancel := ctx()
			txErr := s.store.WithTx(rbCtx, func(tx *store.Store) error {
				if derr := tx.DeleteInstanceRuntime(rbCtx, id); derr != nil {
					return derr
				}
				return tx.SetInstanceStatus(rbCtx, id, model.StatusStopped)
			})
			rbCancel()
			if txErr != nil {
				if s.log != nil {
					s.log.Error("failed to clear runtime hold after already-exited abort; keeping unknown hold",
						"instance", id, "pid", proc.PID(), "error", txErr)
				}
				return fail(fmt.Errorf("浏览器进程已退出，但清理运行记录失败，实例保持无法确认状态：%w", txErr))
			}
			s.clearUnverifiedMark(id)
			return fail(err)
		}
		return fail(fmt.Errorf("无法确认浏览器进程是否已退出，实例已进入无法确认状态：%w", err))
	}
	select {
	case <-proc.Exited():
		return abort(fmt.Errorf("浏览器启动后立即退出（退出代码 %d）", proc.ExitCode()))
	case <-time.After(startSettleDelay):
	}
	info, ierr := s.launcher.Inspect(proc.PID())
	if ierr != nil {
		if errors.Is(ierr, runner.ErrProcessGone) {
			return abort(fmt.Errorf("浏览器启动后立即退出"))
		}
		return abort(fmt.Errorf("无法确认浏览器进程状态：%w", ierr))
	}
	// Fail-closed identity verification: both executable path and exact
	// --user-data-dir must be readable and match before launch counts as running.
	if info.ExecutablePath == "" {
		return abort(fmt.Errorf("无法确认浏览器进程的可执行文件，已拒绝认定启动成功"))
	}
	if !winfs.SameResolvedPath(info.ExecutablePath, exe) {
		return abort(fmt.Errorf("启动的进程与所选浏览器内核不一致"))
	}
	if !info.HasCommandLine {
		return abort(fmt.Errorf("无法读取浏览器进程的命令行，不能确认其使用的实例文件，已拒绝认定启动成功"))
	}
	if !commandLineUsesDir(info.CommandLine, launchDir) {
		return abort(fmt.Errorf("浏览器进程未使用该实例的实例文件，已拒绝认定启动成功"))
	}
	op.Step("确认浏览器运行", logging.StatusSuccess, nil)

	rt := model.InstanceRuntime{
		InstanceID:       id,
		PID:              proc.PID(),
		ProcessCreatedAt: proc.CreatedAt(),
		Platform:         runtime.GOOS,
		ExecutablePath:   info.ExecutablePath,
		UserDataDir:      inst.UserDataDir,
		StartedAt:        time.Now().Format(time.RFC3339),
	}
	// Pre-check exit under rtMu, then commit runtime+status atomically outside rtMu
	// so SQLite fsync/busy_timeout never stalls concurrent status readers.
	s.rtMu.Lock()
	if w.exited || processExited(proc) {
		s.rtMu.Unlock()
		return abort(fmt.Errorf("浏览器启动后立即退出"))
	}
	s.rtMu.Unlock()

	if err := s.store.WithTx(c, func(tx *store.Store) error {
		if err := tx.UpsertInstanceRuntime(c, rt); err != nil {
			return err
		}
		return tx.SetInstanceStatus(c, id, model.StatusRunning)
	}); err != nil {
		return abort(fmt.Errorf("保存运行状态失败：%w", err))
	}

	s.rtMu.Lock()
	if w.exited || processExited(proc) {
		s.rtMu.Unlock()
		rbCtx, rbCancel := ctx()
		txErr := s.store.WithTx(rbCtx, func(tx *store.Store) error {
			if err := tx.DeleteInstanceRuntime(rbCtx, id); err != nil {
				return err
			}
			return tx.SetInstanceStatus(rbCtx, id, model.StatusStopped)
		})
		rbCancel()
		if txErr != nil {
			if s.log != nil {
				s.log.Error("failed to roll back immediate-exit runtime record; holding as unknown",
					"instance", id, "pid", proc.PID(), "error", txErr)
			}
			s.detachWatch(id, w, false)
			s.rtMu.Lock()
			s.unverified[id] = unverifiedSession
			delete(s.transient, id)
			s.rtMu.Unlock()
			return fmt.Errorf("浏览器启动后立即退出，且清理运行记录失败，实例已进入无法确认状态：%w", txErr)
		}
		return abort(fmt.Errorf("浏览器启动后立即退出"))
	}
	w.persisted = true
	delete(s.transient, id)
	s.rtMu.Unlock()
	s.log.Info("browser instance started", "id", id, "pid", proc.PID(), "dir", inst.UserDataDir)
	s.notifyStateChange()
	return nil
}

// StopInstance gracefully closes only the tracked, identity-verified browser
// process (never force-killed). Refuses when the instance is StatusUnknown.
func (s *InstanceService) StopInstance(operationID string, id string) error {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.stop", "instance", id)
	err := s.stopInstance(id, op)
	finishOp(op, err)
	return err
}

func (s *InstanceService) stopInstance(id string, op *logging.Operation) error {
	c, cancel := ctx()
	defer cancel()
	unlock := s.lockInstanceFiles(id)
	inst, err := s.loadInstance(c, id)
	if err != nil {
		unlock()
		return err
	}
	s.rtMu.Lock()
	if _, tracked := s.procs[id]; !tracked && s.unverified[id] == unverifiedStartup {
		s.rtMu.Unlock()
		s.tryRecoverUnverified(c, id)
		s.rtMu.Lock()
	}
	w, tracked := s.procs[id]
	if tracked {
		if s.transient[id] == model.StatusStarting {
			s.rtMu.Unlock()
			unlock()
			return fmt.Errorf("实例正在启动中")
		}
		if s.transient[id] == model.StatusStopping {
			s.rtMu.Unlock()
			unlock()
			return fmt.Errorf("实例正在关闭中")
		}
		s.transient[id] = model.StatusStopping
		w.stopAsked = true
	}
	s.rtMu.Unlock()
	unlock()
	if !tracked {
		if s.effectiveStatus(inst) == model.StatusUnknown {
			return fmt.Errorf("实例运行状态无法确认，不能执行关闭")
		}
		return fmt.Errorf("实例未在运行")
	}
	// From here the watcher owns exit cleanup and clears StatusStopping before
	// closing w.done; only revert stopAsked/transient on timeout if !w.exited.
	closeErr := w.proc.CloseGracefully(closeTimeout)
	finish := func() error {
		op.Step("关闭浏览器", logging.StatusSuccess, nil)
		s.log.Info("browser instance stopped", "id", id, "pid", w.proc.PID())
		return nil
	}
	if errors.Is(closeErr, runner.ErrNoWindow) {
		select {
		case <-w.done:
			return finish()
		default:
		}
		s.rtMu.Lock()
		exited := w.exited
		if !exited {
			w.stopAsked = false
			delete(s.transient, id)
		}
		s.rtMu.Unlock()
		if exited {
			timer := time.NewTimer(stopConfirmTimeout)
			defer timer.Stop()
			select {
			case <-w.done:
				return finish()
			case <-timer.C:
			}
			op.Step("关闭浏览器", logging.StatusFailed, nil)
			return fmt.Errorf("浏览器已退出，但实例状态落盘超时，请稍后刷新状态")
		}
		op.Step("关闭浏览器", logging.StatusFailed, nil)
		return fmt.Errorf("关闭未完成：未找到可关闭的浏览器窗口，实例仍在运行")
	}
	timer := time.NewTimer(stopConfirmTimeout)
	defer timer.Stop()
	select {
	case <-w.done:
		return finish()
	case <-timer.C:
	}
	select {
	case <-w.done:
		return finish()
	default:
	}
	s.rtMu.Lock()
	exited := w.exited
	if !exited {
		w.stopAsked = false
		delete(s.transient, id)
	}
	s.rtMu.Unlock()
	op.Step("关闭浏览器", logging.StatusFailed, nil)
	if exited {
		return fmt.Errorf("浏览器已退出，但实例状态落盘超时，请稍后刷新状态")
	}
	return fmt.Errorf("关闭未完成：浏览器未能正常退出，实例仍在运行")
}

// runningInstanceIDs returns the IDs of tracked live (non-exited) instances.
func (s *InstanceService) runningInstanceIDs() []string {
	if s == nil {
		return nil
	}
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	ids := make([]string, 0, len(s.procs))
	for id, w := range s.procs {
		if w != nil && w.proc != nil && !w.exited {
			ids = append(ids, id)
		}
	}
	return ids
}

// ActiveInstanceCount returns the live count of tracked running or starting
// browser instances. Package-level so Wails never exposes an extra RPC.
func ActiveInstanceCount(s *InstanceService) int {
	if s == nil {
		return 0
	}
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	count := 0
	for _, w := range s.procs {
		if w != nil && w.proc != nil && !w.exited {
			count++
		}
	}
	for id, st := range s.transient {
		if st == model.StatusStarting {
			if w, ok := s.procs[id]; !ok || w == nil || w.proc == nil || w.exited {
				count++
			}
		}
	}
	return count
}

// StopAllInstancesForShutdown closes every DeBrowser-tracked running browser
// instance concurrently during confirmed application exit: it first sends a
// graceful close (WM_CLOSE) up to timeout, then falls back to identity-verified
// ForceClose (2s) so no managed browser is orphaned. Package-level so Wails
// never exposes a shutdown RPC on InstanceService.
func StopAllInstancesForShutdown(s *InstanceService, timeout time.Duration) {
	if s == nil {
		return
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	type entry struct {
		id string
		w  *procWatch
	}
	// Gate new launches and ensure shutdown runs at most once even when both
	// App.beginConfirmedClose and ShutdownServices invoke it.
	s.rtMu.Lock()
	if s.shutdownStopped {
		s.rtMu.Unlock()
		return
	}
	s.shuttingDown = true
	s.shutdownStopped = true
	s.rtMu.Unlock()
	s.startWG.Wait()

	s.rtMu.Lock()
	snapshot := make([]entry, 0, len(s.procs))
	for id, w := range s.procs {
		if w == nil || w.proc == nil {
			continue
		}
		w.stopAsked = true
		s.transient[id] = model.StatusStopping
		snapshot = append(snapshot, entry{id: id, w: w})
	}
	s.rtMu.Unlock()

	if len(snapshot) > 0 {
		var wg sync.WaitGroup
		for _, item := range snapshot {
			item := item
			wg.Add(1)
			lifecycle.SafeGo(s.log, "instance.shutdownClose", func() {
				defer wg.Done()
				closeErr := item.w.proc.CloseGracefully(timeout)
				if closeErr != nil && !processExited(item.w.proc) {
					if fc, ok := item.w.proc.(forceCloser); ok {
						if ferr := fc.ForceClose(2 * time.Second); ferr != nil && s.log != nil {
							s.log.Warn("force close during app exit failed", "instance", item.id, "pid", item.w.proc.PID(), "error", ferr)
						}
					}
				}
			})
		}
		wg.Wait()
	}

	// Drain watcher DB cleanup while shutdownCtx is still alive (bounded to 5s).
	watchDone := make(chan struct{})
	lifecycle.SafeGo(s.log, "instance.shutdownWatchDrain", func() {
		s.watchWG.Wait()
		close(watchDone)
	})
	drainTimer := time.NewTimer(5 * time.Second)
	defer drainTimer.Stop()
	select {
	case <-watchDone:
	case <-drainTimer.C:
		if s.log != nil {
			s.log.Warn("shutdown watcher drain timed out before context cancel")
		}
	}
}

// safeStartURL rejects CLI flag injection (leading '-'), ASCII control bytes
// (including inside #fragment where net/url.Parse allows them), and non-HTTP(S) schemes.
func safeStartURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" || strings.HasPrefix(u, "-") {
		return ""
	}
	for i := 0; i < len(u); i++ {
		if u[i] < 0x20 || u[i] == 0x7f {
			return ""
		}
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return u
	default:
		return ""
	}
}
