package engine

import (
	"testing"

	"pr-manager/internal/github"
)

func crPR(decision string, reviews []github.Review) github.PR {
	pr := openPR()
	pr.ReviewDecision = decision
	pr.LatestReviews = reviews
	return pr
}

func TestUpdateCRReviewers(t *testing.T) {
	cases := []struct {
		name      string
		persisted []string
		pr        github.PR
		want      []string
	}{
		{
			name:      "adds latest CR while decision is CR",
			persisted: nil,
			pr:        crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}),
			want:      []string{"alice"},
		},
		{
			name:      "does not add latest CR when decision is not CR",
			persisted: nil,
			pr:        crPR("APPROVED", []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}),
			want:      []string{},
		},
		{
			name:      "keeps reviewer whose latest became COMMENTED",
			persisted: []string{"alice"},
			pr:        crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}}),
			want:      []string{"alice"},
		},
		{
			name:      "keeps reviewer whose latest became DISMISSED",
			persisted: []string{"alice"},
			pr:        crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "DISMISSED"}}),
			want:      []string{"alice"},
		},
		{
			name:      "removes reviewer whose latest became APPROVED",
			persisted: []string{"alice", "bob"},
			pr: crPR("CHANGES_REQUESTED", []github.Review{
				{AuthorLogin: "alice", State: "APPROVED"},
				{AuthorLogin: "bob", State: "CHANGES_REQUESTED"},
			}),
			want: []string{"bob"},
		},
		{
			name:      "keeps persisted reviewer with no latest review entry",
			persisted: []string{"alice"},
			pr:        crPR("CHANGES_REQUESTED", nil),
			want:      []string{"alice"},
		},
		{
			name:      "null author CR review is skipped",
			persisted: nil,
			pr:        crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "", State: "CHANGES_REQUESTED"}}),
			want:      []string{},
		},
		{
			name:      "deduplicates persisted case-insensitively keeping first casing",
			persisted: []string{"Alice", "alice", "ALICE"},
			pr:        crPR("CHANGES_REQUESTED", nil),
			want:      []string{"Alice"},
		},
		{
			name:      "multiple CR reviewers sorted",
			persisted: nil,
			pr: crPR("CHANGES_REQUESTED", []github.Review{
				{AuthorLogin: "zoe", State: "CHANGES_REQUESTED"},
				{AuthorLogin: "amy", State: "CHANGES_REQUESTED"},
			}),
			want: []string{"amy", "zoe"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := UpdateCRReviewers(tc.persisted, tc.pr)
			if len(got) != len(tc.want) {
				t.Fatalf("UpdateCRReviewers = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("UpdateCRReviewers = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// The vacuous-truth case is load-bearing (SPEC section 5): with an
// empty CR set, "every member is re-requested" is trivially true
// and must never bypass. The decision stays authoritative.
func TestChangesRequestedVacuousTruthNeverBypasses(t *testing.T) {
	pr := crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "bob", State: "COMMENTED"}})
	pr.ReviewRequests = []github.ReviewRequest{userRequest("bob")}

	if got := ChangesRequestedSet(nil, pr); len(got) != 0 {
		t.Fatalf("ChangesRequestedSet = %v, want empty", got)
	}
	if ChangesRequestedBypassed(nil, pr) {
		t.Errorf("empty CR set bypassed; vacuous truth must not bypass")
	}
	if !EffectiveChangesRequested(nil, pr) {
		t.Errorf("decision CHANGES_REQUESTED with empty CR set: effective = false, want true")
	}
	got := Derive(Input{PR: pr, RequireCI: true}, testNow)
	if got.Status != StatusChangesRequested {
		t.Errorf("Status = %q, want %q", got.Status, StatusChangesRequested)
	}

	// Same with nobody requested at all.
	pr.ReviewRequests = nil
	if ChangesRequestedBypassed(nil, pr) {
		t.Errorf("empty CR set with no requests bypassed")
	}
}

func TestEffectiveChangesRequested(t *testing.T) {
	cases := []struct {
		name      string
		persisted []string
		pr        github.PR
		wantEff   bool
		wantByp   bool
	}{
		{
			name:      "decision not CR is never effective",
			persisted: []string{"alice"},
			pr:        crPR("APPROVED", []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}),
			wantEff:   false, wantByp: false,
		},
		{
			name:      "CR reviewer not re-requested is effective",
			persisted: nil,
			pr:        crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "CHANGES_REQUESTED"}}),
			wantEff:   true, wantByp: false,
		},
		{
			name:      "all CR reviewers re-requested bypasses",
			persisted: []string{"alice"},
			pr: func() github.PR {
				pr := crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}})
				pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
				return pr
			}(),
			wantEff: false, wantByp: true,
		},
		{
			name:      "team request does not match a reviewer login",
			persisted: []string{"alice"},
			pr: func() github.PR {
				pr := crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}})
				pr.ReviewRequests = []github.ReviewRequest{{Kind: "Team", Slug: "alice"}}
				return pr
			}(),
			wantEff: true, wantByp: false,
		},
		{
			name:      "login match is case-insensitive",
			persisted: []string{"Alice"},
			pr: func() github.PR {
				pr := crPR("CHANGES_REQUESTED", []github.Review{{AuthorLogin: "alice", State: "COMMENTED"}})
				pr.ReviewRequests = []github.ReviewRequest{userRequest("ALICE")}
				return pr
			}(),
			wantEff: false, wantByp: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveChangesRequested(tc.persisted, tc.pr); got != tc.wantEff {
				t.Errorf("EffectiveChangesRequested = %v, want %v", got, tc.wantEff)
			}
			if got := ChangesRequestedBypassed(tc.persisted, tc.pr); got != tc.wantByp {
				t.Errorf("ChangesRequestedBypassed = %v, want %v", got, tc.wantByp)
			}
		})
	}
}

func TestCurrentCRReviewers(t *testing.T) {
	pr := crPR("CHANGES_REQUESTED", []github.Review{
		{AuthorLogin: "zoe", State: "CHANGES_REQUESTED"},
		{AuthorLogin: "amy", State: "APPROVED"},
		{AuthorLogin: "", State: "CHANGES_REQUESTED"},
	})
	if got := CurrentCRReviewers(pr); len(got) != 1 || got[0] != "zoe" {
		t.Errorf("CurrentCRReviewers = %v, want [zoe]", got)
	}
}
