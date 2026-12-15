package engine

import "testing"

func TestRollupWorstStatus(t *testing.T) {
	cases := []struct {
		name     string
		statuses []Status
		want     Status
	}{
		{"empty", nil, ""},
		{"all terminal has no worst", []Status{StatusMerged, StatusClosed}, ""},
		{"terminal ignored", []Status{StatusMerged, StatusClosed, StatusSelfReview}, StatusSelfReview},
		{"draft worst by precedence", []Status{StatusConflict, StatusDraft}, StatusDraft},
		{"conflict over ci_failed", []Status{StatusCIFailed, StatusConflict}, StatusConflict},
		{"ci_failed over changes_requested", []Status{StatusChangesRequested, StatusCIFailed}, StatusCIFailed},
		{"changes_requested over ci_pending", []Status{StatusCIPending, StatusChangesRequested}, StatusChangesRequested},
		{"ci_pending over ready", []Status{StatusReadyToMerge, StatusCIPending}, StatusCIPending},
		{"ready over approved", []Status{StatusApproved, StatusReadyToMerge}, StatusReadyToMerge},
		{"approved over awaiting", []Status{StatusAwaitingReview, StatusApproved}, StatusApproved},
		{"awaiting over self_review", []Status{StatusSelfReview, StatusAwaitingReview}, StatusAwaitingReview},
		{"awaiting over pending_team_ask", []Status{StatusPendingTeamAsk, StatusAwaitingReview}, StatusAwaitingReview},
		{"pending_team_ask over self_review", []Status{StatusSelfReview, StatusPendingTeamAsk}, StatusPendingTeamAsk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComputeRollupFromStatuses(tc.statuses); got.Worst != tc.want {
				t.Errorf("Worst = %q, want %q", got.Worst, tc.want)
			}
		})
	}
}

func TestRollupCounts(t *testing.T) {
	roll := ComputeRollupFromStatuses([]Status{
		StatusMerged, StatusMerged, StatusClosed,
		StatusDraft, StatusConflict, StatusConflict,
		StatusSelfReview,
	})
	if roll.Total != 7 || roll.Open != 4 || roll.Merged != 2 || roll.Closed != 1 {
		t.Errorf("totals = total %d open %d merged %d closed %d, want 7/4/2/1", roll.Total, roll.Open, roll.Merged, roll.Closed)
	}
	want := map[Status]int{
		StatusMerged:     2,
		StatusClosed:     1,
		StatusDraft:      1,
		StatusConflict:   2,
		StatusSelfReview: 1,
	}
	for s, n := range want {
		if roll.Counts[s] != n || roll.Count(s) != n {
			t.Errorf("Counts[%q] = %d, want %d", s, roll.Counts[s], n)
		}
	}
	for _, s := range []Status{StatusCIFailed, StatusChangesRequested, StatusCIPending, StatusReadyToMerge, StatusApproved, StatusAwaitingReview, StatusPendingTeamAsk} {
		if roll.Counts[s] != 0 {
			t.Errorf("Counts[%q] = %d, want 0", s, roll.Counts[s])
		}
	}
	if roll.Worst != StatusDraft {
		t.Errorf("Worst = %q, want draft", roll.Worst)
	}
}

func TestFeatureRollupDone(t *testing.T) {
	cases := []struct {
		name     string
		statuses []Status
		wantDone bool
		wantM    int
		wantN    int
	}{
		{"empty feature is not done", nil, false, 0, 0},
		{"all merged is done", []Status{StatusMerged, StatusMerged}, true, 2, 2},
		{"merged and closed unmerged is done", []Status{StatusMerged, StatusClosed}, true, 1, 2},
		{"closed only is done", []Status{StatusClosed}, true, 0, 1},
		{"one open is not done", []Status{StatusMerged, StatusSelfReview}, false, 1, 2},
		{"one open of three not done progress 1/3", []Status{StatusMerged, StatusClosed, StatusAwaitingReview}, false, 1, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeFeatureRollupFromStatuses(tc.statuses)
			if got.Done != tc.wantDone {
				t.Errorf("Done = %v, want %v", got.Done, tc.wantDone)
			}
			if got.Merged != tc.wantM || got.Total != tc.wantN {
				t.Errorf("Merged/Total = %d/%d, want %d/%d", got.Merged, got.Total, tc.wantM, tc.wantN)
			}
		})
	}
}

func TestRollupsFromDerived(t *testing.T) {
	derived := []Derived{
		{Status: StatusMerged, Number: 1},
		{Status: StatusCIFailed, Number: 2},
		{Status: StatusAwaitingReview, Number: 3},
	}
	repo := ComputeRepoRollup(derived)
	if repo.Worst != StatusCIFailed || repo.Total != 3 || repo.Open != 2 || repo.Merged != 1 {
		t.Errorf("repo rollup = %+v", repo)
	}
	feature := ComputeFeatureRollup(derived)
	if feature.Done {
		t.Errorf("feature with open PRs Done = true, want false")
	}
	if feature.Count(StatusCIFailed) != 1 || feature.Count(StatusMerged) != 1 {
		t.Errorf("feature counts = %v", feature.Counts)
	}

	allDone := ComputeFeatureRollup([]Derived{{Status: StatusMerged}, {Status: StatusClosed}})
	if !allDone.Done || allDone.Worst != "" {
		t.Errorf("all-terminal feature = %+v, want Done with no worst", allDone)
	}
}
