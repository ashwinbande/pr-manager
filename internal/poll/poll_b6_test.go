package poll_test

import (
	"testing"
	"time"

	"pr-manager/internal/core"
	"pr-manager/internal/store"
)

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
