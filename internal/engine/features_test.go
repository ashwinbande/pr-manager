package engine

import (
	"reflect"
	"testing"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// C2 aggregate detection tests (SPEC-HOOKS-V2 section 5.3): bool
// flips over universes A (open non-draft) and B (open incl. drafts),
// seed-silently on absent bools (D15), suppression on partial
// fetch, archived skip (D19 interim), and tracking-caused flips
// (D22).

var featTime = time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)

func featSnapshot(state, decision, mergeable string, draft bool) *github.PR {
	return &github.PR{State: state, ReviewDecision: decision, Mergeable: mergeable, IsDraft: draft}
}

func featPR(url string, snap *github.PR, d Derived, fetched bool) FeaturePRInput {
	return FeaturePRInput{URL: url, Snapshot: snap, Derived: d, FetchedThisPoll: fetched}
}

func featPriorAll(value bool) map[string]bool {
	out := map[string]bool{}
	for _, name := range FeatureEvents {
		out[string(name)] = value
	}
	return out
}

func featEventNames(events []Event) []string {
	names := []string{}
	for _, ev := range events {
		names = append(names, string(ev.Name))
	}
	return names
}

func TestDetectFeaturesRowsFire(t *testing.T) {
	open := func(decision, mergeable string, draft bool) *github.PR {
		return featSnapshot("OPEN", decision, mergeable, draft)
	}
	green := Derived{CI: CIGreen}
	pending := Derived{CI: CIPending}

	cases := []struct {
		name  string
		prs   []FeaturePRInput
		prior map[string]bool
		want  []string
	}{
		{
			name: "all_ci_passed on last green transition",
			prs: []FeaturePRInput{
				featPR("u1", open("", "MERGEABLE", false), green, true),
				featPR("u2", open("", "MERGEABLE", false), green, true),
			},
			prior: featPriorAll(false),
			want:  []string{"all_ci_passed"},
		},
		{
			name: "all_approved",
			prs: []FeaturePRInput{
				featPR("u1", open("APPROVED", "MERGEABLE", false), pending, true),
				featPR("u2", open("APPROVED", "MERGEABLE", false), pending, true),
			},
			prior: featPriorAll(false),
			want:  []string{"all_approved"},
		},
		{
			name: "all_ready_to_merge (row-8 condition)",
			prs: []FeaturePRInput{
				featPR("u1", open("APPROVED", "MERGEABLE", false), Derived{CI: CIGreen, Ready: true}, true),
			},
			// all_ci_passed/all_approved already stored true, so
			// only the ready flip fires.
			prior: map[string]bool{"all_ci_passed": true, "all_approved": true, "all_ready_to_merge": false},
			want:  []string{"all_ready_to_merge"},
		},
		{
			name: "all_self_reviewed over B incl drafts",
			prs: []FeaturePRInput{
				{URL: "u1", Snapshot: open("", "MERGEABLE", false), Derived: pending, FetchedThisPoll: true, Tracked: store.TrackedPR{SelfReviewedAt: &featTime}},
				{URL: "u2", Snapshot: open("", "MERGEABLE", true), Derived: pending, FetchedThisPoll: true, Tracked: store.TrackedPR{SelfReviewedAt: &featTime}},
			},
			prior: featPriorAll(false),
			want:  []string{"all_self_reviewed"},
		},
		{
			name: "all_team_asked over B",
			prs: []FeaturePRInput{
				{URL: "u1", Snapshot: open("", "MERGEABLE", false), Derived: pending, FetchedThisPoll: true, Tracked: store.TrackedPR{TeamAskedAt: &featTime}},
			},
			prior: featPriorAll(false),
			want:  []string{"all_team_asked"},
		},
		{
			name: "feature_completed all merged",
			prs: []FeaturePRInput{
				featPR("u1", featSnapshot("MERGED", "APPROVED", "MERGEABLE", false), Derived{}, true),
				featPR("u2", featSnapshot("MERGED", "APPROVED", "MERGEABLE", false), Derived{}, true),
			},
			prior: featPriorAll(false),
			want:  []string{"feature_completed"},
		},
		{
			name: "any_ci_failed over B",
			prs: []FeaturePRInput{
				featPR("u1", open("", "MERGEABLE", false), Derived{CI: CIFailed}, true),
				featPR("u2", open("", "MERGEABLE", false), pending, true),
			},
			prior: featPriorAll(false),
			want:  []string{"any_ci_failed"},
		},
		{
			name: "any_changes_requested effective CR",
			prs: []FeaturePRInput{
				featPR("u1", open("CHANGES_REQUESTED", "MERGEABLE", false), Derived{CI: pending.CI, EffectiveChangesRequested: true}, true),
			},
			prior: featPriorAll(false),
			want:  []string{"any_changes_requested"},
		},
		{
			name: "any_conflict over B incl draft",
			prs: []FeaturePRInput{
				featPR("u1", open("", "MERGEABLE", false), pending, true),
				featPR("u2", open("", "CONFLICTING", true), pending, true),
			},
			prior: featPriorAll(false),
			want:  []string{"any_conflict"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectFeatures(FeatureInput{Name: "F", PRs: tc.prs, PriorAggregates: tc.prior})
			if got.Suppressed {
				t.Fatalf("Suppressed = true, want detection")
			}
			if names := featEventNames(got.Events); !reflect.DeepEqual(names, tc.want) {
				t.Fatalf("events = %v, want %v", names, tc.want)
			}
			for _, name := range tc.want {
				if !got.Aggregates[name] {
					t.Errorf("aggregates[%q] = false after firing, want true (%v)", name, got.Aggregates)
				}
			}
			// Every unsuppressed poll stores all nine bools.
			for _, name := range FeatureEvents {
				if _, ok := got.Aggregates[string(name)]; !ok {
					t.Errorf("aggregates missing %q after unsuppressed poll: %v", name, got.Aggregates)
				}
			}
		})
	}
}

