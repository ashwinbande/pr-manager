package poll_test

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/store"
)

// C4 poll-integration tests (SPEC-HOOKS-V2 D19): archived features
// suppress everything and stop fetching; the first poll after
// unarchive treats each PR as a first observation (D15 seed, fresh
// fetch, interim changes never fire) and reseeds aggregates.
//
// pr show staleness (documented D19 limitation, no code change):
// an archived PR's snapshot is retained stale while generated_at
// keeps advancing on successful archived polls, so `pr show` on an
// archived PR may display pre-archive status.

func writeTrackingArchived(t *testing.T, st *store.Store, archived bool, urls ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("tracking_version: 1\nfeatures:\n  - name: Feature\n")
	if archived {
		b.WriteString("    archived: true\n")
	}
	if len(urls) > 0 {
		b.WriteString("    prs:\n")
		for i, u := range urls {
			b.WriteString("      - url: " + u + "\n")
			if i == 0 {
				b.WriteString("        stack: 1\n")
			} else {
				b.WriteString("        stack: 2\n")
			}
		}
	}
	if err := os.WriteFile(st.TrackingPath(), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write tracking.yaml: %v", err)
	}
}

func cloneEventValues(in map[string]store.EventValue) map[string]store.EventValue {
	if in == nil {
		return nil
	}
	out := make(map[string]store.EventValue, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestPollArchivedFeatureNotFetchedNoEventsStateUntouched(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo)}),
		chunkPayload([]prSpec{pendingSpecN(8001, frontendRepo)}),
		// Queued would-be transitions (CI failure): archived polls
		// must consume neither payload.
		chunkPayload([]prSpec{failedSpec(7002)}),
		chunkPayload([]prSpec{failedSpec(8001)}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002, frontend8001)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")
	if invs := readInvocations(t, logPath); len(invs) != 2 {
		t.Fatalf("poll1 invocations = %d, want 2 (one per repo)", len(invs))
	}

	// Seed waiting-clock/epoch state detection would normally own,
	// then capture the full pre-archive detection state.
	state := mustState(t, st)
	waiting := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	reminded := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	entry := state.PRs[backend7002]
	entry.WaitingSince = &waiting
	entry.LastRemindedAt = &reminded
	entry.UnresolvedEpoch = 5
	state.PRs[backend7002] = entry
	if err := st.SaveState(state); err != nil {
		t.Fatalf("seed lifecycle state: %v", err)
	}
	before := mustState(t, st)
	beforeEV7002 := cloneEventValues(before.PRs[backend7002].EventValues)
	beforeEV8001 := cloneEventValues(before.PRs[frontend8001].EventValues)
	beforeAgg := featureAggregates(t, st, "Feature")

	writeTrackingArchived(t, st, true, backend7002, frontend8001)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("archived poll result = %+v, want success Fetched=0 (both repos only-archived)", res)
	}
	wantPollEvents(t, res)
	if invs := readInvocations(t, logPath); len(invs) != 2 {
		t.Fatalf("invocations after archived poll = %d, want 2 (no fetch while archived)", len(invs))
	}
	after := mustState(t, st)
	for url, beforeEV := range map[string]map[string]store.EventValue{backend7002: beforeEV7002, frontend8001: beforeEV8001} {
		got := after.PRs[url]
		if !reflect.DeepEqual(got.EventValues, beforeEV) {
			t.Errorf("%s EventValues changed while archived:\n got %v\nwant %v", url, got.EventValues, beforeEV)
		}
		if !got.Archived {
			t.Errorf("%s archived stamp = false, want true", url)
		}
		if _, snap := snapshotOf(t, st, url); snap.State != "OPEN" {
			t.Errorf("%s snapshot state = %q, want stale OPEN kept", url, snap.State)
		}
	}
	got7002 := after.PRs[backend7002]
	if got7002.WaitingSince == nil || !got7002.WaitingSince.Equal(waiting) ||
		got7002.LastRemindedAt == nil || !got7002.LastRemindedAt.Equal(reminded) ||
		got7002.UnresolvedEpoch != 5 {
		t.Errorf("archived waiting clock = %v/%v epoch %d, want untouched %v/%v epoch 5",
			got7002.WaitingSince, got7002.LastRemindedAt, got7002.UnresolvedEpoch, waiting, reminded)
	}
	if agg := featureAggregates(t, st, "Feature"); !reflect.DeepEqual(agg, beforeAgg) {
		t.Errorf("archived aggregates = %v, want untouched %v", agg, beforeAgg)
	}
}

