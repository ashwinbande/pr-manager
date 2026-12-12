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
