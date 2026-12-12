package engine

import (
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Feature aggregate events (SPEC-HOOKS-V2 section 5.3, D7). These
// constants live in engine only: config.KnownEvents stays the
// section 3 PR-event list (the B7 sync test pins it), while
// config.FeatureEvents carries the same nine names for validation
// (IsKnownHookEvent / IsFeatureEvent, A6). Feature events bind at
// global+feature scope only (D21); they are never PR-hook events.
const (
	EventAllCIPassed         EventName = "all_ci_passed"
	EventAllApproved         EventName = "all_approved"
	EventAllReadyToMerge     EventName = "all_ready_to_merge"
	EventAllSelfReviewed     EventName = "all_self_reviewed"
	EventAllTeamAsked        EventName = "all_team_asked"
	EventFeatureCompleted    EventName = "feature_completed"
	EventAnyCIFailed         EventName = "any_ci_failed"
	EventAnyChangesRequested EventName = "any_changes_requested"
	EventAnyConflict         EventName = "any_conflict"
)

// FeatureEvents lists the nine feature aggregate events in
// SPEC-HOOKS-V2 section 5.3 table order. DetectFeatures emits fired
// events in exactly this order, after every PR event of the poll.
var FeatureEvents = []EventName{
	EventAllCIPassed,
	EventAllApproved,
	EventAllReadyToMerge,
	EventAllSelfReviewed,
	EventAllTeamAsked,
	EventFeatureCompleted,
	EventAnyCIFailed,
	EventAnyChangesRequested,
	EventAnyConflict,
}

// FeaturePRInput is one tracked PR's contribution to DetectFeatures.
// Snapshot is the current (next-state) snapshot, nil when the PR has
// no usable snapshot. PriorSnapshot is the snapshot stored before
// this poll, nil when none exists: the suppression rule reads it
// (nil counts as non-terminal). Derived is the derivation captured
// during this poll's PR detection (DetectResult.After); it is the
// zero value for PRs not fetched this poll, which can only reach
// the universes below when their prior snapshot was terminal (and
// therefore excluded from both universes anyway). Tracked carries
// the manual flags (self_reviewed_at / team_asked_at).
type FeaturePRInput struct {
	URL             string
	Tracked         store.TrackedPR
	Snapshot        *github.PR
	PriorSnapshot   *github.PR
	Derived         Derived
	FetchedThisPoll bool
}

// FeatureInput is everything DetectFeatures needs for one feature.
// PriorAggregates is the stored per-feature bool map (nil on a
// feature never seeded); presence of a key is what distinguishes
// "seed silently" from a stored false (D15/D7).
type FeatureInput struct {
	Name            string
	Archived        bool
	PRs             []FeaturePRInput // tracking order
	PriorAggregates map[string]bool
}

// FeatureDetection is the outcome for one feature. When Suppressed
// is true, Aggregates is nil and Events is empty: the caller must
// leave the stored bools untouched (no seeding, no new map entry).
// Otherwise Aggregates is the new bool map to persist (a copy of
// the prior map with the nine section 5.3 bools overwritten) and
// Events holds the false->true flips of this poll, in section 5.3
// table order.
type FeatureDetection struct {
	Aggregates map[string]bool
	Events     []Event
	Suppressed bool
}

// DetectFeatures computes one feature's aggregate bools and the
// feature events fired this poll (SPEC-HOOKS-V2 section 5.3, D7,
// D15, D19 interim, D22). It is pure: no IO, no clock.
//
// Universes (per row): A = open non-draft PRs (snapshot state OPEN
// && !isDraft), B = open PRs including drafts. Empty universe =>
// false. Rows:
//
//	all_ci_passed        A nonempty, every Derived.CI == green
//	all_approved         A nonempty, every reviewDecision == APPROVED
//	all_ready_to_merge   A nonempty, every Derived.Ready (the
//	                     section 7.1 row-8 condition, evaluated
//	                     independently of primary-status precedence)
//	all_self_reviewed    B nonempty, every tracked self_reviewed_at set
//	all_team_asked       B nonempty, every tracked team_asked_at set
//	feature_completed    >=1 tracked and every tracked snapshot
//	                     state == MERGED (nil snapshot => false;
//	                     a closed-unmerged PR blocks)
//	any_ci_failed        B nonempty, any Derived.CI == failed
//	any_changes_requested B nonempty, any Derived effective
//	                     changes-requested (the row-6 condition:
//	                     decision CHANGES_REQUESTED and not bypassed
//	                     by a full re-request)
//	any_conflict         B nonempty, any mergeable == CONFLICTING
//
// Flip rule (D7/D15): a bool absent from PriorAggregates seeds the
// current value silently; false->true fires; true->false is silent;
// the current bool is stored every unsuppressed poll. A flip
// caused purely by a tracking edit (untrack the red PR, D22) fires
// like any other: the universes are computed from the current
// tracking list.
//
// Suppression: if any tracked PR is non-terminal per its PRIOR
// snapshot (prior nil counts as non-terminal) and was not fetched
// this poll, detection is skipped entirely for the feature — a
// failed repo fetch must not flip aggregates on mixed fresh/stale
// snapshots (the wider rule of section 5.3). Archived features are
// skipped entirely too, bools untouched (D19 interim: C4 stops
// fetching archived PRs and reseeds on unarchive; until then an
// archived feature whose PRs keep being fetched still seeds
// nothing and fires nothing here).
// FeaturePRSnapshot is one tracked PR's snapshot state for count
// computation (SPEC-HOOKS-V2 section 7, FIX-A): URL plus the raw
// GitHub state/draft flag. A PR with no usable snapshot is passed
// with empty State: it counts toward PRCount only.
type FeaturePRSnapshot struct {
	URL     string
	State   string
	IsDraft bool
}

// FeatureCounts is the shared count/prs computation behind the
// {{feature_pr_count}}/{{feature_open_count}}/
// {{feature_merged_count}}/{{prs}} placeholders: PRCount = all
// tracked PRs in the feature, OpenCount = universe B (snapshot
// OPEN incl. drafts), MergedCount = snapshots state MERGED, Prs =
// universe-A URLs (OPEN non-draft) in tracking order. SPEC
// section 7 makes these unconditional: every PR-event and
// feature-event context carries them (poll snapshot, DetectFeatures,
// core test contexts all stamp from this one helper).
type FeatureCounts struct {
	PRCount     int
	OpenCount   int
	MergedCount int
	Prs         []string
}

// FeatureCountsFor computes FeatureCounts from per-PR snapshot
// states in tracking order.
func FeatureCountsFor(prs []FeaturePRSnapshot) FeatureCounts {
	out := FeatureCounts{PRCount: len(prs), Prs: []string{}}
	for _, pr := range prs {
		switch {
		case pr.State == "MERGED":
			out.MergedCount++
		case pr.State == "OPEN":
			out.OpenCount++
			if !pr.IsDraft {
				out.Prs = append(out.Prs, pr.URL)
			}
		}
	}
	return out
}

// FeatureCountsForInputs is FeatureCountsFor over DetectFeatures
// inputs (nil snapshot => empty state).
func FeatureCountsForInputs(prs []FeaturePRInput) FeatureCounts {
	snaps := make([]FeaturePRSnapshot, 0, len(prs))
	for _, pr := range prs {
		snap := FeaturePRSnapshot{URL: pr.URL}
		if pr.Snapshot != nil {
			snap.State = pr.Snapshot.State
			snap.IsDraft = pr.Snapshot.IsDraft
		}
		snaps = append(snaps, snap)
	}
	return FeatureCountsFor(snaps)
}

// Stamp writes the counts/prs into ctx's feature fields (event,
// feature, and every PR field untouched) and returns it.
func (c FeatureCounts) Stamp(ctx EventContext) EventContext {
	ctx.FeaturePRCount = c.PRCount
	ctx.FeatureOpenCount = c.OpenCount
	ctx.FeatureMergedCount = c.MergedCount
	ctx.Prs = append([]string{}, c.Prs...)
	return ctx
}

func DetectFeatures(in FeatureInput) FeatureDetection {
	if in.Archived {
		return FeatureDetection{Suppressed: true, Events: []Event{}}
	}
	for _, pr := range in.PRs {
		if pr.FetchedThisPoll {
			continue
		}
		if pr.PriorSnapshot == nil || !isTerminalGitHubState(pr.PriorSnapshot.State) {
			return FeatureDetection{Suppressed: true, Events: []Event{}}
		}
	}

	isA := func(pr FeaturePRInput) bool {
		return pr.Snapshot != nil && pr.Snapshot.State == "OPEN" && !pr.Snapshot.IsDraft
	}
	isB := func(pr FeaturePRInput) bool {
		return pr.Snapshot != nil && pr.Snapshot.State == "OPEN"
	}
	var universeA, universeB []FeaturePRInput
	for _, pr := range in.PRs {
		if isA(pr) {
			universeA = append(universeA, pr)
		}
		if isB(pr) {
			universeB = append(universeB, pr)
		}
	}

	allA := func(ok func(FeaturePRInput) bool) bool {
		if len(universeA) == 0 {
			return false
		}
		for _, pr := range universeA {
			if !ok(pr) {
				return false
			}
		}
		return true
	}
	anyB := func(ok func(FeaturePRInput) bool) bool {
		for _, pr := range universeB {
			if ok(pr) {
				return true
			}
		}
		return false
	}

	completed := len(in.PRs) > 0
	for _, pr := range in.PRs {
		if pr.Snapshot == nil || pr.Snapshot.State != "MERGED" {
			completed = false
			break
		}
	}

	current := map[EventName]bool{
		EventAllCIPassed: allA(func(pr FeaturePRInput) bool {
			return pr.Derived.CI == CIGreen
		}),
		EventAllApproved: allA(func(pr FeaturePRInput) bool {
			return pr.Snapshot.ReviewDecision == "APPROVED"
		}),
		EventAllReadyToMerge: allA(func(pr FeaturePRInput) bool {
			return pr.Derived.Ready
		}),
		EventAllSelfReviewed: len(universeB) > 0 && allB(universeB, func(pr FeaturePRInput) bool {
			return pr.Tracked.SelfReviewedAt != nil
		}),
		EventAllTeamAsked: len(universeB) > 0 && allB(universeB, func(pr FeaturePRInput) bool {
			return pr.Tracked.TeamAskedAt != nil
		}),
		EventFeatureCompleted:    completed,
		EventAnyCIFailed:         anyB(func(pr FeaturePRInput) bool { return pr.Derived.CI == CIFailed }),
		EventAnyChangesRequested: anyB(func(pr FeaturePRInput) bool { return pr.Derived.EffectiveChangesRequested }),
		EventAnyConflict: anyB(func(pr FeaturePRInput) bool {
			return pr.Snapshot.Mergeable == "CONFLICTING"
		}),
	}

	out := make(map[string]bool, len(in.PriorAggregates)+len(FeatureEvents))
	for event, value := range in.PriorAggregates {
		out[event] = value
	}
	events := []Event{}
	for _, name := range FeatureEvents {
		cur := current[name]
		prior, present := in.PriorAggregates[string(name)]
		out[string(name)] = cur
		if present && cur && !prior {
			events = append(events, Event{
				Name: name,
				Context: FeatureCountsForInputs(in.PRs).Stamp(EventContext{
					Event:   name,
					Feature: in.Name,
				}),
			})
		}
	}
	return FeatureDetection{Aggregates: out, Events: events}
}

func allB(universe []FeaturePRInput, ok func(FeaturePRInput) bool) bool {
	for _, pr := range universe {
		if !ok(pr) {
			return false
		}
	}
	return true
}
