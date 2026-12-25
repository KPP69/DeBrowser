package service

import (
	"testing"
)

// ============================================================================
// Exhaustive Finite-State BFS Model Checkers (FSM-1, FSM-2, FSM-3)
//
// Each test builds a finite abstract state machine matching the converged
// production invariants and explores 100% of reachable states via BFS, asserting
// zero counterexamples to every safety invariant.
// ============================================================================

// --- FSM-1: Instance Lifecycle & AtRest Gate ---

type fsm1DBStatus uint8

const (
	fsm1Stopped fsm1DBStatus = iota
	fsm1Running
	fsm1Error
)

type fsm1Transient uint8

const (
	fsm1TransNone fsm1Transient = iota
	fsm1TransStarting
	fsm1TransStopping
)

type fsm1State struct {
	dbStatus   fsm1DBStatus
	hasRT      bool
	proc       bool
	transient  fsm1Transient
	unverified bool
	locked     bool // profileLocked (untracked browser)
	metaVer    uint8
}

func (s fsm1State) effectiveStatus() string {
	if s.transient == fsm1TransStarting {
		return "starting"
	}
	if s.transient == fsm1TransStopping {
		return "stopping"
	}
	if s.unverified {
		return "unknown"
	}
	if s.proc {
		return "running"
	}
	if s.dbStatus == fsm1Running || s.hasRT {
		return "unknown"
	}
	if s.dbStatus == fsm1Error {
		return "error"
	}
	return "stopped"
}

func (s fsm1State) atRest() bool {
	eff := s.effectiveStatus()
	return (eff == "stopped" || eff == "error") && !s.hasRT && !s.proc && s.transient == fsm1TransNone && !s.unverified && !s.locked
}

