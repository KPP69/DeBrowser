package service

import (
	"fmt"
	"math/rand"
	"sync"
	"testing"

	"github.com/KPP69/DeBrowser/internal/logging"
)

func TestReconcileNoteConcurrentRaceAndBounded(t *testing.T) {
	s, cfg := testInstanceService(t)
	logs, err := logging.NewSystem(cfg)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	defer func() { _ = logs.Close() }()
	s.Auditor = logs

	const writers = 16
	const perWriter = 120
	const flushers = 4

	var wg sync.WaitGroup
	wg.Add(writers + flushers)
	for g := 0; g < writers; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				s.noteReconcile(fmt.Sprintf("inst-%d-%d", id, i), "reconcile", logging.StatusSuccess, "detail")
				s.reconcileMu.Lock()
				n := len(s.reconcileEvents)
				s.reconcileMu.Unlock()
				if n > maxReconcileEvents {
					t.Errorf("reconcileEvents exceeded cap: len=%d > %d", n, maxReconcileEvents)
				}
			}
		}(g)
	}
	for f := 0; f < flushers; f++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				ReportReconciliation(s)
			}
		}()
	}
	wg.Wait()

	s.reconcileMu.Lock()
	got := len(s.reconcileEvents)
	s.reconcileMu.Unlock()
	if got > maxReconcileEvents {
		t.Fatalf("reconcileEvents grew unbounded: len=%d, want <= %d", got, maxReconcileEvents)
	}
}

func TestReconcileEventsBoundedRingProp(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		s := &InstanceService{}
		total := rng.Intn(maxReconcileEvents*4 + 1)

		for i := 0; i < total; i++ {
			s.noteReconcile(fmt.Sprintf("inst-%d", i), "act", logging.StatusSuccess, "")
			if len(s.reconcileEvents) > maxReconcileEvents {
				t.Fatalf("seed=%d step=%d: len=%d > max=%d", seed, i, len(s.reconcileEvents), maxReconcileEvents)
			}
		}

		wantLen := total
		if wantLen > maxReconcileEvents {
			wantLen = maxReconcileEvents
		}
		if len(s.reconcileEvents) != wantLen {
			t.Fatalf("seed=%d total=%d: len=%d, want %d", seed, total, len(s.reconcileEvents), wantLen)
		}
		startIdx := total - wantLen
		for j, ev := range s.reconcileEvents {
			wantID := fmt.Sprintf("inst-%d", startIdx+j)
			if ev.instanceID != wantID {
				t.Fatalf("seed=%d total=%d idx=%d: got %q, want %q", seed, total, j, ev.instanceID, wantID)
			}
		}
	}
}
