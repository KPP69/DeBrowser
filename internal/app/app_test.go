package app

import (
	"context"
	"log/slog"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

func TestClosePromptAckClamping(t *testing.T) {
	a := &App{log: slog.Default()}

	// No prompt issued yet (closePromptSeq == 0): every ack must be rejected.
	if a.recordClosePromptAck(float64(1)) {
		t.Fatal("accepted ack before any close prompt was issued")
	}
	if got := a.closePromptAcked.Load(); got != 0 {
		t.Fatalf("closePromptAcked = %d, want 0", got)
	}

	a.closePromptSeq.Store(3)

	invalid := []any{
		nil,
		"3",
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		float64(0),
		float64(-1),
		float64(1.5),
		float64(4),
		float64(1e30),
		float64(uint64(1)<<53 + 1024),
		int(0),
		int(-5),
		int(4),
		int64(4),
		uint64(0),
		uint64(4),
		uint64(math.MaxUint64),
	}
	for _, sample := range invalid {
		if a.recordClosePromptAck(sample) {
			t.Errorf("recordClosePromptAck(%#v) accepted invalid/out-of-bounds value", sample)
		}
	}
	if got := a.closePromptAcked.Load(); got != 0 {
		t.Fatalf("closePromptAcked poisoned to %d", got)
	}

	if !a.recordClosePromptAck(float64(2)) {
		t.Fatal("failed to record valid float64 ack 2")
	}
	if got := a.closePromptAcked.Load(); got != 2 {
		t.Fatalf("closePromptAcked = %d, want 2", got)
	}
	// Stale ack <= current must be ignored.
	if a.recordClosePromptAck(float64(1)) || a.recordClosePromptAck(uint64(2)) {
		t.Fatal("accepted stale ack <= current")
	}
	// Exact upper bound succeeds.
	if !a.recordClosePromptAck(uint64(3)) {
		t.Fatal("failed to record valid uint64 ack 3")
	}
	if got := a.closePromptAcked.Load(); got != 3 {
		t.Fatalf("closePromptAcked = %d, want 3", got)
	}
}

func TestTrackedTasksDrainAndRejectAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{cancel: cancel, log: slog.Default()}

	started := make(chan struct{})
	release := make(chan struct{})
	var completed atomic.Bool

	if !a.spawnTracked("test:tracked", func() {
		close(started)
		<-release
		completed.Store(true)
	}) {
		t.Fatal("spawnTracked rejected task before shutdown")
	}
	<-started

	a.beginShutdown()
	if ctx.Err() == nil {
		t.Fatal("beginShutdown did not cancel context")
	}
	if a.spawnTracked("test:after-shutdown", func() {}) {
		t.Fatal("spawnTracked accepted task after beginShutdown")
	}

	drained := make(chan struct{})
	go func() {
		a.drainBackground()
		close(drained)
	}()

	select {
	case <-drained:
		t.Fatal("drainBackground returned while tracked task was still running")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("drainBackground did not return after tracked task finished")
	}
	if !completed.Load() {
		t.Fatal("tracked task did not complete before drain returned")
	}
}

func TestShutdownGateSuppressesEmissions(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	a := &App{cancel: cancel, log: slog.Default()}

	var emitted atomic.Int32
	if !a.emitLive(func() { emitted.Add(1) }) {
		t.Fatal("emitLive returned false before shutdown")
	}
	if got := emitted.Load(); got != 1 {
		t.Fatalf("emitted before shutdown = %d, want 1", got)
	}
	if a.emitLive(nil) {
		t.Fatal("emitLive(nil) must return false")
	}

	a.beginShutdown()
	if a.emitLive(func() { emitted.Add(1) }) {
		t.Fatal("emitLive returned true after beginShutdown")
	}
	if got := emitted.Load(); got != 1 {
		t.Fatalf("emitted after beginShutdown = %d, want 1", got)
	}
}