func TestPollArchivedMixedRepoFetchesOnlyActiveNumbers(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7003, backendRepo)}),
		chunkPayload([]prSpec{failedSpec(7003)}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7003)
	// ArchivedFeat (backend 7002) + active Feature (backend 7003),
	// same repo: the repo fetches, but only the active number.
	tracking := "tracking_version: 1\nfeatures:\n" +
		"  - name: ArchivedFeat\n    archived: true\n    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"  - name: Feature\n    prs:\n      - url: " + backend7003 + "\n        stack: 1\n"
	if err := os.WriteFile(st.TrackingPath(), []byte(tracking), 0o644); err != nil {
		t.Fatalf("write tracking.yaml: %v", err)
	}

	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll1 result = %+v, want Fetched=1 (active PR only)", res)
	}
	wantPollEvents(t, res, "pr_added")
	if invs := readInvocations(t, logPath); len(invs) != 1 {
		t.Fatalf("poll1 invocations = %d, want 1", len(invs))
	}
	entry := mustState(t, st).PRs[backend7002]
	if !entry.Archived {
		t.Error("never-fetched archived PR archived stamp = false, want true")
	}
	if entry.Snapshot != nil {
		t.Errorf("archived PR snapshot = %#v, want none (never fetched)", entry.Snapshot)
	}

	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll2 result = %+v, want Fetched=1 (active PR only)", res)
	}
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")
	for _, ev := range res.Events {
		if ev.Context.PRURL != "" && ev.Context.PRURL != backend7003 {
			t.Errorf("poll2 event %q for %q, want only active %s (or feature-scope)", ev.Name, ev.Context.PRURL, backend7003)
		}
		if ev.Context.PRURL == backend7002 || ev.Context.Feature == "ArchivedFeat" {
			t.Errorf("poll2 event %q from archived PR/feature: %+v", ev.Name, ev.Context)
		}
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read invocation log: %v", err)
	}
	if strings.Contains(string(raw), "p7002") {
		t.Errorf("invocation log requests archived p7002:\n%s", raw)
	}
}

