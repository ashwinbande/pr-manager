package engine

import (
	"reflect"
	"testing"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

var testNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func greenCheckRun(name string) github.Check {
	return github.Check{Name: name, Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS"}
}

func openPR() github.PR {
	return github.PR{
		Number:         7002,
		Title:          "work",
		URL:            "https://github.com/owner/repo/pull/7002",
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		Checks:         []github.Check{greenCheckRun("ci")},
		LatestReviews:  []github.Review{},
		ReviewRequests: []github.ReviewRequest{},
	}
}

func baseInput() Input {
	return Input{
		PR:        openPR(),
		Tracked:   store.TrackedPR{URL: "https://github.com/owner/repo/pull/7002", Stack: 1},
		RequireCI: true,
	}
}

func userRequest(login string) github.ReviewRequest {
	return github.ReviewRequest{Kind: "User", Login: login}
}

func TestCategorizeCheck(t *testing.T) {
	cases := []struct {
		name  string
		check github.Check
		want  CheckCategory
	}{
		{"checkrun success", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS"}, CheckGreen},
		{"checkrun skipped", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SKIPPED"}, CheckGreen},
		{"checkrun neutral", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "NEUTRAL"}, CheckGreen},
		{"checkrun failure", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}, CheckFailed},
		{"checkrun timed out", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "TIMED_OUT"}, CheckFailed},
		{"checkrun cancelled", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "CANCELLED"}, CheckFailed},
		{"checkrun startup failure", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "STARTUP_FAILURE"}, CheckFailed},
		{"checkrun stale", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "STALE"}, CheckFailed},
		{"checkrun action required is pending", github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "ACTION_REQUIRED"}, CheckPending},
		{"checkrun in progress", github.Check{Kind: "CheckRun", Status: "IN_PROGRESS"}, CheckPending},
		{"checkrun queued", github.Check{Kind: "CheckRun", Status: "QUEUED"}, CheckPending},
		{"checkrun waiting", github.Check{Kind: "CheckRun", Status: "WAITING"}, CheckPending},
		{"checkrun requested", github.Check{Kind: "CheckRun", Status: "REQUESTED"}, CheckPending},
		{"checkrun completed no conclusion", github.Check{Kind: "CheckRun", Status: "COMPLETED"}, CheckPending},
		{"checkrun success but not completed", github.Check{Kind: "CheckRun", Status: "IN_PROGRESS", Conclusion: "SUCCESS"}, CheckPending},
		{"statuscontext success", github.Check{Kind: "StatusContext", State: "SUCCESS"}, CheckGreen},
		{"statuscontext failure", github.Check{Kind: "StatusContext", State: "FAILURE"}, CheckFailed},
		{"statuscontext error", github.Check{Kind: "StatusContext", State: "ERROR"}, CheckFailed},
		{"statuscontext pending", github.Check{Kind: "StatusContext", State: "PENDING"}, CheckPending},
		{"statuscontext expected", github.Check{Kind: "StatusContext", State: "EXPECTED"}, CheckPending},
		{"statuscontext unknown is pending", github.Check{Kind: "StatusContext", State: ""}, CheckPending},
		{"kind inferred statuscontext", github.Check{State: "SUCCESS"}, CheckGreen},
		{"kind inferred checkrun", github.Check{Status: "COMPLETED", Conclusion: "FAILURE"}, CheckFailed},
		{"unknown kind is pending", github.Check{Kind: "SomethingElse", Status: "COMPLETED", Conclusion: "SUCCESS"}, CheckPending},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CategorizeCheck(tc.check); got != tc.want {
				t.Errorf("CategorizeCheck(%+v) = %q, want %q", tc.check, got, tc.want)
			}
		})
	}
}

