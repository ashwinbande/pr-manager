package poll_test

import (
	"testing"
	"time"
)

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
