package service

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/runner"
)

func TestKeyedMutexRefCountCleanupProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, _ := testRuntimeService(t, fl)

	const (
		goroutines = 24
		iters      = 80
		idSpace    = 12
	)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := range goroutines {
		go func(seed uint64) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(seed+1, seed+101))
			for range iters {
				id := fmt.Sprintf("inst-%d", rng.IntN(idSpace))
				unlock := svc.lockInstanceFiles(id)
				unlock()
			}
		}(uint64(g))
	}
	wg.Wait()

	svc.fileMu.Lock()
	remaining := len(svc.fileLock)
	svc.fileMu.Unlock()
	if remaining != 0 {
		t.Fatalf("fileLock map leaked %d entries after all unlocks", remaining)
	}
}

func TestSafeStartURLProp(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"--load-extension=/tmp/evil", ""},
		{"-incognito", ""},
		{"javascript:alert(1)", ""},
		{"file:///C:/Windows/System32", ""},
		{"chrome://settings", ""},
		{"http://", ""},
		{"https://", ""},
		{"https://example.com", "https://example.com"},
		{"  http://127.0.0.1:8080/path?q=1  ", "http://127.0.0.1:8080/path?q=1"},
	}
	for _, tc := range cases {
		if got := safeStartURL(tc.in); got != tc.want {
			t.Errorf("safeStartURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestServiceShutdownDrainsWatchersWithoutDBWrite(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-sd", "fake-browser.exe")

	origSettle := startSettleDelay
	startSettleDelay = 10 * time.Millisecond
	t.Cleanup(func() { startSettleDelay = origSettle })

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "退出排空", BrowserID: "reg-sd"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.StartInstance("", inst.ID); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- svc.ServiceShutdown()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServiceShutdown returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServiceShutdown hung waiting for watcher goroutine")
	}

	// Browser process must still be alive (shutdown never closes user browsers).
	svc.rtMu.Lock()
	w := svc.procs[inst.ID]
	svc.rtMu.Unlock()
	if w == nil {
		t.Fatal("expected proc watch to remain registered")
	}
	select {
	case <-w.done:
	default:
		t.Fatal("expected watcher done channel to be closed after ServiceShutdown")
	}
	select {
	case <-w.proc.Exited():
		t.Fatal("ServiceShutdown unexpectedly exited browser process")
	default:
	}
}

func TestDeleteInstanceInvokesOnInstanceDeletedHook(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-del", "fake-browser.exe")

	var called atomic.Int32
	var deletedID string
	svc.onInstanceDeleted = func(_ context.Context, id string) {
		deletedID = id
		called.Add(1)
	}

	inst, err := svc.CreateInstance("", CreateInstanceInput{Name: "删除钩子", BrowserID: "reg-del"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInstance("", inst.ID); err != nil {
		t.Fatal(err)
	}
	if called.Load() != 1 || deletedID != inst.ID {
		t.Fatalf("onInstanceDeleted called=%d id=%q, want 1 and %q", called.Load(), deletedID, inst.ID)
	}
}

func holdExclusiveProfileLock(t *testing.T, dir string) {
	t.Helper()
	lockPath := filepath.Join(dir, "lockfile")
	p, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.CREATE_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
}

// Property (BUG-1A & BUG-1B): a profile directory with an exclusively held
// lockfile is never offered in ListAvailableProfiles and refuses UpdateInstance
// profile swap/rename.
func TestProfileLockfileGatesUpdateAndAvailableProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-lock", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{
		Name: "LockedInst", BrowserID: "reg-lock",
		ProfileMode: ProfileModeCustom, ProfileName: "p_locked1",
	})
	if err != nil {
		t.Fatal(err)
	}
	prof1 := filepath.Join(cfg.Layout.Profiles, "p_locked1")
	prof2 := filepath.Join(cfg.Layout.Profiles, "p_locked2")
	if err := os.MkdirAll(prof2, 0o755); err != nil {
		t.Fatal(err)
	}
	holdExclusiveProfileLock(t, prof1)
	holdExclusiveProfileLock(t, prof2)

	avail, err := svc.ListAvailableProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range avail {
		if p.Name == "p_locked2" {
			t.Fatalf("locked profile %q must not appear in ListAvailableProfiles", p.Name)
		}
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-lock",
		ProfileAction: ProfileActionSwap, ProfileName: "p_locked2",
	}); err == nil {
		t.Fatal("UpdateInstance(ProfileActionSwap) must fail when profile lockfile is held")
	}
	if _, err := svc.UpdateInstance("", UpdateInstanceInput{
		ID: inst.ID, Name: inst.Name, BrowserID: "reg-lock",
		ProfileAction: ProfileActionRename, ProfileName: "p_renamed",
	}); err == nil {
		t.Fatal("UpdateInstance(ProfileActionRename) must fail when profile lockfile is held")
	}
}

