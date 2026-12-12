package daemon

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// A3: every skipped decode unit in a poll Result gets exactly one
// daemon.log line (on success and on the error path alike).

func TestRunCycleLogsSkippedUnits(t *testing.T) {
	st := newLoopStore(t, "config_version: 1\npoll_interval_seconds: 90\n")
	unit := store.SkippedUnit{
		Feature: "F", PRURL: "https://github.com/a/b/pull/1",
		Block: "schedules", Item: "daily", Reason: "bad field type",
	}

	var log bytes.Buffer
	loop := &Loop{Store: st, Log: &log}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures: map[string]string{},
			Events:   []engine.Event{},
			Skipped:  []store.SkippedUnit{unit},
		}, nil
	}
	loop.runCycle(context.Background())
	out := log.String()
	if n := strings.Count(out, "skipped schedules"); n != 1 {
		t.Fatalf("skip lines = %d, want exactly 1 in:\n%s", n, out)
	}
	if !strings.Contains(out, `"daily"`) || !strings.Contains(out, "https://github.com/a/b/pull/1") {
		t.Fatalf("skip line missing item/entry:\n%s", out)
	}

	// Error path: skips collected before a structural abort are
	// still logged (PollOnce returns them in Result).
	log.Reset()
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{Skipped: []store.SkippedUnit{unit}}, context.DeadlineExceeded
	}
	loop.runCycle(context.Background())
	out = log.String()
	if n := strings.Count(out, "skipped schedules"); n != 1 {
		t.Fatalf("error-path skip lines = %d, want exactly 1 in:\n%s", n, out)
	}
}
