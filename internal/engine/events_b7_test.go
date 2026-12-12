package engine

import (
	"slices"
	"testing"

	"pr-manager/internal/config"
	"pr-manager/internal/github"
)

// B7 sync test (SPEC-HOOKS-V2 section 3, owner ruling: engine order
// follows section 3 exactly). Three sources must agree in order:
// the engine event constants (listed here in section 3 poll order),
// config.KnownEvents, and the hard-coded section 3 list below.
// eventDimensions must yield the same order minus reminder_due
// (not a D17 dimension; Detect splices it between team_asked and
// status_changed). Package choice: engine tests import
// internal/config — config imports only internal/store, so there is
// no cycle (engine itself does not import config).
func TestEventOrderSyncSection3(t *testing.T) {
	want := []string{
		"pr_added", "pr_merged", "pr_closed", "draft_entered",
		"ready_for_review", "new_commits", "pr_conflicted",
		"conflict_resolved", "ci_failed", "ci_pending", "ci_passed",
		"review_approved", "review_changes_requested", "review_commented",
		"review_dismissed", "reviewer_requested", "reviewer_removed",
		"new_unresolved_comment", "threads_resolved",
		"became_stack_blocked", "stack_unblocked", "ready_to_merge",
		"title_changed", "base_retargeted", "self_reviewed", "team_asked",
		"reminder_due", "status_changed",
	}

	constants := []EventName{
		EventPRAdded, EventPRMerged, EventPRClosed, EventDraftEntered,
		EventReadyForReview, EventNewCommits, EventPRConflicted,
		EventConflictResolved, EventCIFailed, EventCIPending, EventCIPassed,
		EventReviewApproved, EventReviewChangesRequested, EventReviewCommented,
		EventReviewDismissed, EventReviewerRequested, EventReviewerRemoved,
		EventNewUnresolvedComment, EventThreadsResolved,
		EventBecameStackBlocked, EventStackUnblocked, EventReadyToMerge,
		EventTitleChanged, EventBaseRetargeted, EventSelfReviewed, EventTeamAsked,
		EventReminderDue, EventStatusChanged,
	}
	gotConstants := make([]string, len(constants))
	for i, c := range constants {
		gotConstants[i] = string(c)
	}
	if !slices.Equal(gotConstants, want) {
		t.Errorf("engine constants (section 3 order) = %v, want %v", gotConstants, want)
	}
	if !slices.Equal(config.KnownEvents, want) {
		t.Errorf("config.KnownEvents = %v, want section 3 order %v", config.KnownEvents, want)
	}

	dims := eventDimensions(DetectInput{}, github.PR{}, Derived{}, nil, 0, nil)
	gotDims := make([]string, 0, len(dims))
	for _, d := range dims {
		gotDims = append(gotDims, string(d.name))
	}
	wantDims := make([]string, 0, len(want)-1)
	for _, name := range want {
		if name != string(EventReminderDue) {
			wantDims = append(wantDims, name)
		}
	}
	if !slices.Equal(gotDims, wantDims) {
		t.Errorf("eventDimensions order = %v, want section 3 minus reminder_due %v", gotDims, wantDims)
	}
}