func TestDetectFeaturesSeedsSilently(t *testing.T) {
	// Absent bools seed the current (true) values and fire nothing.
	prs := []FeaturePRInput{
		featPR("u1", featSnapshot("OPEN", "APPROVED", "MERGEABLE", false), Derived{CI: CIGreen, Ready: true}, true),
	}
	got := DetectFeatures(FeatureInput{Name: "F", PRs: prs})
	if len(got.Events) != 0 {
		t.Fatalf("seed poll events = %v, want silent seed (%+v)", featEventNames(got.Events), got.Events)
	}
	for _, name := range []string{"all_ci_passed", "all_approved", "all_ready_to_merge"} {
		if !got.Aggregates[name] {
			t.Errorf("seeded aggregates[%q] = false, want true (%v)", name, got.Aggregates)
		}
	}
	for _, name := range []string{"all_self_reviewed", "feature_completed", "any_ci_failed"} {
		if got.Aggregates[name] {
			t.Errorf("seeded aggregates[%q] = true, want false (%v)", name, got.Aggregates)
		}
	}
}

func TestDetectFeaturesBreakRestoreRefires(t *testing.T) {
	greenPR := featPR("u1", featSnapshot("OPEN", "", "MERGEABLE", false), Derived{CI: CIGreen}, true)
	pendingPR := featPR("u1", featSnapshot("OPEN", "", "MERGEABLE", false), Derived{CI: CIPending}, true)

	prior := featPriorAll(false)
	step := func(pr FeaturePRInput) FeatureDetection {
		return DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{pr}, PriorAggregates: prior})
	}
	got := step(greenPR)
	if names := featEventNames(got.Events); !reflect.DeepEqual(names, []string{"all_ci_passed"}) {
		t.Fatalf("green transition events = %v, want [all_ci_passed]", names)
	}
	prior = got.Aggregates
	got = step(pendingPR) // break: true->false silent
	if len(got.Events) != 0 || got.Aggregates["all_ci_passed"] {
		t.Fatalf("break poll = events %v agg %v, want silent false", featEventNames(got.Events), got.Aggregates["all_ci_passed"])
	}
	prior = got.Aggregates
	got = step(greenPR) // restore: refires
	if names := featEventNames(got.Events); !reflect.DeepEqual(names, []string{"all_ci_passed"}) {
		t.Fatalf("restore events = %v, want [all_ci_passed] refire", names)
	}
	prior = got.Aggregates
	got = step(greenPR) // steady state: no refire
	if len(got.Events) != 0 {
		t.Fatalf("steady events = %v, want none", featEventNames(got.Events))
	}
}

