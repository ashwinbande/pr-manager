package engine

import (
	"strings"
	"testing"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// B5 (SPEC-HOOKS-V2 section 5.2 batch 2, review activity): the six
// new PR events run through the B2 D17 two-value rule — absent
// values seed silently, member loss exits silently, gains refire.

func b5Review(login, state, submitted string) github.Review {
	return github.Review{
		AuthorLogin: login, State: state,
		SubmittedAt: mustTime(submitted), CommitOid: "head1",
	}
}

func b5PendingCheck(started string) github.Check {
	return github.Check{
		Name: "ci", Kind: "CheckRun", Status: "IN_PROGRESS",
		StartedAt: mustTime(started),
	}
}

func TestDetectB5ReviewCommentedGainLeaveRegain(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.LatestReviews = []github.Review{b5Review("alice", "COMMENTED", "2026-12-11T13:00:00Z")}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_commented")
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T13:00:00Z" {
		t.Fatalf("review_commented key = %q, want user:alice + submittedAt", got)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("review_commented reviewer = %q, want alice", got)
	}

	// Identical re-poll: no member gained, no refire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Alice's latest review becomes APPROVED: the COMMENTED member
	// leaves the set — silent D17 exit, no event.
	curr.LatestReviews = []github.Review{b5Review("alice", "APPROVED", "2026-12-11T14:00:00Z")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// A fresh comment (new submittedAt) gains a member again and
	// refires even though the reviewer is the same.
	curr.LatestReviews = []github.Review{b5Review("alice", "COMMENTED", "2026-12-11T15:00:00Z")}
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_commented")
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T15:00:00Z" {
		t.Fatalf("re-gained review_commented key = %q, want new submittedAt member", got)
	}
}

func TestDetectB5ReviewCommentedCoalescesTwoReviewers(t *testing.T) {
	// D16: two reviewers commenting between polls are ONE event
	// whose value is the full sorted set; {{reviewer}} is the
	// pickLatestReview winner (equal submittedAt -> identity asc).
	prev := evPR()
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.LatestReviews = []github.Review{
		b5Review("bob", "COMMENTED", "2026-12-11T13:00:00Z"),
		b5Review("alice", "COMMENTED", "2026-12-11T13:00:00Z"),
		b5Review("carol", "COMMENTED", "2026-12-11T12:30:00Z"),
	}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_commented")
	wantKey := "user:alice:2026-12-11T13:00:00Z,user:bob:2026-12-11T13:00:00Z,user:carol:2026-12-11T12:30:00Z"
	if got := res.Events[0].DedupKey; got != wantKey {
		t.Fatalf("coalesced key = %q, want %q", got, wantKey)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("coalesced reviewer = %q, want alice (tie-break identity asc)", got)
	}
}

func TestDetectB5ReviewCommentedSameAuthorDoubleCommentOneEvent(t *testing.T) {
	// latestReviews is latest-per-author: two COMMENTED entries for
	// one author fold to the latest submittedAt, one set member,
	// one event.
	prev := evPR()
	h := newEvHarness(&prev)
	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.LatestReviews = []github.Review{
		b5Review("alice", "COMMENTED", "2026-12-11T13:00:00Z"),
		b5Review("alice", "COMMENTED", "2026-12-11T13:30:00Z"),
	}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_commented")
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T13:30:00Z" {
		t.Fatalf("double-comment key = %q, want only the latest member", got)
	}
}

