package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/poll"
)

// A4 daemon test: runCycle executes PollOnce's snapshot without
// reloading config for hooks — even a config.yaml that no longer
// decodes after the poll cannot stop or change the snapshot runs.
// (The delay reload may still happen; it only feeds NextDelay.)

// D3/D27 daemon test: the poll's dropped-slot summaries become one
// actions.log record per schedule per poll (event schedule_due,
// outcome dropped, expired/superseded counts, no rendered command),
// written before the snapshot runs execute.
func TestRunCycleLogsScheduleDroppedSummaries(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures: map[string]string{},
			Events: []engine.Event{{
				Name: engine.EventScheduleDue,
				Context: engine.EventContext{
					Event:    engine.EventScheduleDue,
					Feature:  "Feature",
					Schedule: "minutely",
					PRURL:    "https://github.com/delightiq/diq-backend/pull/7002",
				},
				Runs: []engine.ResolvedRun{{
					Scope:    engine.ScopePR,
					Feature:  "Feature",
					Command:  "printf 'sched\\n' >> order.txt",
					Schedule: "minutely",
					Context: engine.EventContext{
						Event:    engine.EventScheduleDue,
						Feature:  "Feature",
						Schedule: "minutely",
						PRURL:    "https://github.com/delightiq/diq-backend/pull/7002",
					},
				}},
			}},
			ScheduleDropped: []poll.ScheduleDropped{
				{Feature: "Feature", PRURL: "https://github.com/delightiq/diq-backend/pull/7002", Schedule: "minutely", Scope: engine.ScopePR, Expired: 2, Superseded: 3},
				{Feature: "Feature", Schedule: "digest", Scope: engine.ScopeFeature, Expired: 1, Superseded: 0},
			},
		}, nil
	}

	loop.runCycle(context.Background())

	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 10)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("actions.log entries = %+v, want 2 dropped summaries + 1 run", entries)
	}
	d0 := entries[0]
	if d0.Event != "schedule_due" || d0.Outcome != "dropped" || d0.Expired != 2 || d0.Superseded != 3 ||
		d0.Schedule != "minutely" || d0.Scope != "pr" || d0.Feature != "Feature" ||
		d0.PRURL != "https://github.com/delightiq/diq-backend/pull/7002" || d0.RenderedCommand != "" {
		t.Errorf("dropped entry 0 = %+v, want minutely pr expired=2 superseded=3 no command", d0)
	}
	d1 := entries[1]
	if d1.Event != "schedule_due" || d1.Outcome != "dropped" || d1.Expired != 1 || d1.Superseded != 0 ||
		d1.Schedule != "digest" || d1.Scope != "feature" || d1.PRURL != "" {
		t.Errorf("dropped entry 1 = %+v, want digest feature expired=1 superseded=0", d1)
	}
	run := entries[2]
	if run.Event != "schedule_due" || run.Schedule != "minutely" || run.Outcome != "" || run.RenderedCommand == "" {
		t.Errorf("run entry = %+v, want the executed minutely run after the summaries", run)
	}
}

func TestRunCycleExecutesSnapshotWithoutConfigReload(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	// Break config after the (stub) poll: a hooks reload would fail
	// and, pre-A4, skip every event.
	writeTestFile(t, st.ConfigPath(), "config_version: [unterminated\n")

	loop := &Loop{Store: st}
	ectx := engine.EventContext{
		Event:   engine.EventCIFailed,
		PRURL:   "https://github.com/delightiq/diq-backend/pull/7002",
		Number:  7002,
		Repo:    "delightiq/diq-backend",
		Feature: "Feature",
	}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures: map[string]string{},
			Events: []engine.Event{{
				Name:    engine.EventCIFailed,
				Context: ectx,
				Runs: []engine.ResolvedRun{
					{Scope: engine.ScopeGlobal, Feature: "Feature", Command: "printf 'snap\\n' >> order.txt", TimeoutSeconds: 5, Context: ectx},
					{Scope: engine.ScopePR, Feature: "Feature", Command: "printf 'snap-pr\\n' >> order.txt", TimeoutSeconds: 5, Context: ectx},
				},
			}},
		}, nil
	}

	delay := loop.runCycle(context.Background())
	data, err := os.ReadFile(filepath.Join(st.Dir, "order.txt"))
	if err != nil {
		t.Fatalf("snapshot commands did not run: %v", err)
	}
	if got := strings.Fields(string(data)); len(got) != 2 || got[0] != "snap" || got[1] != "snap-pr" {
		t.Fatalf("order.txt = %q, want snapshot runs in order", data)
	}
	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 10)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(entries) != 2 || entries[0].Scope != "global" || entries[1].Scope != "pr" {
		t.Fatalf("actions.log = %+v, want global then pr snapshot scopes", entries)
	}
	// Broken config for delay: empty config -> clamped default 90s.
	if delay != 90*time.Second {
		t.Errorf("delay = %s, want 90s default from unloadable config", delay)
	}
}