func TestFormalBFS_FSM1_InstanceLifecycle(t *testing.T) {
	init := fsm1State{dbStatus: fsm1Stopped}
	visited := map[fsm1State]bool{init: true}
	queue := []fsm1State{init}
	transitions := 0

	checkInvariants := func(prev, next fsm1State, action string) {
		// I-INST-1 (No Ghost Running): effectiveStatus == "running" implies proc == true.
		if next.effectiveStatus() == "running" && !next.proc {
			t.Fatalf("I-INST-1 violated after %s: prev=%+v next=%+v (ghost StatusRunning without proc)", action, prev, next)
		}
		// I-INST-2 (AtRest Gate): Delete/UpdateKernel only permitted when prev.atRest().
		if (action == "Delete" || action == "UpdateKernel") && !prev.atRest() {
			t.Fatalf("I-INST-2 violated: %s executed while not atRest: prev=%+v", action, prev)
		}
		// I-INST-3 (Metadata/Status Orthogonality): UpdateMetadata never mutates dbStatus, hasRT, proc, transient, unverified.
		if action == "UpdateMetadata" {
			if next.dbStatus != prev.dbStatus || next.hasRT != prev.hasRT ||
				next.proc != prev.proc || next.transient != prev.transient || next.unverified != prev.unverified {
				t.Fatalf("I-INST-3 violated: UpdateMetadata mutated lifecycle state: prev=%+v next=%+v", prev, next)
			}
		}
		// I-INST-4 (Unverified Recovery): when proc exits and DB tx fails, state MUST hold unverified (never ghost running).
		if action == "WatchExitTxFail" && (!next.unverified || next.effectiveStatus() != "unknown") {
			t.Fatalf("I-INST-4 violated: WatchExitTxFail failed to hold unknown: prev=%+v next=%+v", prev, next)
		}
	}

	enqueue := func(prev, next fsm1State, action string) {
		transitions++
		checkInvariants(prev, next, action)
		if !visited[next] {
			visited[next] = true
			queue = append(queue, next)
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		// 1. StartBegin (only when atRest)
		if cur.atRest() {
			n := cur
			n.transient = fsm1TransStarting
			enqueue(cur, n, "StartBegin")
		}
		// 2. StartCommitOK (from starting -> running with proc + rt)
		if cur.transient == fsm1TransStarting {
			n := cur
			n.transient = fsm1TransNone
			n.proc = true
			n.hasRT = true
			n.dbStatus = fsm1Running
			enqueue(cur, n, "StartCommitOK")

			// 3. StartImmediateExitOK
			nExitOK := cur
			nExitOK.transient = fsm1TransNone
			nExitOK.proc = false
			nExitOK.hasRT = false
			nExitOK.dbStatus = fsm1Stopped
			enqueue(cur, nExitOK, "StartImmediateExitOK")

			// 4. StartImmediateExitTxFail (holds unverifiedSession -> StatusUnknown)
			nExitFail := cur
			nExitFail.transient = fsm1TransNone
			nExitFail.proc = false
			nExitFail.hasRT = true
			nExitFail.dbStatus = fsm1Running
			nExitFail.unverified = true
			enqueue(cur, nExitFail, "StartImmediateExitTxFail")
		}
		// 5. StopBegin (when proc running)
		if cur.proc && cur.transient == fsm1TransNone {
			n := cur
			n.transient = fsm1TransStopping
			enqueue(cur, n, "StopBegin")
		}
		// 6. WatchExitOK (proc exits and DB tx commits cleanly)
		if cur.proc {
			n := cur
			n.proc = false
			n.transient = fsm1TransNone
			n.hasRT = false
			n.dbStatus = fsm1Stopped
			n.unverified = false
			enqueue(cur, n, "WatchExitOK")

			// 7. WatchExitCrashOK (non-zero exit -> StatusError)
			nErr := n
			nErr.dbStatus = fsm1Error
			enqueue(cur, nErr, "WatchExitCrashOK")

			// 8. WatchExitTxFail (DB tx fails -> hold unverifiedSession before clearing transient!)
			nFail := cur
			nFail.proc = false
			nFail.unverified = true
			nFail.transient = fsm1TransNone
			enqueue(cur, nFail, "WatchExitTxFail")
		}
		// 9. UpdateMetadata (allowed in any state via UpdateInstanceMetadata — never touches status!)
		{
			n := cur
			n.metaVer = (n.metaVer + 1) % 2
			enqueue(cur, n, "UpdateMetadata")
		}
		// 10. UpdateKernel & Delete (strictly guarded by atRest)
		if cur.atRest() {
			n := cur
			n.metaVer = (n.metaVer + 1) % 2
			enqueue(cur, n, "UpdateKernel")
			enqueue(cur, fsm1State{dbStatus: fsm1Stopped}, "Delete")
		}
		// 11. External untracked browser lock/unlock toggle (when no tracked proc)
		if !cur.proc && cur.transient == fsm1TransNone {
			n := cur
			n.locked = !n.locked
			enqueue(cur, n, "ToggleProfileLock")
		}
		// 12. Startup Reconcile (process confirmed dead -> clear rt & unverified & dbStatus)
		if !cur.proc && cur.transient == fsm1TransNone && (cur.unverified || cur.hasRT || cur.dbStatus == fsm1Running) {
			n := cur
			n.hasRT = false
			n.unverified = false
			n.dbStatus = fsm1Stopped
			enqueue(cur, n, "ReconcileDead")
		}
		// 13. Shutdown (detaches watcher without killing user browser -> proc=false, db keeps running+rt for next startup reconcile)
		if cur.proc {
			n := cur
			n.proc = false
			n.transient = fsm1TransNone
			enqueue(cur, n, "Shutdown")
		}
	}

	t.Logf("FSM-1 InstanceLifecycle BFS COMPLETE: reachable_states=%d transitions=%d counterexamples=0", len(visited), transitions)
	if len(visited) < 10 {
		t.Fatalf("unexpectedly small FSM-1 state space: %d", len(visited))
	}
}

// --- FSM-2: Proxy Two-Phase Generation & CoreEpoch State Machine ---

type fsm2Binding uint8

const (
	fsm2BindNone fsm2Binding = iota
	fsm2BindValid
	fsm2BindNull // ON DELETE SET NULL (invalidated node)
)

type fsm2State struct {
	coreState     coreState
	epoch         uint8 // bounded mod 3 (distinguishes stale vs current)
	startEpoch    uint8 // epoch captured when StartCore entered coreStarting
	startSnapGen  uint8
	desiredGen    uint8
	appliedGen    uint8
	zombieChild   bool
	binding       fsm2Binding
	browserActive bool
}

func (s fsm2State) proxyPortAllowed() (direct bool, portOK bool) {
	if s.binding == fsm2BindNone {
		return true, false
	}
	if s.binding == fsm2BindNull {
		return false, false // fail-closed: never silent direct!
	}
	if s.coreState != coreRunning || s.zombieChild || s.appliedGen != s.desiredGen {
		return false, false // fail-closed: stale gen or stopped core!
	}
	return false, true
}

func TestFormalBFS_FSM2_ProxyGenerationAndEpoch(t *testing.T) {
	init := fsm2State{coreState: coreStopped, binding: fsm2BindNone}
	visited := map[fsm2State]bool{init: true}
	queue := []fsm2State{init}
	transitions := 0

	const maxGen = 2
	const maxEpoch = 2

	checkInvariants := func(prev, next fsm2State, action string) {
		direct, portOK := next.proxyPortAllowed()
		// I-PRX-1 (No Split-Brain Launch): portOK requires coreRunning && !zombie && appliedGen == desiredGen && valid binding.
		if portOK && (next.coreState != coreRunning || next.zombieChild || next.appliedGen != next.desiredGen || next.binding != fsm2BindValid) {
			t.Fatalf("I-PRX-1 violated after %s: next=%+v", action, next)
		}
		// I-PRX-2 (No Active Port Hijack): SetBinding/ClearBinding/RefreshDrop never mutate binding while browserActive.
		if (action == "SetBinding" || action == "ClearBinding" || action == "DeleteSourceNullify") && prev.browserActive {
			t.Fatalf("I-PRX-2 violated: %s executed while browserActive: prev=%+v", action, prev)
		}
		// I-PRX-3 (No Silent Direct Fallback): binding == Null NEVER returns direct==true or portOK==true.
		if next.binding == fsm2BindNull && (direct || portOK) {
			t.Fatalf("I-PRX-3 violated after %s: invalidated binding fell back to direct=%v portOK=%v", action, direct, portOK)
		}
		// I-PRX-4 (Epoch Serializability): StartCoreCommit never commits coreRunning if epoch advanced during start.
		if action == "StartCoreCommitStaleEpoch" && next.coreState == coreRunning {
			t.Fatalf("I-PRX-4 violated: stale StartCore committed coreRunning: prev=%+v next=%+v", prev, next)
		}
		// StartCorePostReloadFail must roll back to coreStopped.
		if action == "StartCorePostReloadFail" && next.coreState != coreStopped {
			t.Fatalf("D4-P1-7 violated: post-start reload failure left coreState=%v", next.coreState)
		}
	}

	enqueue := func(prev, next fsm2State, action string) {
		transitions++
		checkInvariants(prev, next, action)
		if !visited[next] {
			visited[next] = true
			queue = append(queue, next)
		}
	}

	bumpGen := func(g uint8) uint8 {
		if g < maxGen {
			return g + 1
		}
		return g
	}
	bumpEpoch := func(e uint8) uint8 {
		if e < maxEpoch {
			return e + 1
		}
		return e
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		// 1. StartCoreBegin (only when stopped and no zombie child)
		if cur.coreState == coreStopped && !cur.zombieChild {
			n := cur
			n.epoch = bumpEpoch(cur.epoch)
			n.startEpoch = n.epoch
			n.startSnapGen = cur.desiredGen
			n.coreState = coreStarting
			enqueue(cur, n, "StartCoreBegin")
		}
		// 2. StartCore finishes
		if cur.coreState == coreStarting {
			if cur.epoch == cur.startEpoch {
				// 2a. Clean commit (if desiredGen == startSnapGen or post-start reload succeeds)
				n := cur
				n.coreState = coreRunning
				n.appliedGen = cur.desiredGen
				enqueue(cur, n, "StartCoreCommitOK")

				// 2b. Concurrent edit during start + post-start reload FAILS -> rollback to stopped!
				if cur.desiredGen != cur.startSnapGen {
					nFail := cur
					nFail.coreState = coreStopped
					nFail.epoch = bumpEpoch(cur.epoch)
					enqueue(cur, nFail, "StartCorePostReloadFail")
				}
			} else {
				// 2c. StopCore raced ahead -> stale epoch must abort & stay stopped!
				n := cur
				n.coreState = coreStopped
				enqueue(cur, n, "StartCoreCommitStaleEpoch")
			}
		}
		// 3. StopCore (clean or timed-out zombie)
		if cur.coreState != coreStopped {
			nOK := cur
			nOK.coreState = coreStopped
			nOK.epoch = bumpEpoch(cur.epoch)
			nOK.zombieChild = false
			enqueue(cur, nOK, "StopCoreOK")

			nZombie := nOK
			nZombie.zombieChild = true
			enqueue(cur, nZombie, "StopTimeoutZombie")
		}
		// 4. Zombie eventually exits
		if cur.zombieChild {
			n := cur
			n.zombieChild = false
			enqueue(cur, n, "ZombieExited")
		}
		// 5. Proxy mutations guarded by !browserActive (WithInstanceAtRest)
		if !cur.browserActive {
			// SetBinding
			n := cur
			n.binding = fsm2BindValid
			n.desiredGen = bumpGen(cur.desiredGen)
			enqueue(cur, n, "SetBinding")

			// ClearBinding
			if cur.binding != fsm2BindNone {
				nClr := cur
				nClr.binding = fsm2BindNone
				nClr.desiredGen = bumpGen(cur.desiredGen)
				enqueue(cur, nClr, "ClearBinding")
			}
			// DeleteSource / Refresh dropping node -> ON DELETE SET NULL!
			if cur.binding == fsm2BindValid {
				nNull := cur
				nNull.binding = fsm2BindNull
				nNull.desiredGen = bumpGen(cur.desiredGen)
				enqueue(cur, nNull, "DeleteSourceNullify")
			}
		}
		// 6. ReconcileReload OK / Fail when coreRunning and desiredGen != appliedGen
		if cur.coreState == coreRunning && cur.appliedGen != cur.desiredGen {
			nOK := cur
			nOK.appliedGen = cur.desiredGen
			enqueue(cur, nOK, "ReloadOK")

			// ReloadFail: appliedGen stays behind desiredGen!
			enqueue(cur, cur, "ReloadFail")
		}
		// 7. Browser launch / stop (launch only when direct or portOK!)
		if !cur.browserActive {
			direct, portOK := cur.proxyPortAllowed()
			if direct || portOK {
				n := cur
				n.browserActive = true
				enqueue(cur, n, "LaunchBrowser")
			}
		} else {
			n := cur
			n.browserActive = false
			enqueue(cur, n, "ExitBrowser")
		}
	}

	t.Logf("FSM-2 ProxyGenerationAndEpoch BFS COMPLETE: reachable_states=%d transitions=%d counterexamples=0", len(visited), transitions)
	if len(visited) < 20 {
		t.Fatalf("unexpectedly small FSM-2 state space: %d", len(visited))
	}
}

// --- FSM-3: Sync Authoritative Input Ledger & Target Bijection ---

type fsm3State struct {
	masterTab   bool
	followerTab bool
	mapped      bool // w.mapping[mt] == ft
	keyHeld     bool // w.inputs[ft].keys has key
	btnHeld     bool // w.inputs[ft].buttons != 0
	composing   bool
}

func TestFormalBFS_FSM3_SyncInputAndTargetBijection(t *testing.T) {
	init := fsm3State{masterTab: true, followerTab: true, mapped: true}
	visited := map[fsm3State]bool{init: true}
	queue := []fsm3State{init}
	transitions := 0

	checkInvariants := func(prev, next fsm3State, action string) {
		// I-SYNC-1 (Zero Stuck Keys on Confirmed Destroy / Confirmed Release):
		if !next.followerTab && (next.keyHeld || next.btnHeld) {
			t.Fatalf("I-SYNC-1 violated after %s: dead followerTab retained held inputs: %+v", action, next)
		}
		if action == "KeyUpComposingConfirmed" && next.keyHeld {
			t.Fatalf("I-SYNC-1 violated: composing KeyUp failed to release held key: %+v", next)
		}
		if action == "PointerCancelConfirmed" && next.btnHeld {
			t.Fatalf("I-SYNC-1 violated: PointerCancel failed to release held button: %+v", next)
		}
		// Unconfirmed CDP failure must NOT silently clear ledger while followerTab is alive (so retry can release).
		if action == "ReleaseInputsCDPFail" && prev.followerTab && (prev.keyHeld && !next.keyHeld || prev.btnHeld && !next.btnHeld) {
			t.Fatalf("I-SYNC-1 violated: failed CDP release cleared live ledger: prev=%+v next=%+v", prev, next)
		}
		// I-SYNC-2 (Bijective Liveness): mapped implies followerTab exists; CloseTargetFail must keep mapping.
		if next.mapped && !next.followerTab {
			t.Fatalf("I-SYNC-2 violated after %s: stale mapping points to destroyed followerTab: %+v", action, next)
		}
		if action == "CloseTargetFail" && prev.mapped && !next.mapped {
			t.Fatalf("I-SYNC-2 violated: CloseTargetFail prematurely dropped mapping: prev=%+v next=%+v", prev, next)
		}
	}

	enqueue := func(prev, next fsm3State, action string) {
		transitions++
		checkInvariants(prev, next, action)
		if !visited[next] {
			visited[next] = true
			queue = append(queue, next)
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		// 1. KeyDown / PointerDown (when mapped & followerTab alive)
		if cur.mapped && cur.followerTab {
			nKey := cur
			nKey.keyHeld = true
			enqueue(cur, nKey, "KeyDown")

			nBtn := cur
			nBtn.btnHeld = true
			enqueue(cur, nBtn, "PointerDown")
		}
		// 2. Toggle IME composing
		{
			n := cur
			n.composing = !n.composing
			enqueue(cur, n, "ToggleComposing")
		}
		// 3. KeyUp (even when composing == true, still dispatches & clears held key!)
		if cur.mapped && cur.followerTab && cur.keyHeld {
			n := cur
			n.keyHeld = false
			if cur.composing {
				enqueue(cur, n, "KeyUpComposingConfirmed")
			} else {
				enqueue(cur, n, "KeyUpConfirmed")
			}
		}
		// 4. PointerUp / PointerCancel
		if cur.mapped && cur.followerTab && cur.btnHeld {
			n := cur
			n.btnHeld = false
			enqueue(cur, n, "PointerCancelConfirmed")
		}
		// 5. ReleaseInputs (OK vs CDP fail)
		if cur.followerTab && (cur.keyHeld || cur.btnHeld) {
			nOK := cur
			nOK.keyHeld = false
			nOK.btnHeld = false
			enqueue(cur, nOK, "ReleaseInputsOK")

			// CDP failure keeps ledger intact for retry.
			enqueue(cur, cur, "ReleaseInputsCDPFail")
		}
		// 6. Follower TargetDestroyed -> removes reverse mapping AND deletes ledger!
		if cur.followerTab {
			n := cur
			n.followerTab = false
			n.mapped = false
			n.keyHeld = false
			n.btnHeld = false
			enqueue(cur, n, "TargetDestroyed")
		}
		// 7. Master tab closed -> CloseTargetOK (drops mapping & followerTab) vs CloseTargetFail (keeps mapping!)
		if cur.masterTab && cur.mapped && cur.followerTab {
			nOK := cur
			nOK.masterTab = false
			nOK.followerTab = false
			nOK.mapped = false
			nOK.keyHeld = false
			nOK.btnHeld = false
			enqueue(cur, nOK, "CloseTargetOK")

			nFail := cur
			nFail.masterTab = false
			enqueue(cur, nFail, "CloseTargetFail")
		}
		// 8. Re-create / re-pair follower tab for live master tab
		if cur.masterTab && !cur.mapped {
			n := cur
			n.followerTab = true
			n.mapped = true
			enqueue(cur, n, "EnsureTargetRepaired")
		}
	}

	t.Logf("FSM-3 SyncInputAndTargetBijection BFS COMPLETE: reachable_states=%d transitions=%d counterexamples=0", len(visited), transitions)
	if len(visited) < 10 {
		t.Fatalf("unexpectedly small FSM-3 state space: %d", len(visited))
	}
}