func TestPollUnarchiveAfterMergeInterimSeedsSilently(t *testing.T) {
	merged := prSpec{repo: backendRepo, number: 7002, title: "done", state: "MERGED", decision: "APPROVED",
		reviews: []reviewSpec{{login: "alice", state: "APPROVED", submitted: "2026-12-11T15:00:00Z"}},
		checks:  []checkSpec{{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T15:30:00Z"}}}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo)}),
		chunkPayload([]prSpec{merged}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")
	if agg := featureAggregates(t, st, "Feature"); agg["feature_completed"] {
		t.Fatalf("poll1 feature_completed seeded true, want false (%v)", agg)
	}

	// Archived poll: the merged payload is next in the scenario
	// but must not be fetched or detected.
	writeTrackingArchived(t, st, true, backend7002)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("archived poll result = %+v, want Fetched=0", res)
	}
	wantPollEvents(t, res)
	if _, snap := snapshotOf(t, st, backend7002); snap.State != "OPEN" {
		t.Fatalf("archived snapshot state = %q, want stale OPEN", snap.State)
	}

	// Unarchive poll: fresh fetch sees MERGED, but interim changes
	// never fire — seeded silently, aggregates reseeded.
	writeTrackingArchived(t, st, false, backend7002)
	*now = now.Add(48 * time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("unarchive poll result = %+v, want Fetched=1", res)
	}
	wantPollEvents(t, res)
	entry, snap := snapshotOf(t, st, backend7002)
	if snap.State != "MERGED" {
		t.Fatalf("unarchive snapshot state = %q, want fresh MERGED", snap.State)
	}
	if entry.Archived {
		t.Error("unarchived PR archived stamp = true, want false")
	}
	if ev := entry.EventValues["pr_merged"]; ev != (store.EventValue{Observed: "terminal", Fired: "terminal"}) {
		t.Errorf("unarchive pr_merged event value = %+v, want seeded terminal", ev)
	}
	if agg := featureAggregates(t, st, "Feature"); !agg["feature_completed"] {
		t.Errorf("unarchive aggregates feature_completed = false, want reseeded true (%v)", agg)
	}

	// Terminal now: never refetched, nothing fires later either.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("post-unarchive poll result = %+v, want Fetched=0", res)
	}
	wantPollEvents(t, res)
	if invs := readInvocations(t, logPath); len(invs) != 2 {
		t.Fatalf("invocations = %d, want 2 (seed + unarchive fetch only)", len(invs))
	}
}

func TestPollUnarchiveOpenWaitingClockFreshAndSubsequentTransitionFires(t *testing.T) {
	pendingReq := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI(),
		requests: []requestSpec{{kind: "User", login: "alice"}}}
	failedReq := prSpec{repo: backendRepo, number: 7002, title: "w", checks: failedCI,
		requests: []requestSpec{{kind: "User", login: "alice"}}}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingReq}),
		chunkPayload([]prSpec{pendingReq}),
		chunkPayload([]prSpec{failedReq}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002)
	poll1Now := *now

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")

	// Seed an old waiting clock + epoch, as pre-archive polls
	// would have left them.
	state := mustState(t, st)
	entry := state.PRs[backend7002]
	waiting := poll1Now.Add(-100 * time.Hour)
	reminded := poll1Now.Add(-99 * time.Hour)
	entry.WaitingSince = &waiting
	entry.LastRemindedAt = &reminded
	entry.UnresolvedEpoch = 3
	state.PRs[backend7002] = entry
	if err := st.SaveState(state); err != nil {
		t.Fatalf("seed lifecycle state: %v", err)
	}
	beforeEV := cloneEventValues(entry.EventValues)

	// Archive, and mark self/team flags during the archive
	// (team_asked_at during archive is >timeout old by unarchive).
	teamAsked := poll1Now.Add(10 * time.Hour)
	selfReviewed := poll1Now.Add(time.Hour)
	trackingWithFlags := func(archived bool) string {
		archLine := ""
		if archived {
			archLine = "    archived: true\n"
		}
		return "tracking_version: 1\nfeatures:\n  - name: Feature\n" + archLine +
			"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
			"        self_reviewed_at: " + selfReviewed.Format(time.RFC3339) + "\n" +
			"        team_asked_at: " + teamAsked.Format(time.RFC3339) + "\n"
	}
	if err := os.WriteFile(st.TrackingPath(), []byte(trackingWithFlags(true)), 0o644); err != nil {
		t.Fatalf("write archived tracking: %v", err)
	}
	*now = poll1Now.Add(24 * time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("archived poll result = %+v, want Fetched=0", res)
	}
	wantPollEvents(t, res)
	got := mustState(t, st).PRs[backend7002]
	if !reflect.DeepEqual(got.EventValues, beforeEV) {
		t.Errorf("archived EventValues changed: got %v want %v", got.EventValues, beforeEV)
	}
	if got.WaitingSince == nil || !got.WaitingSince.Equal(waiting) || got.UnresolvedEpoch != 3 {
		t.Errorf("archived clock = %v epoch %d, want untouched %v epoch 3", got.WaitingSince, got.UnresolvedEpoch, waiting)
	}

	// Unarchive 72h after poll1: fresh fetch, identical snapshot.
	// First-observation treatment, silent cycle (LOW-1): no
	// events at all, pr_added included — everything seeds,
	// in particular no reminder_due from the old clock/team_asked
	// timestamp, and no team_asked/self_reviewed for flags set
	// during the archive.
	if err := os.WriteFile(st.TrackingPath(), []byte(trackingWithFlags(false)), 0o644); err != nil {
		t.Fatalf("write unarchived tracking: %v", err)
	}
	*now = poll1Now.Add(72 * time.Hour)
	unarchiveNow := *now
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("unarchive poll result = %+v, want Fetched=1", res)
	}
	wantPollEvents(t, res)
	got = mustState(t, st).PRs[backend7002]
	if got.WaitingSince == nil || !got.WaitingSince.Equal(unarchiveNow) {
		t.Errorf("unarchive waiting_since = %v, want fresh clock start %v", got.WaitingSince, unarchiveNow)
	}
	if got.LastRemindedAt != nil {
		t.Errorf("unarchive last_reminded_at = %v, want nil (fresh clock)", got.LastRemindedAt)
	}
	if got.UnresolvedEpoch != 0 {
		t.Errorf("unarchive epoch = %d, want reset 0", got.UnresolvedEpoch)
	}
	if got.Archived {
		t.Error("unarchived PR archived stamp = true, want false")
	}

	// Subsequent real transition fires normally, clock preserved.
	*now = unarchiveNow.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")
	got = mustState(t, st).PRs[backend7002]
	if got.WaitingSince == nil || !got.WaitingSince.Equal(unarchiveNow) {
		t.Errorf("post-unarchive waiting_since = %v, want preserved %v", got.WaitingSince, unarchiveNow)
	}
}

