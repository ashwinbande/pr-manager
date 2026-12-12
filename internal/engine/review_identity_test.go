package engine

import (
	"reflect"
	"testing"
	"time"

	"pr-manager/internal/github"
)

func TestReviewerIdentity(t *testing.T) {
	cases := []struct {
		name string
		kind string
		id   string
		want string
	}{
		{"user kind and login lowercased", "User", "Alice", "user:alice"},
		{"team alice is not user alice", "Team", "Alice", "team:alice"},
		{"kind and slug trimmed and lowercased", " TEAM ", " Platform-Team ", "team:platform-team"},
		{"empty kind defaults to user", "", "Bob", "user:bob"},
		{"bot kind preserved", "Bot", "dependabot[bot]", "bot:dependabot[bot]"},
		{"enterprise team preserved", "EnterpriseTeam", "Core", "enterpriseteam:core"},
		{"mannequin preserved", "Mannequin", "Copilot", "mannequin:copilot"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReviewerIdentity(tc.kind, tc.id); got != tc.want {
				t.Errorf("ReviewerIdentity(%q, %q) = %q, want %q", tc.kind, tc.id, got, tc.want)
			}
		})
	}
	if ReviewerIdentity("User", "alice") == ReviewerIdentity("Team", "alice") {
		t.Error("User alice and Team alice must be distinct identities")
	}
}

func TestSortedIdentities(t *testing.T) {
	got := sortedIdentities([]string{"user:bob", "team:alice", "user:alice", "user:bob", "", " user:carol "})
	want := []string{"team:alice", "user:alice", "user:bob", "user:carol"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sortedIdentities = %v, want %v", got, want)
	}
	if got := sortedIdentities(nil); !reflect.DeepEqual(got, []string{}) {
		t.Errorf("sortedIdentities(nil) = %#v, want empty non-nil slice", got)
	}
}

func TestReviewRequestIdentities(t *testing.T) {
	got := reviewRequestIdentities([]github.ReviewRequest{
		{Kind: "User", Login: "Alice"},
		{Kind: "Team", Slug: "alice"},
		{Kind: "User", Login: "ALICE"}, // duplicate identity, different case
		{Kind: "Bot", Login: "dependabot[bot]"},
		{Kind: "EnterpriseTeam", Slug: "Core-Team"},
		{Kind: "User"}, // no login or slug: skipped
	})
	want := []string{"bot:dependabot[bot]", "enterpriseteam:core-team", "team:alice", "user:alice"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reviewRequestIdentities = %v, want %v", got, want)
	}
}

func rev(login, kind, state string, at time.Time) github.Review {
	return github.Review{AuthorLogin: login, AuthorKind: kind, State: state, SubmittedAt: at}
}

