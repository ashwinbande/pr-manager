package poll_test

import (
	"os"
	"reflect"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// Task 8 poll-integration tests: PollOnce runs engine detection for
// fetched PRs, persists the lifecycle state in the same state.yaml
// write as the snapshots, and returns the events (hooks are Task
// 9/10 and deliberately not run here).

func newEventEnv(t *testing.T, responsesDir, configYAML, trackingYAML string) (*store.Store, *time.Time, poll.Poller, string) {
	t.Helper()
	logPath := setupFakeGH(t, responsesDir)
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(st.ConfigPath(), []byte(configYAML), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
	if err := os.WriteFile(st.TrackingPath(), []byte(trackingYAML), 0o644); err != nil {
		t.Fatalf("write tracking.yaml: %v", err)
	}
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	p := poll.Poller{
		Store:  st,
		Client: github.NewClient(),
		Now:    func() time.Time { return now },
	}
	return st, &now, p, logPath
}

func pollEventNames(events []engine.Event) []string {
	names := make([]string, 0, len(events))
	for _, e := range events {
		names = append(names, string(e.Name))
	}
	return names
}

func wantPollEvents(t *testing.T, res poll.Result, want ...string) {
	t.Helper()
	got := pollEventNames(res.Events)
	if len(want) == 0 {
		if len(got) != 0 {
			t.Fatalf("events = %v, want none (%+v)", got, res.Events)
		}
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v (%+v)", got, want, res.Events)
	}
}

func pendingCI() []checkSpec {
	return []checkSpec{{name: "ci", status: "IN_PROGRESS"}}
}

func TestPollReminderLifecycleAndApprovalPersisted(t *testing.T) {
	pending := prSpec{
		repo: backendRepo, number: 7002, title: "w",
		checks:   pendingCI(),
		requests: []requestSpec{{kind: "User", login: "alice"}},
	}
	approved := prSpec{
		repo: backendRepo, number: 7002, title: "w",
		decision: "APPROVED",
		reviews:  []reviewSpec{{login: "alice", state: "APPROVED", submitted: "2026-12-11T15:00:00Z"}},
		checks:   []checkSpec{{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T15:30:00Z"}},
	}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pending}),
		chunkPayload([]prSpec{pending}),
		chunkPayload([]prSpec{pending}),
		chunkPayload([]prSpec{pending}),
		chunkPayload([]prSpec{approved}),
	)
	configYAML := "config_version: 1\n" +
		"poll_interval_seconds: 90\n" +
		"repos:\n  - name: " + backendRepo + "\n" +
		"reminder:\n  timeout_hours: 1\n  repeat_hours: 1\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n        self_reviewed_at: 2026-12-11T11:00:00Z\n"
	st, now, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	// Poll 1 (12:00): pending CI, clock starts at poll time.
	// First-seen OPEN fires pr_added only (B4).
	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")
	entry, _ := snapshotOf(t, st, backend7002)
	if entry.WaitingSince == nil || !entry.WaitingSince.Equal(*now) {
		t.Fatalf("poll1 waiting_since = %v, want clock start %v", entry.WaitingSince, *now)
	}

	// Poll 2 (14:00): 1h timeout elapsed -> reminder_due, and the
	// stamp is persisted in the same write as the snapshot.
	*now = now.Add(2 * time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "reminder_due")
	ctx := res.Events[0].Context
	if ctx.WaitingHours != 2 || ctx.Feature != "Feature" || ctx.Repo != backendRepo ||
		ctx.Number != 7002 || ctx.PRURL != backend7002 {
		t.Fatalf("reminder context = %+v, want 2h waiting for backend7002 in Feature", ctx)
	}
	if !reflect.DeepEqual(ctx.Reviewers, []string{"alice"}) {
		t.Fatalf("reminder reviewers = %v, want [alice]", ctx.Reviewers)
	}
	entry, _ = snapshotOf(t, st, backend7002)
	if entry.LastRemindedAt == nil || !entry.LastRemindedAt.Equal(*now) {
		t.Fatalf("poll2 last_reminded_at = %v, want stamped %v in persisted state", entry.LastRemindedAt, *now)
	}
	if entry.WaitingSince == nil || !entry.WaitingSince.Equal(time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("poll2 waiting_since = %v, want original 12:00 origin", entry.WaitingSince)
	}

	// Poll 3 (14:30): inside the 1h repeat window — silent, stamp kept.
	*now = now.Add(30 * time.Minute)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res)
	entry, _ = snapshotOf(t, st, backend7002)
	if entry.LastRemindedAt == nil || !entry.LastRemindedAt.Equal(time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("poll3 last_reminded_at = %v, want still 14:00", entry.LastRemindedAt)
	}

	// Poll 4 (15:30): repeat elapsed (1.5h) — reminder_due again.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "reminder_due")

	// Poll 5 (16:00): approved + green — ci_passed, approval and
	// ready_to_merge in section 3 order; clock cleared; all dedup keys
	// persisted alongside the snapshot.
	*now = now.Add(30 * time.Minute)
	res = mustPoll(t, &poller)
	// B5: alice's request disappears with her approval; her
	// submittedAt (15:00) predates the prior poll (15:30), so
	// reviewer_removed is not suppressed.
	// C2: the single green+approved+ready PR also flips the three
	// feature aggregates, appended after the PR events.
	wantPollEvents(t, res, "ci_passed", "review_approved", "reviewer_removed", "ready_to_merge", "status_changed", "all_ci_passed", "all_approved", "all_ready_to_merge")
	entry, _ = snapshotOf(t, st, backend7002)
	if entry.WaitingSince != nil || entry.LastRemindedAt != nil {
		t.Fatalf("poll5 clock = %v/%v, want cleared on approval", entry.WaitingSince, entry.LastRemindedAt)
	}
	// B2: dedup state lives in EventValues (both fields = cur on a
	// fire poll); the legacy Fired map is cleared by detection.
	wantFired := map[string]string{
		"review_approved": "alice:2026-12-11T15:00:00Z",
		"ci_passed":       "head7002:2026-12-11T15:30:00Z",
		"ready_to_merge":  "head7002",
	}
	for name, want := range wantFired {
		if got := entry.EventValues[name]; got != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("poll5 event_values[%s] = %+v, want {%q %q}", name, got, want, want)
		}
	}
	if len(entry.Fired) != 0 {
		t.Errorf("poll5 legacy fired = %v, want cleared (B2 writes EventValues only)", entry.Fired)
	}
}

