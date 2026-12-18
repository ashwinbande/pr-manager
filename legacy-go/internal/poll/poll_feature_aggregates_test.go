package poll_test

import (
	"os"
	"pr-manager/internal/store"
	"reflect"
	"testing"
	"time"
)

// C1: feature aggregate state is garbage-collected each poll to
// current tracking names: removed features are pruned, a renamed
// feature's old name is pruned and its new name is seeded by C2
// detection, and archived features — still in tracking — are kept
// with their bools untouched (C2 skips archived detection). For a
// kept, non-archived feature the poll now also runs C2 detection:
// the seeded bools below are overwritten with the current values
// (all false for a pending-CI open PR) and the remaining seven
// section 5.3 bools are stored.
func TestPollOnceFeatureStateCarryAndGC(t *testing.T) {
	aggregates := map[string]bool{
		"all_ci_passed":     true,
		"feature_completed": false,
	}

	seedFeatures := func(t *testing.T, st *store.Store, features map[string]store.StateFeature) {
		t.Helper()
		state := mustState(t, st)
		state.Features = features
		if err := st.SaveState(state); err != nil {
			t.Fatalf("seed feature state: %v", err)
		}
	}
	assertAggregates := func(t *testing.T, st *store.Store, name string, want map[string]bool) {
		t.Helper()
		feat, ok := mustState(t, st).Features[name]
		if !ok {
			t.Fatalf("state missing feature %q (have %v)", name, mustState(t, st).Features)
		}
		if len(feat.Aggregates) != len(want) {
			t.Errorf("feature %q aggregates = %v, want %v", name, feat.Aggregates, want)
		}
		for event, wantValue := range want {
			if gotValue, present := feat.Aggregates[event]; !present || gotValue != wantValue {
				t.Errorf("feature %q aggregates[%q] = %v (present %v), want %v", name, event, gotValue, present, wantValue)
			}
		}
	}
	writeTrackingRaw := func(t *testing.T, st *store.Store, content string) {
		t.Helper()
		if err := os.WriteFile(st.TrackingPath(), []byte(content), 0o644); err != nil {
			t.Fatalf("write tracking.yaml: %v", err)
		}
	}

	allFalse := map[string]bool{
		"all_ci_passed": false, "all_approved": false, "all_ready_to_merge": false,
		"all_self_reviewed": false, "all_team_asked": false, "feature_completed": false,
		"any_ci_failed": false, "any_changes_requested": false, "any_conflict": false,
	}

	t.Run("kept feature bools updated by C2 detection", func(t *testing.T) {
		responses := writeScenario(t,
			chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedFeatures(t, st, map[string]store.StateFeature{
			"Feature": {Aggregates: aggregates},
		})

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 1 {
			t.Fatalf("poll result = %+v, want Fetched=1 success", res)
		}
		// Detection ran (PR entry written); C2 overwrites the
		// seeded bools with current values (all false here: the
		// fetched PR has pending CI) and stores the other seven.
		if _, ok := mustState(t, st).PRs[backend7002]; !ok {
			t.Fatalf("state missing fetched PR %s", backend7002)
		}
		assertAggregates(t, st, "Feature", allFalse)
	})

	t.Run("removed feature pruned next poll", func(t *testing.T) {
		responses := writeScenario(t)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedFeatures(t, st, map[string]store.StateFeature{
			"Feature": {Aggregates: aggregates},
			"Gone":    {Aggregates: aggregates},
		})
		writeTracking(t, st) // only "Feature", no PRs: no fetch this poll

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 0 {
			t.Fatalf("poll result = %+v, want Fetched=0 success", res)
		}
		if _, ok := mustState(t, st).Features["Gone"]; ok {
			t.Errorf("removed feature state kept: %v", mustState(t, st).Features)
		}
		// Feature tracks no PRs this poll: empty universes seed
		// all-false bools (C2), overwriting the seeded pair.
		assertAggregates(t, st, "Feature", allFalse)
	})

	t.Run("renamed feature: old pruned, new seeded by C2", func(t *testing.T) {
		responses := writeScenario(t,
			chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedFeatures(t, st, map[string]store.StateFeature{
			"Feature": {Aggregates: aggregates},
		})
		writeTrackingRaw(t, st, "tracking_version: 1\nfeatures:\n  - name: Renamed\n    prs:\n      - url: "+backend7002+"\n        stack: 1\n")

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 1 {
			t.Fatalf("poll result = %+v, want Fetched=1 success", res)
		}
		got := mustState(t, st).Features
		if _, ok := got["Feature"]; ok {
			t.Errorf("renamed feature's old name kept: %v", got)
		}
		// The new name seeds silently from the fetched pending PR:
		// all nine bools present and false, nothing fired.
		assertAggregates(t, st, "Renamed", allFalse)
		if len(got) != 1 {
			t.Errorf("features after rename poll = %v, want only Renamed", got)
		}
	})

	t.Run("archived feature kept", func(t *testing.T) {
		responses := writeScenario(t)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedFeatures(t, st, map[string]store.StateFeature{
			"Feature": {Aggregates: aggregates},
		})
		writeTrackingRaw(t, st, "tracking_version: 1\nfeatures:\n  - name: Feature\n    archived: true\n    prs: []\n")

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 0 {
			t.Fatalf("poll result = %+v, want Fetched=0 success", res)
		}
		assertAggregates(t, st, "Feature", aggregates)
	})
}

// C2 poll-integration tests (SPEC-HOOKS-V2 section 5.3): feature
// aggregate events fire on the false->true flip after all PR events
// of the poll, partial-fetch polls suppress (bools untouched),
// archived features skip detection (D19 interim; C4 owns the
// fetch-stop), and a tracking-caused flip fires (D22).

func greenSpec(number int, repo string) prSpec {
	return prSpec{repo: repo, number: number, checks: []checkSpec{
		{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T15:30:00Z"},
	}}
}

func pendingSpecN(number int, repo string) prSpec {
	return prSpec{repo: repo, number: number, checks: pendingCI()}
}

func featureAggregates(t *testing.T, st *store.Store, name string) map[string]bool {
	t.Helper()
	feat, ok := mustState(t, st).Features[name]
	if !ok {
		t.Fatalf("state missing feature %q (have %v)", name, mustState(t, st).Features)
	}
	return feat.Aggregates
}

func TestPollAllCIPassedFiresOnLastGreenAfterPREvents(t *testing.T) {
	responses := writeScenario(t,
		// Poll 1: all pending — seeds silently.
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo), pendingSpecN(7003, backendRepo), pendingSpecN(7004, backendRepo)}),
		// Poll 2: two green, one pending.
		chunkPayload([]prSpec{greenSpec(7002, backendRepo), greenSpec(7003, backendRepo), pendingSpecN(7004, backendRepo)}),
		// Poll 3: last one green.
		chunkPayload([]prSpec{greenSpec(7002, backendRepo), greenSpec(7003, backendRepo), greenSpec(7004, backendRepo)}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002, backend7003, backend7004)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added", "pr_added")
	if agg := featureAggregates(t, st, "Feature"); agg["all_ci_passed"] {
		t.Fatalf("poll1 all_ci_passed seeded true, want false (%v)", agg)
	}

	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "ci_passed", "status_changed", "ci_passed", "status_changed")
	if agg := featureAggregates(t, st, "Feature"); agg["all_ci_passed"] {
		t.Fatalf("poll2 all_ci_passed = true with one pending, want false")
	}

	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	// PR events first (ci_passed + status_changed for 7004), then
	// the feature event.
	wantPollEvents(t, res, "ci_passed", "status_changed", "all_ci_passed")
	feat := res.Events[len(res.Events)-1]
	ctx := feat.Context
	if ctx.Feature != "Feature" || ctx.PRURL != "" || ctx.Status != "" {
		t.Errorf("feature context = %+v, want Feature with empty PRURL/status", ctx)
	}
	if ctx.FeaturePRCount != 3 || ctx.FeatureOpenCount != 3 || ctx.FeatureMergedCount != 0 {
		t.Errorf("counts = pr %d open %d merged %d, want 3/3/0", ctx.FeaturePRCount, ctx.FeatureOpenCount, ctx.FeatureMergedCount)
	}
	if !reflect.DeepEqual(ctx.Prs, []string{backend7002, backend7003, backend7004}) {
		t.Errorf("Prs = %v, want universe A in tracking order", ctx.Prs)
	}
	if feat.Runs == nil {
		t.Error("feature event Runs = nil, want snapshot (non-nil)")
	}
	if agg := featureAggregates(t, st, "Feature"); !agg["all_ci_passed"] {
		t.Fatalf("poll3 persisted all_ci_passed = false, want true (%v)", agg)
	}
}