// Property (BUG-2): concurrent UpdateInstance(ProfileActionRename) calls never
// detach the real profile directory or leave the instance bound to an empty dir.
func TestConcurrentUpdateRenamePreservesProfileDataProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, cfg, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-ren", "fake-browser.exe")

	inst, err := svc.CreateInstance("", CreateInstanceInput{
		Name: "RenInst", BrowserID: "reg-ren",
		ProfileMode: ProfileModeCustom, ProfileName: "orig_prof",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Layout.Profiles, "orig_prof", "Bookmarks"), []byte(`{"roots":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	for iter := range 20 {
		targetA := fmt.Sprintf("renA_%d", iter)
		targetB := fmt.Sprintf("renB_%d", iter)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = svc.UpdateInstance("", UpdateInstanceInput{
				ID: inst.ID, Name: inst.Name, BrowserID: "reg-ren",
				ProfileAction: ProfileActionRename, ProfileName: targetA,
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = svc.UpdateInstance("", UpdateInstanceInput{
				ID: inst.ID, Name: inst.Name, BrowserID: "reg-ren",
				ProfileAction: ProfileActionRename, ProfileName: targetB,
			})
		}()
		close(start)
		wg.Wait()

		got, err := svc.getInstance(inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		curDir := filepath.Join(cfg.Layout.Data, filepath.FromSlash(got.UserDataDir))
		if _, err := os.Stat(filepath.Join(curDir, "Bookmarks")); err != nil {
			t.Fatalf("iter %d: profile detached! bound dir %q missing Bookmarks: %v", iter, got.UserDataDir, err)
		}
	}
}

// Property (BUG-8): concurrent CreateInstance calls with case-variant names
// allow strictly one creation and reject the duplicate.
func TestConcurrentCreateCaseInsensitiveUniquenessProp(t *testing.T) {
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-uniq", "fake-browser.exe")

	for iter := range 20 {
		n1 := fmt.Sprintf("CaseName_%d", iter)
		n2 := strings.ToLower(n1)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var okCount atomic.Int32
		wg.Add(2)
		for _, name := range []string{n1, n2} {
			go func(nm string) {
				defer wg.Done()
				<-start
				if _, err := svc.CreateInstance("", CreateInstanceInput{Name: nm, BrowserID: "reg-uniq"}); err == nil {
					okCount.Add(1)
				}
			}(name)
		}
		close(start)
		wg.Wait()
		if okCount.Load() != 1 {
			t.Fatalf("iter %d: expected exactly 1 creation for %q/%q, got %d", iter, n1, n2, okCount.Load())
		}
	}
}

type propRaceProc struct {
	pid       int
	createdAt int64
	exited    chan struct{}
}

func (p *propRaceProc) PID() int                            { return p.pid }
func (p *propRaceProc) CreatedAt() int64                    { return p.createdAt }
func (p *propRaceProc) Exited() <-chan struct{}             { return p.exited }
func (p *propRaceProc) ExitCode() int                       { return 0 }
func (p *propRaceProc) CloseGracefully(time.Duration) error { return runner.ErrNoWindow }

type propRaceLauncher struct{ proc *propRaceProc }

func (l *propRaceLauncher) Launch(string, ...string) (runner.Process, error) { return l.proc, nil }
func (l *propRaceLauncher) Inspect(int) (runner.Info, error) {
	return runner.Info{}, runner.ErrAccessDenied
}
func (l *propRaceLauncher) Open(int, int64) (runner.Process, error) {
	return nil, runner.ErrProcessGone
}

// Property (BUG-9): if an unverified child exits concurrently with
// holdUnconfirmedInstance + detachWatch, the dead instance never wedges in StatusUnknown.
func TestHoldUnconfirmedDetachWatchRaceNeverWedgesProp(t *testing.T) {
	origSettle := startSettleDelay
	origAbort := abortCloseTimeout
	startSettleDelay = 2 * time.Millisecond
	abortCloseTimeout = 2 * time.Millisecond
	t.Cleanup(func() {
		startSettleDelay = origSettle
		abortCloseTimeout = origAbort
	})

	for iter := range 15 {
		proc := &propRaceProc{pid: 50000 + iter, createdAt: int64(800000 + iter), exited: make(chan struct{})}
		svc, _, db := testRuntimeService(t, &propRaceLauncher{proc: proc})
		registerFakeBrowser(t, db, "reg-race", "fake-browser.exe")
		inst, err := svc.CreateInstance("", CreateInstanceInput{Name: fmt.Sprintf("Race_%d", iter), BrowserID: "reg-race"})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				svc.rtMu.Lock()
				v := svc.unverified[inst.ID]
				svc.rtMu.Unlock()
				if v == unverifiedSession {
					close(proc.exited)
					return
				}
				time.Sleep(100 * time.Microsecond)
			}
		}()
		_ = svc.StartInstance("", inst.ID)
		// Wait briefly for watcher cleanup if watcher ran after detachWatch.
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			got, _ := svc.getInstance(inst.ID)
			if got.Status != model.StatusUnknown {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		got, err := svc.getInstance(inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == model.StatusUnknown {
			t.Fatalf("iter %d: dead process wedged in StatusUnknown", iter)
		}
		_ = svc.ServiceShutdown()
	}
}

type modelInst struct {
	id       string
	name     string
	kernelID string
	folder   string // folder name under data/profiles
	status   model.InstanceStatus
	proc     *fakeProcess
}

func openExclusiveLockHandle(t *testing.T, dir string) syscall.Handle {
	t.Helper()
	lockPath := filepath.Join(dir, "lockfile")
	p, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.CREATE_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestInstanceLifecycleStateMachineModelProp drives Create, Start, Reconcile,
// Update(Swap/Rename/Meta), Stop, Delete(Meta/WithProfile), ExternalExit, and
// LockfileToggle across 500 randomized steps per seed against an explicit
// reference model, asserting DB, runtime, and filesystem invariants after every step.
func TestInstanceLifecycleStateMachineModelProp(t *testing.T) {
	origSettle := startSettleDelay
	origStop := stopConfirmTimeout
	startSettleDelay = 2 * time.Millisecond
	stopConfirmTimeout = 500 * time.Millisecond
	t.Cleanup(func() {
		startSettleDelay = origSettle
		stopConfirmTimeout = origStop
	})

	seeds := []uint64{1, 42, 2026}
	const stepsPerSeed = 500

	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed*31+7))
			fl := newFakeLauncher()
			svc, cfg, db := testRuntimeService(t, fl)
			registerFakeBrowser(t, db, "reg-k1", "chrome-k1.exe")
			registerFakeBrowser(t, db, "reg-k2", "chrome-k2.exe")

			ref := map[string]*modelInst{}
			refOrder := []string{}
			diskFolders := map[string]bool{} // folder -> exists on disk
			lockedHandles := map[string]syscall.Handle{}
			seq := 0

			releaseAllLocks := func() {
				for folder, h := range lockedHandles {
					_ = syscall.CloseHandle(h)
					delete(lockedHandles, folder)
				}
			}
			t.Cleanup(func() {
				releaseAllLocks()
				_ = svc.ServiceShutdown()
			})

			pickInst := func() *modelInst {
				if len(refOrder) == 0 {
					return nil
				}
				return ref[refOrder[rng.IntN(len(refOrder))]]
			}
			removeFromOrder := func(id string) {
				for i, v := range refOrder {
					if v == id {
						refOrder = append(refOrder[:i], refOrder[i+1:]...)
						return
					}
				}
			}
			unboundFolders := func() []string {
				bound := map[string]bool{}
				for _, m := range ref {
					bound[strings.ToLower(m.folder)] = true
				}
				var out []string
				for f := range diskFolders {
					if !bound[strings.ToLower(f)] {
						out = append(out, f)
					}
				}
				return out
			}

			assertInvariants := func(step int, opName string) {
				t.Helper()
				list, err := svc.ListInstances()
				if err != nil {
					t.Fatalf("step %d (%s): ListInstances: %v", step, opName, err)
				}
				if len(list) != len(ref) {
					t.Fatalf("step %d (%s): len(list)=%d != len(ref)=%d", step, opName, len(list), len(ref))
				}
				seenNames := map[string]bool{}
				seenDirs := map[string]bool{}
				for _, got := range list {
					m, ok := ref[got.ID]
					if !ok {
						t.Fatalf("step %d (%s): unexpected instance %q in DB", step, opName, got.ID)
					}
					if got.Name != m.name || got.KernelID != m.kernelID ||
						got.UserDataDir != "profiles/"+m.folder || got.Status != m.status {
						t.Fatalf("step %d (%s): inst %s mismatch:\n got={name:%q kernel:%q dir:%q status:%q}\nwant={name:%q kernel:%q dir:%q status:%q}",
							step, opName, got.ID,
							got.Name, got.KernelID, got.UserDataDir, got.Status,
							m.name, m.kernelID, "profiles/"+m.folder, m.status)
					}
					ln := strings.ToLower(got.Name)
					if seenNames[ln] {
						t.Fatalf("step %d (%s): duplicate case-insensitive name %q", step, opName, got.Name)
					}
					seenNames[ln] = true
					ld := strings.ToLower(got.UserDataDir)
					if seenDirs[ld] {
						t.Fatalf("step %d (%s): duplicate UserDataDir %q", step, opName, got.UserDataDir)
					}
					seenDirs[ld] = true
					if diskFolders[m.folder] {
						marker := filepath.Join(cfg.Layout.Profiles, m.folder, "sentinel.txt")
						if _, err := os.Stat(marker); err != nil {
							t.Fatalf("step %d (%s): bound folder %q lost sentinel: %v", step, opName, m.folder, err)
						}
					}
				}
				// Verify ListAvailableProfiles never exposes bound or locked folders.
				avail, err := svc.ListAvailableProfiles()
				if err != nil {
					t.Fatalf("step %d (%s): ListAvailableProfiles: %v", step, opName, err)
				}
				for _, a := range avail {
					if seenDirs[strings.ToLower("profiles/"+a.Name)] {
						t.Fatalf("step %d (%s): bound folder %q leaked into ListAvailableProfiles", step, opName, a.Name)
					}
					if _, locked := lockedHandles[a.Name]; locked {
						t.Fatalf("step %d (%s): locked folder %q leaked into ListAvailableProfiles", step, opName, a.Name)
					}
				}
			}

			for step := range stepsPerSeed {
				action := rng.IntN(8)
				opName := ""
				switch action {
				case 0: // Create (cap at 8 live instances so transitions stay dense)
					opName = "Create"
					if len(ref) >= 8 {
						continue
					}
					seq++
					name := fmt.Sprintf("Inst_%d", seq)
					kernelID := "reg-k1"
					if rng.IntN(2) == 1 {
						kernelID = "reg-k2"
					}
					mode := ProfileModeDefault
					profName := ""
					switch rng.IntN(3) {
					case 1:
						mode = ProfileModeCustom
						profName = fmt.Sprintf("custom_%d", seq)
					case 2:
						ub := unboundFolders()
						if len(ub) > 0 {
							pick := ub[rng.IntN(len(ub))]
							mode = ProfileModeExisting
							profName = pick
						}
					}
					inst, err := svc.CreateInstance("", CreateInstanceInput{
						Name: name, BrowserID: kernelID, ProfileMode: mode, ProfileName: profName,
					})
					if mode == ProfileModeExisting {
						if _, locked := lockedHandles[profName]; locked {
							if err == nil {
								t.Fatalf("step %d: Create(existing) succeeded on locked profile %q", step, profName)
							}
							break
						}
					}
					if err != nil {
						t.Fatalf("step %d: Create(%s, %q): %v", step, mode, profName, err)
					}
					folder := profileFolder(inst.UserDataDir)
					if !diskFolders[folder] {
						if err := os.WriteFile(filepath.Join(cfg.Layout.Profiles, folder, "sentinel.txt"), []byte(folder), 0o600); err != nil {
							t.Fatal(err)
						}
						diskFolders[folder] = true
					}
					ref[inst.ID] = &modelInst{
						id: inst.ID, name: name, kernelID: kernelID,
						folder: folder, status: model.StatusStopped,
					}
					refOrder = append(refOrder, inst.ID)

				case 1: // Start
					opName = "Start"
					m := pickInst()
					if m == nil {
						continue
					}
					_, locked := lockedHandles[m.folder]
					err := svc.StartInstance("", m.id)
					if m.status == model.StatusRunning {
						if err != nil {
							t.Fatalf("step %d: idempotent Start on running %s failed: %v", step, m.id, err)
						}
					} else if locked {
						if err == nil {
							t.Fatalf("step %d: Start succeeded on locked profile %q", step, m.folder)
						}
					} else {
						if err != nil {
							t.Fatalf("step %d: Start(%s) failed: %v", step, m.id, err)
						}
						m.status = model.StatusRunning
						fl.mu.Lock()
						m.proc = fl.lastProc
						fl.mu.Unlock()
					}

				case 2: // Stop
					opName = "Stop"
					m := pickInst()
					if m == nil {
						continue
					}
					err := svc.StopInstance("", m.id)
					if m.status != model.StatusRunning {
						if err == nil {
							t.Fatalf("step %d: Stop on non-running %s (%s) succeeded", step, m.id, m.status)
						}
					} else {
						if err != nil {
							t.Fatalf("step %d: Stop(%s) failed: %v", step, m.id, err)
						}
						m.status = model.StatusStopped
						m.proc = nil
					}

				case 3: // Update (Meta / Rename / Swap)
					opName = "Update"
					m := pickInst()
					if m == nil {
						continue
					}
					_, curLocked := lockedHandles[m.folder]
					sub := rng.IntN(3)
					newName := m.name
					newKernel := m.kernelID
					profAction := ProfileActionNone
					profTarget := ""
					switch sub {
					case 0: // Meta (rename display name + maybe switch kernel)
						seq++
						newName = fmt.Sprintf("Renamed_%d", seq)
						if rng.IntN(2) == 1 {
							if newKernel == "reg-k1" {
								newKernel = "reg-k2"
							} else {
								newKernel = "reg-k1"
							}
						}
					case 1: // ProfileActionRename
						seq++
						profAction = ProfileActionRename
						profTarget = fmt.Sprintf("ren_%d", seq)
					case 2: // ProfileActionSwap
						ub := unboundFolders()
						if len(ub) == 0 {
							continue
						}
						profAction = ProfileActionSwap
						profTarget = ub[rng.IntN(len(ub))]
					}
					_, err := svc.UpdateInstance("", UpdateInstanceInput{
						ID: m.id, Name: newName, BrowserID: newKernel,
						ProfileAction: profAction, ProfileName: profTarget,
					})
					shouldFail := (profAction != ProfileActionNone && (m.status == model.StatusRunning || curLocked)) ||
						(newKernel != m.kernelID && m.status == model.StatusRunning)
					if profAction == ProfileActionSwap {
						if _, tLocked := lockedHandles[profTarget]; tLocked {
							shouldFail = true
						}
					}
					if shouldFail {
						if err == nil {
							t.Fatalf("step %d: Update(%s, action=%q) should have failed (status=%s locked=%v)", step, m.id, profAction, m.status, curLocked)
						}
					} else {
						if err != nil {
							t.Fatalf("step %d: Update(%s, action=%q) failed: %v", step, m.id, profAction, err)
						}
						m.name = newName
						m.kernelID = newKernel
						if profAction == ProfileActionRename {
							delete(diskFolders, m.folder)
							diskFolders[profTarget] = true
							m.folder = profTarget
						} else if profAction == ProfileActionSwap {
							m.folder = profTarget
						}
					}

				case 4: // Delete (metadata-only or with profile)
					opName = "Delete"
					m := pickInst()
					if m == nil {
						continue
					}
					_, locked := lockedHandles[m.folder]
					withProfile := rng.IntN(2) == 1
					var err error
					if withProfile {
						err = svc.DeleteInstanceAndProfile("", m.id)
					} else {
						err = svc.DeleteInstance("", m.id)
					}
					if m.status == model.StatusRunning || locked {
						if err == nil {
							t.Fatalf("step %d: Delete(withProfile=%v) succeeded on status=%s locked=%v", step, withProfile, m.status, locked)
						}
					} else {
						if err != nil {
							t.Fatalf("step %d: Delete(withProfile=%v) failed: %v", step, withProfile, err)
						}
						if withProfile {
							delete(diskFolders, m.folder)
						}
						delete(ref, m.id)
						removeFromOrder(m.id)
					}

				case 5: // ExternalExit (clean code=0 -> stopped, crash code=1 -> error)
					opName = "ExternalExit"
					m := pickInst()
					if m == nil || m.status != model.StatusRunning || m.proc == nil {
						continue
					}
					svc.rtMu.Lock()
					w := svc.procs[m.id]
					svc.rtMu.Unlock()
					exitCode := 0
					wantStatus := model.StatusStopped
					if rng.IntN(2) == 1 {
						exitCode = 1
						wantStatus = model.StatusError
					}
					m.proc.exit(exitCode)
					if w != nil {
						<-w.done
					}
					m.status = wantStatus
					m.proc = nil

				case 6: // LockfileToggle (toggle exclusive lockfile on a stopped or unbound profile)
					opName = "LockfileToggle"
					var candidates []string
					for f := range diskFolders {
						candidates = append(candidates, f)
					}
					if len(candidates) == 0 {
						continue
					}
					folder := candidates[rng.IntN(len(candidates))]
					if h, ok := lockedHandles[folder]; ok {
						_ = syscall.CloseHandle(h)
						delete(lockedHandles, folder)
					} else {
						lockedHandles[folder] = openExclusiveLockHandle(t, filepath.Join(cfg.Layout.Profiles, folder))
					}

				case 7: // Reconcile (simulate DeBrowser restart with fresh InstanceService)
					opName = "Reconcile"
					if err := svc.ServiceShutdown(); err != nil {
						t.Fatalf("step %d: ServiceShutdown: %v", step, err)
					}
					// Optionally let one running process die while DeBrowser is down.
					if m := pickInst(); m != nil && m.status == model.StatusRunning && m.proc != nil && rng.IntN(2) == 1 {
						m.proc.exit(0)
						m.status = model.StatusStopped
						m.proc = nil
					}
					nextSvc, err := newInstanceService(db, cfg.Layout, svc.log, fl)
					if err != nil {
						t.Fatalf("step %d: Reconcile newInstanceService: %v", step, err)
					}
					svc = nextSvc
				}

				assertInvariants(step, opName)
			}
		})
	}
}
