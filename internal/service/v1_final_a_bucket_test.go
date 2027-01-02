package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/winmgr"
)

type fakeCoreManager struct {
	running    atomic.Bool
	stopCalls  atomic.Int32
	startCalls atomic.Int32
	startErr   error
	stopErr    error
	onStart    func(runningAtStart bool) error
}

func (f *fakeCoreManager) Running() bool  { return f.running.Load() }
func (f *fakeCoreManager) WaitErr() error { return nil }
func (f *fakeCoreManager) Stop() error {
	f.stopCalls.Add(1)
	if f.stopErr != nil {
		return f.stopErr
	}
	f.running.Store(false)
	return nil
}
func (f *fakeCoreManager) Start(_ context.Context, _ int, _ *mihomo.Client) error {
	f.startCalls.Add(1)
	if f.onStart != nil {
		if err := f.onStart(f.running.Load()); err != nil {
			return err
		}
	}
	if f.startErr != nil {
		return f.startErr
	}
	f.running.Store(true)
	return nil
}

// P1 (BE P1-2): GetCoreStatus observing an unhealthy-but-running child must NOT
// drop s.state to coreStopped, and the next StartCore must stop the wedged child
// before rotating the secret and starting a fresh process.
func TestStartCoreStopsWedgedChildViaGetCoreStatus(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	s := NewProxyService(db, layout, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = s.shutdown() }()

	mgr := &fakeCoreManager{}
	mgr.running.Store(true)
	var sawRunningAtStart atomic.Bool
	mgr.onStart = func(runningAtStart bool) error {
		if runningAtStart {
			sawRunningAtStart.Store(true)
			return errors.New("401 wedge: Start called while old child still running")
		}
		return nil
	}

	s.mu.Lock()
	s.coreInited = true
	s.manager = mgr
	s.state = coreRunning
	s.coreEpoch = 1
	s.secret = "old-secret"
	s.probeCoreFn = func() bool { return false }
	s.mu.Unlock()

	status := s.GetCoreStatus()
	if status.Running {
		t.Fatalf("expected GetCoreStatus Running=false when probe fails, got true")
	}
	s.mu.Lock()
	stateAfterStatus := s.state
	s.mu.Unlock()
	if stateAfterStatus != coreRunning {
		t.Fatalf("expected state to stay coreRunning while child is still alive, got %v", stateAfterStatus)
	}

	started, err := s.StartCore("")
	if err != nil {
		t.Fatalf("StartCore after wedged GetCoreStatus failed: %v", err)
	}
	if !started.Running {
		t.Fatalf("expected StartCore Running=true, got %+v", started)
	}
	if mgr.stopCalls.Load() != 1 {
		t.Fatalf("expected mgr.Stop called once before secret rotation, got %d", mgr.stopCalls.Load())
	}
	if sawRunningAtStart.Load() {
		t.Fatalf("mgr.Start was called while old wedged child was still running")
	}
}

// P1 (BE P1-2): reconcileReloadLocked observing an unhealthy-but-running child
// must NOT drop s.state to coreStopped, and the next StartCore must stop it first.
func TestStartCoreStopsWedgedChildViaReconcileReloadLocked(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	s := NewProxyService(db, layout, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = s.shutdown() }()

	mgr := &fakeCoreManager{}
	mgr.running.Store(true)
	mgr.onStart = func(runningAtStart bool) error {
		if runningAtStart {
			return errors.New("401 wedge: Start called while old child still running")
		}
		return nil
	}

	s.mu.Lock()
	s.coreInited = true
	s.manager = mgr
	s.state = coreRunning
	s.coreEpoch = 2
	s.desiredGen = 2
	s.appliedGen = 1
	s.secret = "old-secret"
	s.probeCoreFn = func() bool { return false }
	s.mu.Unlock()

	if err := s.reconcileReload(context.Background(), 2); err == nil {
		t.Fatalf("expected reconcileReload error when core is unhealthy")
	}
	s.mu.Lock()
	stateAfterReload := s.state
	s.mu.Unlock()
	if stateAfterReload != coreRunning {
		t.Fatalf("expected state to stay coreRunning while child is still alive, got %v", stateAfterReload)
	}

	started, err := s.StartCore("")
	if err != nil {
		t.Fatalf("StartCore after wedged reconcileReload failed: %v", err)
	}
	if !started.Running || mgr.stopCalls.Load() != 1 {
		t.Fatalf("expected clean stop-then-start, running=%v stopCalls=%d", started.Running, mgr.stopCalls.Load())
	}
}

// P1 defense-in-depth: even if s.state is already coreStopped (e.g. after a prior
// failed StopCore), StartCore must still stop a live child before rotating secret.
func TestStartCoreStopsLiveChildEvenWhenStateIsCoreStopped(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	s := NewProxyService(db, layout, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = s.shutdown() }()

	mgr := &fakeCoreManager{}
	mgr.running.Store(true)
	mgr.onStart = func(runningAtStart bool) error {
		if runningAtStart {
			return errors.New("401 wedge: Start called while old child still running")
		}
		return nil
	}

	s.mu.Lock()
	s.coreInited = true
	s.manager = mgr
	s.state = coreStopped
	s.mu.Unlock()

	started, err := s.StartCore("")
	if err != nil {
		t.Fatalf("StartCore with live child in coreStopped failed: %v", err)
	}
	if !started.Running || mgr.stopCalls.Load() != 1 {
		t.Fatalf("expected stop-before-rotate, running=%v stopCalls=%d", started.Running, mgr.stopCalls.Load())
	}
}

