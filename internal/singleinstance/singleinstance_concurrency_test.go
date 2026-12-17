package singleinstance

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// TestSingleInstanceConcurrentAcquireMutualExclusion races 16 goroutines
// calling Acquire on the same lock file across 10 rounds and asserts that in
// every round strictly 1 goroutine acquires the OS lock while all 15 contenders
// fail with ErrAlreadyRunning. After Release, the next Acquire must succeed.
func TestSingleInstanceConcurrentAcquireMutualExclusion(t *testing.T) {
	lockFile := filepath.Join(t.TempDir(), "debrowser.lock")
	const (
		rounds     = 10
		contenders = 16
	)

	for round := range rounds {
		start := make(chan struct{})
		var wg sync.WaitGroup
		var winners atomic.Int32
		var alreadyRunning atomic.Int32
		var otherErr atomic.Int32
		var winnerLock *Lock
		var winMu sync.Mutex

		wg.Add(contenders)
		for range contenders {
			go func() {
				defer wg.Done()
				<-start
				lk, err := Acquire(lockFile)
				if err == nil {
					winners.Add(1)
					winMu.Lock()
					winnerLock = lk
					winMu.Unlock()
					return
				}
				if errors.Is(err, ErrAlreadyRunning) {
					var are *AlreadyRunningError
					if !errors.As(err, &are) || are.LockFile != lockFile {
						otherErr.Add(1)
						return
					}
					alreadyRunning.Add(1)
					return
				}
				otherErr.Add(1)
			}()
		}
		close(start)
		wg.Wait()

		if winners.Load() != 1 {
			t.Fatalf("round %d: winners=%d, want strictly 1 (alreadyRunning=%d otherErr=%d)",
				round, winners.Load(), alreadyRunning.Load(), otherErr.Load())
		}
		if alreadyRunning.Load() != contenders-1 || otherErr.Load() != 0 {
			t.Fatalf("round %d: alreadyRunning=%d otherErr=%d, want %d and 0",
				round, alreadyRunning.Load(), otherErr.Load(), contenders-1)
		}
		if err := winnerLock.Release(); err != nil {
			t.Fatalf("round %d: Release winner lock: %v", round, err)
		}
		// Release must be idempotent.
		if err := winnerLock.Release(); err != nil {
			t.Fatalf("round %d: second Release: %v", round, err)
		}
	}

	// Two independent portable directories must never block each other.
	lockA, err := Acquire(filepath.Join(t.TempDir(), "debrowser.lock"))
	if err != nil {
		t.Fatalf("Acquire dir A: %v", err)
	}
	defer func() { _ = lockA.Release() }()
	lockB, err := Acquire(filepath.Join(t.TempDir(), "debrowser.lock"))
	if err != nil {
		t.Fatalf("Acquire dir B while dir A held: %v", err)
	}
	defer func() { _ = lockB.Release() }()
}
