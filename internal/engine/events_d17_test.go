package engine

import (
	"testing"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// B2 (SPEC-HOOKS-V2 D15/D16/D17): first observation seeds every
// D17 dimension silently; identical re-polls never refire; exits
// silently reset fired so oscillation back to the same value on
// the same head refires (the v1 single-key flaws).

func TestDetectD17SeedThenIdenticalThenTransition(t *testing.T) {
	// Rich first-seen OPEN snapshot: approved, green, unresolved
	// threads, conflicting, and a latest-CR review alongside the
	// approval. Every dimension condition holds against the zero
	// previous, yet B2 seeds all of them and fires nothing — except
	// pr_added (B4), the D15 exemption, which fires alone here.
	curr := evPR()
	curr.ReviewDecision = "APPROVED"
	curr.UnresolvedThreadCount = 2
	curr.Mergeable = "CONFLICTING"
	curr.LatestReviews = []github.Review{
		{AuthorLogin: "alice", State: "APPROVED", SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "head1"},
		{AuthorLogin: "bob", State: "CHANGES_REQUESTED", SubmittedAt: mustTime("2026-12-11T10:30:00Z"), CommitOid: "head1"},
	}

	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: curr, Tracked: baseTracked(), RequireCI: true,
	}, evNow)
	wantEvents(t, res, "pr_added")
	if len(res.EventValues) != 27 {
		t.Fatalf("event_values = %v, want 27 seeded dimensions", res.EventValues)
	}
	wantSeeded := map[string]string{
		"review_approved":          "alice:2026-12-11T11:00:00Z",
		"review_changes_requested": "bob:2026-12-11T10:30:00Z:head1",
		"new_unresolved_comment":   "head1:2:0",
		"ci_passed":                "head1:2026-12-11T10:00:00Z",
		"ci_failed":                "",
		"pr_conflicted":            "head1:base1",
		"ready_to_merge":           "",
	}
	for name, want := range wantSeeded {
		if ev := res.EventValues[name]; ev != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("%s = %+v, want seeded {%q %q}", name, ev, want, want)
		}
	}

	// Identical second poll: nothing refires for any seeded event.
	prev := curr
	res = Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
		EventValues: res.EventValues,
	}, evNow.Add(time.Hour))
	wantEvents(t, res)

	// Transition poll (conflict clears, threads resolve): the PR
	// becomes ready; the conflict clear also fires
	// conflict_resolved (B4), ahead of ready_to_merge in poll order,
	// and B5's threads_resolved fires as count goes 2 -> 0.
	curr.Mergeable = "MERGEABLE"
	curr.UnresolvedThreadCount = 0
	res = Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
		EventValues: res.EventValues,
	}, evNow.Add(2*time.Hour))
	wantEvents(t, res, "conflict_resolved", "threads_resolved", "ready_to_merge", "status_changed")
}

func TestDetectD17ReadyAndStackOscillationRefiresSameHead(t *testing.T) {
	lowerOpen := []Sibling{{Number: 7001, Position: 1, State: "OPEN"}, {Number: 7002, Position: 2, State: "OPEN"}}
	lowerMerged := []Sibling{{Number: 7001, Position: 1, State: "MERGED"}, {Number: 7002, Position: 2, State: "OPEN"}}

	prev := evPR()
	prev.ReviewDecision = "APPROVED"
	h := newEvHarness(&prev)
	tracked := baseTracked()
	tracked.Stack = 2
	pr := evPR()
	pr.ReviewDecision = "APPROVED"

	// Unblock into ready: both fire (section 3 order: stack before ready).
	res := h.run(evNow, pr, tracked, evStepOpts{beforeSiblings: lowerOpen, afterSiblings: lowerMerged})
	wantEvents(t, res, "stack_unblocked", "ready_to_merge", "status_changed")

	// Re-blocked (lower reopens): became_stack_blocked fires (B4);
	// the ready/stack_unblocked exits silently reset their fired
	// values to "".
	res = h.run(evNow.Add(time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerMerged, afterSiblings: lowerOpen})
	wantEvents(t, res, "became_stack_blocked", "status_changed")
	if ev := res.EventValues["ready_to_merge"]; ev.Fired != "" {
		t.Fatalf("ready fired after re-block = %q, want silent reset to empty", ev.Fired)
	}

	// Unblocked again on the same head with the same blocker: both
	// refire. Under v1 the stored keys (head1 / head1:7001) would
	// have suppressed both forever.
	res = h.run(evNow.Add(2*time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerOpen, afterSiblings: lowerMerged})
	wantEvents(t, res, "stack_unblocked", "ready_to_merge", "status_changed")
	if got := res.Events[1].DedupKey; got != "head1" {
		t.Fatalf("second ready key = %q, want head1", got)
	}
	if got := res.Events[0].DedupKey; got != "head1:7001" {
		t.Fatalf("second stack_unblocked key = %q, want head1:7001", got)
	}
}

func TestDetectD17CIPassedOscillationSameCompletedAtRefires(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T10:00:00Z")}
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")

	// Green -> failed at the same completedAt: the failed poll's
	// ci_passed exit resets its fired value to "".
	curr.Checks = []github.Check{failedAt("ci", "2026-12-11T10:00:00Z")}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")
	if ev := res.EventValues["ci_passed"]; ev != (store.EventValue{}) {
		t.Fatalf("ci_passed after failed poll = %+v, want silent-reset zero", ev)
	}

	// Failed -> green with the identical completedAt refires
	// ci_passed (v1's head1:ts key would have suppressed it).
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T10:00:00Z")}
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:2026-12-11T10:00:00Z" {
		t.Fatalf("second green key = %q, want head1 + original completedAt", got)
	}
}

