package service

import (
	"fmt"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/winmgr"
)

// SyncMonitor is one display for the UI.
type SyncMonitor struct {
	ID      int    `json:"id"`
	Primary bool   `json:"primary"`
	Label   string `json:"label"`
}

// ListSyncMonitors enumerates connected displays for window arrangement.
func (s *SyncService) ListSyncMonitors() ([]SyncMonitor, error) {
	monitors, err := winmgr.ListMonitors()
	if err != nil {
		return nil, err
	}
	out := make([]SyncMonitor, 0, len(monitors))
	for _, m := range monitors {
		label := fmt.Sprintf("显示器 %d", m.ID+1)
		if m.Primary {
			label += "（主显示器）"
		}
		label += fmt.Sprintf(" · %d×%d", m.WorkArea.Width, m.WorkArea.Height)
		out = append(out, SyncMonitor{ID: m.ID, Primary: m.Primary, Label: label})
	}
	return out, nil
}

func (s *SyncService) resolveWindow(instanceID string) (uintptr, SyncRuntimeInfo, error) {
	info, ok := s.instances.syncRuntimeInfo(instanceID)
	if !ok || !info.Running || !info.Verified {
		return 0, info, fmt.Errorf("实例未运行或运行状态无法确认")
	}
	wins, err := winmgr.ListProcessWindows(info.PID)
	if err != nil {
		return 0, info, err
	}
	hwnd, err := winmgr.PickMainWindow(wins)
	if err != nil {
		return 0, info, err
	}
	if winmgr.WindowOwnerPID(hwnd) != info.PID {
		return 0, info, fmt.Errorf("窗口身份复核失败")
	}
	return hwnd, info, nil
}

func (s *SyncService) defaultVerifySavedWindow(hwnd uintptr, rec savedWindow) bool {
	if s.instances == nil || rec.InstanceID == "" || rec.PID <= 0 {
		return false
	}
	info, ok := s.instances.syncRuntimeInfo(rec.InstanceID)
	if !ok || !info.Running || !info.Verified {
		return false
	}
	return info.PID == rec.PID && info.ProcessCreateAt == rec.CreatedAt && winmgr.WindowOwnerPID(hwnd) == rec.PID
}

// ArrangeSyncWindows tiles the verified windows of instanceIDs on monitorID's
// work area, saving each window's pre-arrange placement once (with process
// identity) and refreshing the mirror baseline so mirroring does not undo it.
func (s *SyncService) ArrangeSyncWindows(operationID string, instanceIDs []string, monitorID int) error {
	op := beginOp(s.Auditor, operationID, "多开同步", "arrange", "", "")
	err := s.arrange(instanceIDs, monitorID)
	finishOp(op, err)
	s.notifyStateChange()
	return err
}

func (s *SyncService) arrange(instanceIDs []string, monitorID int) error {
	s.winMu.Lock()
	defer s.winMu.Unlock()
	defer s.refreshMirrorBaseline()
	if len(instanceIDs) == 0 {
		return fmt.Errorf("请选择要排列的实例")
	}
	monitors, err := winmgr.ListMonitors()
	if err != nil {
		return err
	}
	var work *winmgr.Rect
	for _, m := range monitors {
		if m.ID == monitorID {
			r := m.WorkArea
			work = &r
			break
		}
	}
	if work == nil {
		return fmt.Errorf("所选显示器不存在")
	}
	wins := make([]arrangeWinRef, 0, len(instanceIDs))
	pendingSaved := make(map[uintptr]savedWindow, len(instanceIDs))
	seen := make(map[string]bool, len(instanceIDs))
	for _, id := range instanceIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		hwnd, info, err := s.resolveWindow(id)
		if err != nil {
			return fmt.Errorf("实例 %s：%w", id, err)
		}
		pl, scr, err := s.geometryOf(hwnd)
		if err != nil {
			return err
		}
		if _, dup := pendingSaved[hwnd]; !dup {
			pendingSaved[hwnd] = savedWindow{
				InstanceID: id, PID: info.PID, CreatedAt: info.ProcessCreateAt, Placement: pl,
			}
		}
		wins = append(wins, arrangeWinRef{hwnd: hwnd, current: pl, screen: scr})
	}
	rects := winmgr.ArrangeRects(*work, len(wins))
	return s.applyArrangePlan(wins, rects, pendingSaved)
}

