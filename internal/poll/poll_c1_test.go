package poll_test

import (
	"os"
	"testing"

	"pr-manager/internal/store"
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