func TestDetectB5ReviewDismissedByAbsenceAndState(t *testing.T) {
	// Absence: alice (APPROVED) and bob (CHANGES_REQUESTED) both
	// vanish from latestReviews in one poll -> one coalesced
	// dismissed event; re-review clears the set silently; a second
	// dismissal (new submittedAt) refires.
	prev := evPR()
	prev.ReviewDecision = "APPROVED"
	prev.LatestReviews = []github.Review{
		b5Review("alice", "APPROVED", "2026-12-11T11:00:00Z"),
		b5Review("bob", "CHANGES_REQUESTED", "2026-12-11T10:00:00Z"),
	}
	h := newEvHarness(&prev)
	res := h.run(evNow, prev, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.LatestReviews = []github.Review{}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_dismissed", "status_changed")
	wantKey := "user:alice:2026-12-11T11:00:00Z,user:bob:2026-12-11T10:00:00Z"
	if got := res.Events[0].DedupKey; got != wantKey {
		t.Fatalf("dismissed-by-absence key = %q, want %q (previous submittedAts)", got, wantKey)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("dismissed reviewer = %q, want alice (latest previous review)", got)
	}

	// Still absent: silent (prev snapshot has no approved/CR
	// latest review left to dismiss).
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Re-review clears the dismissed set silently (approval event
	// only; the dismissed set shrinks to empty with no event).
	curr.ReviewDecision = "APPROVED"
	curr.LatestReviews = []github.Review{b5Review("alice", "APPROVED", "2026-12-11T14:00:00Z")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_approved", "ready_to_merge", "status_changed")

	// Dismissed again: refires with the re-review's submittedAt.
	curr.ReviewDecision = ""
	curr.LatestReviews = []github.Review{}
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_dismissed", "status_changed")
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T14:00:00Z" {
		t.Fatalf("second dismissal key = %q, want alice + re-review submittedAt", got)
	}

	// DISMISSED state (review present, state flipped): same
	// behaviour on a fresh harness.
	prev2 := evPR()
	prev2.ReviewDecision = "APPROVED"
	prev2.LatestReviews = []github.Review{b5Review("alice", "APPROVED", "2026-12-11T11:00:00Z")}
	h2 := newEvHarness(&prev2)
	res = h2.run(evNow, prev2, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr2 := evPR()
	curr2.LatestReviews = []github.Review{b5Review("alice", "DISMISSED", "2026-12-11T11:00:00Z")}
	res = h2.run(evNow.Add(time.Hour), curr2, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_dismissed", "status_changed")
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T11:00:00Z" {
		t.Fatalf("dismissed-by-state key = %q, want previous approved member", got)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("dismissed-by-state reviewer = %q, want alice", got)
	}

	// Still DISMISSED: silent. Re-approve, then dismiss again
	// refires.
	res = h2.run(evNow.Add(2*time.Hour), curr2, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr2.ReviewDecision = "APPROVED"
	curr2.LatestReviews = []github.Review{b5Review("alice", "APPROVED", "2026-12-11T15:00:00Z")}
	res = h2.run(evNow.Add(3*time.Hour), curr2, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_approved", "ready_to_merge", "status_changed")
	curr2.ReviewDecision = ""
	curr2.LatestReviews = []github.Review{b5Review("alice", "DISMISSED", "2026-12-11T15:00:00Z")}
	res = h2.run(evNow.Add(4*time.Hour), curr2, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_dismissed", "status_changed")
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T15:00:00Z" {
		t.Fatalf("second dismissed-by-state key = %q, want re-approval submittedAt", got)
	}
}

func TestDetectB5ReviewDismissedReviewerGainedOnly(t *testing.T) {
	// LOW-2: {{reviewer}} for review_dismissed comes from gained
	// members only. Seed a stored dismissed set already containing
	// alice's member; alice (later submittedAt) and bob both leave
	// the approved set this poll, so only bob's member is gained
	// and bob is the reviewer despite alice outranking him.
	prev := evPR()
	prev.ReviewDecision = "APPROVED"
	prev.LatestReviews = []github.Review{
		b5Review("alice", "APPROVED", "2026-12-11T14:00:00Z"),
		b5Review("bob", "APPROVED", "2026-12-11T11:00:00Z"),
	}
	curr := evPR()
	curr.LatestReviews = []github.Review{}
	seededAlice := "user:alice:2026-12-11T14:00:00Z"
	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
		EventValues: map[string]store.EventValue{
			"review_dismissed": {Observed: seededAlice, Fired: seededAlice},
		},
	}, evNow)
	// Only review_dismissed is seeded here: status_changed has no
	// stored value, so it seeds silently (D15) and does not fire.
	wantEvents(t, res, "review_dismissed")
	if got := res.Events[0].Context.Reviewer; got != "bob" {
		t.Fatalf("review_dismissed reviewer = %q, want bob (gained only)", got)
	}
	if got := res.Events[0].DedupKey; got != "user:alice:2026-12-11T14:00:00Z,user:bob:2026-12-11T11:00:00Z" {
		t.Fatalf("review_dismissed key = %q, want full current dismissed set", got)
	}
}

func TestDetectB5ReviewerRequestedGains(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)
	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// User alice and Team alice are distinct identities.
	curr := evPR()
	curr.ReviewRequests = []github.ReviewRequest{
		userRequest("alice"),
		{Kind: "Team", Slug: "alice"},
	}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "reviewer_requested", "status_changed")
	if got := res.Events[0].DedupKey; got != "team:alice,user:alice" {
		t.Fatalf("reviewer_requested key = %q, want distinct team+user identities sorted", got)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("reviewer_requested context reviewer = %q, want alice (name part)", got)
	}
	if got := res.Events[0].Context.Reviewers; len(got) != 2 || got[0] != "alice" || got[1] != "alice" {
		t.Fatalf("pending reviewers = %v, want both snapshot-order alices unchanged", got)
	}

	// Identical re-poll: no gain, no refire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// A further gain fires with the full current identity set and
	// the gained login as reviewer.
	curr.ReviewRequests = append(curr.ReviewRequests, userRequest("bob"))
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "reviewer_requested")
	if got := res.Events[0].DedupKey; got != "team:alice,user:alice,user:bob" {
		t.Fatalf("second reviewer_requested key = %q, want full sorted set", got)
	}
	if got := res.Events[0].Context.Reviewer; got != "bob" {
		t.Fatalf("second reviewer_requested reviewer = %q, want bob (the gained identity)", got)
	}
}

