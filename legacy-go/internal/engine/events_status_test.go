package engine

import (
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"testing"
	"time"
)

// B6 (SPEC-HOOKS-V2 section 5.2 manual-flag + status events, D23):
// self_reviewed / team_asked fire on any change of the tracked flag
// timestamp vs the stored Observed (which IS the persisted
// last-seen flag value — no separate StatePR fields), including
// unset; status_changed fires on any derived-status change vs the
// stored previous observed status, with honest from/to.

func TestDetectB6SelfReviewedSetResetUnsetFiresOnceEach(t *testing.T) {
	prev := evPR() // green, no requests: self_review until flagged, then pending_team_ask
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)
	if ev := res.EventValues["self_reviewed"]; ev != (store.EventValue{}) {
		t.Fatalf("seeded self_reviewed = %+v, want zero (unset)", ev)
	}

	// Set between polls, snapshot identical: fires once with the
	// flag timestamp as the value. With no requests and no
	// team-asked mark the derived status moves self_review ->
	// pending_team_ask (row 11), so status_changed rides along.
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(mustTime("2026-12-11T12:30:00Z"))
	res = h.run(evNow.Add(time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "self_reviewed", "status_changed")
	if got := res.Events[1].Context.FromStatus; got != StatusSelfReview {
		t.Fatalf("status_changed from = %q, want %q", got, StatusSelfReview)
	}
	if got := res.Events[1].Context.ToStatus; got != StatusPendingTeamAsk {
		t.Fatalf("status_changed to = %q, want %q", got, StatusPendingTeamAsk)
	}
	if got := res.Events[0].DedupKey; got != "2026-12-11T12:30:00Z" {
		t.Fatalf("self_reviewed key = %q, want flag timestamp", got)
	}
	if ev := res.EventValues["self_reviewed"]; ev != (store.EventValue{Observed: "2026-12-11T12:30:00Z", Fired: "2026-12-11T12:30:00Z"}) {
		t.Fatalf("self_reviewed value after set = %+v, want seeded-by-fire timestamp", ev)
	}
	// from/to placeholders are status_changed-only.
	if res.Events[0].Context.FromStatus != "" || res.Events[0].Context.ToStatus != "" {
		t.Fatalf("self_reviewed from/to = %q/%q, want empty", res.Events[0].Context.FromStatus, res.Events[0].Context.ToStatus)
	}

	// Identical re-poll: silent.
	res = h.run(evNow.Add(2*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res)

	// Reset to a new timestamp (hand edit / re-mark after unset
	// cycles): fires again with the new value. Status stays
	// pending_team_ask, so no status_changed rides along.
	tracked.SelfReviewedAt = timePtr(mustTime("2026-12-11T14:30:00Z"))
	res = h.run(evNow.Add(3*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "self_reviewed")
	if got := res.Events[0].DedupKey; got != "2026-12-11T14:30:00Z" {
		t.Fatalf("reset self_reviewed key = %q, want new timestamp", got)
	}

	// Unset (pr mark self-reviewed --unset clears the tracking
	// timestamp): fires with value "". Any change fires, unset
	// included (spec section 5.2: timestamp differs from last-seen).
	// Manual unset is the one deliberate step back: status returns
	// pending_team_ask -> self_review, so status_changed fires too.
	tracked.SelfReviewedAt = nil
	res = h.run(evNow.Add(4*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "self_reviewed", "status_changed")
	if got := res.Events[1].Context.FromStatus; got != StatusPendingTeamAsk {
		t.Fatalf("unset status_changed from = %q, want %q", got, StatusPendingTeamAsk)
	}
	if got := res.Events[1].Context.ToStatus; got != StatusSelfReview {
		t.Fatalf("unset status_changed to = %q, want %q", got, StatusSelfReview)
	}
	if got := res.Events[0].DedupKey; got != "" {
		t.Fatalf("unset self_reviewed key = %q, want empty", got)
	}
	if ev := res.EventValues["self_reviewed"]; ev != (store.EventValue{}) {
		t.Fatalf("self_reviewed value after unset = %+v, want zero", ev)
	}

	// Still unset: silent. Set again (even to a previously seen
	// timestamp): fires, because fired now holds "".
	res = h.run(evNow.Add(5*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res)
	tracked.SelfReviewedAt = timePtr(mustTime("2026-12-11T12:30:00Z"))
	res = h.run(evNow.Add(6*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "self_reviewed", "status_changed")
	if got := res.Events[0].DedupKey; got != "2026-12-11T12:30:00Z" {
		t.Fatalf("re-set self_reviewed key = %q, want timestamp again", got)
	}
	if got := res.Events[1].Context.FromStatus; got != StatusSelfReview {
		t.Fatalf("re-set status_changed from = %q, want %q", got, StatusSelfReview)
	}
	if got := res.Events[1].Context.ToStatus; got != StatusPendingTeamAsk {
		t.Fatalf("re-set status_changed to = %q, want %q", got, StatusPendingTeamAsk)
	}
}

func TestDetectB6TeamAskedSetResetUnsetFires(t *testing.T) {
	// Requests already outstanding, so the derived status is
	// awaiting_review before and after every flag change: only
	// team_asked itself fires (no status_changed noise).
	prev := evPR()
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&prev)

	res := h.run(evNow, prev, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	tracked := baseTracked()
	tracked.TeamAskedAt = timePtr(mustTime("2026-12-11T12:30:00Z"))
	res = h.run(evNow.Add(time.Hour), prev, tracked, evStepOpts{})
	wantEvents(t, res, "team_asked")
	if got := res.Events[0].DedupKey; got != "2026-12-11T12:30:00Z" {
		t.Fatalf("team_asked key = %q, want flag timestamp", got)
	}

	// Identical re-poll: silent.
	res = h.run(evNow.Add(2*time.Hour), prev, tracked, evStepOpts{})
	wantEvents(t, res)

	// Re-mark at a new timestamp (pr mark team-asked resets):
	// fires with the new timestamp.
	tracked.TeamAskedAt = timePtr(mustTime("2026-12-11T15:00:00Z"))
	res = h.run(evNow.Add(3*time.Hour), prev, tracked, evStepOpts{})
	wantEvents(t, res, "team_asked")
	if got := res.Events[0].DedupKey; got != "2026-12-11T15:00:00Z" {
		t.Fatalf("reset team_asked key = %q, want new timestamp", got)
	}

	// Cleared flag (no CLI unset for team-asked; the tracking line
	// removed by hand): fires with "" like self_reviewed unset.
	tracked.TeamAskedAt = nil
	res = h.run(evNow.Add(4*time.Hour), prev, tracked, evStepOpts{})
	wantEvents(t, res, "team_asked")
	if got := res.Events[0].DedupKey; got != "" {
		t.Fatalf("unset team_asked key = %q, want empty", got)
	}
}

func TestDetectB6FlagsSeedSilentlyOnFirstPollAndUpgrade(t *testing.T) {
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(mustTime("2026-12-11T10:00:00Z"))
	tracked.TeamAskedAt = timePtr(mustTime("2026-12-11T11:00:00Z"))

	// First-ever poll (Previous nil, no stored values): flags
	// already set seed silently; only pr_added (the D15 exemption)
	// fires, and the seeded flag/status values are persisted.
	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: evPR(), Tracked: tracked, RequireCI: true,
	}, evNow)
	wantEvents(t, res, "pr_added")
	if ev := res.EventValues["self_reviewed"]; ev != (store.EventValue{Observed: "2026-12-11T10:00:00Z", Fired: "2026-12-11T10:00:00Z"}) {
		t.Fatalf("first-poll self_reviewed = %+v, want seeded timestamp", ev)
	}
	if ev := res.EventValues["team_asked"]; ev != (store.EventValue{Observed: "2026-12-11T11:00:00Z", Fired: "2026-12-11T11:00:00Z"}) {
		t.Fatalf("first-poll team_asked = %+v, want seeded timestamp", ev)
	}
	// Status with team_asked set and no requests: awaiting_review.
	if ev := res.EventValues["status_changed"]; ev != (store.EventValue{Observed: "awaiting_review", Fired: "awaiting_review"}) {
		t.Fatalf("first-poll status_changed = %+v, want seeded awaiting_review", ev)
	}

	// Upgrade day (Previous exists, no stored values, flags set):
	// everything seeds silently, nothing fires (D15 accepted loss).
	prev := evPR()
	res = Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: evPR(), Tracked: tracked, RequireCI: true,
	}, evNow)
	wantEvents(t, res)
	if ev := res.EventValues["self_reviewed"]; ev.Fired != "2026-12-11T10:00:00Z" {
		t.Fatalf("upgrade self_reviewed = %+v, want seeded timestamp", ev)
	}
}

func TestDetectB6StatusChangedFlagCausedHonestFrom(t *testing.T) {
	// No review requests: status is self_review until team_asked
	// is marked, then awaiting_review (derivation row 10 second
	// clause). The before-derivation reuses the CURRENT tracked
	// flags, so it would compute awaiting_review for "before" too
	// and hide the transition — the stored observed status is the
	// honest from.
	prev := evPR()
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)
	if ev := res.EventValues["status_changed"]; ev != (store.EventValue{Observed: "self_review", Fired: "self_review"}) {
		t.Fatalf("seeded status_changed = %+v, want self_review", ev)
	}

	tracked := baseTracked()
	tracked.TeamAskedAt = timePtr(mustTime("2026-12-11T12:30:00Z"))
	res = h.run(evNow.Add(time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "team_asked", "status_changed")
	st := res.Events[1]
	if st.Context.FromStatus != StatusSelfReview || st.Context.ToStatus != StatusAwaitingReview {
		t.Fatalf("status_changed from/to = %q/%q, want self_review/awaiting_review", st.Context.FromStatus, st.Context.ToStatus)
	}
	if got := st.DedupKey; got != "awaiting_review" {
		t.Fatalf("status_changed key = %q, want new status", got)
	}
	// Non-status events in the same poll carry empty from/to.
	if res.Events[0].Context.FromStatus != "" || res.Events[0].Context.ToStatus != "" {
		t.Fatalf("team_asked from/to = %q/%q, want empty", res.Events[0].Context.FromStatus, res.Events[0].Context.ToStatus)
	}

	// Identical re-poll: neither refires.
	res = h.run(evNow.Add(2*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res)

	// Unset team_asked: status falls back to self_review, again
	// with the honest stored from (awaiting_review).
	tracked.TeamAskedAt = nil
	res = h.run(evNow.Add(3*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "team_asked", "status_changed")
	if got := res.Events[1].Context.FromStatus; got != StatusAwaitingReview {
		t.Fatalf("unset status_changed from = %q, want awaiting_review", got)
	}
	if got := res.Events[1].Context.ToStatus; got != StatusSelfReview {
		t.Fatalf("unset status_changed to = %q, want self_review", got)
	}
}

func TestDetectPendingTeamAskToAwaitingOnTeamAsked(t *testing.T) {
	// Seeded already self-reviewed with no requests and no
	// team-asked mark: derived status is pending_team_ask. The
	// owner pressing T (team_asked set) is the core journey out
	// of that status: team_asked + status_changed
	// pending_team_ask -> awaiting_review, then silence.
	prev := evPR()
	h := newEvHarness(&prev)

	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(mustTime("2026-12-11T10:00:00Z"))
	res := h.run(evNow, evPR(), tracked, evStepOpts{})
	wantEvents(t, res)
	if ev := res.EventValues["status_changed"]; ev != (store.EventValue{Observed: "pending_team_ask", Fired: "pending_team_ask"}) {
		t.Fatalf("seeded status_changed = %+v, want pending_team_ask", ev)
	}

	tracked.TeamAskedAt = timePtr(mustTime("2026-12-11T12:30:00Z"))
	res = h.run(evNow.Add(time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res, "team_asked", "status_changed")
	st := res.Events[1]
	if st.Context.FromStatus != StatusPendingTeamAsk || st.Context.ToStatus != StatusAwaitingReview {
		t.Fatalf("status_changed from/to = %q/%q, want pending_team_ask/awaiting_review", st.Context.FromStatus, st.Context.ToStatus)
	}
	if got := st.DedupKey; got != "awaiting_review" {
		t.Fatalf("status_changed key = %q, want awaiting_review", got)
	}

	// Identical re-poll: neither refires.
	res = h.run(evNow.Add(2*time.Hour), evPR(), tracked, evStepOpts{})
	wantEvents(t, res)
}

func TestDetectB6StatusChangedStackCaused(t *testing.T) {
	lowerOpen := []Sibling{{Number: 7001, Position: 1, State: "OPEN"}, {Number: 7002, Position: 2, State: "OPEN"}}
	lowerMerged := []Sibling{{Number: 7001, Position: 1, State: "MERGED"}, {Number: 7002, Position: 2, State: "OPEN"}}

	prev := evPR()
	prev.ReviewDecision = "APPROVED"
	h := newEvHarness(&prev)
	tracked := baseTracked()
	tracked.Stack = 2
	pr := evPR()
	pr.ReviewDecision = "APPROVED"

	// Blocked seed poll: status is approved (row 9), not ready.
	res := h.run(evNow, pr, tracked, evStepOpts{beforeSiblings: lowerOpen, afterSiblings: lowerOpen})
	wantEvents(t, res)

	// Sibling merges between polls: ready_to_merge +
	// stack_unblocked fire, and status_changed rides last with
	// from = the blocked status (approved), to = ready_to_merge.
	res = h.run(evNow.Add(time.Hour), pr, tracked, evStepOpts{beforeSiblings: lowerOpen, afterSiblings: lowerMerged})
	wantEvents(t, res, "stack_unblocked", "ready_to_merge", "status_changed")
	st := res.Events[2]
	if st.Context.FromStatus != StatusApproved || st.Context.ToStatus != StatusReadyToMerge {
		t.Fatalf("stack-caused from/to = %q/%q, want approved/ready_to_merge", st.Context.FromStatus, st.Context.ToStatus)
	}
}

func TestDetectB6StatusChangedDoubleFiresWithCIPassed(t *testing.T) {
	// D23 documentation: no suppression between status_changed and
	// the specific events — configuring both hooks fires both.
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	h := newEvHarness(&prev)

	res := h.run(evNow, prev, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR() // green again: ci_pending -> self_review
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")
	st := res.Events[1]
	if st.Context.FromStatus != StatusCIPending || st.Context.ToStatus != StatusSelfReview {
		t.Fatalf("double-fire from/to = %q/%q, want ci_pending/self_review", st.Context.FromStatus, st.Context.ToStatus)
	}

	// Identical re-poll: neither refires.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Back into pending: ci_pending + status_changed again
	// (A -> B -> A oscillation refires; fired tracks observed).
	curr.Checks = []github.Check{pendingCheck("ci")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_pending", "status_changed")
	if got := res.Events[1].Context.FromStatus; got != StatusSelfReview {
		t.Fatalf("oscillation from = %q, want self_review", got)
	}
}

func TestDetectB6StatusChangedAfterReminderDue(t *testing.T) {
	// Section 3 order: ... reminder_due, status_changed LAST.
	// One poll carries ci_pending (status flip) and a due reminder.
	prev := evPR() // green + request: awaiting_review
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&prev)
	h.waiting = timePtr(evNow.Add(-49 * time.Hour))
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))

	curr := evPR()
	curr.Checks = []github.Check{pendingCheck("ci")}
	curr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	res := h.run(evNow, curr, tracked, evStepOpts{})
	wantEvents(t, res, "ci_pending", "reminder_due", "status_changed")
	st := res.Events[2]
	if st.Context.FromStatus != StatusAwaitingReview || st.Context.ToStatus != StatusCIPending {
		t.Fatalf("reminder-poll from/to = %q/%q, want awaiting_review/ci_pending", st.Context.FromStatus, st.Context.ToStatus)
	}
}

func TestDetectB6FlagOrderAfterBaseRetargeted(t *testing.T) {
	// Section 3 placements: title_changed, base_retargeted,
	// self_reviewed, team_asked, (reminder_due), status_changed.
	// One poll with a base change and both flags newly set (the
	// team_asked mark also flips self_review -> awaiting_review).
	prev := evPR()
	h := newEvHarness(&prev)

	res := h.run(evNow, evPR(), baseTracked(), evStepOpts{})
	wantEvents(t, res)

	curr := evPR()
	curr.BaseRefName = "develop"
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(mustTime("2026-12-11T12:30:00Z"))
	tracked.TeamAskedAt = timePtr(mustTime("2026-12-11T12:31:00Z"))
	res = h.run(evNow.Add(time.Hour), curr, tracked, evStepOpts{})
	wantEvents(t, res, "base_retargeted", "self_reviewed", "team_asked", "status_changed")
}