type arrangeWinRef struct {
	hwnd    uintptr
	current winmgr.Placement
	screen  winmgr.Rect
}

func (s *SyncService) applyArrangePlan(wins []arrangeWinRef, rects []winmgr.Rect, pendingSaved map[uintptr]savedWindow) error {
	newlySaved := make(map[uintptr]bool, len(pendingSaved))
	s.savedMu.Lock()
	if s.savedPlacements == nil {
		s.savedPlacements = map[uintptr]savedWindow{}
	}
	for hwnd, sw := range pendingSaved {
		prev, kept := s.savedPlacements[hwnd]
		sameProcess := kept && prev.InstanceID == sw.InstanceID && prev.PID == sw.PID && prev.CreatedAt == sw.CreatedAt
		if !sameProcess {
			s.savedPlacements[hwnd] = sw
			newlySaved[hwnd] = true
		}
	}
	s.savedMu.Unlock()
	moved := make([]arrangeWinRef, 0, len(wins))
	rollback := func(moveErr error) error {
		rolledBack := make(map[uintptr]bool, len(moved))
		movedSet := make(map[uintptr]bool, len(moved))
		rollbackFailed := false
		for j := len(moved) - 1; j >= 0; j-- {
			mw := moved[j]
			movedSet[mw.hwnd] = true
			if err := s.setWindowPlacement(mw.hwnd, mw.current); err != nil {
				rollbackFailed = true
			} else {
				rolledBack[mw.hwnd] = true
			}
		}
		s.savedMu.Lock()
		for hwnd := range newlySaved {
			if !movedSet[hwnd] || rolledBack[hwnd] {
				delete(s.savedPlacements, hwnd)
			}
		}
		s.savedMu.Unlock()
		if rollbackFailed {
			return fmt.Errorf("%w（部分窗口未能自动回滚，请点击「恢复窗口」重试）", moveErr)
		}
		return moveErr
	}
	for i, w := range wins {
		restore, screen := winmgr.PlanArrange(w.current, w.screen, rects[i])
		if restore != nil {
			if err := s.setWindowPlacement(w.hwnd, *restore); err != nil {
				return rollback(err)
			}
			moved = append(moved, w)
		}
		if screen != nil {
			if err := s.applyWindowVisibleRect(w.hwnd, *screen); err != nil {
				return rollback(err)
			}
			if restore == nil {
				moved = append(moved, w)
			}
		}
	}
	return nil
}

// RestoreSyncWindows restores previously arranged windows after re-verifying
// each saved HWND's PID, process creation time, and current owner to guard
// against handle recycling. Dead-identity records are dropped; failed restores
// stay saved for retry.
func (s *SyncService) RestoreSyncWindows(operationID string) error {
	op := beginOp(s.Auditor, operationID, "多开同步", "restore", "", "")
	err := s.restore()
	finishOp(op, err)
	s.notifyStateChange()
	return err
}

func (s *SyncService) restore() error {
	s.winMu.Lock()
	defer s.winMu.Unlock()
	defer s.refreshMirrorBaseline()
	s.savedMu.Lock()
	snapshot := make(map[uintptr]savedWindow, len(s.savedPlacements))
	for hwnd, rec := range s.savedPlacements {
		snapshot[hwnd] = rec
	}
	s.savedMu.Unlock()
	if len(snapshot) == 0 {
		return fmt.Errorf("没有可恢复的窗口排列")
	}
	verify := s.verifySavedWindow
	if verify == nil {
		verify = s.defaultVerifySavedWindow
	}
	var firstErr error
	note := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	dropSaved := func(hwnd uintptr) {
		s.savedMu.Lock()
		delete(s.savedPlacements, hwnd)
		s.savedMu.Unlock()
	}
	for hwnd, rec := range snapshot {
		if !verify(hwnd, rec) {
			dropSaved(hwnd)
			note(fmt.Errorf("一个窗口的身份已失效，已跳过并清除其恢复记录"))
			continue
		}
		if err := s.setWindowPlacement(hwnd, rec.Placement); err != nil {
			note(err)
			continue
		}
		dropSaved(hwnd)
	}
	return firstErr
}