func TestDetectB5ReviewerRemovedSuppressionAndInvisibility(t *testing.T) {
	prev := evPR()
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice"), userRequest("bob")}
	h := newEvHarness(&prev)

	res := h.run(evNow, prev, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Alice removed, no review by alice since last poll: fires.
	// (h.lastPoll is now evNow.)
	curr := evPR()
	curr.ReviewRequests = []github.ReviewRequest{userRequest("bob")}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "reviewer_removed")
	if got := res.Events[0].DedupKey; got != "user:alice" {
		t.Fatalf("reviewer_removed key = %q, want user:alice", got)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("reviewer_removed reviewer = %q, want alice", got)
	}

	// Alice re-requested: reviewer_requested fires. (h.lastPoll is
	// now evNow+2h after this run.)
	curr.ReviewRequests = []github.ReviewRequest{userRequest("alice"), userRequest("bob")}
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "reviewer_requested")

	// Request -> review -> remove between polls is suppressed by
	// the review-after-last_poll_at check (alice commented at
	// evNow+2h30m, after the evNow+2h last poll): only the
	// commented gain fires.
	curr.ReviewRequests = []github.ReviewRequest{userRequest("bob")}
	curr.LatestReviews = []github.Review{b5Review("alice", "COMMENTED", "2026-12-11T14:30:00Z")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "review_commented")

	// Request+remove inside one poll interval is invisible: the
	// identical snapshot shows neither, so nothing fires (and
	// nothing crashes).
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Alice requested again, then removed with only her OLD review
	// (14:30, before the evNow+5h last poll): not suppressed,
	// reviewer_removed fires.
	curr.ReviewRequests = []github.ReviewRequest{userRequest("alice"), userRequest("bob")}
	res = h.run(evNow.Add(5*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "reviewer_requested")
	curr.ReviewRequests = []github.ReviewRequest{userRequest("bob")}
	res = h.run(evNow.Add(6*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "reviewer_removed")
	if got := res.Events[0].DedupKey; got != "user:alice" {
		t.Fatalf("later reviewer_removed key = %q, want user:alice", got)
	}
}

func TestDetectB5ThreadsResolved(t *testing.T) {
	prev := evPR()
	prev.UnresolvedThreadCount = 2
	h := newEvHarness(&prev)

	curr := evPR()
	curr.UnresolvedThreadCount = 2
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// 2 -> 0: threads_resolved fires; epoch already incremented on
	// the decrease, so the key is head:0:1.
	curr.UnresolvedThreadCount = 0
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "threads_resolved")
	if got := res.Events[0].DedupKey; got != "head1:0:1" {
		t.Fatalf("threads_resolved key = %q, want head1:0:1", got)
	}
	if res.UnresolvedEpoch != 1 {
		t.Fatalf("epoch after resolve = %d, want 1", res.UnresolvedEpoch)
	}

	// 0 -> 0: no fire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Resolve -> new thread -> resolve refires (new epoch).
	curr.UnresolvedThreadCount = 1
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_unresolved_comment")
	curr.UnresolvedThreadCount = 0
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "threads_resolved")
	if got := res.Events[0].DedupKey; got != "head1:0:2" {
		t.Fatalf("second threads_resolved key = %q, want head1:0:2", got)
	}
}

