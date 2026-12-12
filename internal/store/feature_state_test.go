package store

import (
	"strings"
	"testing"
)

// C1: per-feature aggregates round-trip through state.yaml — true and
// false bools both kept, and a present-but-empty feature stays present
// (absent entry is what makes C2 seed, D15).
func TestStateFeaturesRoundTrip(t *testing.T) {
	s := newTestStore(t)
	st := &State{
		StateVersion: 1,
		Features: map[string]StateFeature{
			"Entity resolution": {
				Aggregates: map[string]bool{
					"all_ci_passed":      true,
					"feature_completed":  false,
					"any_new_event_name": true,
				},
			},
			"Empty feature": {},
		},
	}
	if err := s.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	raw := readTestFile(t, s.StatePath())
	for _, want := range []string{"features:", "aggregates:", "feature_completed: false"} {
		if !strings.Contains(raw, want) {
			t.Errorf("saved state missing %q:\n%s", want, raw)
		}
	}

	got, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	feat, ok := got.Features["Entity resolution"]
	if !ok {
		t.Fatalf("state missing feature entry: %v", got.Features)
	}
	want := map[string]bool{
		"all_ci_passed":      true,
		"feature_completed":  false,
		"any_new_event_name": true,
	}
	if len(feat.Aggregates) != len(want) {
		t.Errorf("aggregates = %v, want %v", feat.Aggregates, want)
	}
	for event, wantValue := range want {
		if gotValue, present := feat.Aggregates[event]; !present || gotValue != wantValue {
			t.Errorf("aggregates[%q] = %v (present %v), want %v", event, gotValue, present, wantValue)
		}
	}
	empty, ok := got.Features["Empty feature"]
	if !ok {
		t.Errorf("empty feature entry missing after round-trip: %v", got.Features)
	} else if len(empty.Aggregates) != 0 {
		t.Errorf("empty feature aggregates = %v, want none", empty.Aggregates)
	}
}

// C1 upgrade: a legacy state.yaml with no features key decodes with a
// nil Features map (poll must cope; C2 seeds per feature).
func TestLegacyStateWithoutFeaturesDecodesNil(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.StatePath(), `state_version: 1
generated_at: 2026-12-11T12:00:00Z
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      state: OPEN
    unresolved_epoch: 1
    fired:
      ci_failed: "head7002:failed"
`)
	st, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState(legacy): %v", err)
	}
	if st.Features != nil {
		t.Errorf("legacy Features = %v, want nil (no features key in file)", st.Features)
	}
}

// C1 schema: features keys dynamic (feature names), aggregates keys
// dynamic (event names) with bool leaves; unknown keys inside a
// feature entry, or nested values under an aggregate, are reported.
func TestStateSchemaFeatures(t *testing.T) {
	clean := parseDoc(t, `state_version: 1
features:
  Entity resolution:
    aggregates:
      all_ci_passed: true
      feature_completed: false
      any_new_event: true
  Empty feature: {}
`)
	if got := FindUnknownKeys(clean, StateSchema); len(got) != 0 {
		t.Errorf("clean features state reported unknown keys: %v", got)
	}

	dirty := parseDoc(t, `state_version: 1
features:
  Entity resolution:
    aggregate:
      all_ci_passed: true
    aggregates:
      all_ci_passed:
        nested: true
`)
	got := unknownPaths(FindUnknownKeys(dirty, StateSchema))
	for _, want := range []string{
		"features.Entity resolution.aggregate",
		"features.Entity resolution.aggregates.all_ci_passed.nested",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("unknown keys %v missing %q", got, want)
		}
	}
	for _, unwanted := range []string{
		"features",
		"features.Entity resolution",
		"features.Entity resolution.aggregates",
		"features.Entity resolution.aggregates.all_ci_passed",
	} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("known key %q wrongly reported unknown (%v)", unwanted, got)
		}
	}
}
