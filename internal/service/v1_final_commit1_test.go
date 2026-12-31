package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
)

func TestIsBlockedProxyServerRejectsThisNetworkAndTrailingDot(t *testing.T) {
	blocked := []string{
		"0.0.0.0",
		"0.0.0.1",
		"0.255.255.255",
		"::ffff:0.0.0.1",
		"169.254.169.254.",
		"METADATA.GOOGLE.INTERNAL.",
		"metadata.goog.",
		"100.100.100.200.",
		"fd00:ec2::254",
	}
	for _, host := range blocked {
		if err := isBlockedProxyServer(host, 443); err == nil {
			t.Errorf("expected isBlockedProxyServer(%q, 443) to reject, got nil", host)
		}
	}
	allowed := []string{
		"1.1.1.1",
		"example.com",
		"2606:4700:4700::1111",
	}
	for _, host := range allowed {
		if err := isBlockedProxyServer(host, 443); err != nil {
			t.Errorf("expected isBlockedProxyServer(%q, 443) to allow, got %v", host, err)
		}
	}
}

func TestProxyServiceDirtyPortsDrainAndRollback(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	s := NewProxyService(db, layout, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = s.shutdown() }()

	s.mu.Lock()
	s.state = coreRunning
	s.coreEpoch = 3
	s.desiredGen = 5
	s.appliedGen = 4
	s.mu.Unlock()

	s.markDirtyPorts(21001, 21002)
	// Not converged yet (appliedGen 4 != desiredGen 5): drain must return nil.
	if got := s.drainDirtyPortsForEpoch(3); len(got) != 0 {
		t.Fatalf("expected no drain before convergence, got %v", got)
	}
	// Rollback removes port 21002.
	s.unmarkDirtyPorts(21002)

	// Converge appliedGen == desiredGen: only 21001 should drain.
	s.mu.Lock()
	s.appliedGen = 5
	s.mu.Unlock()
	got := s.drainDirtyPortsForEpoch(3)
	if len(got) != 1 || got[0] != 21001 {
		t.Fatalf("expected [21001], got %v", got)
	}
	// Second drain must be empty.
	if got2 := s.drainDirtyPortsForEpoch(3); len(got2) != 0 {
		t.Fatalf("expected empty second drain, got %v", got2)
	}

	// Stop clears dirtyPorts.
	s.markDirtyPorts(21003)
	if err := s.stopCoreInternal(); err != nil {
		t.Fatalf("stopCoreInternal: %v", err)
	}
	s.mu.Lock()
	remaining := len(s.dirtyPorts)
	s.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected dirtyPorts cleared on stop, got %d", remaining)
	}
}

func TestProxyServiceConcurrentStopPropagatesLastStopErr(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	s := NewProxyService(db, layout, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = s.shutdown() }()

	wantErr := errors.New("simulated stop failure")
	sd := make(chan struct{})
	s.mu.Lock()
	s.coreEpoch = 1
	s.state = coreStopping
	s.stopDone = sd
	s.mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		errCh <- s.stopCoreInternal()
	}()

	time.Sleep(15 * time.Millisecond)
	s.mu.Lock()
	s.state = coreStopped
	s.stopDone = nil
	s.lastStopErr = wantErr
	s.mu.Unlock()
	close(sd)

	if err := <-errCh; !errors.Is(err, wantErr) {
		t.Fatalf("expected waiter to receive %v, got %v", wantErr, err)
	}
}

func TestOnStateChangeAtomicConcurrentRaceFree(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := NewInstanceService(db, layout, log)
	if err != nil {
		t.Fatalf("NewInstanceService: %v", err)
	}
	defer func() { _ = inst.shutdown() }()
	proxy := NewProxyService(db, layout, log)
	defer func() { _ = proxy.shutdown() }()
	syncSvc := NewSyncService(inst)
	defer func() { _ = syncSvc.shutdown() }()

	var calls atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				SetInstanceOnStateChange(inst, func() { calls.Add(1) })
				SetProxyOnStateChange(proxy, func() { calls.Add(1) })
				SetSyncOnStateChange(syncSvc, func() { calls.Add(1) })
				inst.notifyStateChange()
				proxy.notifyStateChange()
				syncSvc.notifyStateChange()
			}
		}()
	}
	wg.Wait()
	if calls.Load() == 0 {
		t.Fatalf("expected state change callbacks to fire")
	}
}

func TestStartInstanceReleasesFileLockDuringEnsureProxyFor(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := NewInstanceService(db, layout, log)
	if err != nil {
		t.Fatalf("NewInstanceService: %v", err)
	}
	defer func() { _ = inst.shutdown() }()

	entered := make(chan struct{})
	release := make(chan struct{})
	inst.EnsureProxyFor = func(instanceID string) error {
		close(entered)
		<-release
		return errors.New("proxy failed")
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- inst.StartInstance("", "inst-nonblocking-lock")
	}()

	<-entered
	// fileLock must NOT be held during EnsureProxyFor: acquiring it must succeed immediately.
	lockDone := make(chan struct{})
	go func() {
		unlock := inst.lockInstanceFiles("inst-nonblocking-lock")
		unlock()
		close(lockDone)
	}()
	select {
	case <-lockDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatalf("fileLock was held during EnsureProxyFor")
	}

	close(release)
	if err := <-errCh; err == nil {
		t.Fatalf("expected StartInstance to fail when EnsureProxyFor returns error")
	}
	// StatusStarting must be cleaned up on failure.
	inst.rtMu.Lock()
	tr := inst.transient["inst-nonblocking-lock"]
	inst.rtMu.Unlock()
	if tr != "" {
		t.Fatalf("expected transient cleared after failure, got %q", tr)
	}
}

func TestStartInstanceUnverifiedStartupRunsRecoveryBeforeStarting(t *testing.T) {
	db, layout := openProtocolPropDB(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := NewInstanceService(db, layout, log)
	if err != nil {
		t.Fatalf("NewInstanceService: %v", err)
	}
	defer func() { _ = inst.shutdown() }()

	// Seed an instance with an unverifiedStartup marker and a non-existent runtime record
	// so tryRecoverUnverified clears unverifiedStartup (instead of being skipped by StatusStarting).
	c := context.Background()
	created, err := inst.store.CreateInstance(c, model.Instance{
		ID:          "inst-unverified-recover",
		Name:        "Recover Test",
		UserDataDir: "P-RecoverTest",
		Status:      model.StatusStopped,
	})
	if err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	inst.rtMu.Lock()
	inst.unverified[created.ID] = unverifiedStartup
	inst.rtMu.Unlock()

	err = inst.StartInstance("", created.ID)
	// It should advance past unverifiedStartup recovery and fail only because no kernel is attached.
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("expected missing-kernel error, got %v", err)
	}
	inst.rtMu.Lock()
	u := inst.unverified[created.ID]
	inst.rtMu.Unlock()
	if u != 0 {
		t.Fatalf("expected unverifiedStartup cleared by lazy recovery before StatusStarting, still %v", u)
	}
}
