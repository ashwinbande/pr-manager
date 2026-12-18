package engine

import (
	"sort"
	"strings"

	"pr-manager/internal/github"
)

// Reviewer identity and latest-review selection (SPEC-HOOKS-V2
// section 5.2 preamble, ticket B3).
//
// Identity normalization: identity = kind + ":" + login-or-slug,
// kind/login/slug lowercased (GitHub logins are case-insensitive;
// User "alice" is a different reviewer from Team "alice"). Sets of
// identities are sorted by identity string (sortedIdentities).
//
// Latest-review selection is deterministic: order candidates by
// submittedAt descending (a missing/zero submittedAt sorts last, so
// a pending review never outranks a submitted one), then identity
// ascending, then state order APPROVED < CHANGES_REQUESTED <
// COMMENTED < DISMISSED < PENDING (earlier wins). pickLatestReview
// is the one helper behind per-author folding, latest-in-state
// selection, and {{reviewer}} derivation.

// ReviewerIdentity returns the normalised identity for one reviewer:
// lower(kind) + ":" + lower(login-or-slug). An empty kind defaults
// to "user" — review authors from snapshots recorded before
// AuthorKind existed (and canned fixtures without author
// __typename) carry no kind, and those authors are overwhelmingly
// users.
func ReviewerIdentity(kind, loginOrSlug string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = "user"
	}
	return kind + ":" + strings.ToLower(strings.TrimSpace(loginOrSlug))
}

// reviewIdentity is the identity of a review's author. The kind
// comes from the author's GraphQL __typename (Review.AuthorKind)
// when fetched, else the "user" default in ReviewerIdentity.
func reviewIdentity(rev github.Review) string {
	return ReviewerIdentity(rev.AuthorKind, rev.AuthorLogin)
}

// requestIdentity is the identity of one reviewRequests entry: the
// preserved union kind plus its login (User/Bot/Mannequin) or slug
// (Team/EnterpriseTeam), whichever the entry carries.
func requestIdentity(req github.ReviewRequest) string {
	name := strings.TrimSpace(req.Login)
	if name == "" {
		name = strings.TrimSpace(req.Slug)
	}
	return ReviewerIdentity(req.Kind, name)
}

// reviewRequestIdentities returns the sorted, deduplicated identity
// set of a reviewRequests list. Entries with neither login nor slug
// carry no identity and are skipped. B5's reviewer_requested /
// reviewer_removed values are built from this set.
func reviewRequestIdentities(requests []github.ReviewRequest) []string {
	ids := []string{}
	for _, req := range requests {
		name := strings.TrimSpace(req.Login)
		if name == "" {
			name = strings.TrimSpace(req.Slug)
		}
		if name == "" {
			continue
		}
		ids = append(ids, requestIdentity(req))
	}
	return sortedIdentities(ids)
}

// sortedIdentities deduplicates and sorts identity strings. Empty
// entries (after trimming) are dropped. The result is non-nil.
func sortedIdentities(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := []string{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// reviewStateRank is the SPEC-HOOKS-V2 section 5.2 state order:
// APPROVED < CHANGES_REQUESTED < COMMENTED < DISMISSED < PENDING
// (earlier wins a tie). Unknown states rank after PENDING.
func reviewStateRank(state string) int {
	switch state {
	case "APPROVED":
		return 0
	case "CHANGES_REQUESTED":
		return 1
	case "COMMENTED":
		return 2
	case "DISMISSED":
		return 3
	case "PENDING":
		return 4
	default:
		return 5
	}
}

// reviewRanksBefore reports whether review a ranks ahead of review
// b under the section 5.2 order (see the file comment).
func reviewRanksBefore(a, b github.Review) bool {
	aZero := a.SubmittedAt.IsZero()
	bZero := b.SubmittedAt.IsZero()
	if aZero != bZero {
		return !aZero // zero submittedAt sorts last
	}
	if !a.SubmittedAt.Equal(b.SubmittedAt) {
		return a.SubmittedAt.After(b.SubmittedAt)
	}
	if ia, ib := reviewIdentity(a), reviewIdentity(b); ia != ib {
		return ia < ib
	}
	return reviewStateRank(a.State) < reviewStateRank(b.State)
}

// pickLatestReview returns the winning review under the section
// 5.2 order. Reviews with no author login carry no identity and
// are skipped; if none remain, ok is false.
func pickLatestReview(reviews []github.Review) (github.Review, bool) {
	var best github.Review
	found := false
	for _, rev := range reviews {
		rev.AuthorLogin = strings.TrimSpace(rev.AuthorLogin)
		if rev.AuthorLogin == "" {
			continue
		}
		if !found || reviewRanksBefore(rev, best) {
			best, found = rev, true
		}
	}
	return best, found
}
