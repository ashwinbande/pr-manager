package engine

import (
	"sort"
	"strings"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Status is a derived primary status (SPEC section 7.1). The string
// values are the SPEC names.
type Status string

const (
	StatusMerged           Status = "merged"
	StatusClosed           Status = "closed"
	StatusDraft            Status = "draft"
	StatusConflict         Status = "conflict"
	StatusCIFailed         Status = "ci_failed"
	StatusChangesRequested Status = "changes_requested"
	StatusCIPending        Status = "ci_pending"
	StatusReadyToMerge     Status = "ready_to_merge"
	StatusApproved         Status = "approved"
	StatusAwaitingReview   Status = "awaiting_review"
	StatusPendingTeamAsk   Status = "pending_team_ask"
	StatusSelfReview       Status = "self_review"
)

// allStatuses lists every status in SPEC section 7.1 precedence order.
var allStatuses = []Status{
	StatusMerged,
	StatusClosed,
	StatusDraft,
	StatusConflict,
	StatusCIFailed,
	StatusChangesRequested,
	StatusCIPending,
	StatusReadyToMerge,
	StatusApproved,
	StatusAwaitingReview,
	StatusPendingTeamAsk,
	StatusSelfReview,
}

// Rank returns the 1-based SPEC section 7.1 precedence row for s
// (1 = merged, the highest precedence), or 0 for an unknown status.
func (s Status) Rank() int {
	for i, known := range allStatuses {
		if s == known {
			return i + 1
		}
	}
	return 0
}

// IsOpen reports whether s is a non-terminal status (rows 3-12).
func (s Status) IsOpen() bool {
	return s != StatusMerged && s != StatusClosed && s.Rank() != 0
}

// CheckCategory is the per-check CI category (SPEC section 5).
type CheckCategory string

const (
	CheckGreen   CheckCategory = "green"
	CheckFailed  CheckCategory = "failed"
	CheckPending CheckCategory = "pending"
)

// CICategory is the rolled-up CI state for one PR (SPEC section 5).
type CICategory string

const (
	CIGreen   CICategory = "green"
	CIFailed  CICategory = "failed"
	CIPending CICategory = "ci_pending"
	// CINone is zero checks with require_ci=false: green-equivalent for
	// awaiting/ready derivation, but never CI green for events.
	CINone CICategory = "none"
)

// IsGreenEquivalent reports whether c counts as passing for the
// awaiting/ready derivation: actual green, or none.
func (c CICategory) IsGreenEquivalent() bool {
	return c == CIGreen || c == CINone
}

var failedCheckRunConclusions = map[string]bool{
	"FAILURE":         true,
	"TIMED_OUT":       true,
	"CANCELLED":       true,
	"STARTUP_FAILURE": true,
	"STALE":           true,
}

var greenCheckRunConclusions = map[string]bool{
	"SUCCESS": true,
	"SKIPPED": true,
	"NEUTRAL": true,
}

// CategorizeCheck maps one normalised check to green/failed/pending
// per SPEC section 5. Unknown kinds and unknown values are pending:
// they block green without claiming failure.
func CategorizeCheck(check github.Check) CheckCategory {
	kind := check.Kind
	if kind == "" {
		// Tolerate hand-built checks (the client always sets Kind):
		// a lone State marks a StatusContext, anything else a CheckRun.
		if check.State != "" && check.Status == "" && check.Conclusion == "" {
			kind = "StatusContext"
		} else {
			kind = "CheckRun"
		}
	}
	switch kind {
	case "CheckRun":
		if failedCheckRunConclusions[check.Conclusion] {
			return CheckFailed
		}
		if check.Status == "COMPLETED" && greenCheckRunConclusions[check.Conclusion] {
			return CheckGreen
		}
		// QUEUED/IN_PROGRESS/WAITING/REQUESTED, ACTION_REQUIRED
		// (blocks green, is not a failure), and anything else.
		return CheckPending
	case "StatusContext":
		switch check.State {
		case "SUCCESS":
			return CheckGreen
		case "FAILURE", "ERROR":
			return CheckFailed
		default: // PENDING, EXPECTED, unknown
			return CheckPending
		}
	default:
		return CheckPending
	}
}

// CIRollup rolls checks up per SPEC section 5: green needs >=1 check
// with all green; any failed fails; otherwise any pending (or zero
// checks with requireCI) is pending; zero checks without requireCI
// is none.
func CIRollup(checks []github.Check, requireCI bool) CICategory {
	if len(checks) == 0 {
		if requireCI {
			return CIPending
		}
		return CINone
	}
	anyPending := false
	for _, check := range checks {
		switch CategorizeCheck(check) {
		case CheckFailed:
			return CIFailed
		case CheckPending:
			anyPending = true
		}
	}
	if anyPending {
		return CIPending
	}
	return CIGreen
}

// Input is everything derivation needs for one PR: its GitHub
// snapshot, its tracking entry (manual flags and stack position),
// its repo's require_ci, the persisted changes-requested reviewer
// set from state.yaml, the reminder clock origin from state.yaml
// (input only; the lifecycle is Task 8), and its stack siblings.
type Input struct {
	PR github.PR
	// Tracked supplies self_reviewed_at / team_asked_at /
	// snoozed_until and Stack (the PR's own stack position, used to
	// filter Siblings to lower positions).
	Tracked store.TrackedPR
	// RequireCI is the repo config's require_ci (absent defaults to
	// true upstream; see store.RepoConfig.RequireCIValue).
	RequireCI bool
	// PersistedCRReviewers is state.yaml's cr_reviewers for this PR.
	PersistedCRReviewers []string
	// WaitingSince is state.yaml's waiting_since, if set. It is only
	// echoed into Derived as a waiting-age input here.
	WaitingSince *time.Time
	// Siblings are the other PRs in the same feature+repo. Only
	// siblings with Position < Tracked.Stack can block; callers may
	// pass the whole group including this PR itself.
	Siblings []Sibling
}

// Derived is the pure derivation result for one PR: primary status
// plus the badge/derived fields of SPEC section 7.1 as data (no
// rendering). Zero timestamps mean the corresponding flag is unset.
type Derived struct {
	Status Status
	CI     CICategory
	Number int

	// Review derivation (SPEC section 5).
	Approved                  bool // reviewDecision == APPROVED
	EffectiveChangesRequested bool
	ChangesRequestedBypassed  bool     // effective CR bypassed by re-request of the whole CR set
	CRReviewers               []string // effective CR set: current latest-CR union maintained persisted set, sorted
	UpdatedCRReviewers        []string // persisted set after SPEC section 5 maintenance, sorted (Task 5 persists this)
	Ready                     bool     // the section 7.1 row-8 condition, evaluated independently of precedence
	ReviewRequestCount        int
	Conflicting               bool
	UnresolvedCount           int
	FailingChecks             []string // sorted names of failed checks

	// Stack derivation (SPEC section 2).
	StackBlocked          bool
	BlockedBy             int   // lowest (numerically smallest) blocking PR number, 0 if none
	LowestPositionBlocker int   // PR number of the blocking sibling closest to the base, 0 if none
	BlockingPRs           []int // all blocking PR numbers, sorted ascending

	// Manual-flag indicators (tracking entry).
	SelfReviewed   bool
	SelfReviewedAt time.Time
	TeamAsked      bool
	TeamAskedAt    time.Time
	TeamAskedAge   time.Duration // now - team_asked_at, 0 when unset
	Snoozed        bool          // snoozed_until set and still in the future at `now`
	SnoozedUntil   time.Time

	// Waiting-age inputs (state.yaml origin passed through in Input).
	Waiting      bool // waiting_since was supplied
	WaitingSince time.Time
	WaitingAge   time.Duration // now - waiting_since, 0 when unset
}

// IsOpen reports whether this PR's derived status is non-terminal.
func (d Derived) IsOpen() bool { return d.Status.IsOpen() }

// DeriveWithClock is Derive with the time taken from clock (a nil
// clock means SystemClock).
func DeriveWithClock(in Input, clock Clock) Derived {
	if clock == nil {
		clock = SystemClock{}
	}
	return Derive(in, clock.Now())
}

// Derive computes the primary status and derived fields for one PR
// (SPEC sections 5 and 7.1). It is pure and deterministic: all inputs
// arrive in `in` plus the explicit `now`.
func Derive(in Input, now time.Time) Derived {
	pr := in.PR
	ci := CIRollup(pr.Checks, in.RequireCI)
	cr := analyzeChangesRequested(pr, in.PersistedCRReviewers)
	stack := AnalyzeStack(in.Tracked.Stack, in.Siblings)

	d := Derived{
		Status:                    deriveStatus(in, pr, ci, cr, stack),
		CI:                        ci,
		Number:                    pr.Number,
		Approved:                  pr.ReviewDecision == "APPROVED",
		EffectiveChangesRequested: cr.effective,
		ChangesRequestedBypassed:  cr.bypassed,
		CRReviewers:               cr.set,
		UpdatedCRReviewers:        cr.updated,
		ReviewRequestCount:        len(pr.ReviewRequests),
		Conflicting:               pr.Mergeable == "CONFLICTING",
		UnresolvedCount:           pr.UnresolvedThreadCount,
		FailingChecks:             failingCheckNames(pr.Checks),
		StackBlocked:              stack.Blocked,
		BlockedBy:                 stack.BlockedBy,
		LowestPositionBlocker:     stack.LowestPositionBlocker,
		BlockingPRs:               stack.BlockingPRs,
	}
	// Ready condition (row 8), evaluated on its own terms even when an
	// earlier-precedence row wins the primary status.
	d.Ready = isReady(pr, ci, stack)

	if in.Tracked.SelfReviewedAt != nil {
		d.SelfReviewed = true
		d.SelfReviewedAt = *in.Tracked.SelfReviewedAt
	}
	if in.Tracked.TeamAskedAt != nil {
		d.TeamAsked = true
		d.TeamAskedAt = *in.Tracked.TeamAskedAt
		d.TeamAskedAge = now.Sub(d.TeamAskedAt)
	}
	if in.Tracked.SnoozedUntil != nil {
		d.SnoozedUntil = *in.Tracked.SnoozedUntil
		d.Snoozed = now.Before(d.SnoozedUntil)
	}
	if in.WaitingSince != nil {
		d.Waiting = true
		d.WaitingSince = *in.WaitingSince
		d.WaitingAge = now.Sub(d.WaitingSince)
	}
	return d
}

// deriveStatus applies SPEC section 7.1 rows 1-12, first match wins.
func deriveStatus(in Input, pr github.PR, ci CICategory, cr changesRequested, stack StackResult) Status {
	switch {
	case pr.State == "MERGED": // 1
		return StatusMerged
	case pr.State == "CLOSED": // 2
		return StatusClosed
	case pr.IsDraft: // 3
		return StatusDraft
	case pr.Mergeable == "CONFLICTING": // 4
		return StatusConflict
	case ci == CIFailed: // 5
		return StatusCIFailed
	case cr.effective: // 6
		return StatusChangesRequested
	case ci == CIPending: // 7
		return StatusCIPending
	case isReady(pr, ci, stack): // 8
		return StatusReadyToMerge
	case pr.ReviewDecision == "APPROVED": // 9 (outranks awaiting_review)
		return StatusApproved
	case len(pr.ReviewRequests) > 0 || (in.Tracked.TeamAskedAt != nil && pr.ReviewDecision != "APPROVED"): // 10
		return StatusAwaitingReview
	case in.Tracked.SelfReviewedAt != nil && len(pr.ReviewRequests) == 0 && in.Tracked.TeamAskedAt == nil: // 11
		// Self-review done, team not yet asked. Guard restates
		// row 10's negations so this row does not rely on order
		// alone. Unresolved threads and reviewer comments do not
		// move the stage here or back; Derived.SelfReviewed and
		// the threads badge carry those signals.
		return StatusPendingTeamAsk
	default: // 12
		return StatusSelfReview
	}
}

func isReady(pr github.PR, ci CICategory, stack StackResult) bool {
	return pr.ReviewDecision == "APPROVED" && ci.IsGreenEquivalent() &&
		pr.Mergeable != "CONFLICTING" && pr.UnresolvedThreadCount == 0 &&
		!stack.Blocked && !pr.IsDraft
}

func failingCheckNames(checks []github.Check) []string {
	names := []string{}
	for _, check := range checks {
		if CategorizeCheck(check) == CheckFailed && strings.TrimSpace(check.Name) != "" {
			names = append(names, check.Name)
		}
	}
	sort.Strings(names)
	return names
}
