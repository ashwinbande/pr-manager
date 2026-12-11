package core

import (
	"strings"
	"testing"
	"time"

	"pr-manager/internal/store"
)

// Task 7 read tests: ListPRs/ShowPR join tracking + state snapshots
// through the engine, freshness follows SPEC section 9.3, and
// no-snapshot PRs render as "unknown" (never a fabricated status).

func writeReadFixture(t *testing.T, s *store.Store, generatedAt, pollError string) {
	t.Helper()
	writeFile(t, s.ConfigPath(), `config_version: 1
poll_interval_seconds: 90
repos:
  - name: delightiq/diq-backend
  - name: delightiq/diq-frontend
    require_ci: false
`)
	writeFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        self_reviewed_at: 2026-12-11T09:00:00Z
        team_asked_at: 2026-12-11T10:00:00Z
        snoozed_until: 2026-12-13T09:00:00Z
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 3
      - url: https://github.com/delightiq/diq-frontend/pull/8001
        stack: 1
  - name: Canon timezone
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7100
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7101
        stack: 2
  - name: Never polled
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7200
        stack: 1
        snoozed_until: 2026-12-13T09:00:00Z
  - name: Old stuff
    archived: true
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7300
        stack: 1
`)
	state := `state_version: 1
generated_at: ` + generatedAt + `
poll_error: "` + pollError + `"
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      title: "email/meeting APIs v2"
      url: "https://github.com/delightiq/diq-backend/pull/7002"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: CHANGES_REQUESTED
      headRefOid: head7002
      baseRefOid: base7002
      baseRefName: main
      headRefName: feat/email-v2
      updatedAt: 2026-12-11T08:30:00Z
      additions: 120
      deletions: 30
      changedFiles: 6
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-11T08:00:00Z
        - name: lint
          kind: StatusContext
          state: SUCCESS
          completedAt: 2026-12-11T08:05:00Z
      latestReviews:
        - authorLogin: alice
          state: CHANGES_REQUESTED
          submittedAt: 2026-12-11T08:00:00Z
          commitOid: head7002
        - authorLogin: bob
          state: COMMENTED
          submittedAt: 2026-12-11T08:10:00Z
          commitOid: head7002
      reviewRequests:
        - kind: User
          login: carol
        - kind: Team
          slug: backend-reviewers
      unresolvedThreadCount: 3
    waiting_since: 2026-12-10T12:00:00Z
    cr_reviewers: ["alice"]
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7003":
    snapshot:
      number: 7003
      title: "models + migrations"
      url: "https://github.com/delightiq/diq-backend/pull/7003"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      headRefOid: head7003
      baseRefOid: base7003
      baseRefName: main
      headRefName: feat/models
      updatedAt: 2026-12-11T07:00:00Z
      additions: 40
      deletions: 5
      changedFiles: 2
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-11T07:00:00Z
        - name: test
          kind: CheckRun
          status: COMPLETED
          conclusion: FAILURE
          completedAt: 2026-12-11T07:05:00Z
      latestReviews: []
      reviewRequests:
        - kind: User
          login: dave
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7004":
    snapshot:
      number: 7004
      title: "handlers"
      url: "https://github.com/delightiq/diq-backend/pull/7004"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      headRefOid: head7004
      baseRefOid: base7004
      baseRefName: main
      headRefName: feat/handlers
      updatedAt: 2026-12-11T07:30:00Z
      additions: 10
      deletions: 1
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: IN_PROGRESS
          conclusion: ""
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-frontend/pull/8001":
    snapshot:
      number: 8001
      title: "timezone picker"
      url: "https://github.com/delightiq/diq-frontend/pull/8001"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head8001
      baseRefOid: base8001
      baseRefName: main
      headRefName: feat/tz-picker
      updatedAt: 2026-12-11T06:00:00Z
      additions: 20
      deletions: 2
      changedFiles: 3
      checks: []
      latestReviews:
        - authorLogin: bob
          state: APPROVED
          submittedAt: 2026-12-11T06:00:00Z
          commitOid: head8001
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7100":
    snapshot:
      number: 7100
      title: "canon base"
      url: "https://github.com/delightiq/diq-backend/pull/7100"
      state: MERGED
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head7100
      baseRefOid: base7100
      baseRefName: main
      headRefName: feat/canon-base
      updatedAt: 2026-12-10T00:00:00Z
      additions: 5
      deletions: 0
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-10T00:00:00Z
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7101":
    snapshot:
      number: 7101
      title: "canon top"
      url: "https://github.com/delightiq/diq-backend/pull/7101"
      state: MERGED
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head7101
      baseRefOid: base7101
      baseRefName: main
      headRefName: feat/canon-top
      updatedAt: 2026-12-10T01:00:00Z
      additions: 5
      deletions: 0
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-10T01:00:00Z
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7300":
    snapshot:
      number: 7300
      title: "archived merged"
      url: "https://github.com/delightiq/diq-backend/pull/7300"
      state: MERGED
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head7300
      baseRefOid: base7300
      baseRefName: main
      headRefName: feat/old
      updatedAt: 2026-12-01T00:00:00Z
      additions: 1
      deletions: 0
      changedFiles: 1
      checks: []
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
`
	writeFile(t, s.StatePath(), state)
}

func listEntry(t *testing.T, view PRListView, number int) PRListEntry {
	t.Helper()
	for _, f := range view.Features {
		for _, r := range f.Repos {
			for _, pr := range r.PRs {
				if pr.Number == number {
					return pr
				}
			}
		}
	}
	t.Fatalf("PR #%d not in list view %+v", number, view.Features)
	return PRListEntry{}
}

func TestListPRsTreeRollupsAndNoSnapshot(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime) // 2026-12-11T10:00:00Z
	writeReadFixture(t, s, "2026-12-11T09:59:00Z", "")

	view, err := svc.ListPRs(PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	// Archived feature excluded from the default tree.
	names := []string{}
	for _, f := range view.Features {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "Entity resolution,Canon timezone,Never polled" {
		t.Fatalf("features = %v, want active features in tracking order", names)
	}
	// Freshness: 60s old at 90s interval -> fresh.
	if view.Freshness.Stale || view.Freshness.PollError != "" || view.Freshness.PollIntervalSeconds != 90 {
		t.Fatalf("freshness = %+v, want fresh 90s no error", view.Freshness)
	}
	if view.Freshness.GeneratedAt == nil || !view.Freshness.GeneratedAt.Equal(time.Date(2026, 12, 11, 9, 59, 0, 0, time.UTC)) {
		t.Fatalf("generated_at = %v", view.Freshness.GeneratedAt)
	}

	cr := listEntry(t, view, 7002)
	if cr.Status != "changes_requested" || !cr.SnapshotPresent || cr.CICategory != "green" ||
		cr.UnresolvedCount != 3 || cr.Stack != 1 || cr.StackTotal != 3 || cr.BlockedBy != 0 {
		t.Fatalf("7002 entry = %+v", cr)
	}
	if cr.Title != "email/meeting APIs v2" || cr.Repo != "delightiq/diq-backend" || cr.Feature != "Entity resolution" {
		t.Fatalf("7002 identity = %+v", cr)
	}
	if cr.SelfReviewedAt == nil || cr.TeamAskedAt == nil || cr.SnoozedUntil == nil || !cr.Snoozed {
		t.Fatalf("7002 flags = %+v, want flags set and snoozed active", cr)
	}
	if cr.WaitingSince == nil {
		t.Fatalf("7002 waiting_since missing: %+v", cr)
	}

	failed := listEntry(t, view, 7003)
	if failed.Status != "ci_failed" || failed.CICategory != "failed" || failed.BlockedBy != 7002 || !failed.StackBlocked {
		t.Fatalf("7003 entry = %+v, want ci_failed blocked by 7002", failed)
	}
	pending := listEntry(t, view, 7004)
	if pending.Status != "ci_pending" || pending.BlockedBy != 7002 {
		t.Fatalf("7004 entry = %+v, want ci_pending blocked by 7002", pending)
	}
	ready := listEntry(t, view, 8001)
	if ready.Status != "ready_to_merge" || ready.CICategory != "none" {
		t.Fatalf("8001 entry = %+v, want ready_to_merge with ci none (require_ci false)", ready)
	}

	unknown := listEntry(t, view, 7200)
	if unknown.Status != StatusUnknown || unknown.SnapshotPresent || unknown.CICategory != "unknown" || unknown.Title != "" {
		t.Fatalf("7200 entry = %+v, want explicit unknown/no-snapshot", unknown)
	}
	if !unknown.Snoozed {
		t.Fatalf("7200 snoozed = false, want tracking-derived snooze even without a snapshot: %+v", unknown)
	}

	// Feature rollups: Done feature with progress; worst status;
	// repo order follows config (backend before frontend).
	canon := view.Features[1]
	if !canon.Done || canon.MergedCount != 2 || canon.PRCount != 2 || canon.OpenCount != 0 {
		t.Fatalf("canon rollup = %+v, want Done 2/2 merged", canon)
	}
	entity := view.Features[0]
	if entity.Done || entity.WorstStatus != "ci_failed" || entity.StatusCounts["changes_requested"] != 1 ||
		entity.StatusCounts["unknown"] != 0 || len(entity.Repos) != 2 ||
		entity.Repos[0].Repo != "delightiq/diq-backend" || entity.Repos[1].Repo != "delightiq/diq-frontend" {
		t.Fatalf("entity rollup = %+v", entity)
	}
	if len(entity.Repos[0].PRs) != 3 || entity.Repos[0].PRs[0].Number != 7002 || entity.Repos[0].PRs[2].Number != 7004 {
		t.Fatalf("backend stack order wrong: %+v", entity.Repos[0].PRs)
	}
}

func TestListPRsFilters(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeReadFixture(t, s, "2026-12-11T09:59:00Z", "")

	// --feature
	view, err := svc.ListPRs(PRListFilter{Feature: "Canon timezone"})
	if err != nil || len(view.Features) != 1 || view.Features[0].Name != "Canon timezone" {
		t.Fatalf("feature filter = %+v err=%v", view, err)
	}
	// Explicit --feature names an archived feature: included
	// (documented Task 7 decision; default tree still excludes it).
	view, err = svc.ListPRs(PRListFilter{Feature: "Old stuff"})
	if err != nil || len(view.Features) != 1 || !view.Features[0].Archived {
		t.Fatalf("archived explicit feature = %+v err=%v", view, err)
	}
	// Unknown feature: exit 2 naming candidates.
	if _, err := svc.ListPRs(PRListFilter{Feature: "Nope"}); err == nil || errExit(t, err) != 2 || !strings.Contains(err.Error(), "Entity resolution") {
		t.Fatalf("unknown feature err = %v, want exit 2 with candidates", err)
	}
	// --repo
	view, err = svc.ListPRs(PRListFilter{Repo: "delightiq/diq-frontend"})
	if err != nil || len(view.Features) != 1 || len(view.Features[0].Repos) != 1 || view.Features[0].Repos[0].PRs[0].Number != 8001 {
		t.Fatalf("repo filter = %+v err=%v", view, err)
	}
	if _, err := svc.ListPRs(PRListFilter{Repo: "bogus"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("bad repo err = %v, want exit 2", err)
	}
	// --status (including unknown)
	view, err = svc.ListPRs(PRListFilter{Status: "unknown"})
	if err != nil || len(view.Features) != 1 || view.Features[0].Name != "Never polled" {
		t.Fatalf("status unknown = %+v err=%v", view, err)
	}
	view, err = svc.ListPRs(PRListFilter{Status: "CI_FAILED"}) // case-insensitive input
	if err != nil || len(view.Features) != 1 || view.Features[0].PRCount != 1 {
		t.Fatalf("status ci_failed = %+v err=%v", view, err)
	}
	// Unknown status: exit 2 listing the valid statuses.
	_, err = svc.ListPRs(PRListFilter{Status: "bogus"})
	if err == nil || errExit(t, err) != 2 {
		t.Fatalf("bogus status err = %v, want exit 2", err)
	}
	for _, want := range []string{"merged", "changes_requested", "self_review", "unknown"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("bogus-status error %q missing valid status %q", err, want)
		}
	}
	// --open-only drops the merged Done feature entirely.
	view, err = svc.ListPRs(PRListFilter{OpenOnly: true})
	if err != nil {
		t.Fatalf("open-only: %v", err)
	}
	for _, f := range view.Features {
		if f.Name == "Canon timezone" {
			t.Fatalf("open-only still shows Done/merged feature: %+v", f)
		}
		for _, r := range f.Repos {
			for _, pr := range r.PRs {
				if pr.Status == "merged" || pr.Status == "closed" {
					t.Fatalf("open-only shows terminal PR %+v", pr)
				}
			}
		}
	}
}

func TestShowPRDetailAndNeighbors(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeReadFixture(t, s, "2026-12-11T09:59:00Z", "")

	view, err := svc.ShowPR(PRRef{Raw: "delightiq/diq-backend#7002"})
	if err != nil {
		t.Fatalf("ShowPR 7002: %v", err)
	}
	if view.Status != "changes_requested" || !view.SnapshotPresent || view.Title != "email/meeting APIs v2" || view.StackTotal != 3 {
		t.Fatalf("7002 view = %+v", view)
	}
	if view.Snapshot == nil {
		t.Fatalf("7002 snapshot nil")
	}
	snap := view.Snapshot
	if snap.State != "OPEN" || snap.IsDraft || snap.Mergeable != "MERGEABLE" || snap.ReviewDecision != "CHANGES_REQUESTED" || snap.UnresolvedCount != 3 {
		t.Fatalf("7002 snapshot = %+v", snap)
	}
	if len(snap.Checks) != 2 || snap.Checks[0].Name != "build" || snap.Checks[0].Category != "green" || snap.Checks[1].Category != "green" {
		t.Fatalf("7002 checks = %+v", snap.Checks)
	}
	if len(snap.LatestReviews) != 2 || !snap.LatestReviews[0].ChangesRequested || snap.LatestReviews[1].ChangesRequested {
		t.Fatalf("7002 reviews = %+v, want alice flagged changes-requested only", snap.LatestReviews)
	}
	if len(snap.ReviewRequests) != 2 || snap.ReviewRequests[0].Login != "carol" || snap.ReviewRequests[0].Slug != "" ||
		snap.ReviewRequests[1].Slug != "backend-reviewers" || snap.ReviewRequests[1].Login != "" {
		t.Fatalf("7002 reviewRequests = %+v, want user+team distinct", snap.ReviewRequests)
	}
	der := view.Derivation
	if !der.EffectiveChangesRequested || der.ChangesRequestedBypassed || len(der.CRReviewers) != 1 || der.CRReviewers[0] != "alice" ||
		len(der.PersistedCRReviewers) != 1 || der.RequireCI == false || der.ReviewRequestCount != 2 {
		t.Fatalf("7002 derivation = %+v", der)
	}
	if view.StackNeighbors.Lower != nil || view.StackNeighbors.Higher == nil || view.StackNeighbors.Higher.Number != 7003 {
		t.Fatalf("7002 neighbors = %+v", view.StackNeighbors)
	}
	if view.SelfReviewedAt == nil || view.TeamAskedAt == nil || view.SnoozedUntil == nil || !view.Snoozed || view.WaitingSince == nil {
		t.Fatalf("7002 manual flags = %+v", view)
	}
	if view.Freshness.Stale {
		t.Fatalf("7002 freshness stale, want fresh: %+v", view.Freshness)
	}

	mid, err := svc.ShowPR(PRRef{Raw: "7003", Repo: "delightiq/diq-backend"})
	if err != nil {
		t.Fatalf("ShowPR 7003 bare+repo: %v", err)
	}
	if mid.StackNeighbors.Lower == nil || mid.StackNeighbors.Lower.Number != 7002 ||
		mid.StackNeighbors.Higher == nil || mid.StackNeighbors.Higher.Number != 7004 {
		t.Fatalf("7003 neighbors = %+v", mid.StackNeighbors)
	}
	if len(mid.Snapshot.FailingChecks) != 1 || mid.Snapshot.FailingChecks[0] != "test" || mid.Derivation.BlockedBy != 7002 {
		t.Fatalf("7003 failing/blocked = snap %+v der %+v", mid.Snapshot.FailingChecks, mid.Derivation)
	}

	if _, err := svc.ShowPR(PRRef{Raw: backend7002}); err != nil {
		t.Fatalf("ShowPR first PR by URL: %v", err)
	}
	ghost, err := svc.ShowPR(PRRef{Raw: "https://github.com/delightiq/diq-backend/pull/7200"})
	if err != nil {
		t.Fatalf("ShowPR 7200: %v", err)
	}
	if ghost.Status != StatusUnknown || ghost.SnapshotPresent || ghost.Snapshot != nil || ghost.Title != "" {
		t.Fatalf("7200 view = %+v, want explicit no-snapshot", ghost)
	}
	if ghost.Derivation.Status != StatusUnknown || ghost.Derivation.CICategory != "unknown" {
		t.Fatalf("7200 derivation = %+v", ghost.Derivation)
	}
	if _, err := svc.ShowPR(PRRef{Raw: "delightiq/diq-backend#9999"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("unknown ShowPR err = %v, want exit 2", err)
	}
}

func TestFreshnessStaleRules(t *testing.T) {
	cases := []struct {
		name       string
		generated  string // "" = no state.yaml at all
		pollError  string
		wantStale  bool
		wantGenNil bool
	}{
		{"fresh 60s", "2026-12-11T09:59:00Z", "", false, false},
		{"exactly 3x interval is fresh", "2026-12-11T09:55:30Z", "", false, false}, // 270s at baseTime 10:00
		{"3x plus a second is stale", "2026-12-11T09:55:29Z", "", true, false},
		{"poll_error is stale even when recent", "2026-12-11T09:59:00Z", "gh boom", true, false},
		{"never polled (no state file)", "", "", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, s, _ := newTestService(t, baseTime)
			if tc.generated != "" {
				writeReadFixture(t, s, tc.generated, tc.pollError)
			} else {
				// No state.yaml and no config.yaml: defaults apply.
				writeFile(t, s.TrackingPath(), "tracking_version: 1\nfeatures: []\n")
			}
			f, err := svc.Freshness()
			if err != nil {
				t.Fatalf("Freshness: %v", err)
			}
			if f.Stale != tc.wantStale {
				t.Errorf("stale = %v, want %v (%+v)", f.Stale, tc.wantStale, f)
			}
			if (f.GeneratedAt == nil) != tc.wantGenNil {
				t.Errorf("generated_at nil = %v, want %v (%+v)", f.GeneratedAt == nil, tc.wantGenNil, f)
			}
			if tc.pollError != "" && f.PollError != tc.pollError {
				t.Errorf("poll_error = %q, want %q", f.PollError, tc.pollError)
			}
			if f.PollIntervalSeconds != 90 {
				t.Errorf("interval = %d, want clamped/default 90", f.PollIntervalSeconds)
			}
		})
	}
}

func TestValidDerivedStatusesIncludesUnknown(t *testing.T) {
	got := ValidDerivedStatuses()
	if len(got) != 12 || got[0] != "merged" || got[len(got)-2] != "self_review" || got[len(got)-1] != StatusUnknown {
		t.Fatalf("ValidDerivedStatuses = %v", got)
	}
}