// startMirror captures the master window's initial geometry as baseline before
// starting the 300ms poll loop, so pre-existing layout is not mistaken for a
// change and stacked onto followers.
func (s *SyncService) startMirror(sess *syncSession) {
	s.winMu.Lock()
	if sess.isTornDown() {
		s.winMu.Unlock()
		return
	}
	masterHWND, masterInfo, err := s.resolveWindow(sess.masterID)
	if err != nil || masterHWND == 0 ||
		masterInfo.PID != sess.master.PID || masterInfo.ProcessCreateAt != sess.master.ProcessCreateAt {
		s.winMu.Unlock()
		sess.setMirrorWarning("无法定位主实例窗口，窗口跟随未启用")
		return
	}
	pl, scr, err := s.geometryOf(masterHWND)
	if err != nil {
		s.winMu.Unlock()
		sess.setMirrorWarning("无法读取主实例窗口位置，窗口跟随未启用")
		return
	}
	resolvedFollowers := map[string]followerWinRef{}
	sess.forEachFollower(func(w *followerWorker) {
		if w.isFailed() {
			return
		}
		if hwnd, info, err := s.resolveWindow(w.id); err == nil && hwnd != 0 &&
			info.PID == w.identity.PID && info.ProcessCreateAt == w.identity.ProcessCreateAt {
			plCopy, scrCopy := pl, scr
			resolvedFollowers[w.id] = followerWinRef{
				hwnd:          hwnd,
				pid:           info.PID,
				createdAt:     info.ProcessCreateAt,
				lastMasterPl:  &plCopy,
				lastMasterScr: &scrCopy,
			}
		}
	})
	sess.mu.Lock()
	sess.lastMasterPl = &pl
	sess.lastMasterScr = &scr
	sess.masterHWND = masterHWND
	sess.followerHWNDs = resolvedFollowers
	sess.mu.Unlock()
	s.winMu.Unlock()
	if s.getWindowGeometry == nil {
		winmgr.FocusWindow(masterHWND, sess.master.PID)
	}
	if sess.isTornDown() {
		return
	}
	lifecycle.SafeGo(nil, "sync.mirrorLoop", func() {
		tick := time.NewTicker(300 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-sess.ctx.Done():
				return
			case <-tick.C:
				s.mirrorOnce(sess)
			}
		}
	})
}

func (sess *syncSession) masterGeometryChanged(pl winmgr.Placement, scr winmgr.Rect) bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.lastMasterPl == nil || sess.lastMasterScr == nil {
		sess.lastMasterPl, sess.lastMasterScr = &pl, &scr
		return false
	}
	return !winmgr.PlacementsEqual(*sess.lastMasterPl, pl) || *sess.lastMasterScr != scr
}

func (sess *syncSession) commitMasterGeometry(pl winmgr.Placement, scr winmgr.Rect) {
	sess.mu.Lock()
	sess.lastMasterPl, sess.lastMasterScr = &pl, &scr
	sess.mu.Unlock()
}

func (sess *syncSession) noteMasterGeometry(pl winmgr.Placement, scr winmgr.Rect) bool {
	if !sess.masterGeometryChanged(pl, scr) {
		return false
	}
	sess.commitMasterGeometry(pl, scr)
	return true
}

// refreshMirrorBaseline re-reads the master's post-layout geometry while winMu
// is held by arrange/restore so the next mirror tick does not fight the layout.
func (s *SyncService) refreshMirrorBaseline() {
	sess := s.current()
	if sess == nil {
		return
	}
	sess.mu.Lock()
	hwnd := sess.masterHWND
	sess.mu.Unlock()
	if hwnd == 0 || s.ownerPID(hwnd) != sess.master.PID {
		return
	}
	pl, scr, err := s.geometryOf(hwnd)
	if err != nil {
		return
	}
	sess.mu.Lock()
	sess.lastMasterPl, sess.lastMasterScr = &pl, &scr
	for id, ref := range sess.followerHWNDs {
		plCopy, scrCopy := pl, scr
		ref.lastMasterPl = &plCopy
		ref.lastMasterScr = &scrCopy
		sess.followerHWNDs[id] = ref
	}
	sess.mu.Unlock()
}

