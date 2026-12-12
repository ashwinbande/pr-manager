package engine

import (
	"testing"
	"time"

	"pr-manager/internal/store"
)

// B4 (SPEC-HOOKS-V2 section 5.2 batch 1, lifecycle): the eight new
// PR events run through the same B2 D17 two-value rule — absent
// values seed silently (pr_added exempt), exits reset fired, so
// oscillations refire on the same head/base/title.

func TestDetectB4PRAddedFiresFirstOpenPollOnly(t *testing.T) {
	curr := evPR()
	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: curr, Tracked: baseTracked(), RequireCI: true,
	}, evNow)
	wantEvents(t, res, "pr_added")
	if got := res.Events[0].DedupKey; got != evURL {
		t.Fatalf("pr_added key = %q, want URL %q", got, evURL)
	}
	if ev := res.EventValues["pr_added"]; ev != (store.EventValue{Observed: evURL, Fired: evURL}) {
		t.Fatalf("pr_added seeded = %+v, want {%q %q}", ev, evURL, evURL)
	}

	// Second poll: Previous exists, so pr_added can never fire again.
	prev := curr
	res = Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
		EventValues: res.EventValues,
	}, evNow.Add(time.Hour))
	wantEvents(t, res)

	// Upgrade day: Previous exists but no EventValues — pr_added
	// seeds silently like every other dimension (never on upgrade).
	res = Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
	}, evNow.Add(2*time.Hour))
	wantEvents(t, res)
	if ev := res.EventValues["pr_added"]; ev != (store.EventValue{Observed: evURL, Fired: evURL}) {
		t.Fatalf("pr_added upgrade seed = %+v, want {%q %q}", ev, evURL, evURL)
	}
}

func TestDetectB4PRAddedNotOnBaselineTerminal(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		curr := evPR()
		curr.State = state
		// Both baseline spellings: the flag, and Previous == nil
		// with a terminal snapshot.
		for _, baseline := range []bool{true, false} {
			res := Detect(DetectInput{
				URL: evURL, Feature: "Feature", Repo: "owner/repo",
				Previous: nil, Current: curr, Tracked: baseTracked(),
				RequireCI: true, Baseline: baseline,
			}, evNow)
			wantEvents(t, res)
			if ev := res.EventValues["pr_added"]; ev != (store.EventValue{}) {
				t.Fatalf("state %s baseline=%v: pr_added = %+v, want seeded empty", state, baseline, ev)
			}
		}
	}
	// Baseline flag with an OPEN snapshot is still silent wholesale
	// (the baseline early return seeds every dimension).
	curr := evPR()
	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: curr, Tracked: baseTracked(),
		RequireCI: true, Baseline: true,
	}, evNow)
	wantEvents(t, res)
}

func TestDetectC4UnarchivingSuppressesPRAdded(t *testing.T) {
	// LOW-1 (owner ruling): the archive/unarchive cycle is
	// silent. With Unarchiving set (poll passes Previous=nil +
	// nil EventValues as a first observation), an OPEN snapshot
	// seeds pr_added like every other dimension instead of
	// firing it via the seed exemption.
	curr := evPR()
	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: curr, Tracked: baseTracked(), RequireCI: true,
		Unarchiving: true,
	}, evNow)
	wantEvents(t, res)
	if ev := res.EventValues["pr_added"]; ev != (store.EventValue{Observed: evURL, Fired: evURL}) {
		t.Fatalf("unarchiving pr_added = %+v, want seeded {%q %q}", ev, evURL, evURL)
	}
}

func TestDetectB4SeedPollFiresOnlyPRAdded(t *testing.T) {
	// Rich first-seen OPEN snapshot that would satisfy every B4
	// transition against a zero previous: draft, stack-blocked,
	// MERGEABLE, titled, based. All B4 dimensions seed silently;
	// pr_added alone fires.
	curr := evPR()
	curr.IsDraft = true
	curr.Title = "seeded title"
	curr.BaseRefName = "main"
	tracked := baseTracked()
	tracked.Stack = 2
	blocked := []Sibling{{Number: 7001, Position: 1, State: "OPEN"}, {Number: 7002, Position: 2, State: "OPEN"}}

	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: curr, Tracked: tracked, RequireCI: true,
		AfterSiblings: blocked,
	}, evNow)
	wantEvents(t, res, "pr_added")
	wantSeeded := map[string]string{
		"draft_entered":        "true",
		"ready_for_review":     "",
		"new_commits":          "head1",
		"conflict_resolved":    "head1:base1",
		"became_stack_blocked": "head1:7001",
		"title_changed":        "seeded title",
		"base_retargeted":      "main",
	}
	for name, want := range wantSeeded {
		if ev := res.EventValues[name]; ev != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("%s = %+v, want seeded {%q %q}", name, ev, want, want)
		}
	}
}