func TestDetectFeaturesEmptyUniversesAndDrafts(t *testing.T) {
	// Empty feature: all bools false, seeded, nothing fires.
	got := DetectFeatures(FeatureInput{Name: "F"})
	if len(got.Events) != 0 {
		t.Fatalf("empty feature events = %v, want none", featEventNames(got.Events))
	}
	for _, name := range FeatureEvents {
		if got.Aggregates[string(name)] {
			t.Errorf("empty aggregates[%q] = true, want false", name)
		}
	}

	// Draft green+approved+ready-true: universe A empty, so none of
	// the A rows fire; the draft still counts in B (self-reviewed).
	draft := FeaturePRInput{
		URL:             "u1",
		Snapshot:        featSnapshot("OPEN", "APPROVED", "MERGEABLE", true),
		Derived:         Derived{CI: CIGreen, Ready: true},
		FetchedThisPoll: true,
		Tracked:         store.TrackedPR{SelfReviewedAt: &featTime},
	}
	got = DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{draft}, PriorAggregates: featPriorAll(false)})
	if names := featEventNames(got.Events); !reflect.DeepEqual(names, []string{"all_self_reviewed"}) {
		t.Fatalf("draft-only events = %v, want [all_self_reviewed] (A rows must not fire)", names)
	}
}

func TestDetectFeaturesCompletedBlocked(t *testing.T) {
	merged := featPR("u1", featSnapshot("MERGED", "APPROVED", "MERGEABLE", false), Derived{}, true)
	closed := featPR("u2", featSnapshot("CLOSED", "", "MERGEABLE", false), Derived{}, true)
	got := DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{merged, closed}, PriorAggregates: featPriorAll(false)})
	if got.Aggregates["feature_completed"] || len(got.Events) != 0 {
		t.Fatalf("closed-unmerged: agg=%v events=%v, want false/no events", got.Aggregates["feature_completed"], featEventNames(got.Events))
	}

	// Nil snapshot blocks too (fetched, so suppression does not apply).
	noSnap := featPR("u2", nil, Derived{}, true)
	got = DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{merged, noSnap}, PriorAggregates: featPriorAll(false)})
	if got.Aggregates["feature_completed"] {
		t.Fatal("nil-snapshot PR: feature_completed = true, want false")
	}
}

func TestDetectFeaturesSuppression(t *testing.T) {
	fresh := featPR("u1", featSnapshot("OPEN", "", "MERGEABLE", false), Derived{CI: CIGreen}, true)
	stale := FeaturePRInput{
		URL:             "u2",
		Snapshot:        featSnapshot("OPEN", "", "MERGEABLE", false),
		PriorSnapshot:   featSnapshot("OPEN", "", "MERGEABLE", false),
		Derived:         Derived{CI: CIPending},
		FetchedThisPoll: false,
	}
	got := DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{fresh, stale}})
	if !got.Suppressed || got.Aggregates != nil || len(got.Events) != 0 {
		t.Fatalf("partial fetch = suppressed %v agg %v events %v, want suppressed untouched/no seed",
			got.Suppressed, got.Aggregates, featEventNames(got.Events))
	}

	// Prior nil counts as non-terminal: an unfetched never-polled PR
	// suppresses even alongside a fetched one.
	neverPolled := FeaturePRInput{URL: "u3", FetchedThisPoll: false}
	got = DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{fresh, neverPolled}, PriorAggregates: featPriorAll(false)})
	if !got.Suppressed {
		t.Fatal("prior-nil unfetched PR did not suppress")
	}

	// A terminal prior that was not fetched does NOT suppress: the
	// merged PR (provider history) plus a fetched green PR detect.
	terminal := FeaturePRInput{
		URL:             "u4",
		Snapshot:        featSnapshot("MERGED", "APPROVED", "MERGEABLE", false),
		PriorSnapshot:   featSnapshot("MERGED", "APPROVED", "MERGEABLE", false),
		FetchedThisPoll: false,
	}
	got = DetectFeatures(FeatureInput{Name: "F", PRs: []FeaturePRInput{fresh, terminal}, PriorAggregates: featPriorAll(false)})
	if got.Suppressed {
		t.Fatal("terminal unfetched PR suppressed detection, want unsuppressed")
	}
	if names := featEventNames(got.Events); !reflect.DeepEqual(names, []string{"all_ci_passed"}) {
		t.Fatalf("events = %v, want [all_ci_passed]", names)
	}
}