// P2-2: Rollback must preserve dirtyPorts when the port was already dirty
// beforehand OR concurrently re-dirtied by another operation (e.g. source update).
func TestDirtyPortSwitchRollbackPreservesPriorAndConcurrentDirty(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	s := NewProxyService(db, layout, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = s.shutdown() }()

	s.mu.Lock()
	s.state = coreRunning
	s.coreEpoch = 1
	s.desiredGen = 1
	s.appliedGen = 1
	s.mu.Unlock()

	// Case 1: clean port -> switch marks -> converged rollback unmarks it.
	gen1, wasDirty1 := s.markDirtyPortForSwitch(22001)
	if wasDirty1 || gen1 == 0 {
		t.Fatalf("expected clean port mark (gen>0, wasDirty=false), got (%d, %v)", gen1, wasDirty1)
	}
	s.unmarkDirtyPortIfMatch(22001, gen1)
	if got := s.drainDirtyPortsForEpoch(1); len(got) != 0 {
		t.Fatalf("expected clean rollback to unmark port 22001, got %v", got)
	}

	// Case 2: port already dirty from prior failed reload -> switch sees wasDirty=true.
	s.markDirtyPorts(22002)
	_, wasDirty2 := s.markDirtyPortForSwitch(22002)
	if !wasDirty2 {
		t.Fatalf("expected already-dirty port 22002 to report wasDirty=true")
	}

	// Case 3: clean port marked by switch, then concurrently re-dirtied by source update.
	gen3, wasDirty3 := s.markDirtyPortForSwitch(22003)
	if wasDirty3 {
		t.Fatalf("expected port 22003 initially clean")
	}
	s.markDirtyPorts(22003) // concurrent source update bumps generation
	s.unmarkDirtyPortIfMatch(22003, gen3)

	got := s.drainDirtyPortsForEpoch(1)
	seen := map[int]bool{}
	for _, p := range got {
		seen[p] = true
	}
	if !seen[22002] || !seen[22003] {
		t.Fatalf("expected both 22002 and 22003 preserved in dirtyPorts, got %v", got)
	}
}

// P2-1: mirrorOnce must re-read per-follower baselines inside s.winMu so a
// concurrent refreshMirrorBaseline() (Arrange/Restore) cannot be clobbered by
// a stale pre-lock followerWins snapshot.
func TestMirrorOnceReReadsFollowerBaselineInsideWinMu(t *testing.T) {
	instances, _ := testInstanceService(t)
	instances.rtMu.Lock()
	instances.procs["m"] = &procWatch{proc: &fakeSyncProcess{pid: 100, createdAt: 10}}
	instances.procs["f"] = &procWatch{proc: &fakeSyncProcess{pid: 200, createdAt: 20}}
	instances.rtMu.Unlock()

	oldPl := winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 0, Y: 0, Width: 800, Height: 600}}
	oldScr := winmgr.Rect{X: 0, Y: 0, Width: 800, Height: 600}
	arrangedMasterPl := winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 0, Y: 0, Width: 960, Height: 1080}}
	arrangedMasterScr := winmgr.Rect{X: 0, Y: 0, Width: 960, Height: 1080}
	followerPl := winmgr.Placement{ShowCmd: winmgr.ShowNormal, NormalRect: winmgr.Rect{X: 960, Y: 0, Width: 960, Height: 1080}}
	followerScr := winmgr.Rect{X: 960, Y: 0, Width: 960, Height: 1080}

	var appliedRects, appliedPlacements atomic.Int32
	var refreshed atomic.Bool
	svc := NewSyncService(instances)
	svc.getWindowGeometry = func(hwnd uintptr) (winmgr.Placement, winmgr.Rect, error) {
		if hwnd == 1 {
			return arrangedMasterPl, arrangedMasterScr, nil
		}
		return followerPl, followerScr, nil
	}
	svc.setWindowRect = func(uintptr, winmgr.Rect) error {
		appliedRects.Add(1)
		return nil
	}
	svc.setWindowPlacement = func(uintptr, winmgr.Placement) error {
		appliedPlacements.Add(1)
		return nil
	}

	w := newFollowerWorker("f", nil, nil)
	w.identity = SyncRuntimeInfo{InstanceID: "f", Running: true, Verified: true, PID: 200, ProcessCreateAt: 20}
	sess := &syncSession{
		id:           "s-win-race",
		masterID:     "m",
		master:       SyncRuntimeInfo{InstanceID: "m", Running: true, Verified: true, PID: 100, ProcessCreateAt: 10},
		phase:        syncRunning,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{},
		masterHWND:   1,
		followerHWNDs: map[string]followerWinRef{
			"f": {
				hwnd:          2,
				pid:           200,
				createdAt:     20,
				lastMasterPl:  &oldPl,
				lastMasterScr: &oldScr,
			},
		},
		lastMasterPl:  &oldPl,
		lastMasterScr: &oldScr,
	}
	sess.addFollowerIfLive("f", w)
	svc.sess = sess

	// Inject refreshMirrorBaseline() right after mirrorOnce takes its pre-lock
	// snapshot (when ownerPID is called on masterHWND outside s.winMu).
	svc.windowOwnerPID = func(hwnd uintptr) int {
		if hwnd == 1 {
			if refreshed.CompareAndSwap(false, true) {
				svc.winMu.Lock()
				svc.refreshMirrorBaseline()
				svc.winMu.Unlock()
			}
			return 100
		}
		return 200
	}

	svc.mirrorOnce(sess)
	if appliedRects.Load() != 0 || appliedPlacements.Load() != 0 {
		t.Fatalf("stale pre-lock followerWins snapshot clobbered arranged follower: rects=%d placements=%d",
			appliedRects.Load(), appliedPlacements.Load())
	}
}