func TestCIRollup(t *testing.T) {
	pending := github.Check{Kind: "CheckRun", Status: "IN_PROGRESS"}
	failed := github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}
	actionRequired := github.Check{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "ACTION_REQUIRED"}
	cases := []struct {
		name      string
		checks    []github.Check
		requireCI bool
		want      CICategory
	}{
		{"all green", []github.Check{greenCheckRun("a"), greenCheckRun("b")}, true, CIGreen},
		{"any failed wins over pending", []github.Check{greenCheckRun("a"), pending, failed}, true, CIFailed},
		{"any pending", []github.Check{greenCheckRun("a"), pending}, true, CIPending},
		{"action required pending not failed", []github.Check{greenCheckRun("a"), actionRequired}, true, CIPending},
		{"zero checks require_ci", nil, true, CIPending},
		{"zero checks not require_ci", nil, false, CINone},
		{"failed still fails when require_ci false", []github.Check{failed}, false, CIFailed},
		{"pending still pending when require_ci false", []github.Check{pending}, false, CIPending},
		{"single skipped is green", []github.Check{{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SKIPPED"}}, true, CIGreen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CIRollup(tc.checks, tc.requireCI); got != tc.want {
				t.Errorf("CIRollup(%v checks, requireCI=%v) = %q, want %q", len(tc.checks), tc.requireCI, got, tc.want)
			}
		})
	}
}