func TestDetectFeaturesArchivedSkipped(t *testing.T) {
	prs := []FeaturePRInput{
		featPR("u1", featSnapshot("OPEN", "", "MERGEABLE", false), Derived{CI: CIGreen}, true),
	}
	got := DetectFeatures(FeatureInput{Name: "F", Archived: true, PRs: prs, PriorAggregates: featPriorAll(false)})
	if !got.Suppressed || got.Aggregates != nil || len(got.Events) != 0 {
		t.Fatalf("archived = suppressed %v agg %v events %v, want skipped untouched",
			got.Suppressed, got.Aggregates, featEventNames(got.Events))
	}
}

func TestDetectFeaturesTrackingCausedFlip(t *testing.T) {
	// D22: prior poll had a red PR blocking all_ci_passed=false.
	// The red PR is untracked, so the current universe is all
	// green and the flip fires with no PR transition at all.
	prs := []FeaturePRInput{
		featPR("u1", featSnapshot("OPEN", "", "MERGEABLE", false), Derived{CI: CIGreen}, true),
	}
	got := DetectFeatures(FeatureInput{Name: "F", PRs: prs, PriorAggregates: featPriorAll(false)})
	if names := featEventNames(got.Events); !reflect.DeepEqual(names, []string{"all_ci_passed"}) {
		t.Fatalf("untrack events = %v, want [all_ci_passed] (D22)", names)
	}
}

func TestDetectFeaturesEventContext(t *testing.T) {
	pending := Derived{CI: CIPending}
	prs := []FeaturePRInput{
		featPR("u1", featSnapshot("OPEN", "", "MERGEABLE", false), Derived{CI: CIGreen}, true),
		featPR("u2", featSnapshot("OPEN", "", "MERGEABLE", true), pending, true), // draft: B only
		featPR("u3", featSnapshot("MERGED", "APPROVED", "MERGEABLE", false), Derived{}, true),
	}
	// any_ci_failed flip on the draft (CI failed) so the context is
	// checked on an event whose universe is B, while Prs stays A.
	prs[1].Derived = Derived{CI: CIFailed}
	got := DetectFeatures(FeatureInput{Name: "Feat", PRs: prs, PriorAggregates: featPriorAll(false)})
	if names := featEventNames(got.Events); !reflect.DeepEqual(names, []string{"all_ci_passed", "any_ci_failed"}) {
		t.Fatalf("events = %v, want [all_ci_passed any_ci_failed] in section 5.3 order", names)
	}
	ctx := got.Events[1].Context
	if ctx.Event != EventAnyCIFailed || ctx.Feature != "Feat" || ctx.PRURL != "" || ctx.Status != "" {
		t.Errorf("context identity = %+v, want feature event with empty PRURL/status", ctx)
	}
	if ctx.FeaturePRCount != 3 || ctx.FeatureOpenCount != 2 || ctx.FeatureMergedCount != 1 {
		t.Errorf("counts = pr %d open %d merged %d, want 3/2/1", ctx.FeaturePRCount, ctx.FeatureOpenCount, ctx.FeatureMergedCount)
	}
	if !reflect.DeepEqual(ctx.Prs, []string{"u1"}) {
		t.Errorf("Prs = %v, want universe A only [u1]", ctx.Prs)
	}
}