func (s *SyncService) mirrorOnce(sess *syncSession) {
	if !sess.live() || !s.instances.verifySyncIdentity(sess.master) {
		return
	}
	sess.mu.Lock()
	masterHWND := sess.masterHWND
	followerWins := make(map[string]followerWinRef, len(sess.followerHWNDs))
	for id, ref := range sess.followerHWNDs {
		followerWins[id] = ref
	}
	sess.mu.Unlock()
	// Check master HWND first (and lazily re-resolve outside winMu if stale)
	// before enumerating any follower windows.
	if masterHWND == 0 || s.ownerPID(masterHWND) != sess.master.PID {
		hwnd, info, err := s.resolveWindow(sess.masterID)
		if err != nil || hwnd == 0 ||
			info.PID != sess.master.PID || info.ProcessCreateAt != sess.master.ProcessCreateAt ||
			s.ownerPID(hwnd) != sess.master.PID {
			return
		}
		masterHWND = hwnd
		sess.mu.Lock()
		sess.masterHWND = hwnd
		sess.mu.Unlock()
	}
	// Lazily resolve missing or stale follower HWNDs outside winMu.
	var needResolve []*followerWorker
	sess.forEachFollower(func(w *followerWorker) {
		if w.isFailed() {
			return
		}
		ref, ok := followerWins[w.id]
		if !ok || ref.hwnd == 0 || ref.pid != w.identity.PID ||
			ref.createdAt != w.identity.ProcessCreateAt || s.ownerPID(ref.hwnd) != w.identity.PID {
			needResolve = append(needResolve, w)
		}
	})
	for _, w := range needResolve {
		if !s.instances.verifySyncIdentity(w.identity) {
			continue
		}
		if hwnd, info, err := s.resolveWindow(w.id); err == nil && hwnd != 0 &&
			info.PID == w.identity.PID && info.ProcessCreateAt == w.identity.ProcessCreateAt &&
			s.ownerPID(hwnd) == w.identity.PID {
			ref := followerWinRef{hwnd: hwnd, pid: info.PID, createdAt: info.ProcessCreateAt}
			sess.mu.Lock()
			if sess.followerHWNDs == nil {
				sess.followerHWNDs = map[string]followerWinRef{}
			}
			if cur, ok := sess.followerHWNDs[w.id]; ok && cur.hwnd == ref.hwnd && cur.pid == ref.pid && cur.createdAt == ref.createdAt {
				ref.lastMasterPl = cur.lastMasterPl
				ref.lastMasterScr = cur.lastMasterScr
			}
			sess.followerHWNDs[w.id] = ref
			sess.mu.Unlock()
		} else {
			delete(followerWins, w.id)
			sess.mu.Lock()
			delete(sess.followerHWNDs, w.id)
			sess.mu.Unlock()
		}
	}

	s.winMu.Lock()
	defer s.winMu.Unlock()
	if !sess.live() || !s.instances.verifySyncIdentity(sess.master) ||
		masterHWND == 0 || s.ownerPID(masterHWND) != sess.master.PID {
		return
	}
	// Re-read per-follower mirror baselines strictly inside s.winMu so any
	// concurrent ArrangeSyncWindows / RestoreSyncWindows (refreshMirrorBaseline)
	// is never overwritten by a pre-lock snapshot.
	sess.mu.Lock()
	followerWins = make(map[string]followerWinRef, len(sess.followerHWNDs))
	for id, ref := range sess.followerHWNDs {
		followerWins[id] = ref
	}
	sess.mu.Unlock()
	pl, scr, err := s.geometryOf(masterHWND)
	if err != nil {
		return
	}
	masterChanged := sess.masterGeometryChanged(pl, scr)
	anyFollowerPending := false
	if !masterChanged {
		for id, ref := range followerWins {
			w := sess.followerByID(id)
			if w == nil || w.isFailed() {
				continue
			}
			if followerMirrorPending(ref, pl, scr) {
				anyFollowerPending = true
				break
			}
		}
		if !anyFollowerPending {
			return
		}
	}
	for id, ref := range followerWins {
		w := sess.followerByID(id)
		if w == nil || w.isFailed() {
			continue
		}
		if !masterChanged && !followerMirrorPending(ref, pl, scr) {
			continue
		}
		if !s.instances.verifySyncIdentity(w.identity) ||
			ref.pid != w.identity.PID ||
			ref.createdAt != w.identity.ProcessCreateAt ||
			s.ownerPID(ref.hwnd) != w.identity.PID {
			continue
		}
		fpl, fscr, err := s.geometryOf(ref.hwnd)
		if err != nil {
			continue
		}
		targetMasterScr := scr
		if s.getWindowGeometry == nil {
			mDPI := winmgr.WindowMonitorDPI(masterHWND)
			fDPI := winmgr.WindowMonitorDPI(ref.hwnd)
			if mDPI > 0 && fDPI > 0 && mDPI != fDPI {
				targetMasterScr.Width = int32(int64(scr.Width) * int64(fDPI) / int64(mDPI))
				targetMasterScr.Height = int32(int64(scr.Height) * int64(fDPI) / int64(mDPI))
			}
		}
		screen, placement := winmgr.PlanWindowMirror(pl, targetMasterScr, fpl, fscr)
		var applyErr error
		if screen != nil {
			applyErr = s.applyWindowRect(ref.hwnd, *screen)
		} else if placement != nil {
			applyErr = s.setWindowPlacement(ref.hwnd, *placement)
			if applyErr == nil && placement.ShowCmd == winmgr.ShowNormal && targetMasterScr.Width > 0 && targetMasterScr.Height > 0 {
				if fpl2, fscr2, gerr := s.geometryOf(ref.hwnd); gerr == nil && fpl2.ShowCmd == winmgr.ShowNormal &&
					(fscr2.Width != targetMasterScr.Width || fscr2.Height != targetMasterScr.Height) {
					applyErr = s.applyWindowRect(ref.hwnd, winmgr.Rect{
						X:      fscr2.X,
						Y:      fscr2.Y,
						Width:  targetMasterScr.Width,
						Height: targetMasterScr.Height,
					})
				}
			}
		}
		if applyErr == nil {
			plCopy, scrCopy := pl, scr
			sess.mu.Lock()
			if cur, ok := sess.followerHWNDs[id]; ok && cur.hwnd == ref.hwnd {
				cur.lastMasterPl = &plCopy
				cur.lastMasterScr = &scrCopy
				sess.followerHWNDs[id] = cur
			}
			sess.mu.Unlock()
		}
	}
	if masterChanged {
		sess.commitMasterGeometry(pl, scr)
	}
}

