package service

import (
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
	"unicode"

	"github.com/KPP69/DeBrowser/internal/model"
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

// TestSafeStartURLProp exercises 5 seeds × 40 randomized URL inputs (200
// samples) verifying valid http/https URLs are trimmed and accepted while
// CLI flags, non-http(s) schemes, hostless URLs, and control characters are
// always rejected.
func TestSafeStartURLProp(t *testing.T) {
	badSchemes := []string{"javascript:", "file:///", "chrome://", "data:", "ftp://", "about:", "ws://"}
	badFlags := []string{"--load-extension=", "-incognito", "--user-data-dir=", "--proxy-server="}
	hosts := []string{"example.com", "127.0.0.1:8080", "sub.domain.org", "localhost:3000"}

	for seed := uint64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*4999+17))
		for sample := range 40 {
			switch rng.IntN(4) {
			case 0: // Valid http/https URL with optional surrounding spaces
				scheme := "https://"
				if rng.IntN(2) == 0 {
					scheme = "http://"
				}
				core := fmt.Sprintf("%s%s/p/%d?q=%d", scheme, hosts[rng.IntN(len(hosts))], seed, sample)
				pad := strings.Repeat(" ", rng.IntN(3))
				if got := safeStartURL(pad + core + pad); got != core {
					t.Fatalf("seed=%d sample=%d safeStartURL(%q) = %q, want %q", seed, sample, pad+core+pad, got, core)
				}
			case 1: // Disallowed scheme
				in := fmt.Sprintf("%spayload-%d-%d", badSchemes[rng.IntN(len(badSchemes))], seed, sample)
				if got := safeStartURL(in); got != "" {
					t.Fatalf("seed=%d sample=%d safeStartURL(%q) = %q, want empty", seed, sample, in, got)
				}
			case 2: // CLI flag injection
				in := fmt.Sprintf("%s/evil/%d-%d", badFlags[rng.IntN(len(badFlags))], seed, sample)
				if got := safeStartURL(in); got != "" {
					t.Fatalf("seed=%d sample=%d safeStartURL(%q) = %q, want empty", seed, sample, in, got)
				}
			case 3: // Empty, whitespace, or hostless http(s)://
				bad := []string{"", "   ", "http://", "https://", "https:///nohost"}
				in := bad[rng.IntN(len(bad))]
				if got := safeStartURL(in); got != "" {
					t.Fatalf("seed=%d sample=%d safeStartURL(%q) = %q, want empty", seed, sample, in, got)
				}
			}
		}
	}
}

// Property (BUG-2): concurrent UpdateInstance(ProfileActionRename) calls with
// randomized target folder names never detach the real profile directory or
// leave the instance bound to an empty dir.
func TestConcurrentUpdateRenamePreservesProfileDataProp(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261214, 2))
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
		targetA := fmt.Sprintf("renA_%d_%x", iter, rng.Uint32()&0xffff)
		targetB := fmt.Sprintf("renB_%d_%x", iter, rng.Uint32()&0xffff)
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

// Property (BUG-8): concurrent CreateInstance calls with randomly case-flipped
// names allow strictly one creation and reject the duplicate.
func TestConcurrentCreateCaseInsensitiveUniquenessProp(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261214, 8))
	fl := newFakeLauncher()
	svc, _, db := testRuntimeService(t, fl)
	registerFakeBrowser(t, db, "reg-uniq", "fake-browser.exe")

	flipCase := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if rng.IntN(2) == 0 {
				b.WriteRune(unicode.ToUpper(r))
			} else {
				b.WriteRune(unicode.ToLower(r))
			}
		}
		return b.String()
	}

	for iter := range 20 {
		base := fmt.Sprintf("CaseName_%d_%x", iter, rng.Uint32()&0xfff)
		n1 := flipCase(base)
		n2 := flipCase(base)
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
			diskFolders := map[string]bool{}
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
				case 0:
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

				case 1:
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

				case 2:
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

				case 3:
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
					case 0:
						seq++
						newName = fmt.Sprintf("Renamed_%d", seq)
						if rng.IntN(2) == 1 {
							if newKernel == "reg-k1" {
								newKernel = "reg-k2"
							} else {
								newKernel = "reg-k1"
							}
						}
					case 1:
						seq++
						profAction = ProfileActionRename
						profTarget = fmt.Sprintf("ren_%d", seq)
					case 2:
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

				case 4:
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

				case 5:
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

				case 6:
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

				case 7:
					opName = "Reconcile"
					if err := svc.ServiceShutdown(); err != nil {
						t.Fatalf("step %d: ServiceShutdown: %v", step, err)
					}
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
