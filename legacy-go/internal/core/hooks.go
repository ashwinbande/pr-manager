package core

import (
	"sort"
	"strings"
	"time"

	"pr-manager/internal/engine"
)

// Hook test context (SPEC section 8.4; Task 9): builds the
// engine.EventContext a hook command would fire with for one tracked
// PR, from the PR's current snapshot (state.yaml) + tracking entry
// via the same join/derivation `pr show` uses (ShowPR). This is the
// context `pr-manager hooks test` renders with; the daemon path gets its
// contexts from engine.Detect during PollOnce instead, and both fill
// ConfigDir from the store dir.

// HookTestContext is the result of building a test context: the
// context itself, whether it is degraded (the PR was never polled,
// so the GitHub-sourced fields are empty/unknown), and the names of
// the placeholder fields that render empty in the degraded case.
// EmptyFields is non-nil (possibly empty) always, in SPEC section
// 8.2 placeholder order.
type HookTestContext struct {
	Context     engine.EventContext `json:"context"`
	Degraded    bool                `json:"degraded"`
	EmptyFields []string            `json:"empty_fields"`
}

// HookContextForTest resolves ref against tracking (SPEC section
// 10.3) and builds its current hook context for eventName. A PR with
// no snapshot yields the explicitly degraded context: title /
// reviewer / reviewers / failing_checks / unresolved_count / waiting
// / blocked_by render empty, status is "unknown" (the same value
// `pr show` reports for never-polled PRs), and Degraded lists the
// empty fields. PRREF failures are *Error (exit 2).
func (s *Service) HookContextForTest(ref PRRef, eventName string) (HookTestContext, error) {
	if err := s.requireStore(); err != nil {
		return HookTestContext{}, err
	}
	view, err := s.ShowPR(ref)
	if err != nil {
		return HookTestContext{}, err
	}
	now := s.now()
	ctx := engine.EventContext{
		Event:         engine.EventName(eventName),
		PRURL:         view.URL,
		Number:        view.Number,
		Title:         view.Title,
		Repo:          view.Repo,
		Feature:       view.Feature,
		Status:        engine.Status(view.Status),
		StackPosition: view.Stack,
		ConfigDir:     s.Store.Dir,
	}
	// FIX-A (SPEC section 7 unconditional): stamp the feature
	// counts/prs onto the PR test context too, from the stored
	// snapshots of the whole feature — same values the poll
	// snapshot stamps on the daemon path.
	ctx = s.featureCountsForName(view.Feature).Stamp(ctx)
	if view.WaitingSince != nil && now.After(*view.WaitingSince) {
		ctx.WaitingHours = int(now.Sub(*view.WaitingSince) / time.Hour)
	}
	// status_changed only (B6 LOW-1, B7): FromStatus is the stored
	// status_changed observed value (the previous poll's derived
	// status, persisted in state EventValues), ToStatus the current
	// derived status from the snapshot/view. Absent stored value
	// leaves FromStatus "" (the degraded listing below then lists
	// from_status). Every other event keeps both empty, matching
	// engine.Detect.
	if eventName == string(engine.EventStatusChanged) {
		ctx.ToStatus = ctx.Status
		st, err := s.Store.LoadState()
		if err != nil {
			return HookTestContext{}, err
		}
		entry, ok := st.PRs[view.URL]
		if !ok {
			if _, _, canonical, perr := ParsePRURL(view.URL); perr == nil {
				entry, ok = st.PRs[canonical]
			}
		}
		if ok {
			if ev, present := entry.EventValues[string(engine.EventStatusChanged)]; present {
				ctx.FromStatus = engine.Status(ev.Observed)
			}
		}
	}
	res := HookTestContext{Context: ctx, EmptyFields: []string{}}
	if !view.SnapshotPresent {
		res.Degraded = true
		// Placeholder fields, in SPEC section 8.2 order, whose
		// values are empty because no snapshot exists. status is
		// "unknown" (not empty) so it is not listed; degraded=true
		// is the signal for it.
		candidates := []struct {
			name  string
			empty bool
		}{
			{"title", ctx.Title == ""},
			{"reviewer", ctx.Reviewer == ""},
			{"reviewers", len(ctx.Reviewers) == 0},
			{"failing_checks", len(ctx.FailingChecks) == 0},
			{"unresolved_count", ctx.UnresolvedCount == 0},
			{"waiting", ctx.WaitingHours == 0},
			{"blocked_by", ctx.BlockedBy == 0},
			{"from_status", ctx.FromStatus == ""},
			{"to_status", ctx.ToStatus == ""},
		}
		for _, c := range candidates {
			if c.empty {
				res.EmptyFields = append(res.EmptyFields, c.name)
			}
		}
		return res, nil
	}

	snap := view.Snapshot
	ctx.Reviewers = pendingReviewerNames(snap.ReviewRequests)
	ctx.FailingChecks = append([]string{}, view.Derivation.FailingChecks...)
	ctx.UnresolvedCount = snap.UnresolvedCount
	ctx.BlockedBy = view.Derivation.BlockedBy
	ctx.HeadRefOid = snap.HeadRefOid
	ctx.BaseRefOid = snap.BaseRefOid
	ctx.Reviewer = reviewerForTestEvent(eventName, snap.LatestReviews)
	res.Context = ctx
	return res, nil
}

func pendingReviewerNames(requests []ReviewRequestView) []string {
	out := []string{}
	for _, req := range requests {
		name := strings.TrimSpace(req.Login)
		if name == "" {
			name = strings.TrimSpace(req.Slug)
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// reviewerForTestEvent picks the single actor for review events the
// way engine.Detect does (latest review in the event's state;
// ties broken by the smallest login for determinism) and "" for
// every other event.
func reviewerForTestEvent(eventName string, reviews []ReviewView) string {
	var wantState string
	switch eventName {
	case string(engine.EventReviewApproved):
		wantState = "APPROVED"
	case string(engine.EventReviewChangesRequested):
		wantState = "CHANGES_REQUESTED"
	default:
		return ""
	}
	sorted := append([]ReviewView{}, reviews...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].AuthorLogin < sorted[j].AuthorLogin })
	best := ""
	var bestAt *time.Time
	for _, rev := range sorted {
		if rev.State != wantState || rev.AuthorLogin == "" {
			continue
		}
		if bestAt == nil || (rev.SubmittedAt != nil && rev.SubmittedAt.After(*bestAt)) {
			best = rev.AuthorLogin
			at := time.Time{}
			if rev.SubmittedAt != nil {
				at = *rev.SubmittedAt
			}
			bestAt = &at
		}
	}
	return best
}