func TestDeriveStatus(t *testing.T) {
	at := func(s string) *time.Time {
		ts, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return &ts
	}
	cases := []struct {
		name          string
		mutate        func(*Input)
		wantStatus    Status
		wantCI        CICategory // "" means CIGreen (the base input)
		wantCR        bool
		wantBypass    bool
		wantReady     bool
		wantApproved  bool
		wantBlocked   bool
		wantBlockedBy int
	}{
		{
			name: "merged beats everything",
			mutate: func(in *Input) {
				in.PR.State = "MERGED"
				in.PR.IsDraft = true
				in.PR.Mergeable = "CONFLICTING"
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
			},
			wantStatus: StatusMerged, wantCR: true, // CR fields derive independently; row 1 wins
		},
		{
			name:       "closed beats draft and conflict",
			mutate:     func(in *Input) { in.PR.State = "CLOSED"; in.PR.IsDraft = true; in.PR.Mergeable = "CONFLICTING" },
			wantStatus: StatusClosed,
		},
		{
			name: "draft beats conflict and ci failure",
			mutate: func(in *Input) {
				in.PR.IsDraft = true
				in.PR.Mergeable = "CONFLICTING"
				in.PR.Checks = []github.Check{{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}}
			},
			wantStatus: StatusDraft, wantCI: CIFailed,
		},
		{
			name: "conflict beats ci_failed beats changes_requested",
			mutate: func(in *Input) {
				in.PR.Mergeable = "CONFLICTING"
				in.PR.Checks = []github.Check{{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE", Name: "ci"}}
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}
			},
			wantStatus: StatusConflict, wantCI: CIFailed, wantCR: true,
		},
		{
			name: "ci_failed beats changes_requested",
			mutate: func(in *Input) {
				in.PR.Checks = []github.Check{{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE", Name: "ci"}}
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}
			},
			wantStatus: StatusCIFailed, wantCI: CIFailed, wantCR: true,
		},
		{
			name: "CR then COMMENTED, not re-requested, stays changes_requested",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}}
				in.PersistedCRReviewers = []string{"alice"}
			},
			wantStatus: StatusChangesRequested, wantCR: true,
		},
		{
			name: "CR then COMMENTED then re-requested falls to awaiting_review",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}}
				in.PersistedCRReviewers = []string{"alice"}
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
			},
			wantStatus: StatusAwaitingReview, wantBypass: true,
		},
		{
			name: "current CR reviewer re-requested bypasses without persisted set",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
			},
			wantStatus: StatusAwaitingReview, wantBypass: true,
		},
		{
			name: "bypass needs every CR reviewer re-requested",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{
					{AuthorLogin: "alice", State: "CHANGES_REQUESTED"},
					{AuthorLogin: "bob", State: "COMMENTED"},
				}
				in.PersistedCRReviewers = []string{"bob"}
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
			},
			wantStatus: StatusChangesRequested, wantCR: true,
		},
		{
			name: "vacuous empty CR set never bypasses",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "bob", State: "COMMENTED"}}
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("bob")}
			},
			wantStatus: StatusChangesRequested, wantCR: true,
		},
		{
			name: "approver removed from CR set lets remaining re-request bypass",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{
					{AuthorLogin: "alice", State: "APPROVED"},
					{AuthorLogin: "bob", State: "CHANGES_REQUESTED"},
				}
				in.PersistedCRReviewers = []string{"alice", "bob"}
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("bob")}
			},
			wantStatus: StatusAwaitingReview, wantBypass: true,
		},
		{
			name: "bypassed CR with ci pending is ci_pending",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}}
				in.PersistedCRReviewers = []string{"alice"}
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
				in.PR.Checks = []github.Check{{Kind: "CheckRun", Status: "IN_PROGRESS", Name: "ci"}}
			},
			wantStatus: StatusCIPending, wantCI: CIPending, wantBypass: true,
		},
		{
			name: "effective CR beats ci_pending",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "CHANGES_REQUESTED"
				in.PR.LatestReviews = []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}
				in.PR.Checks = []github.Check{{Kind: "CheckRun", Status: "IN_PROGRESS", Name: "ci"}}
			},
			wantStatus: StatusChangesRequested, wantCI: CIPending, wantCR: true,
		},
		{
			name:       "zero checks require_ci true is ci_pending even when approved",
			mutate:     func(in *Input) { in.PR.Checks = nil; in.PR.ReviewDecision = "APPROVED" },
			wantStatus: StatusCIPending, wantCI: CIPending, wantApproved: true,
		},
		{
			name:       "zero checks require_ci false can be ready",
			mutate:     func(in *Input) { in.PR.Checks = nil; in.RequireCI = false; in.PR.ReviewDecision = "APPROVED" },
			wantStatus: StatusReadyToMerge, wantCI: CINone, wantReady: true, wantApproved: true,
		},
		{
			name:       "zero checks require_ci false is never ci_pending",
			mutate:     func(in *Input) { in.PR.Checks = nil; in.RequireCI = false },
			wantStatus: StatusSelfReview, wantCI: CINone,
		},
		{
			name: "ACTION_REQUIRED blocks green without failing",
			mutate: func(in *Input) {
				in.PR.Checks = []github.Check{
					greenCheckRun("ci"),
					{Kind: "CheckRun", Status: "COMPLETED", Conclusion: "ACTION_REQUIRED", Name: "deploy"},
				}
				in.PR.ReviewDecision = "APPROVED"
			},
			wantStatus: StatusCIPending, wantCI: CIPending, wantApproved: true,
		},
		{
			name: "approved with leftover requests is ready",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "APPROVED"
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("carol")}
			},
			wantStatus: StatusReadyToMerge, wantReady: true, wantApproved: true,
		},
		{
			name:       "approved with unresolved threads is approved not ready",
			mutate:     func(in *Input) { in.PR.ReviewDecision = "APPROVED"; in.PR.UnresolvedThreadCount = 2 },
			wantStatus: StatusApproved, wantApproved: true,
		},
		{
			name: "approved stack-blocked is approved not ready",
			mutate: func(in *Input) {
				in.PR.ReviewDecision = "APPROVED"
				in.Tracked.Stack = 3
				in.Siblings = []Sibling{{Number: 7001, Position: 1, State: "OPEN"}}
			},
			wantStatus: StatusApproved, wantApproved: true, wantBlocked: true, wantBlockedBy: 7001,
		},
		{
			name:       "awaiting via review requests",
			mutate:     func(in *Input) { in.PR.ReviewRequests = []github.ReviewRequest{userRequest("alice")} },
			wantStatus: StatusAwaitingReview,
		},
		{
			name:       "awaiting via team asked",
			mutate:     func(in *Input) { in.Tracked.TeamAskedAt = at("2026-12-11T10:00:00Z") },
			wantStatus: StatusAwaitingReview,
		},
		{
			name:       "self review fallthrough",
			mutate:     func(in *Input) {},
			wantStatus: StatusSelfReview,
		},
		{
			name: "self-reviewed with no requests or team ask is pending_team_ask",
			mutate: func(in *Input) {
				in.Tracked.SelfReviewedAt = at("2026-12-11T09:00:00Z")
			},
			wantStatus: StatusPendingTeamAsk,
		},
		{
			name: "self-reviewed with unresolved threads stays pending_team_ask",
			mutate: func(in *Input) {
				in.Tracked.SelfReviewedAt = at("2026-12-11T09:00:00Z")
				in.PR.UnresolvedThreadCount = 2
			},
			wantStatus: StatusPendingTeamAsk,
		},
		{
			name: "self-reviewed with review requests is awaiting_review",
			mutate: func(in *Input) {
				in.Tracked.SelfReviewedAt = at("2026-12-11T09:00:00Z")
				in.PR.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
			},
			wantStatus: StatusAwaitingReview,
		},
		{
			name: "self-reviewed draft masks pending_team_ask",
			mutate: func(in *Input) {
				in.Tracked.SelfReviewedAt = at("2026-12-11T09:00:00Z")
				in.PR.IsDraft = true
			},
			wantStatus: StatusDraft,
		},
		{
			name: "self-reviewed ci_pending masks pending_team_ask",
			mutate: func(in *Input) {
				in.Tracked.SelfReviewedAt = at("2026-12-11T09:00:00Z")
				in.PR.Checks = nil
			},
			wantStatus: StatusCIPending, wantCI: CIPending,
		},
		{
			name: "self-reviewed approved with unresolved threads is approved",
			mutate: func(in *Input) {
				in.Tracked.SelfReviewedAt = at("2026-12-11T09:00:00Z")
				in.PR.ReviewDecision = "APPROVED"
				in.PR.UnresolvedThreadCount = 2
			},
			wantStatus: StatusApproved, wantApproved: true,
		},
		{
			name:       "draft approved is draft and not ready",
			mutate:     func(in *Input) { in.PR.IsDraft = true; in.PR.ReviewDecision = "APPROVED" },
			wantStatus: StatusDraft, wantApproved: true,
		},
		{
			name:       "conflicting approved is conflict and not ready",
			mutate:     func(in *Input) { in.PR.Mergeable = "CONFLICTING"; in.PR.ReviewDecision = "APPROVED" },
			wantStatus: StatusConflict, wantApproved: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mutate(&in)
			got := Derive(in, testNow)
			wantCI := tc.wantCI
			if wantCI == "" {
				wantCI = CIGreen
			}
			if got.Status != tc.wantStatus {
				t.Errorf("Status = %q, want %q (Derived %+v)", got.Status, tc.wantStatus, got)
			}
			if got.CI != wantCI {
				t.Errorf("CI = %q, want %q", got.CI, wantCI)
			}
			if got.EffectiveChangesRequested != tc.wantCR {
				t.Errorf("EffectiveChangesRequested = %v, want %v", got.EffectiveChangesRequested, tc.wantCR)
			}
			if got.ChangesRequestedBypassed != tc.wantBypass {
				t.Errorf("ChangesRequestedBypassed = %v, want %v", got.ChangesRequestedBypassed, tc.wantBypass)
			}
			if got.Ready != tc.wantReady {
				t.Errorf("Ready = %v, want %v", got.Ready, tc.wantReady)
			}
			if got.Approved != tc.wantApproved {
				t.Errorf("Approved = %v, want %v", got.Approved, tc.wantApproved)
			}
			if got.StackBlocked != tc.wantBlocked || got.BlockedBy != tc.wantBlockedBy {
				t.Errorf("StackBlocked/BlockedBy = %v/%d, want %v/%d", got.StackBlocked, got.BlockedBy, tc.wantBlocked, tc.wantBlockedBy)
			}
		})
	}
}