func TestDetectB4DraftReadyOscillationRefires(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.IsDraft = true
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "draft_entered", "status_changed")
	if got := res.Events[0].DedupKey; got != "true" {
		t.Fatalf("draft_entered key = %q, want true", got)
	}

	// Identical draft poll: no refire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Ready again on the same head.
	curr.IsDraft = false
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ready_for_review", "status_changed")
	if got := res.Events[0].DedupKey; got != "true" {
		t.Fatalf("ready_for_review key = %q, want true", got)
	}

	// Draft again: fires a second time (the ready poll's "" exit
	// reset draft_entered's fired value).
	curr.IsDraft = true
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "draft_entered", "status_changed")
}

func TestDetectB4NewCommitsHeadChangeOnly(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.HeadRefOid = "head2"
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_commits")
	if got := res.Events[0].DedupKey; got != "head2" {
		t.Fatalf("new_commits key = %q, want head2", got)
	}

	// Identical head: no fire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Empty head: never fires.
	curr.HeadRefOid = ""
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Terminal poll with a changed head: pr_merged fires, but
	// new_commits requires OPEN so it does not (documented).
	curr.HeadRefOid = "head3"
	curr.State = "MERGED"
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_merged", "status_changed")
}

func TestDetectB4TitleAndBaseChangesRefire(t *testing.T) {
	prev := evPR()
	prev.BaseRefName = "main"
	h := newEvHarness(&prev)

	curr := prev
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Title change: key and context carry the NEW title.
	curr.Title = "renamed"
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "title_changed")
	if got := res.Events[0].DedupKey; got != "renamed" {
		t.Fatalf("title_changed key = %q, want renamed", got)
	}
	if got := res.Events[0].Context.Title; got != "renamed" {
		t.Fatalf("title_changed context title = %q, want renamed", got)
	}

	// Identical re-poll: no fire. Back to the original title: refires
	// (always-value cur tracks the previous title as fired).
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr.Title = "work"
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "title_changed")
	if got := res.Events[0].DedupKey; got != "work" {
		t.Fatalf("second title_changed key = %q, want work", got)
	}

	// Base retarget: key is the new baseRefName; identical no fire;
	// oscillating back refires.
	curr.BaseRefName = "develop"
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "base_retargeted")
	if got := res.Events[0].DedupKey; got != "develop" {
		t.Fatalf("base_retargeted key = %q, want develop", got)
	}
	res = h.run(evNow.Add(5*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr.BaseRefName = "main"
	res = h.run(evNow.Add(6*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "base_retargeted")
}

func TestDetectB4ConflictResolvedOscillationRefires(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Mergeable = "CONFLICTING"
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_conflicted", "status_changed")

	curr.Mergeable = "MERGEABLE"
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:base1" {
		t.Fatalf("conflict_resolved key = %q, want head1:base1", got)
	}

	// Identical MERGEABLE poll: no refire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Conflict -> resolved again on the same head+base refires both.
	curr.Mergeable = "CONFLICTING"
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_conflicted", "status_changed")
	curr.Mergeable = "MERGEABLE"
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved", "status_changed")
}

func TestDetectB4ConflictResolvedAcrossUnknownGap(t *testing.T) {
	// MED-3: stored-memory across UNKNOWN gaps. The
	// conflict_resolved dimension preserves its stored Observed on
	// UNKNOWN/other polls, so the CONFLICTING episode is remembered
	// until a MERGEABLE poll resolves it.

	// Plain CONFLICTING -> MERGEABLE still fires (direct case).
	prev := evPR()
	prev.Mergeable = "CONFLICTING"
	h := newEvHarness(&prev)
	curr := evPR()
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved", "status_changed")

	// CONFLICTING -> UNKNOWN -> MERGEABLE: conflict_resolved fires
	// once, on the MERGEABLE poll. The UNKNOWN poll itself already
	// flips the derived status conflict -> self_review, so
	// status_changed fires THERE (B6); the identical re-poll after
	// resolving does not refire either event.
	prev = evPR()
	prev.Mergeable = "CONFLICTING"
	h = newEvHarness(&prev)
	curr = evPR()
	curr.Mergeable = "UNKNOWN"
	res = h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "status_changed")
	curr.Mergeable = "MERGEABLE"
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved")
	if got := res.Events[0].DedupKey; got != "head1:base1" {
		t.Fatalf("conflict_resolved key = %q, want head1:base1", got)
	}
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// CONFLICTING -> UNKNOWN -> UNKNOWN -> MERGEABLE also fires.
	prev = evPR()
	prev.Mergeable = "CONFLICTING"
	h = newEvHarness(&prev)
	curr = evPR()
	curr.Mergeable = "UNKNOWN"
	res = h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "status_changed")
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr.Mergeable = "MERGEABLE"
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved")

	// MERGEABLE -> UNKNOWN -> MERGEABLE with no conflict episode
	// does NOT fire: the preserved observed is the old
	// head:base value, never "conflicting".
	prev = evPR()
	h = newEvHarness(&prev)
	curr = evPR()
	curr.Mergeable = "UNKNOWN"
	res = h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr.Mergeable = "MERGEABLE"
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
}

