package github

import "time"

// Types returned by the GitHub client (SPEC section 5). These are the
// normalised snapshot shapes consumed by the derivation engine (Task 4);
// derivation itself (CI categories, status precedence) does not live here.

// PR is one tracked pull request as normalised from the GraphQL response.
// The yaml tags (Task 5, additive) name the state.yaml snapshot keys after
// the SPEC section 5 GraphQL fields, so a snapshot stored in state.yaml
// round-trips back into this shape.
type PR struct {
	Number int    `yaml:"number"`
	Title  string `yaml:"title"`
	URL    string `yaml:"url"`
	// AuthorLogin is the PR author's login (Task 11, additive within
	// schema v1): the re-request fallback reviewer set excludes the PR
	// author (SPEC section 11). Empty for snapshots recorded before
	// this field existed / responses without an author.
	AuthorLogin    string    `yaml:"authorLogin,omitempty"`
	State          string    `yaml:"state"` // OPEN | CLOSED | MERGED
	IsDraft        bool      `yaml:"isDraft"`
	Mergeable      string    `yaml:"mergeable"`      // MERGEABLE | CONFLICTING | UNKNOWN | "" (null while computing)
	ReviewDecision string    `yaml:"reviewDecision"` // APPROVED | CHANGES_REQUESTED | REVIEW_REQUIRED | "" (null)
	HeadRefOid     string    `yaml:"headRefOid"`
	BaseRefOid     string    `yaml:"baseRefOid"` // direct scalar on PullRequest (SPEC section 5)
	BaseRefName    string    `yaml:"baseRefName"`
	HeadRefName    string    `yaml:"headRefName"`
	UpdatedAt      time.Time `yaml:"updatedAt"`
	// CreatedAt is the PR creation time (TUI age; zero for snapshots
	// recorded before this field existed).
	CreatedAt    time.Time `yaml:"createdAt,omitempty"`
	Additions    int       `yaml:"additions"`
	Deletions    int       `yaml:"deletions"`
	ChangedFiles int       `yaml:"changedFiles"`

	// Checks is the normalised statusCheckRollup of the head commit.
	// A null rollup (0-check commit) normalises to an empty, non-nil slice.
	Checks []Check `yaml:"checks"`

	LatestReviews []Review `yaml:"latestReviews"`

	// ReviewRequests preserves the requestedReviewer union distinctly:
	// users/bots/mannequins carry Login, teams carry Slug (SPEC section 5).
	ReviewRequests []ReviewRequest `yaml:"reviewRequests"`

	// UnresolvedThreadCount is the derived count of reviewThreads with
	// isResolved == false. Only this count is retained (SPEC section 5).
	UnresolvedThreadCount int `yaml:"unresolvedThreadCount"`
}

// Check is one statusCheckRollup context, normalised across the
// CheckRun / StatusContext union. Category derivation (green/failed/
// pending) is the engine's job (Task 4), so the raw per-kind fields are
// preserved here: Status/Conclusion for CheckRun, State for StatusContext.
type Check struct {
	Name string `yaml:"name"` // CheckRun.name or StatusContext.context
	Kind string `yaml:"kind"` // "CheckRun" or "StatusContext" (the GraphQL __typename)

	// CheckRun fields (StatusContext leaves these empty).
	Status     string `yaml:"status"`     // e.g. COMPLETED, IN_PROGRESS, QUEUED
	Conclusion string `yaml:"conclusion"` // e.g. SUCCESS, FAILURE, SKIPPED ("" while running / null)

	// StatusContext field (CheckRun leaves this empty).
	State string `yaml:"state"` // SUCCESS | FAILURE | ERROR | PENDING | EXPECTED

	// CompletedAt is CheckRun.completedAt. For a StatusContext it carries
	// the context's createdAt, mapped in per SPEC section 5 (a
	// StatusContext has no completedAt of its own; the ci_passed dedup
	// key needs the mapped value). Zero when a CheckRun has not completed.
	CompletedAt time.Time `yaml:"completedAt"`

	// StartedAt is CheckRun.startedAt (SPEC-HOOKS-V2 section 5.2
	// snapshot addition; needed for a sane ci_pending value in B5).
	// A StatusContext has no startedAt and always leaves this zero.
	StartedAt time.Time `yaml:"startedAt,omitempty"`
}

// Review is one latestReviews entry.
type Review struct {
	// AuthorLogin is the review author's login, or "" when GitHub reports
	// a null author (deleted user). Null authors are tolerated, never an
	// error (SPEC section 5).
	AuthorLogin string `yaml:"authorLogin"`
	// AuthorKind is the review author's GraphQL __typename ("User",
	// "Bot", "Mannequin", ...), fetched via author { __typename login }
	// so the engine can form reviewer identities (kind:login) without
	// assuming every author is a user. Empty for snapshots recorded
	// before this field existed, for canned responses without the
	// typename, and for null authors; the engine defaults an empty
	// kind to "user" when forming an identity.
	AuthorKind  string    `yaml:"authorKind,omitempty"`
	State       string    `yaml:"state"`       // APPROVED | CHANGES_REQUESTED | COMMENTED | DISMISSED | PENDING
	SubmittedAt time.Time `yaml:"submittedAt"` // zero for a pending (unsubmitted) review
	CommitOid   string    `yaml:"commitOid"`   // the head oid the review was submitted against
}

// ReviewRequest is one reviewRequests entry with the requestedReviewer
// union preserved distinctly (SPEC section 5): a team slug must never be
// passed where a user login is expected (SPEC section 11 re-request).
type ReviewRequest struct {
	Kind  string `yaml:"kind"`  // GraphQL __typename: "User", "Team", "Bot", "Mannequin", "EnterpriseTeam", ...
	Login string `yaml:"login"` // set for User / Bot / Mannequin
	Slug  string `yaml:"slug"`  // set for Team / EnterpriseTeam
}

// IsTeam reports whether this request is for a team rather than a user-like actor.
func (r ReviewRequest) IsTeam() bool {
	return r.Kind == "Team" || r.Kind == "EnterpriseTeam"
}