func TestPollStackUnblockedAfterLowerMerges(t *testing.T) {
	lowerOpen := prSpec{repo: backendRepo, number: 7002, title: "lower", checks: pendingCI()}
	lowerMerged := prSpec{repo: backendRepo, number: 7002, title: "lower", state: "MERGED", checks: pendingCI()}
	upper := prSpec{repo: backendRepo, number: 7003, title: "upper", checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{lowerOpen, upper}),
		chunkPayload([]prSpec{lowerMerged, upper}),
		chunkPayload([]prSpec{upper}), // poll3: merged PR is not refetched
	)
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"      - url: " + backend7003 + "\n        stack: 2\n"
	st, now, poller, logPath := newEventEnv(t, responses, configYAML, trackingYAML)

	// Poll 1: both PRs first-seen OPEN — pr_added each, in tracking
	// order (B4); became_stack_blocked seeds silently.
	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")
	entry, _ := snapshotOf(t, st, backend7003)
	if entry.StackBlockedBy != 7002 {
		t.Fatalf("poll1 upper stack_blocked_by = %d, want persisted blocker 7002", entry.StackBlockedBy)
	}

	// Poll 2: lower merges. Events are in tracking order: the lower
	// PR's pr_merged first, then its status_changed (B6: ci_pending
	// -> merged for the lower PR), then the upper PR's
	// stack_unblocked (evaluated after all snapshots recomputed
	// for this poll; the upper PR's own status stays ci_pending).
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_merged", "status_changed", "stack_unblocked")
	if res.Events[0].Context.PRURL != backend7002 || res.Events[2].Context.PRURL != backend7003 {
		t.Fatalf("event URLs = %q / %q, want lower then upper", res.Events[0].Context.PRURL, res.Events[2].Context.PRURL)
	}
	if got := res.Events[2].DedupKey; got != "head7003:7002" {
		t.Fatalf("stack_unblocked key = %q, want head7003:7002", got)
	}
	if res.Events[2].Context.BlockedBy != 7002 {
		t.Fatalf("stack_unblocked blocked_by = %d, want removed blocker 7002", res.Events[2].Context.BlockedBy)
	}
	entry, _ = snapshotOf(t, st, backend7003)
	if entry.StackBlockedBy != 0 {
		t.Fatalf("poll2 upper stack_blocked_by = %d, want 0 after unblock", entry.StackBlockedBy)
	}
	if got := entry.EventValues["stack_unblocked"]; got != (store.EventValue{Observed: "head7003:7002", Fired: "head7003:7002"}) {
		t.Fatalf("poll2 upper event_values[stack_unblocked] = %+v, want head7003:7002 persisted", got)
	}

	// Poll 3: unchanged upper snapshot, merged lower not refetched.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll3 result = %+v, want Fetched=1 (upper only)", res)
	}
	wantPollEvents(t, res)
	if invs := readInvocations(t, logPath); len(invs) != 3 {
		t.Fatalf("invocations = %d, want 3 (merged PR never refetched)", len(invs))
	}
}