func followerMirrorPending(ref followerWinRef, pl winmgr.Placement, scr winmgr.Rect) bool {
	if ref.lastMasterPl == nil || ref.lastMasterScr == nil {
		return true
	}
	return !winmgr.PlacementsEqual(*ref.lastMasterPl, pl) || *ref.lastMasterScr != scr
}

func defaultWindowGeometry(hwnd uintptr) (winmgr.Placement, winmgr.Rect, error) {
	pl, err := winmgr.GetPlacement(hwnd)
	if err != nil {
		return winmgr.Placement{}, winmgr.Rect{}, err
	}
	scr, err := winmgr.WindowScreenRect(hwnd)
	if err != nil {
		return winmgr.Placement{}, winmgr.Rect{}, err
	}
	return pl, scr, nil
}

func (s *SyncService) geometryOf(hwnd uintptr) (winmgr.Placement, winmgr.Rect, error) {
	if s.getWindowGeometry != nil {
		return s.getWindowGeometry(hwnd)
	}
	return defaultWindowGeometry(hwnd)
}

func (s *SyncService) applyWindowRect(hwnd uintptr, r winmgr.Rect) error {
	if s.setWindowRect != nil {
		return s.setWindowRect(hwnd, r)
	}
	return winmgr.SetWindowRect(hwnd, r)
}

func (s *SyncService) applyWindowVisibleRect(hwnd uintptr, r winmgr.Rect) error {
	if s.setWindowRect != nil {
		return s.setWindowRect(hwnd, r)
	}
	return winmgr.SetWindowVisibleRect(hwnd, r)
}

func (s *SyncService) ownerPID(hwnd uintptr) int {
	if s.windowOwnerPID != nil {
		return s.windowOwnerPID(hwnd)
	}
	return winmgr.WindowOwnerPID(hwnd)
}
