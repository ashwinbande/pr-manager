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
// carry no reviewer identity and are skipped. The persisted
// cr_reviewers format is plain logins, so authors fold by lowercased
// login here (identity kinds still break the per-author selection
// tie-break inside latestReviewsByAuthor).
func CurrentCRReviewers(pr github.PR) []string {
	latest := latestReviewsByAuthor(pr)
	out := []string{}
	seen := map[string]bool{}
	for _, id := range sortedReviewIdentities(latest) {
		rev := latest[id]
		if rev.State != "CHANGES_REQUESTED" {
			continue
		}
		if key := strings.ToLower(rev.AuthorLogin); !seen[key] {
			seen[key] = true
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
	for _, id := range sortedReviewIdentities(latest) {
		rev := latest[id]
		// The persisted set is keyed by lowercased login (its stored
		// format), whatever kind the review author's identity has.
		key := strings.ToLower(rev.AuthorLogin)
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
// author identity (kind:lower(login); see reviewIdentity). The
// slice from the client is already latest-per-author; folding
// duplicate authors through pickLatestReview keeps hand-built
// inputs deterministic (submittedAt desc, identity asc, zero
// last, then state order) instead of slice-order dependent. A
// User and a Bot sharing a login are distinct authors under this
// key; the login-keyed persisted CR set folds them back together
// in its callers.
func latestReviewsByAuthor(pr github.PR) map[string]github.Review {
	groups := map[string][]github.Review{}
	for _, rev := range pr.LatestReviews {
		login := strings.TrimSpace(rev.AuthorLogin)
		if login == "" {
			continue
		}
		rev.AuthorLogin = login
		key := reviewIdentity(rev)
		groups[key] = append(groups[key], rev)
	}
	latest := make(map[string]github.Review, len(groups))
	for key, revs := range groups {
		if best, ok := pickLatestReview(revs); ok {
			latest[key] = best
		}
	}
	return latest
}

// sortedReviewIdentities returns the keys of a
// latestReviewsByAuthor map in ascending identity order, so
// callers folding over the map iterate deterministically.
func sortedReviewIdentities(latest map[string]github.Review) []string {
	ids := make([]string, 0, len(latest))
	for id := range latest {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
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
