package poll_test

// Issue #9: poll reports MergedRemoveCandidates for daemon-side
// removal after hooks. PollOnce itself never writes tracking.yaml.

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"pr-manager/internal/github"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
	"time"
)

func writeOnMergedTracking(t *testing.T, st *store.Store, onMerged string, urls ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("tracking_version: 1\nfeatures:\n  - name: Feature\n")
	if onMerged != "" {
		fmt.Fprintf(&b, "    on_merged: %s\n", onMerged)
	}
	if len(urls) > 0 {
		b.WriteString("    prs:\n")
		for i, u := range urls {
			fmt.Fprintf(&b, "      - url: %s\n        stack: %d\n", u, i+1)
		}
	}
	if err := os.WriteFile(st.TrackingPath(), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write tracking.yaml: %v", err)
	}
}

func newOnMergedEnv(t *testing.T, responsesDir, onMerged string, urls ...string) (*store.Store, *time.Time, poll.Poller) {
	t.Helper()
	setupFakeGH(t, responsesDir)
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeConfig(t, st)
	writeOnMergedTracking(t, st, onMerged, urls...)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	return st, &now, poll.Poller{
		Store:  st,
		Client: github.NewClient(),
		Now:    func() time.Time { return now },
	}
}

func candURLs(cands []poll.MergedRemoveCandidate) []string {
	out := []string{}
	for _, c := range cands {
		out = append(out, c.URL)
	}
	return out
}

func TestOnMergedRemoveCandidateAfterMerge(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "MERGED", decision: "APPROVED"}}),
	)
	st, now, poller := newOnMergedEnv(t, responses, "remove", backend7002)

	res := mustPoll(t, &poller)
	if len(res.MergedRemoveCandidates) != 0 {
		t.Fatalf("poll1 candidates = %v, want none while OPEN", res.MergedRemoveCandidates)
	}
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if len(res.MergedRemoveCandidates) != 1 || res.MergedRemoveCandidates[0].URL != backend7002 || res.MergedRemoveCandidates[0].Feature != "Feature" {
		t.Fatalf("poll2 candidates = %v, want [%s in Feature]", res.MergedRemoveCandidates, backend7002)
	}
	// Retry semantics: with no removal performed (daemon's job),
	// poll3 recomputes the same candidate from the retained
	// MERGED snapshot even though nothing is fetched.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if urls := candURLs(res.MergedRemoveCandidates); len(urls) != 1 || urls[0] != backend7002 {
		t.Fatalf("poll3 candidates = %v, want [%s] (retry)", res.MergedRemoveCandidates, backend7002)
	}
	// Poll must not write tracking.yaml: removal is the daemon's,
	// after hooks.
	data, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if !strings.Contains(string(data), backend7002) {
		t.Fatalf("poll removed the PR from tracking.yaml itself:\n%s", data)
	}
}

func TestOnMergedKeepNoCandidate(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "MERGED", decision: "APPROVED"}}),
	)
	_, now, poller := newOnMergedEnv(t, responses, "", backend7002)

	mustPoll(t, &poller)
	*now = now.Add(time.Hour)
	res := mustPoll(t, &poller)
	if len(res.MergedRemoveCandidates) != 0 {
		t.Fatalf("merged with no on_merged setting: candidates = %v, want none (keep default)", res.MergedRemoveCandidates)
	}
}

func TestOnMergedRemoveIgnoresClosed(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "CLOSED"}}),
	)
	_, now, poller := newOnMergedEnv(t, responses, "remove", backend7002)

	mustPoll(t, &poller)
	*now = now.Add(time.Hour)
	res := mustPoll(t, &poller)
	if len(res.MergedRemoveCandidates) != 0 {
		t.Fatalf("closed-unmerged: candidates = %v, want none (merged only)", res.MergedRemoveCandidates)
	}
}

func TestOnMergedRemoveBaselineCandidate(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7003, title: "already merged", state: "MERGED", decision: "APPROVED"}}),
	)
	_, _, poller := newOnMergedEnv(t, responses, "remove", backend7003)

	res := mustPoll(t, &poller)
	if len(res.Events) != 0 {
		t.Fatalf("baseline events = %+v, want silent baseline", res.Events)
	}
	if len(res.MergedRemoveCandidates) != 1 || res.MergedRemoveCandidates[0].URL != backend7003 {
		t.Fatalf("baseline merged candidates = %v, want [%s]", res.MergedRemoveCandidates, backend7003)
	}
}

func TestOnMergedExplicitKeepNoCandidate(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "MERGED", decision: "APPROVED"}}),
	)
	_, now, poller := newOnMergedEnv(t, responses, "keep", backend7002)

	mustPoll(t, &poller)
	*now = now.Add(time.Hour)
	res := mustPoll(t, &poller)
	if len(res.MergedRemoveCandidates) != 0 {
		t.Fatalf("explicit keep: candidates = %v, want none", res.MergedRemoveCandidates)
	}
}

// Review major 4: a non-scalar on_merged must not abort every
// poll; it is one skipped unit treated as keep.
func TestOnMergedNonScalarToleratedAsKeep(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "MERGED", decision: "APPROVED"}}),
	)
	st, _, poller := newOnMergedEnv(t, responses, "[remove]", backend7002)

	res := mustPoll(t, &poller)
	if len(res.MergedRemoveCandidates) != 0 {
		t.Fatalf("non-scalar on_merged candidates = %v, want none (treated as keep)", res.MergedRemoveCandidates)
	}
	foundSkip := false
	for _, s := range res.Skipped {
		if s.Block == "on_merged" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Fatalf("skips = %v, want one on_merged skipped unit", res.Skipped)
	}
	_ = st
}