func TestPickLatestReview(t *testing.T) {
	t1 := mustTime("2026-12-11T10:00:00Z")
	t2 := mustTime("2026-12-11T11:00:00Z")
	zero := time.Time{}

	cases := []struct {
		name    string
		reviews []github.Review
		want    github.Review // zero value + ok=false when wantOK is false
		wantOK  bool
	}{
		{
			name: "latest submittedAt wins regardless of order",
			reviews: []github.Review{
				rev("alice", "User", "APPROVED", t1),
				rev("bob", "User", "APPROVED", t2),
			},
			want:   rev("bob", "User", "APPROVED", t2),
			wantOK: true,
		},
		{
			name: "equal submittedAt breaks by identity ascending",
			reviews: []github.Review{
				rev("bob", "User", "APPROVED", t1),
				rev("alice", "User", "APPROVED", t1),
			},
			want:   rev("alice", "User", "APPROVED", t1),
			wantOK: true,
		},
		{
			name: "equal submittedAt identity includes kind",
			reviews: []github.Review{
				rev("amy", "User", "APPROVED", t1),
				rev("zoe", "Bot", "APPROVED", t1),
			},
			want:   rev("zoe", "Bot", "APPROVED", t1), // "bot:zoe" < "user:amy"
			wantOK: true,
		},
		{
			name: "identity comparison is case-insensitive",
			reviews: []github.Review{
				rev("Bob", "User", "APPROVED", t1),
				rev("alice", "User", "APPROVED", t1),
			},
			want:   rev("alice", "User", "APPROVED", t1),
			wantOK: true,
		},
		{
			name: "zero submittedAt loses to a submitted review",
			reviews: []github.Review{
				rev("alice", "User", "PENDING", zero),
				rev("zoe", "User", "APPROVED", t1),
			},
			want:   rev("zoe", "User", "APPROVED", t1),
			wantOK: true,
		},
		{
			name: "both zero submittedAt breaks by identity",
			reviews: []github.Review{
				rev("bob", "User", "PENDING", zero),
				rev("alice", "User", "PENDING", zero),
			},
			want:   rev("alice", "User", "PENDING", zero),
			wantOK: true,
		},
		{
			name: "same identity same time breaks by state order approved first",
			reviews: []github.Review{
				rev("alice", "User", "CHANGES_REQUESTED", t1),
				rev("alice", "User", "APPROVED", t1),
			},
			want:   rev("alice", "User", "APPROVED", t1),
			wantOK: true,
		},
		{
			name: "same identity same time commented beats dismissed",
			reviews: []github.Review{
				rev("alice", "User", "DISMISSED", t1),
				rev("alice", "User", "COMMENTED", t1),
			},
			want:   rev("alice", "User", "COMMENTED", t1),
			wantOK: true,
		},
		{
			name: "same identity same time dismissed beats pending",
			reviews: []github.Review{
				rev("alice", "User", "PENDING", t1),
				rev("alice", "User", "DISMISSED", t1),
			},
			want:   rev("alice", "User", "DISMISSED", t1),
			wantOK: true,
		},
		{
			name: "pending beats unknown state",
			reviews: []github.Review{
				rev("alice", "User", "WEIRDSTATE", t1),
				rev("alice", "User", "PENDING", t1),
			},
			want:   rev("alice", "User", "PENDING", t1),
			wantOK: true,
		},
		{
			name: "both zero same identity breaks by state order",
			reviews: []github.Review{
				rev("alice", "User", "COMMENTED", zero),
				rev("alice", "User", "APPROVED", zero),
			},
			want:   rev("alice", "User", "APPROVED", zero),
			wantOK: true,
		},
		{
			name: "empty author is skipped",
			reviews: []github.Review{
				rev("", "User", "APPROVED", t2),
				rev("alice", "User", "APPROVED", t1),
			},
			want:   rev("alice", "User", "APPROVED", t1),
			wantOK: true,
		},
		{
			name:    "no reviews",
			reviews: nil,
			wantOK:  false,
		},
		{
			name:    "only empty authors",
			reviews: []github.Review{rev("", "User", "APPROVED", t1)},
			wantOK:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := pickLatestReview(tc.reviews)
			if ok != tc.wantOK {
				t.Fatalf("pickLatestReview ok = %v, want %v (got %+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.AuthorLogin != tc.want.AuthorLogin || got.AuthorKind != tc.want.AuthorKind ||
				got.State != tc.want.State || !got.SubmittedAt.Equal(tc.want.SubmittedAt) {
				t.Errorf("pickLatestReview = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestLatestReviewWithStateTieBreak pins the refactored selector:
// latest-per-author folding first (per identity), then the section
// 5.2 order within the requested state.
func TestLatestReviewWithStateTieBreak(t *testing.T) {
	t1 := mustTime("2026-12-11T10:00:00Z")
	t2 := mustTime("2026-12-11T11:00:00Z")
	pr := openPR()
	pr.LatestReviews = []github.Review{
		rev("bob", "User", "APPROVED", t1),
		rev("alice", "User", "APPROVED", t1),
		rev("carol", "User", "CHANGES_REQUESTED", t2),
		// Duplicate author entries: alice's later slice entry has
		// the same submittedAt but a losing state, so per-author
		// folding keeps her APPROVED review (state order), and
		// the equal-time identity tie-break then picks alice.
		rev("alice", "User", "COMMENTED", t1),
	}
	got, ok := latestReviewWithState(pr, "APPROVED")
	if !ok || got.AuthorLogin != "alice" {
		t.Fatalf("latestReviewWithState APPROVED = %+v, %v; want alice", got, ok)
	}
	got, ok = latestReviewWithState(pr, "CHANGES_REQUESTED")
	if !ok || got.AuthorLogin != "carol" {
		t.Fatalf("latestReviewWithState CR = %+v, %v; want carol", got, ok)
	}
	if _, ok := latestReviewWithState(pr, "DISMISSED"); ok {
		t.Error("latestReviewWithState DISMISSED ok = true, want false")
	}
}

// TestDetectReviewerTieBreak pins {{reviewer}} derivation through
// Detect: equal submittedAt approvers resolve to the smallest
// identity, whichever slice order they arrive in. The placeholder
// value stays the login (unchanged format); only the selection
// tie-break is new.
func TestDetectReviewerTieBreak(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewDecision = "REVIEW_REQUIRED"
	pr := prev
	pr.ReviewDecision = "APPROVED"
	at := mustTime("2026-12-11T11:00:00Z")
	pr.LatestReviews = []github.Review{
		{AuthorLogin: "bob", AuthorKind: "User", State: "APPROVED", SubmittedAt: at, CommitOid: "head1"},
		{AuthorLogin: "alice", AuthorKind: "User", State: "APPROVED", SubmittedAt: at, CommitOid: "head1"},
	}
	res := Detect(DetectInput{
		URL: pr.URL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: pr, Tracked: baseTracked(), RequireCI: true,
		EventValues: seededValuesFor(prev),
	}, evNow)
	wantEvents(t, res, "review_approved")
	ev := res.Events[0]
	if ev.Context.Reviewer != "alice" {
		t.Fatalf("reviewer = %q, want alice (equal submittedAt, identity ascending)", ev.Context.Reviewer)
	}
	if ev.DedupKey != "alice,bob:2026-12-11T11:00:00Z" {
		t.Fatalf("dedup key = %q, want alice,bob + shared submittedAt", ev.DedupKey)
	}
}