func TestPollArchivedFromStartThenUnarchiveSeedsAggregates(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{greenSpec(7002, backendRepo)}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002)
	writeTrackingArchived(t, st, true, backend7002)
	state := mustState(t, st)
	state.Features = map[string]store.StateFeature{
		"Feature": {Aggregates: map[string]bool{"all_ci_passed": true, "any_ci_failed": true}},
	}
	if err := st.SaveState(state); err != nil {
		t.Fatalf("seed feature state: %v", err)
	}

	// Archived-from-start poll: no fetch (repo only-archived),
	// seeded aggregates untouched, stamp-only PR entry created.
	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("archived poll result = %+v, want Fetched=0 success", res)
	}
	wantPollEvents(t, res)
	if invs := readInvocations(t, logPath); len(invs) != 0 {
		t.Fatalf("invocations = %d, want 0 while archived", len(invs))
	}
	if agg := featureAggregates(t, st, "Feature"); len(agg) != 2 || !agg["all_ci_passed"] || !agg["any_ci_failed"] {
		t.Fatalf("archived aggregates = %v, want untouched seeded bools", agg)
	}
	if entry := mustState(t, st).PRs[backend7002]; !entry.Archived {
		t.Errorf("archived-from-start stamp = %+v, want Archived=true entry", entry)
	}

	// Unarchive: first fetch. Aggregates cleared before detection
	// so all_ci_passed reseeds silently (true, no feature event).
	// No PR events either (LOW-1): the stamp-only entry makes
	// this an unarchive poll, so even pr_added seeds silently.
	writeTrackingArchived(t, st, false, backend7002)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("unarchive poll result = %+v, want Fetched=1", res)
	}
	wantPollEvents(t, res)
	agg := featureAggregates(t, st, "Feature")
	if len(agg) != 9 || !agg["all_ci_passed"] || agg["any_ci_failed"] {
		t.Fatalf("unarchive aggregates = %v, want 9 reseeded bools with all_ci_passed=true any_ci_failed=false", agg)
	}
	if entry := mustState(t, st).PRs[backend7002]; entry.Archived {
		t.Error("unarchived stamp = true, want false")
	}
}