func TestPollStackUnblockedByUntrackingBlocker(t *testing.T) {
	lower := prSpec{repo: backendRepo, number: 7002, title: "lower", checks: pendingCI()}
	upper := prSpec{repo: backendRepo, number: 7003, title: "upper", checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{lower, upper}),
		chunkPayload([]prSpec{upper}), // poll2: lower untracked, never fetched
	)
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingBoth := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"      - url: " + backend7003 + "\n        stack: 2\n"
	st, now, poller, _ := newEventEnv(t, responses, configYAML, trackingBoth)

	// Poll 1: both PRs first-seen OPEN — pr_added each (B4).
	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")
	if entry, _ := snapshotOf(t, st, backend7003); entry.StackBlockedBy != 7002 {
		t.Fatalf("poll1 upper stack_blocked_by = %d, want 7002", entry.StackBlockedBy)
	}

	// Untrack the blocker (upper renumbered to stack 1, as core
	// untrack would). Current tracking alone can no longer show the
	// upper PR was blocked last poll — the persisted stack_blocked_by
	// from poll1 is what makes this poll fire stack_unblocked.
	trackingUpperOnly := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: " + backend7003 + "\n        stack: 1\n"
	if err := os.WriteFile(st.TrackingPath(), []byte(trackingUpperOnly), 0o644); err != nil {
		t.Fatalf("rewrite tracking.yaml: %v", err)
	}
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if res.Pruned != 1 {
		t.Fatalf("poll2 pruned = %d, want 1 (untracked lower GC'd)", res.Pruned)
	}
	wantPollEvents(t, res, "stack_unblocked")
	if got := res.Events[0].DedupKey; got != "head7003:7002" {
		t.Fatalf("stack_unblocked key = %q, want head7003:7002", got)
	}
	if entry, _ := snapshotOf(t, st, backend7003); entry.StackBlockedBy != 0 {
		t.Fatalf("poll2 upper stack_blocked_by = %d, want 0", entry.StackBlockedBy)
	}
}

func TestPollTeamAskedResetUsesFlagTimestamp(t *testing.T) {
	spec := prSpec{
		repo: backendRepo, number: 7002, title: "w",
		checks:   pendingCI(),
		requests: []requestSpec{{kind: "User", login: "alice"}},
	}
	responses := writeScenario(t,
		chunkPayload([]prSpec{spec}),
		chunkPayload([]prSpec{spec}),
		chunkPayload([]prSpec{spec}),
	)
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n" +
		"reminder:\n  timeout_hours: 48\n  repeat_hours: 24\n"
	trackingV1 := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n        self_reviewed_at: 2026-12-11T11:00:00Z\n"
	st, now, poller, _ := newEventEnv(t, responses, configYAML, trackingV1)

	// Poll 1 (12:00): clock starts at 12:00; first-seen OPEN fires
	// pr_added only (B4).
	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")
	entry, _ := snapshotOf(t, st, backend7002)
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	if entry.WaitingSince == nil || !entry.WaitingSince.Equal(start) {
		t.Fatalf("poll1 waiting_since = %v, want %v", entry.WaitingSince, start)
	}

	// Owner marks team-asked at 12:30, between polls.
	trackingV2 := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n        self_reviewed_at: 2026-12-11T11:00:00Z\n" +
		"        team_asked_at: 2026-12-11T12:30:00Z\n"
	if err := os.WriteFile(st.TrackingPath(), []byte(trackingV2), 0o644); err != nil {
		t.Fatalf("rewrite tracking.yaml: %v", err)
	}

	// Poll 2 (13:00): fresh mark (after last successful poll 12:00,
	// after waiting_since) resets the clock to the *flag* moment.
	// B6: the mark is also poll-detected as a team_asked event
	// whose value is the flag timestamp.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "team_asked", "all_team_asked")
	if got := res.Events[0].DedupKey; got != "2026-12-11T12:30:00Z" {
		t.Fatalf("team_asked key = %q, want flag timestamp", got)
	}
	entry, _ = snapshotOf(t, st, backend7002)
	askedAt := time.Date(2026, 12, 11, 12, 30, 0, 0, time.UTC)
	if entry.WaitingSince == nil || !entry.WaitingSince.Equal(askedAt) {
		t.Fatalf("poll2 waiting_since = %v, want reset to team_asked_at %v", entry.WaitingSince, askedAt)
	}

	// Poll 3 (14:00): the same mark is not fresh any more
	// (LastPollAt advanced to 13:00) — no second reset.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res)
	entry, _ = snapshotOf(t, st, backend7002)
	if entry.WaitingSince == nil || !entry.WaitingSince.Equal(askedAt) {
		t.Fatalf("poll3 waiting_since = %v, want unchanged %v", entry.WaitingSince, askedAt)
	}
}
