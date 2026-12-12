package poll_test

import (
	"testing"
	"time"

	"pr-manager/internal/store"
)

// B2 poll-level D17 seeding (SPEC-HOOKS-V2 D15): a newly tracked
// already-approved+green PR fires nothing on its first poll
// (pr_added is B4), nothing on an identical second poll, and
// fires on the next real transition. A legacy v1 state (only
// Fired strings, no EventValues) seeds silently on its first v2
// poll even when the snapshot differs — the D15 accepted loss.

func approvedGreenSpec() prSpec {
	return prSpec{
		repo: backendRepo, number: 7002, title: "w",
		decision: "APPROVED",
		reviews:  []reviewSpec{{login: "alice", state: "APPROVED", submitted: "2026-12-11T11:00:00Z"}},
		checks:   []checkSpec{{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T11:30:00Z"}},
	}
}

func TestPollD17NewlyTrackedApprovedGreenSeedsSilently(t *testing.T) {
	failed := approvedGreenSpec()
	failed.checks = []checkSpec{{name: "ci", status: "COMPLETED", conclusion: "FAILURE", completedAt: "2026-12-11T12:00:00Z"}}
	responses := writeScenario(t,
		chunkPayload([]prSpec{approvedGreenSpec()}),
		chunkPayload([]prSpec{approvedGreenSpec()}),
		chunkPayload([]prSpec{failed}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002)

	// Poll 1: first observation seeds every D17 dimension and
	// fires nothing (no review_approved/ci_passed/ready flood).
	res := mustPoll(t, &poller)
	wantPollEvents(t, res)
	entry, _ := snapshotOf(t, st, backend7002)
	if len(entry.EventValues) != 10 {
		t.Fatalf("poll1 event_values = %v, want 10 seeded dimensions", entry.EventValues)
	}
	wantSeeded := map[string]string{
		"review_approved": "alice:2026-12-11T11:00:00Z",
		"ci_passed":       "head7002:2026-12-11T11:30:00Z",
		"ready_to_merge":  "head7002",
	}
	for name, want := range wantSeeded {
		if ev := entry.EventValues[name]; ev != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("poll1 event_values[%s] = %+v, want seeded {%q %q}", name, ev, want, want)
		}
	}
	if len(entry.Fired) != 0 {
		t.Errorf("poll1 legacy fired = %v, want empty (B2 writes EventValues only)", entry.Fired)
	}

	// Poll 2: identical snapshot fires nothing.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res)

	// Poll 3: transition into failed fires ci_failed; the ready
	// dimension exits and its fired value resets to "".
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "ci_failed")
	entry, _ = snapshotOf(t, st, backend7002)
	if ev := entry.EventValues["ready_to_merge"]; ev != (store.EventValue{}) {
		t.Errorf("poll3 ready_to_merge = %+v, want silent-reset zero after leaving ready", ev)
	}
	if ev := entry.EventValues["ci_failed"]; ev.Fired != "head7002:ci" {
		t.Errorf("poll3 ci_failed = %+v, want fired head7002:ci", ev)
	}
}

func TestPollD17LegacyStateSeedsSilentlyOnUpgrade(t *testing.T) {
	pending := prSpec{
		repo: backendRepo, number: 7002, title: "w",
		checks: pendingCI(),
	}
	withThread := approvedGreenSpec()
	withThread.unresolvedThreads = 1
	responses := writeScenario(t,
		chunkPayload([]prSpec{pending}),
		chunkPayload([]prSpec{approvedGreenSpec()}),
		chunkPayload([]prSpec{approvedGreenSpec()}),
		chunkPayload([]prSpec{withThread}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002)

	// Poll 1 (v2 binary, pending snapshot): seeds EventValues.
	res := mustPoll(t, &poller)
	wantPollEvents(t, res)

	// Rewrite the entry as a legacy v1 state: only Fired strings,
	// no EventValues. B2 must ignore the strings entirely.
	state := mustState(t, st)
	entry := state.PRs[backend7002]
	entry.EventValues = nil
	entry.Fired = map[string]string{
		"review_approved": "alice:2026-12-11T09:00:00Z",
		"ci_passed":       "head7002:2026-12-11T09:30:00Z",
	}
	state.PRs[backend7002] = entry
	if err := st.SaveState(state); err != nil {
		t.Fatalf("rewrite legacy state: %v", err)
	}

	// Poll 2 (first v2 poll over legacy state): the snapshot
	// differs (approved + green now), but the transition landing
	// in the upgrade gap is seeded away — zero events, values
	// seeded to current, legacy Fired cleared by detection.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res)
	entry, _ = snapshotOf(t, st, backend7002)
	if len(entry.EventValues) != 10 {
		t.Fatalf("upgrade poll event_values = %v, want 10 seeded dimensions", entry.EventValues)
	}
	wantSeeded := map[string]string{
		"review_approved": "alice:2026-12-11T11:00:00Z",
		"ci_passed":       "head7002:2026-12-11T11:30:00Z",
		"ready_to_merge":  "head7002",
	}
	for name, want := range wantSeeded {
		if ev := entry.EventValues[name]; ev != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("upgrade poll event_values[%s] = %+v, want seeded {%q %q}", name, ev, want, want)
		}
	}
	if len(entry.Fired) != 0 {
		t.Errorf("upgrade poll legacy fired = %v, want cleared by detection", entry.Fired)
	}

	// Poll 3: identical snapshot still fires nothing.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res)

	// Poll 4: a real transition fires normally again.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "new_unresolved_comment")
}
