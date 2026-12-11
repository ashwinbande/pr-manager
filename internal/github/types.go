package github

import "time"

// Types returned by the GitHub client (SPEC section 5). These are the
// normalised snapshot shapes consumed by the derivation engine (Task 4);
// derivation itself (CI categories, status precedence) does not live here.

// PR is one tracked pull request as normalised from the GraphQL response.
type PR struct {
	Number         int
	Title          string
	URL            string
	State          string // OPEN | CLOSED | MERGED
	IsDraft        bool
	Mergeable      string // MERGEABLE | CONFLICTING | UNKNOWN | "" (null while computing)
	ReviewDecision string // APPROVED | CHANGES_REQUESTED | REVIEW_REQUIRED | "" (null)
	HeadRefOid     string
	BaseRefOid     string // direct scalar on PullRequest (SPEC section 5)
	BaseRefName    string
	HeadRefName    string
	UpdatedAt      time.Time
	Additions      int
	Deletions      int
	ChangedFiles   int

	// Checks is the normalised statusCheckRollup of the head commit.
	// A null rollup (0-check commit) normalises to an empty, non-nil slice.
	Checks []Check

	LatestReviews []Review

	// ReviewRequests preserves the requestedReviewer union distinctly:
	// users/bots/mannequins carry Login, teams carry Slug (SPEC section 5).
	ReviewRequests []ReviewRequest

	// UnresolvedThreadCount is the derived count of reviewThreads with
	// isResolved == false. Only this count is retained (SPEC section 5).
	UnresolvedThreadCount int
}

// Check is one statusCheckRollup context, normalised across the
// CheckRun / StatusContext union. Category derivation (green/failed/
// pending) is the engine's job (Task 4), so the raw per-kind fields are
// preserved here: Status/Conclusion for CheckRun, State for StatusContext.
type Check struct {
	Name string // CheckRun.name or StatusContext.context
	Kind string // "CheckRun" or "StatusContext" (the GraphQL __typename)

	// CheckRun fields (StatusContext leaves these empty).
	Status     string // e.g. COMPLETED, IN_PROGRESS, QUEUED
	Conclusion string // e.g. SUCCESS, FAILURE, SKIPPED ("" while running / null)

	// StatusContext field (CheckRun leaves this empty).
	State string // SUCCESS | FAILURE | ERROR | PENDING | EXPECTED

	// CompletedAt is CheckRun.completedAt. For a StatusContext it carries
	// the context's createdAt, mapped in per SPEC section 5 (a
	// StatusContext has no completedAt of its own; the ci_passed dedup
	// key needs the mapped value). Zero when a CheckRun has not completed.
	CompletedAt time.Time
}

// Review is one latestReviews entry.
type Review struct {
	// AuthorLogin is the review author's login, or "" when GitHub reports
	// a null author (deleted user). Null authors are tolerated, never an
	// error (SPEC section 5).
	AuthorLogin string
	State       string    // APPROVED | CHANGES_REQUESTED | COMMENTED | DISMISSED | PENDING
	SubmittedAt time.Time // zero for a pending (unsubmitted) review
	CommitOid   string    // the head oid the review was submitted against
}

// ReviewRequest is one reviewRequests entry with the requestedReviewer
// union preserved distinctly (SPEC section 5): a team slug must never be
// passed where a user login is expected (SPEC section 11 re-request).
type ReviewRequest struct {
	Kind  string // GraphQL __typename: "User", "Team", "Bot", "Mannequin", "EnterpriseTeam", ...
	Login string // set for User / Bot / Mannequin
	Slug  string // set for Team / EnterpriseTeam
}

// IsTeam reports whether this request is for a team rather than a user-like actor.
func (r ReviewRequest) IsTeam() bool {
	return r.Kind == "Team" || r.Kind == "EnterpriseTeam"
}
