package engine

import (
	"sort"
	"strings"

	"pr-manager/internal/github"
)

// Effective changes-requested derivation (SPEC section 5).
//
// reviewDecision == CHANGES_REQUESTED is authoritative except for
// the re-request bypass. Because latestReviews forgets a reviewer
// who later COMMENTs (that comment does not clear the decision),
// the engine maintains a persisted per-PR set, cr_reviewers:
// add a reviewer whose latest review is CHANGES_REQUESTED while
// the decision is CHANGES_REQUESTED, and remove a reviewer only
// when their latest review becomes APPROVED.
//
// The bypass compares that maintained set (unioned with the
// current latest-CR reviewers, which maintenance already added)
// against reviewRequests: it applies only when the set is
// non-empty and every member is currently re-requested. The
// non-empty guard is load-bearing: "all zero members are
// re-requested" is vacuously true and must never bypass.

type changesRequested struct {
	effective bool
	bypassed  bool
	set       []string // current latest-CR union maintained persisted set
	updated   []string // persisted set after maintenance
}

// CurrentCRReviewers returns the logins whose latest review is
// CHANGES_REQUESTED, sorted. Reviews with a null (empty) author
// carry no reviewer identity and are skipped.
func CurrentCRReviewers(pr github.PR) []string {
	out := []string{}
	for _, rev := range latestReviewsByAuthor(pr) {
		if rev.State == "CHANGES_REQUESTED" {
			out = append(out, rev.AuthorLogin)
		}
	}
	sortLogins(out)
	return out
}

// UpdateCRReviewers applies SPEC section 5 maintenance to the
// persisted set for one poll and returns the new set, sorted:
// current CHANGES_REQUESTED reviewers are added (only while the
// reviewDecision is CHANGES_REQUESTED) and a reviewer is removed
// only when their latest review is APPROVED. Any other latest
// state (COMMENTED, DISMISSED, ...) leaves membership unchanged.
func UpdateCRReviewers(persisted []string, pr github.PR) []string {
	return maintainCRReviewers(persisted, pr)
}

// ChangesRequestedSet returns the effective CR set for this poll:
// the maintained persisted set unioned with the current
// latest-CHANGES_REQUESTED reviewers, sorted.
func ChangesRequestedSet(persisted []string, pr github.PR) []string {
	return analyzeChangesRequested(pr, persisted).set
}

// EffectiveChangesRequested reports whether the primary status
// must treat this PR as changes-requested: the decision is
// CHANGES_REQUESTED and the re-request bypass does not apply.
func EffectiveChangesRequested(persisted []string, pr github.PR) bool {
	return analyzeChangesRequested(pr, persisted).effective
}

// ChangesRequestedBypassed reports whether the decision is
// CHANGES_REQUESTED but every member of a non-empty CR set is
// currently re-requested, so the status falls through (SPEC
// section 7.1 row 6, the "awaiting re-review" badge).
func ChangesRequestedBypassed(persisted []string, pr github.PR) bool {
	return analyzeChangesRequested(pr, persisted).bypassed
}

func analyzeChangesRequested(pr github.PR, persisted []string) changesRequested {
	updated := maintainCRReviewers(persisted, pr)

	set := append([]string{}, updated...)
	seen := loginSet(set)
	for _, login := range CurrentCRReviewers(pr) {
		if !seen[strings.ToLower(login)] {
			seen[strings.ToLower(login)] = true
			set = append(set, login)
		}
	}
	sortLogins(set)

	res := changesRequested{set: set, updated: updated}
	if pr.ReviewDecision != "CHANGES_REQUESTED" {
		return res
	}
	res.bypassed = len(set) > 0 && allRequested(pr, set)
	res.effective = !res.bypassed
	return res
}

// allRequested reports whether every login in set is currently a
// user-like review request. Team requests carry a Slug, not a
// Login, and never match a reviewer login; matching is
// case-insensitive (GitHub logins are).
func allRequested(pr github.PR, set []string) bool {
	requested := map[string]bool{}
	for _, req := range pr.ReviewRequests {
		if login := strings.TrimSpace(req.Login); login != "" {
			requested[strings.ToLower(login)] = true
		}
	}
	for _, login := range set {
		if !requested[strings.ToLower(login)] {
			return false
		}
	}
	return true
}

func maintainCRReviewers(persisted []string, pr github.PR) []string {
	set := map[string]string{} // lowercase login -> first-seen casing
	for _, login := range persisted {
		login = strings.TrimSpace(login)
		if login == "" {
			continue
		}
		key := strings.ToLower(login)
		if _, ok := set[key]; !ok {
			set[key] = login
		}
	}
	latest := latestReviewsByAuthor(pr)
	authors := make([]string, 0, len(latest))
	for key := range latest {
		authors = append(authors, key)
	}
	sort.Strings(authors)
	for _, key := range authors {
		rev := latest[key]
		switch rev.State {
		case "APPROVED":
			delete(set, key)
		case "CHANGES_REQUESTED":
			if pr.ReviewDecision == "CHANGES_REQUESTED" {
				if _, ok := set[key]; !ok {
					set[key] = rev.AuthorLogin
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for _, login := range set {
		out = append(out, login)
	}
	sortLogins(out)
	return out
}

// latestReviewsByAuthor folds LatestReviews to one review per
// author (login match is case-insensitive). The slice from the
// client is already latest-per-author; folding by SubmittedAt
// (later slice entry wins a tie) keeps hand-built inputs with
// duplicate authors deterministic too.
func latestReviewsByAuthor(pr github.PR) map[string]github.Review {
	latest := map[string]github.Review{}
	for _, rev := range pr.LatestReviews {
		login := strings.TrimSpace(rev.AuthorLogin)
		if login == "" {
			continue
		}
		rev.AuthorLogin = login
		key := strings.ToLower(login)
		if cur, ok := latest[key]; !ok || !rev.SubmittedAt.Before(cur.SubmittedAt) {
			latest[key] = rev
		}
	}
	return latest
}

func loginSet(logins []string) map[string]bool {
	set := make(map[string]bool, len(logins))
	for _, login := range logins {
		set[strings.ToLower(login)] = true
	}
	return set
}

func sortLogins(logins []string) {
	sort.Slice(logins, func(i, j int) bool {
		li, lj := strings.ToLower(logins[i]), strings.ToLower(logins[j])
		if li != lj {
			return li < lj
		}
		return logins[i] < logins[j]
	})
}