func TestPollFeatureSuppressedOnPartialFetch(t *testing.T) {
	responses := writeScenario(t,
		// Poll 1 (seed): backend 001, frontend 002, both pending.
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo)}),
		chunkPayload([]prSpec{pendingSpecN(8001, frontendRepo)}),
		// Poll 2: backend 003 (fails CI), frontend 004 (fetch fails).
		chunkPayload([]prSpec{failedSpec(7002)}),
		chunkPayload([]prSpec{pendingSpecN(8001, frontendRepo)}),
		// Poll 3: backend 005, frontend 006, both succeed.
		chunkPayload([]prSpec{failedSpec(7002)}),
		chunkPayload([]prSpec{pendingSpecN(8001, frontendRepo)}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002, frontend8001)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")

	if err := os.Setenv("FAKEGH_FAIL_ON", "4"); err != nil {
		t.Fatalf("set FAKEGH_FAIL_ON: %v", err)
	}
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if err := os.Unsetenv("FAKEGH_FAIL_ON"); err != nil {
		t.Fatalf("unset FAKEGH_FAIL_ON: %v", err)
	}
	if res.OK() || res.Fetched != 1 {
		t.Fatalf("poll2 result = %+v, want partial failure Fetched=1", res)
	}
	// The backend failure is a PR event; the aggregate must NOT
	// flip while the frontend PR (prior OPEN) was not fetched.
	wantPollEvents(t, res, "ci_failed", "status_changed")
	if agg := featureAggregates(t, st, "Feature"); agg["any_ci_failed"] {
		t.Fatalf("poll2 any_ci_failed = true under suppression, want untouched false (%v)", agg)
	}
	if agg := featureAggregates(t, st, "Feature"); agg["all_ci_passed"] {
		t.Fatalf("poll2 all_ci_passed = true under suppression, want false (%v)", agg)
	}

	// Poll 3 fetches both: any_ci_failed now flips and fires,
	// after the (empty) PR events of this poll.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() {
		t.Fatalf("poll3 result = %+v, want success", res)
	}
	wantPollEvents(t, res, "any_ci_failed")
	if agg := featureAggregates(t, st, "Feature"); !agg["any_ci_failed"] {
		t.Fatalf("poll3 any_ci_failed persisted false, want true (%v)", agg)
	}
}

