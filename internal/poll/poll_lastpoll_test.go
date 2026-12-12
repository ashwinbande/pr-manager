package poll_test

import (
	"pr-manager/internal/core"
	"pr-manager/internal/store"
	"testing"
	"time"
)

// B1: PollOnce sets per-PR last_poll_at on successful fetch only —
// advances per fetch, and does not advance on a poll that does not
// fetch (terminal PR poll3).
func TestPollOnceSetsLastPollAtOnFetchOnly(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1 merged", state: "MERGED", decision: "APPROVED"}}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002)

	poll1 := *now
	mustPoll(t, &poller)
	entry, _ := snapshotOf(t, st, backend7002)
	if entry.LastPollAt == nil || !entry.LastPollAt.Equal(poll1) {
		t.Fatalf("poll1 last_poll_at = %v, want %v", entry.LastPollAt, poll1)
	}

	*now = now.Add(time.Hour)
	poll2 := *now
	mustPoll(t, &poller)
	entry, _ = snapshotOf(t, st, backend7002)
	if entry.LastPollAt == nil || !entry.LastPollAt.Equal(poll2) {
		t.Fatalf("poll2 last_poll_at = %v, want %v (advanced on fetch)", entry.LastPollAt, poll2)
	}

	// Poll3: terminal snapshot is never refetched — no gh call, and
	// last_poll_at must stay at poll2.
	*now = now.Add(time.Hour)
	mustPoll(t, &poller)
	entry, _ = snapshotOf(t, st, backend7002)
	if entry.LastPollAt == nil || !entry.LastPollAt.Equal(poll2) {
		t.Fatalf("poll3 (unfetched) last_poll_at = %v, want unchanged %v", entry.LastPollAt, poll2)
	}
}

// B5 poll-level: reviewer_removed suppression uses this PR's
// per-PR last_poll_at (StatePR.LastPollAt, threaded into
// DetectInput by PollOnce since B5), not a global poll time.
// Alice reviews after poll1's fetch and disappears from
// reviewRequests by poll2: the removal is suppressed (only the
// commented gain fires). Once a later poll has observed her
// review (poll3), removing her request at poll4 fires
// reviewer_removed — her review predates poll3's fetch.
func TestPollB5ReviewerRemovedPerPRLastPollAt(t *testing.T) {
	spec := func(requests []requestSpec, reviews []reviewSpec) prSpec {
		return prSpec{
			repo: backendRepo, number: 7002, title: "w",
			checks:   pendingCI(),
			requests: requests,
			reviews:  reviews,
		}
	}
	aliceReq := []requestSpec{{kind: "User", login: "alice"}}
	aliceCommented := []reviewSpec{{login: "alice", state: "COMMENTED", submitted: "2026-12-11T12:30:00Z"}}
	responses := writeScenario(t,
		chunkPayload([]prSpec{spec(aliceReq, nil)}),
		chunkPayload([]prSpec{spec(nil, aliceCommented)}),
		chunkPayload([]prSpec{spec(aliceReq, aliceCommented)}),
		chunkPayload([]prSpec{spec(nil, aliceCommented)}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002)

	// Poll 1 (12:00): first sighting, alice requested. Per-PR
	// last_poll_at seeds to this fetch time.
	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")
	entry, _ := snapshotOf(t, st, backend7002)
	if entry.LastPollAt == nil || !entry.LastPollAt.Equal(time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("poll1 last_poll_at = %v, want 12:00", entry.LastPollAt)
	}

	// Poll 2 (13:00): alice reviewed at 12:30 (after poll1's
	// per-PR last_poll_at) and is no longer requested. The
	// removal is suppressed; only review_commented fires.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "review_commented")
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("poll2 reviewer = %q, want alice", got)
	}

	// Poll 3 (14:00): alice requested again; her (already
	// observed) comment gains nothing new.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "reviewer_requested")

	// Poll 4 (15:00): alice removed again, but her only review
	// (12:30) predates poll3's per-PR last_poll_at (14:00), so
	// reviewer_removed fires.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "reviewer_removed")
	if got := res.Events[0].DedupKey; got != "user:alice" {
		t.Fatalf("poll4 reviewer_removed key = %q, want user:alice", got)
	}
	if got := res.Events[0].Context.Reviewer; got != "alice" {
		t.Fatalf("poll4 reviewer = %q, want alice", got)
	}
}