func TestDetectB5CIPendingTransitions(t *testing.T) {
	prev := evPR() // green
	h := newEvHarness(&prev)
	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Green -> pending with a startedAt carries head + startedAt.
	curr := evPR()
	curr.Checks = []github.Check{b5PendingCheck("2026-12-11T13:00:00Z")}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_pending", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:2026-12-11T13:00:00Z" {
		t.Fatalf("ci_pending key = %q, want head + startedAt", got)
	}

	// Pending -> pending, same head and value: no fire.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Pending -> pending, same head, later startedAt (check
	// restarted): MED-1 owner ruling — ci_pending fires only on
	// entering pending, so no fire here.
	curr.Checks = []github.Check{b5PendingCheck("2026-12-11T14:00:00Z")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Pending -> pending on a new head: still no ci_pending
	// (MED-1); new_commits covers the push.
	curr.HeadRefOid = "head2"
	curr.Checks = []github.Check{b5PendingCheck("2026-12-11T15:00:00Z")}
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_commits")
	if got := res.Events[0].DedupKey; got != "head2" {
		t.Fatalf("new_commits key = %q, want head2", got)
	}

	// Pending -> failed: ci_failed only, no ci_pending.
	curr.Checks = []github.Check{failedAt("ci", "2026-12-11T15:30:00Z")}
	res = h.run(evNow.Add(5*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")

	// Failed -> pending: ci_pending fires again (the failed poll's
	// "" sentinel reset fired).
	curr.Checks = []github.Check{b5PendingCheck("2026-12-11T16:00:00Z")}
	res = h.run(evNow.Add(6*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_pending", "status_changed")
}

func TestDetectB5CIPendingValueFallsBackToCompletedAt(t *testing.T) {
	// No pending check carries a startedAt (StatusContext shape /
	// pre-B3 snapshot): the value falls back to the latest
	// completedAt among the head's checks.
	prev := evPR()
	h := newEvHarness(&prev)
	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.Checks = []github.Check{
		greenAt("ci", "2026-12-11T10:00:00Z"),
		{Name: "lint", Kind: "CheckRun", Status: "IN_PROGRESS", CompletedAt: mustTime("2026-12-11T12:45:00Z")},
	}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_pending", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:2026-12-11T12:45:00Z" {
		t.Fatalf("ci_pending fallback key = %q, want head + latest completedAt", got)
	}
}

func TestDetectB5PollOrderWithinReviewActivityPoll(t *testing.T) {
	// One poll carrying the whole B5 batch: B5 placements after
	// review_changes_requested, threads_resolved after
	// new_unresolved_comment's slot, ci_pending ahead of
	// ci_passed's slot (existing relative order kept; B7 owns the
	// final section 3 reconciliation).
	prev := evPR()
	prev.ReviewDecision = "APPROVED"
	prev.UnresolvedThreadCount = 1
	prev.LatestReviews = []github.Review{b5Review("alice", "APPROVED", "2026-12-11T11:00:00Z")}
	prev.ReviewRequests = []github.ReviewRequest{userRequest("bob"), userRequest("dave")}
	h := newEvHarness(&prev)

	curr := evPR()
	curr.LatestReviews = []github.Review{b5Review("bob", "COMMENTED", "2026-12-11T13:00:00Z")}
	curr.ReviewRequests = []github.ReviewRequest{userRequest("bob"), userRequest("carol")}
	curr.Checks = []github.Check{b5PendingCheck("2026-12-11T13:05:00Z")}
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res,
		"review_commented",
		"review_dismissed",
		"reviewer_requested",
		"reviewer_removed",
		"threads_resolved",
		"ci_pending",
		"status_changed")
	reviewers := []string{"bob", "alice", "carol", "dave", "", "", ""}
	for i, want := range reviewers {
		if got := res.Events[i].Context.Reviewer; got != want {
			t.Errorf("event %s reviewer = %q, want %q", res.Events[i].Name, got, want)
		}
	}
	if !strings.Contains(res.Events[3].DedupKey, "user:dave") {
		t.Fatalf("reviewer_removed key = %q, want user:dave", res.Events[3].DedupKey)
	}
}