func TestPollArchivedFeatureSkipsDetection(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{greenSpec(7002, backendRepo)}),
	)
	st, _, poller, _ := newEnv(t, responses, backend7002)
	archived := "tracking_version: 1\nfeatures:\n  - name: Feature\n    archived: true\n    prs:\n      - url: " + backend7002 + "\n        stack: 1\n"
	if err := os.WriteFile(st.TrackingPath(), []byte(archived), 0o644); err != nil {
		t.Fatalf("write archived tracking: %v", err)
	}
	// Seed stored bools that detection would overwrite if it ran.
	state := mustState(t, st)
	state.Features = map[string]store.StateFeature{
		"Feature": {Aggregates: map[string]bool{"all_ci_passed": true, "any_ci_failed": true}},
	}
	if err := st.SaveState(state); err != nil {
		t.Fatalf("seed feature state: %v", err)
	}

	res := mustPoll(t, &poller)
	for _, ev := range res.Events {
		if ev.Context.PRURL == "" && ev.Context.Feature == "Feature" {
			t.Fatalf("archived feature produced feature event %q, want detection skipped (%+v)", ev.Name, res.Events)
		}
	}
	agg := featureAggregates(t, st, "Feature")
	if len(agg) != 2 || !agg["all_ci_passed"] || !agg["any_ci_failed"] {
		t.Fatalf("archived aggregates = %v, want untouched seeded bools", agg)
	}
}

func TestPollUntrackRedPRFlipsAllCIPassed(t *testing.T) {
	// D22 poll-level: poll 1 seeds all_ci_passed=false (one green,
	// one failed tracked). Poll 2 untracks the failed PR: the
	// remaining green PR flips all_ci_passed with no PR transition.
	responses := writeScenario(t,
		chunkPayload([]prSpec{greenSpec(7002, backendRepo), failedSpec(7003)}),
		chunkPayload([]prSpec{greenSpec(7002, backendRepo)}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002, backend7003)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")
	if agg := featureAggregates(t, st, "Feature"); agg["all_ci_passed"] {
		t.Fatalf("poll1 all_ci_passed seeded true, want false (%v)", agg)
	}

	writeTracking(t, st, backend7002)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	// No PR events this poll (same head, same checks): the feature
	// event is the only one, fired by the tracking-caused flip.
	wantPollEvents(t, res, "all_ci_passed")
	if agg := featureAggregates(t, st, "Feature"); !agg["all_ci_passed"] {
		t.Fatalf("poll2 all_ci_passed persisted false, want true (%v)", agg)
	}
	if ctx := res.Events[0].Context; ctx.FeaturePRCount != 1 || ctx.FeatureOpenCount != 1 || len(ctx.Prs) != 1 {
		t.Errorf("untrack flip context = %+v, want counts 1/1 and Prs [7002]", ctx)
	}
}
