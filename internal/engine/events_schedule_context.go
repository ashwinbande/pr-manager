package engine

import (
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"time"
)

// SchedulePRContextInput carries everything a schedule_due PR
// context needs beyond Detect's per-event payload (D3): the poll
// builds it from this poll's fresh snapshot, the PR's derived
// result (Detect's After for a fetched PR), and the post-detection
// waiting clock.
type SchedulePRContextInput struct {
	URL          string
	Feature      string
	Repo         string
	Schedule     string
	Current      github.PR
	Tracked      store.TrackedPR
	Derived      Derived
	WaitingSince *time.Time
	Now          time.Time
}

// PRContextForSchedule builds the PR context for one schedule_due
// event (SPEC-HOOKS-V2 section 6, D3), mirroring the base context
// Detect's makeContext builds for PR events: same URL/title/repo/
// reviewer-list/failing-checks/unresolved/status/stack/blocked-by/
// head/base fields, plus the schedule name. Reviewer stays empty
// (a schedule has no single review actor) while the full pending
// reviewer list, approving set and current CR set ride along.
// Feature counts/prs are NOT stamped here: the poll snapshot
// builder stamps them at resolve time, exactly as for PR events.
func PRContextForSchedule(in SchedulePRContextInput) EventContext {
	curr := in.Current
	waitingHours := 0
	if in.WaitingSince != nil && in.Now.After(*in.WaitingSince) {
		waitingHours = int(in.Now.Sub(*in.WaitingSince) / time.Hour)
	}
	return EventContext{
		Event:                     EventScheduleDue,
		PRURL:                     firstNonEmpty(in.URL, curr.URL),
		Number:                    curr.Number,
		Title:                     curr.Title,
		Repo:                      in.Repo,
		Feature:                   in.Feature,
		Reviewers:                 pendingReviewerNames(curr.ReviewRequests),
		FailingChecks:             append([]string{}, in.Derived.FailingChecks...),
		UnresolvedCount:           curr.UnresolvedThreadCount,
		WaitingHours:              waitingHours,
		Status:                    in.Derived.Status,
		StackPosition:             in.Tracked.Stack,
		BlockedBy:                 in.Derived.BlockedBy,
		HeadRefOid:                curr.HeadRefOid,
		BaseRefOid:                curr.BaseRefOid,
		ApprovingReviewers:        approvingReviewers(curr),
		ChangesRequestedReviewers: CurrentCRReviewers(curr),
		Schedule:                  in.Schedule,
	}
}
