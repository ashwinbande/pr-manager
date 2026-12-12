package engine

import (
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"strings"
	"time"
)

func approvingReviewers(pr github.PR) []string {
	// Lowercased logins, as before B3 (the review_approved dedup
	// key and the ApprovingReviewers context field are login
	// lists, not identity strings). sortedIdentities dedupes the
	// rare case of two identity kinds sharing one login and
	// sorts ascending, matching the old sortLogins order on
	// already-lowercased entries.
	out := []string{}
	for _, rev := range latestReviewsByAuthor(pr) {
		if rev.State == "APPROVED" {
			out = append(out, strings.ToLower(rev.AuthorLogin))
		}
	}
	return sortedIdentities(out)
}

// latestReviewWithState returns the winning review in the given
// state under the SPEC-HOOKS-V2 section 5.2 order (pickLatestReview
// over the per-author latest reviews): latest submittedAt wins,
// ties break by identity ascending with zero submittedAt last.
// This selection is also the {{reviewer}} derivation for review
// events; EventContext.Reviewer carries the winner's login.
func latestReviewWithState(pr github.PR, state string) (github.Review, bool) {
	candidates := []github.Review{}
	for _, rev := range latestReviewsByAuthor(pr) {
		if rev.State == state {
			candidates = append(candidates, rev)
		}
	}
	return pickLatestReview(candidates)
}

func latestCompletedAt(checks []github.Check) time.Time {
	var latest time.Time
	for _, check := range checks {
		if check.CompletedAt.After(latest) {
			latest = check.CompletedAt
		}
	}
	return latest
}

// commentedSet returns the sorted (identity,submittedAt) members
// of pr's per-author latest reviews in state COMMENTED, plus the
// member -> winning review map. Member encoding is
// identity + ":" + submittedAt (RFC3339Nano, "" when zero).
func commentedSet(pr github.PR) ([]string, map[string]github.Review) {
	byMember := map[string]github.Review{}
	members := []string{}
	latest := latestReviewsByAuthor(pr)
	for _, id := range sortedReviewIdentities(latest) {
		rev := latest[id]
		if rev.State != "COMMENTED" {
			continue
		}
		member := id + ":" + formatKeyTime(rev.SubmittedAt)
		byMember[member] = rev
		members = append(members, member)
	}
	return sortedIdentities(members), byMember
}

// dismissedSet returns the sorted (identity,submittedAt) members
// for reviewers whose Previous latest review was APPROVED or
// CHANGES_REQUESTED and who are now absent from curr's latest
// reviews or latest DISMISSED, plus the member -> previous review
// map (for Reviewer selection over gained members). The
// submittedAt in each member is the PREVIOUS review's. A nil
// previous yields no members.
func dismissedSet(curr github.PR, previous *github.PR) ([]string, map[string]github.Review) {
	if previous == nil {
		return []string{}, nil
	}
	currLatest := latestReviewsByAuthor(curr)
	prevLatest := latestReviewsByAuthor(*previous)
	members := []string{}
	byMember := map[string]github.Review{}
	for _, id := range sortedReviewIdentities(prevLatest) {
		prevRev := prevLatest[id]
		if prevRev.State != "APPROVED" && prevRev.State != "CHANGES_REQUESTED" {
			continue
		}
		currRev, ok := currLatest[id]
		if ok && currRev.State != "DISMISSED" {
			continue
		}
		member := id + ":" + formatKeyTime(prevRev.SubmittedAt)
		byMember[member] = prevRev
		members = append(members, member)
	}
	return sortedIdentities(members), byMember
}

// identityNamePart returns the login-or-slug part of an identity
// (everything after the kind prefix's first colon), or the whole
// string when it carries no colon.
func identityNamePart(identity string) string {
	if i := strings.Index(identity, ":"); i >= 0 {
		return identity[i+1:]
	}
	return identity
}

// identityDiff returns the sorted members of current absent from
// previous.
func identityDiff(current, previous []string) []string {
	prev := make(map[string]bool, len(previous))
	for _, id := range previous {
		prev[id] = true
	}
	out := []string{}
	for _, id := range current {
		if !prev[id] {
			out = append(out, id)
		}
	}
	return sortedIdentities(out)
}

// removedRequestIdentities returns the sorted request identities
// present in previousRequests, absent from curr's requests, and
// with no review in curr by that login (lowercased name part)
// submitted after lastPollAt (zero time compares as "any submitted
// review suppresses"). Invisibility windows are documented on the
// reviewer_removed row in eventDimensions.
func removedRequestIdentities(previousRequests []github.ReviewRequest, curr github.PR, lastPollAt *time.Time) []string {
	threshold := time.Time{}
	if lastPollAt != nil {
		threshold = *lastPollAt
	}
	currIDs := reviewRequestIdentities(curr.ReviewRequests)
	removed := identityDiff(reviewRequestIdentities(previousRequests), currIDs)
	out := []string{}
	for _, id := range removed {
		login := strings.ToLower(identityNamePart(id))
		suppressed := false
		for _, rev := range curr.LatestReviews {
			if strings.ToLower(strings.TrimSpace(rev.AuthorLogin)) == login && rev.SubmittedAt.After(threshold) {
				suppressed = true
				break
			}
		}
		if !suppressed {
			out = append(out, id)
		}
	}
	return sortedIdentities(out)
}

// pendingCIValue is the ci_pending cur value for one snapshot:
// headOid + ":" + the latest StartedAt among pending checks,
// falling back to the latest completedAt when no pending check
// carries a startedAt (StatusContexts and pre-B3 snapshots).
func pendingCIValue(pr github.PR) string {
	var latestStarted time.Time
	for _, check := range pr.Checks {
		if CategorizeCheck(check) == CheckPending && check.StartedAt.After(latestStarted) {
			latestStarted = check.StartedAt
		}
	}
	ts := latestStarted
	if ts.IsZero() {
		ts = latestCompletedAt(pr.Checks)
	}
	return pr.HeadRefOid + ":" + formatKeyTime(ts)
}

func gainsMember(current, previous []string) bool {
	prev := make(map[string]bool, len(previous))
	for _, name := range previous {
		prev[name] = true
	}
	for _, name := range current {
		if !prev[name] {
			return true
		}
	}
	return false
}

func pendingReviewerNames(requests []github.ReviewRequest) []string {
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

func formatKeyTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func copyEventValues(in map[string]store.EventValue) map[string]store.EventValue {
	out := make(map[string]store.EventValue, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
