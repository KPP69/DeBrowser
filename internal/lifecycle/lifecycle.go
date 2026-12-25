// Package lifecycle provides the small concurrency primitives the
// application shell uses to own its background work: every goroutine
// is started with a context and reports its exit on a done channel,
// so shutdown is ordered and leak-free instead of fire-and-forget.
package lifecycle

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/logging"
)

var defaultLogger atomic.Pointer[slog.Logger]

// SetDefaultLogger installs the fallback logger used by SafeGo and RunTicker
// when a caller passes a nil *slog.Logger. Passing nil restores slog.Default().
func SetDefaultLogger(log *slog.Logger) {
	defaultLogger.Store(log)
}

func resolveLogger(log *slog.Logger) *slog.Logger {
	if log != nil {
		return log
	}
	if l := defaultLogger.Load(); l != nil {
		return l
	}
	return slog.Default()
}

// SafeGo starts fn in a new goroutine with panic recovery so an unexpected
// panic in background work is logged (with credentials scrubbed) instead of
// crashing the process.
func SafeGo(log *slog.Logger, name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				resolveLogger(log).Error("background goroutine panicked",
					"goroutine", name,
					"panic", logging.ScrubErrorText(fmt.Sprint(r)),
					"stack", logging.ScrubErrorText(string(debug.Stack())),
				)
			}
		}()
		fn()
	}()
}

const maxConsecutiveTickerPanics = 3

func invokeTickerCallback(fn func()) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			resolveLogger(nil).Error("background goroutine panicked",
				"goroutine", "lifecycle.RunTicker",
				"panic", logging.ScrubErrorText(fmt.Sprint(r)),
				"stack", logging.ScrubErrorText(string(debug.Stack())),
			)
		}
	}()
	fn()
	return false
}

// RunTicker starts a goroutine that calls fn on every tick of
// interval until ctx is cancelled. The returned channel is closed
// when the goroutine has fully exited — after it closes, fn is
// guaranteed never to run again, so callers can safely release the
// resources fn used (database handles, files) once they observe it.
//
// If interval <= 0 or fn == nil, RunTicker fails closed without spawning a
// goroutine or panicking: it logs an error and returns an already
// closed channel.
//
// Each tick invocation recovers panics and logs them (with secrets scrubbed)
// to the registered default logger so a single transient panic never kills
// the loop. A successful tick resets the consecutive-panic counter; after 3
// consecutive panicking ticks, RunTicker logs the stop and exits, closing
// done even if ctx has not been cancelled.
//
// fn runs on the loop goroutine; a slow fn simply delays later ticks
// (time.Ticker semantics). Cancelling ctx while fn is in flight does
// not interrupt fn; it runs to completion.
//
// The cancellation contract is observation-based, stated exactly:
// the loop starts fn only when cancellation has not been observed
// at the moment it decides. A cancellation that lands concurrently
// with that decision is indistinguishable from one that lands
// during fn itself — either way, that one callback may run to
// completion, and no callback starts after the loop has observed
// the cancellation. No stronger physical-time atomicity is claimed
// or needed: the load-bearing guarantee for callers is the done
// channel — once it closes, fn has finished and will never run
// again, so resources fn touched may be released after observing
// it (see WaitForever).
func RunTicker(ctx context.Context, interval time.Duration, fn func()) <-chan struct{} {
	done := make(chan struct{})
	if interval <= 0 {
		resolveLogger(nil).Error("lifecycle.RunTicker called with non-positive interval", "interval", interval)
		close(done)
		return done
	}
	if fn == nil {
		resolveLogger(nil).Error("lifecycle.RunTicker called with nil callback")
		close(done)
		return done
	}
	SafeGo(nil, "lifecycle.RunTicker", func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		consecutivePanics := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Go's select picks randomly when both ticker.C and ctx.Done()
				// are ready; re-check ctx so observed cancellation never starts
				// another tick.
				if ctx.Err() != nil {
					return
				}
				if invokeTickerCallback(fn) {
					consecutivePanics++
					if consecutivePanics >= maxConsecutiveTickerPanics {
						resolveLogger(nil).Error("lifecycle.RunTicker stopped after consecutive panics",
							"consecutive_panics", consecutivePanics,
						)
						return
					}
					continue
				}
				consecutivePanics = 0
			}
		}
	})
	return done
}

// WaitForever blocks until every done channel has closed. There is
// deliberately NO timeout escape: callers use it when the resources
// the loops touch (database, files) may only be released after the
// loops have provably stopped — returning early would not "time
// out" the loops, it would orphan them against closing resources.
// warn (may be nil) is invoked every warnEvery for as long as any
// loop is still running, purely as an observability signal; it
// never shortens the wait. A loop callback that never returns
// blocks the wait forever by design — loop callbacks must be
// bounded operations.
func WaitForever(warnEvery time.Duration, warn func(), dones ...<-chan struct{}) {
	for _, d := range dones {
		waitOne(d, warnEvery, warn)
	}
}

func waitOne(done <-chan struct{}, warnEvery time.Duration, warn func()) {
	if warnEvery <= 0 {
		<-done
		return
	}
	ticker := time.NewTicker(warnEvery)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if warn != nil {
				warn()
			}
		}
	}
}