func TestDeriveBadgesAndClock(t *testing.T) {
	selfAt := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	teamAt := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	snoozeUntil := testNow.Add(24 * time.Hour)
	waitingSince := testNow.Add(-26 * time.Hour)

	in := baseInput()
	in.Tracked.SelfReviewedAt = &selfAt
	in.Tracked.TeamAskedAt = &teamAt
	in.Tracked.SnoozedUntil = &snoozeUntil
	in.WaitingSince = &waitingSince
	in.PR.UnresolvedThreadCount = 3
	in.PR.Checks = []github.Check{
		{Kind: "CheckRun", Name: "zeta", Status: "COMPLETED", Conclusion: "FAILURE"},
		{Kind: "CheckRun", Name: "alpha", Status: "COMPLETED", Conclusion: "TIMED_OUT"},
		greenCheckRun("ci"),
	}

	got := Derive(in, testNow)
	if !got.SelfReviewed || !got.SelfReviewedAt.Equal(selfAt) {
		t.Errorf("self-reviewed = %v/%v, want true/%v", got.SelfReviewed, got.SelfReviewedAt, selfAt)
	}
	if !got.TeamAsked || got.TeamAskedAge != 2*time.Hour {
		t.Errorf("team-asked = %v age %v, want true/2h", got.TeamAsked, got.TeamAskedAge)
	}
	if !got.Snoozed || !got.SnoozedUntil.Equal(snoozeUntil) {
		t.Errorf("snoozed = %v until %v, want true/%v", got.Snoozed, got.SnoozedUntil, snoozeUntil)
	}
	if !got.Waiting || !got.WaitingSince.Equal(waitingSince) || got.WaitingAge != 26*time.Hour {
		t.Errorf("waiting = %v since %v age %v, want true/%v/26h", got.Waiting, got.WaitingSince, got.WaitingAge, waitingSince)
	}
	if got.UnresolvedCount != 3 {
		t.Errorf("UnresolvedCount = %d, want 3", got.UnresolvedCount)
	}
	if want := []string{"alpha", "zeta"}; !reflect.DeepEqual(got.FailingChecks, want) {
		t.Errorf("FailingChecks = %v, want %v", got.FailingChecks, want)
	}

	// Expiry and ages come from the injected clock only.
	clock := NewFakeClock(testNow)
	if d := DeriveWithClock(in, clock); !d.Snoozed {
		t.Errorf("before expiry: Snoozed = false, want true")
	}
	clock.Advance(24 * time.Hour) // now exactly at snooze expiry
	expired := DeriveWithClock(in, clock)
	if expired.Snoozed {
		t.Errorf("at expiry: Snoozed = true, want false (expiry instant is not snoozed)")
	}
	if expired.TeamAskedAge != 26*time.Hour || expired.WaitingAge != 50*time.Hour {
		t.Errorf("ages after advance = team %v waiting %v, want 26h/50h", expired.TeamAskedAge, expired.WaitingAge)
	}
	clock.Set(testNow)
	if d := DeriveWithClock(in, clock); !d.Snoozed || d.TeamAskedAge != 2*time.Hour {
		t.Errorf("after Set back: %+v", d)
	}
}

func TestDeriveNoFlags(t *testing.T) {
	got := Derive(baseInput(), testNow)
	if got.SelfReviewed || got.TeamAsked || got.Snoozed || got.Waiting {
		t.Errorf("bare input produced flags: %+v", got)
	}
	if !got.SelfReviewedAt.IsZero() || !got.TeamAskedAt.IsZero() || !got.SnoozedUntil.IsZero() || !got.WaitingSince.IsZero() {
		t.Errorf("bare input produced timestamps: %+v", got)
	}
	if got.TeamAskedAge != 0 || got.WaitingAge != 0 {
		t.Errorf("bare input produced ages: team=%v waiting=%v", got.TeamAskedAge, got.WaitingAge)
	}
}
