package poll_test

import (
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