func TestDetectB4BecameStackBlockedOscillationRefires(t *testing.T) {
	lowerOpen := []Sibling{{Number: 7001, Position: 1, State: "OPEN"}, {Number: 7002, Position: 2, State: "OPEN"}}
	lowerMerged := []Sibling{{Number: 7001, Position: 1, State: "MERGED"}, {Number: 7002, Position: 2, State: "OPEN"}}

	prev := evPR()
	h := newEvHarness(&prev)
	tracked := baseTracked()
	tracked.Stack = 2
	pr := evPR()

	// Seed poll, unblocked on both sides: nothing fires.
	res := h.run(evNow, pr, tracked, evStepOpts{beforeSiblings: lowerMerged, afterSiblings: lowerMerged})
	wantEvents(t, res)

	// Becoming blocked fires with head:blocker and names the blocker.
	res = h.run(evNow.Add(time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerMerged, afterSiblings: lowerOpen})
	wantEvents(t, res, "became_stack_blocked")
	if got := res.Events[0].DedupKey; got != "head1:7001" {
		t.Fatalf("became_stack_blocked key = %q, want head1:7001", got)
	}
	if got := res.Events[0].Context.BlockedBy; got != 7001 {
		t.Fatalf("became_stack_blocked context blocked_by = %d, want 7001", got)
	}

	// Still blocked: no refire.
	res = h.run(evNow.Add(2*time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerOpen, afterSiblings: lowerOpen})
	wantEvents(t, res)

	// Unblock fires stack_unblocked (and exits became's fired to "").
	res = h.run(evNow.Add(3*time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerOpen, afterSiblings: lowerMerged})
	wantEvents(t, res, "stack_unblocked")

	// Blocked again on the same head with the same blocker: refires.
	res = h.run(evNow.Add(4*time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerMerged, afterSiblings: lowerOpen})
	wantEvents(t, res, "became_stack_blocked")
}

func TestDetectB4PollOrderWithinTransition(t *testing.T) {
	// One poll carrying several B4 transitions at once:
	// conflict resolves, draft -> ready, new head, title and base
	// change. Poll order (section 3 placements, B7): ready_for_review,
	// new_commits, conflict_resolved (after pr_conflicted's slot),
	// title_changed/base_retargeted after ready_to_merge's slot.
	prev := evPR()
	prev.IsDraft = true
	prev.Mergeable = "CONFLICTING"
	prev.BaseRefName = "main"
	h := newEvHarness(&prev)

	curr := evPR()
	curr.IsDraft = false
	curr.Mergeable = "MERGEABLE"
	curr.HeadRefOid = "head2"
	curr.Title = "renamed"
	curr.BaseRefName = "develop"
	// Keep the CI fires out of this poll: same green checks as prev.
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res,
		"ready_for_review",
		"new_commits",
		"conflict_resolved",
		"title_changed",
		"base_retargeted",
		"status_changed")
}