// B6 poll-level: manual flags are poll-detected (the CLI/core mark
// writes tracking only; the next PollOnce fires self_reviewed).
// Marking via core between polls fires exactly once on the next
// poll; unmarking via the same core path the CLI --unset uses
// fires again with an empty value. The snapshot is identical
// every poll and the status stays ci_pending (pending checks
// outrank the flags), so no other event rides along.
func TestPollB6MarkViaCoreFiresNextPollOnly(t *testing.T) {
	spec := prSpec{
		repo: backendRepo, number: 7002, title: "w",
		checks: pendingCI(),
	}
	responses := writeScenario(t,
		chunkPayload([]prSpec{spec}),
		chunkPayload([]prSpec{spec}),
		chunkPayload([]prSpec{spec}),
		chunkPayload([]prSpec{spec}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7002)
	svc := &core.Service{Store: st, Now: func() time.Time { return *now }}
	ref := core.PRRef{Raw: backend7002}

	// Poll 1 (12:00): first sighting seeds the flag dimensions.
	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added")
	entry, _ := snapshotOf(t, st, backend7002)
	if ev := entry.EventValues["self_reviewed"]; ev != (store.EventValue{}) {
		t.Fatalf("poll1 self_reviewed = %+v, want seeded zero (unset)", ev)
	}

	// Owner marks self-reviewed at 12:30 via core (the
	// `pr mark self-reviewed` path; CLI never fires hooks).
	*now = time.Date(2026, 12, 11, 12, 30, 0, 0, time.UTC)
	marked, err := svc.MarkSelfReviewed(ref, false)
	if err != nil || marked.PR.SelfReviewedAt == nil || !marked.PR.SelfReviewedAt.Equal(*now) {
		t.Fatalf("MarkSelfReviewed = %+v err=%v, want stamped %v", marked, err, *now)
	}

	// Poll 2 (13:00): self_reviewed fires with the flag timestamp,
	// and the single-PR feature's all_self_reviewed flips with it
	// (C2, after the PR events).
	*now = now.Add(30 * time.Minute)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "self_reviewed", "all_self_reviewed")
	if got := res.Events[0].DedupKey; got != "2026-12-11T12:30:00Z" {
		t.Fatalf("poll2 self_reviewed key = %q, want 2026-12-11T12:30:00Z", got)
	}
	entry, _ = snapshotOf(t, st, backend7002)
	if ev := entry.EventValues["self_reviewed"]; ev != (store.EventValue{Observed: "2026-12-11T12:30:00Z", Fired: "2026-12-11T12:30:00Z"}) {
		t.Fatalf("poll2 persisted self_reviewed = %+v, want flag timestamp", ev)
	}

	// Poll 3 (14:00): identical snapshot and flag — silent.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res)

	// Owner unsets at 14:30 via core (the --unset path clears
	// self_reviewed_at in tracking).
	*now = now.Add(30 * time.Minute)
	unmarked, err := svc.MarkSelfReviewed(ref, true)
	if err != nil || unmarked.PR.SelfReviewedAt != nil {
		t.Fatalf("MarkSelfReviewed(unset) = %+v err=%v, want cleared", unmarked, err)
	}

	// Poll 4 (15:00): the unset fires self_reviewed with "".
	*now = now.Add(30 * time.Minute)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "self_reviewed")
	if got := res.Events[0].DedupKey; got != "" {
		t.Fatalf("poll4 self_reviewed key = %q, want empty on unset", got)
	}
	entry, _ = snapshotOf(t, st, backend7002)
	if ev := entry.EventValues["self_reviewed"]; ev != (store.EventValue{}) {
		t.Fatalf("poll4 persisted self_reviewed = %+v, want zero after unset", ev)
	}
}