func TestDetectD17ConflictOscillationSameHeadBaseRefires(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Mergeable = "CONFLICTING"
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_conflicted", "status_changed")

	// Clear on the same head+base: conflict_resolved fires (B4),
	// and pr_conflicted's fired silently resets to "".
	curr.Mergeable = "MERGEABLE"
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved", "status_changed")
	if ev := res.EventValues["pr_conflicted"]; ev != (store.EventValue{}) {
		t.Fatalf("pr_conflicted after clear = %+v, want silent-reset zero", ev)
	}

	// Conflict returns on the same head+base and refires (v1 flaw
	// fixed: the stored head1:base1 key used to suppress it).
	curr.Mergeable = "CONFLICTING"
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_conflicted", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:base1" {
		t.Fatalf("second conflict key = %q, want head1:base1", got)
	}
}

func TestDetectD17CIFailedSilentLossAndRegain(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")

	curr.Checks = []github.Check{
		failedAt("B", "2026-12-11T10:05:00Z"),
		failedAt("A", "2026-12-11T10:00:00Z"),
	}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed")

	// Losing A: no gain, no fire; silent reset stores the smaller
	// set head1:B as fired.
	curr.Checks = []github.Check{failedAt("B", "2026-12-11T10:05:00Z")}
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	if ev := res.EventValues["ci_failed"]; ev.Fired != "head1:B" {
		t.Fatalf("ci_failed after loss = %+v, want fired head1:B", ev)
	}

	// Regaining A fires again.
	curr.Checks = []github.Check{
		failedAt("A", "2026-12-11T10:00:00Z"),
		failedAt("B", "2026-12-11T10:05:00Z"),
	}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed")

	// Failed -> green (ci_passed fires; ci_failed exits to "") ->
	// the same failing set on the same head refires ci_failed.
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T10:00:00Z")}
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")
	curr.Checks = []github.Check{
		failedAt("A", "2026-12-11T10:00:00Z"),
		failedAt("B", "2026-12-11T10:05:00Z"),
	}
	res = h.run(evNow.Add(5*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:A,B" {
		t.Fatalf("refired ci_failed key = %q, want head1:A,B", got)
	}
}

func TestDetectD17ReapprovalAfterInterruptionRefires(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewDecision = "REVIEW_REQUIRED"
	h := newEvHarness(&prev)

	approval := []github.Review{{
		AuthorLogin: "alice", State: "APPROVED",
		SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "head1",
	}}
	curr := prev
	curr.ReviewDecision = "APPROVED"
	curr.LatestReviews = approval
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_approved")

	// Identical re-poll never refires.
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Interruption (decision leaves APPROVED): silent reset for
	// review_approved; the new COMMENTED latest review gains a
	// review_commented member, which fires (B5).
	curr.ReviewDecision = "REVIEW_REQUIRED"
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "COMMENTED",
		SubmittedAt: mustTime("2026-12-11T12:00:00Z"), CommitOid: "head1",
	}}
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_commented")
	if ev := res.EventValues["review_approved"]; ev != (store.EventValue{}) {
		t.Fatalf("review_approved after interruption = %+v, want silent-reset zero", ev)
	}

	// Re-approval by the same reviewer at the same submittedAt
	// refires because fired was reset to "".
	curr.ReviewDecision = "APPROVED"
	curr.LatestReviews = approval
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_approved")
	if got := res.Events[0].DedupKey; got != "alice:2026-12-11T11:00:00Z" {
		t.Fatalf("re-approval key = %q, want alice + original submittedAt", got)
	}
}

func TestDetectD17UpgradeSeedsAwayTransition(t *testing.T) {
	// Upgrade day: a prior snapshot exists but EventValues is
	// absent (only ignored v1 Fired strings would be on disk).
	// The transition into approved+green+ready that landed in the
	// gap is seeded away — the D15 accepted loss — and nothing
	// fires on the first v2 poll.
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewDecision = "REVIEW_REQUIRED"

	curr := evPR()
	curr.ReviewDecision = "APPROVED"
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "APPROVED",
		SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "head1",
	}}

	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
		// EventValues nil: legacy-only state.
	}, evNow)
	wantEvents(t, res)
	wantSeeded := map[string]string{
		"review_approved": "alice:2026-12-11T11:00:00Z",
		"ci_passed":       "head1:2026-12-11T10:00:00Z",
		"ready_to_merge":  "head1",
	}
	for name, want := range wantSeeded {
		if ev := res.EventValues[name]; ev != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("%s = %+v, want seeded {%q %q}", name, ev, want, want)
		}
	}
}

func TestDetectD17ReminderExcludedFromSeeding(t *testing.T) {
	// reminder_due is excluded from D17: it keeps its throttle and
	// fires on a seed poll exactly as in v1, and no EventValue is
	// ever stored for it.
	pr := evPR()
	pr.Checks = []github.Check{pendingCheck("ci")}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))
	waiting := evNow.Add(-72 * time.Hour)

	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &pr, Current: pr, Tracked: tracked, RequireCI: true,
		WaitingSince: &waiting,
	}, evNow)
	wantEvents(t, res, "reminder_due")
	if _, ok := res.EventValues["reminder_due"]; ok {
		t.Fatalf("reminder_due stored in event_values = %v, want excluded from D17", res.EventValues)
	}
	if len(res.EventValues) != 27 {
		t.Fatalf("event_values = %v, want the other 27 dimensions seeded", res.EventValues)
	}
}