func mergedSpecC4(number int, repo string) prSpec {
	return prSpec{repo: repo, number: number, title: "done", state: "MERGED", decision: "APPROVED",
		reviews: []reviewSpec{{login: "alice", state: "APPROVED", submitted: "2026-12-11T15:00:00Z"}},
		checks:  []checkSpec{{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T15:30:00Z"}}}
}

// HIGH-1 regression: an unarchive poll whose fetch fails must not
// erase the reseed signal. The stamp stays true (prior snapshot
// OPEN, not fetched), so the retry poll still treats the PR as a
// first observation and interim changes (merge) never fire.
func TestPollUnarchiveFetchFailureRetainsStampAndReseedsOnRetry(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo)}), // 001 poll1
		chunkPayload([]prSpec{mergedSpecC4(7002, backendRepo)}), // 002 placeholder: invocation 2 fails, never served
		chunkPayload([]prSpec{mergedSpecC4(7002, backendRepo)}), // 003 retry
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")
	beforeEV := cloneEventValues(mustState(t, st).PRs[backend7002].EventValues)

	writeTrackingArchived(t, st, true, backend7002)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("archived poll result = %+v, want Fetched=0", res)
	}
	wantPollEvents(t, res)
	if entry := mustState(t, st).PRs[backend7002]; !entry.Archived {
		t.Fatal("archived poll stamp = false, want true")
	}

	// Unarchive poll with the fetch injected to fail (invocation 2).
	writeTrackingArchived(t, st, false, backend7002)
	if err := os.Setenv("FAKEGH_FAIL_ON", "2"); err != nil {
		t.Fatalf("set FAKEGH_FAIL_ON: %v", err)
	}
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if err := os.Unsetenv("FAKEGH_FAIL_ON"); err != nil {
		t.Fatalf("unset FAKEGH_FAIL_ON: %v", err)
	}
	if res.OK() || res.Fetched != 0 {
		t.Fatalf("failed unarchive poll result = %+v, want failure Fetched=0", res)
	}
	if _, ok := res.Failures[backendRepo]; !ok {
		t.Fatalf("failed unarchive poll Failures = %v, want backend failure", res.Failures)
	}
	wantPollEvents(t, res)
	entry := mustState(t, st).PRs[backend7002]
	if !entry.Archived {
		t.Error("failed unarchive poll stamp = false, want retained true (HIGH-1: retry must re-derive unarchive)")
	}
	if !reflect.DeepEqual(entry.EventValues, beforeEV) {
		t.Errorf("failed unarchive poll EventValues changed: got %v want pre-archive %v", entry.EventValues, beforeEV)
	}
	if _, snap := snapshotOf(t, st, backend7002); snap.State != "OPEN" {
		t.Errorf("failed unarchive poll snapshot state = %q, want stale OPEN", snap.State)
	}

	// Retry poll succeeds: still an unarchive reseed — the interim
	// merge seeds silently, nothing fires, aggregates reseed.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("retry poll result = %+v, want Fetched=1 success", res)
	}
	wantPollEvents(t, res)
	entry, snap := snapshotOf(t, st, backend7002)
	if snap.State != "MERGED" {
		t.Fatalf("retry snapshot state = %q, want fresh MERGED", snap.State)
	}
	if entry.Archived {
		t.Error("retry poll stamp = true, want settled false (fetched this poll)")
	}
	if ev := entry.EventValues["pr_merged"]; ev != (store.EventValue{Observed: "terminal", Fired: "terminal"}) {
		t.Errorf("retry pr_merged event value = %+v, want seeded terminal", ev)
	}
	if agg := featureAggregates(t, st, "Feature"); !agg["feature_completed"] {
		t.Errorf("retry aggregates feature_completed = false, want reseeded true (%v)", agg)
	}
	if invs := readInvocations(t, logPath); len(invs) != 3 {
		t.Fatalf("invocations = %d, want 3 (seed + failed + retry)", len(invs))
	}
}

