package daemon

import (
	"context"
	"math"
	"runtime/debug"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/poll"
)

// Regression test (issue #1): the daemon memory limit must observably
// be in force inside a poll cycle. The unset runtime limit is
// math.MaxInt64, not negative, so the previous `prevLimit >= 0`
// check restored it immediately and the 12 MiB limit never applied.
func TestLoopAppliesMemoryLimitDuringPoll(t *testing.T) {
	st := newLoopStore(t, "config_version: 1\npoll_interval_seconds: 90\n")
	// Start from the unset sentinel regardless of the ambient
	// GOMEMLIMIT, so the "unset" branch is what Run exercises.
	prevAmbient := debug.SetMemoryLimit(math.MaxInt64)
	defer debug.SetMemoryLimit(prevAmbient)
	prevGCAmbient := debug.SetGCPercent(100)
	defer debug.SetGCPercent(prevGCAmbient)

	loop := &Loop{Store: st}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		if got := debug.SetMemoryLimit(-1); got != daemonMemoryLimitBytes {
			t.Errorf("memory limit during poll = %d, want %d (daemonMemoryLimitBytes)", got, daemonMemoryLimitBytes)
		}
		// SetGCPercent has no query form: setting the same value
		// returns the current one without changing behaviour.
		if got := debug.SetGCPercent(daemonGCPercent); got != daemonGCPercent {
			t.Errorf("GC percent during poll = %d, want %d", got, daemonGCPercent)
		}
		cancel() // stop after this cycle
		return poll.Result{Failures: map[string]string{}, Events: []engine.Event{}}, nil
	}
	if err := loop.Run(ctx, make(chan struct{}, 1)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := debug.SetMemoryLimit(-1); got != math.MaxInt64 {
		t.Errorf("memory limit after Run = %d, want math.MaxInt64 restored", got)
	}
}

// An operator-set GOMEMLIMIT (any non-sentinel previous limit) wins:
// Run must not replace it, and must leave it in place afterwards.
func TestLoopOperatorMemoryLimitWins(t *testing.T) {
	st := newLoopStore(t, "config_version: 1\npoll_interval_seconds: 90\n")
	const operatorLimit = 64 << 20
	prevAmbient := debug.SetMemoryLimit(operatorLimit)
	defer debug.SetMemoryLimit(prevAmbient)

	loop := &Loop{Store: st}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		if got := debug.SetMemoryLimit(-1); got != operatorLimit {
			t.Errorf("memory limit during poll = %d, want operator-set %d", got, operatorLimit)
		}
		cancel()
		return poll.Result{Failures: map[string]string{}, Events: []engine.Event{}}, nil
	}
	if err := loop.Run(ctx, make(chan struct{}, 1)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := debug.SetMemoryLimit(-1); got != operatorLimit {
		t.Errorf("memory limit after Run = %d, want operator-set %d kept", got, operatorLimit)
	}
}