// HIGH-1 partial variant: two repos in one feature; on the
// unarchive poll the backend fetch succeeds (settles its stamp,
// interim merge seeds silently) while the frontend fetch fails
// (stamp retained). The retry poll reseeds only the frontend.
func TestPollUnarchivePartialFetchFailureRetainsFailedRepoStamp(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo)}),  // 001 poll1 backend
		chunkPayload([]prSpec{pendingSpecN(8001, frontendRepo)}), // 002 poll1 frontend
		chunkPayload([]prSpec{mergedSpecC4(7002, backendRepo)}),  // 003 poll3 backend (served)
		chunkPayload([]prSpec{mergedSpecC4(8001, frontendRepo)}), // 004 placeholder: invocation 4 fails
		chunkPayload([]prSpec{mergedSpecC4(8001, frontendRepo)}), // 005 retry frontend
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002, frontend8001)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")
	beforeEVFrontend := cloneEventValues(mustState(t, st).PRs[frontend8001].EventValues)

	writeTrackingArchived(t, st, true, backend7002, frontend8001)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 {
		t.Fatalf("archived poll result = %+v, want Fetched=0", res)
	}
	wantPollEvents(t, res)

	// Unarchive: backend invocation 3 succeeds, frontend
	// invocation 4 is injected to fail.
	writeTrackingArchived(t, st, false, backend7002, frontend8001)
	if err := os.Setenv("FAKEGH_FAIL_ON", "4"); err != nil {
		t.Fatalf("set FAKEGH_FAIL_ON: %v", err)
	}
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if err := os.Unsetenv("FAKEGH_FAIL_ON"); err != nil {
		t.Fatalf("unset FAKEGH_FAIL_ON: %v", err)
	}
	if res.OK() || res.Fetched != 1 {
		t.Fatalf("partial unarchive poll result = %+v, want Fetched=1 (backend only) with failure", res)
	}
	if _, ok := res.Failures[frontendRepo]; !ok {
		t.Fatalf("partial unarchive poll Failures = %v, want frontend failure", res.Failures)
	}
	wantPollEvents(t, res)
	state := mustState(t, st)
	if state.PRs[backend7002].Archived {
		t.Error("backend stamp = true after successful unarchive fetch, want settled false")
	}
	if !state.PRs[frontend8001].Archived {
		t.Error("frontend stamp = false after failed unarchive fetch, want retained true (HIGH-1)")
	}
	if !reflect.DeepEqual(state.PRs[frontend8001].EventValues, beforeEVFrontend) {
		t.Errorf("frontend EventValues changed on failed poll: got %v want pre-archive %v", state.PRs[frontend8001].EventValues, beforeEVFrontend)
	}
	if _, snap := snapshotOf(t, st, backend7002); snap.State != "MERGED" {
		t.Errorf("backend snapshot state = %q, want fresh MERGED (reseeded silently)", snap.State)
	}
	if _, snap := snapshotOf(t, st, frontend8001); snap.State != "OPEN" {
		t.Errorf("frontend snapshot state = %q, want stale OPEN", snap.State)
	}

	// Retry: only the frontend fetches (backend terminal now).
	// Frontend reseeds silently; aggregates seed feature_completed
	// with no feature event.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("retry poll result = %+v, want Fetched=1 (frontend only) success", res)
	}
	wantPollEvents(t, res)
	state = mustState(t, st)
	if state.PRs[frontend8001].Archived {
		t.Error("frontend stamp = true after retry fetch, want settled false")
	}
	if state.PRs[backend7002].Archived {
		t.Error("backend stamp = true after retry, want false")
	}
	if ev := state.PRs[frontend8001].EventValues["pr_merged"]; ev != (store.EventValue{Observed: "terminal", Fired: "terminal"}) {
		t.Errorf("retry frontend pr_merged event value = %+v, want seeded terminal", ev)
	}
	if agg := featureAggregates(t, st, "Feature"); !agg["feature_completed"] {
		t.Errorf("retry aggregates feature_completed = false, want reseeded true (%v)", agg)
	}
	if invs := readInvocations(t, logPath); len(invs) != 5 {
		t.Fatalf("invocations = %d, want 5 (2 seed + backend + failed + retry)", len(invs))
	}
}
