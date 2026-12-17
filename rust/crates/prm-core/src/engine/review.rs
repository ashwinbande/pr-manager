//! Port of Go `events_review_helpers.go` and the identity helpers in `review_identity.go`.

use super::Ts;
use crate::derive::{
    check_category, latest_reviews_by_author, pick_latest_review, reviewer_identity, submitted,
};
use crate::{Check, PullRequest, Review, ReviewRequest};
use std::collections::{BTreeMap, BTreeSet};

/// Go `formatKeyTime`: UTC RFC 3339 with nanoseconds, or "" when unset.
pub(super) fn key_time(t: Option<Ts>) -> String {
    t.map(|t| crate::rfc3339_nano(&t)).unwrap_or_default()
}

/// Go `sortedIdentities`: trimmed, non-empty, unique, sorted.
pub(super) fn sorted_identities(ids: impl IntoIterator<Item = String>) -> Vec<String> {
    let set: BTreeSet<String> = ids
        .into_iter()
        .map(|id| id.trim().to_string())
        .filter(|id| !id.is_empty())
        .collect();
    set.into_iter().collect()
}

pub(super) fn approving_reviewers(pr: &PullRequest) -> Vec<String> {
    sorted_identities(
        latest_reviews_by_author(pr)
            .values()
            .filter(|r| r.state == "APPROVED")
            .map(|r| r.author_login.to_lowercase()),
    )
}

pub(super) fn latest_review_with_state(pr: &PullRequest, state: &str) -> Option<Review> {
    let candidates: Vec<Review> = latest_reviews_by_author(pr)
        .into_values()
        .filter(|r| r.state == state)
        .collect();
    pick_latest_review(&candidates)
}

/// Go `latestCompletedAt`: the newest completion time, or `None`.
pub(super) fn latest_completed_at(checks: &[Check]) -> Option<Ts> {
    checks
        .iter()
        .filter_map(|c| c.completed_at)
        .filter(|t| !t.is_zero())
        .map(|t| t.0.with_timezone(&chrono::Utc))
        .max()
}

/// Go `commentedSet`: `identity:submittedAt` members for COMMENTED reviews.
pub(super) fn commented_set(pr: &PullRequest) -> (Vec<String>, BTreeMap<String, Review>) {
    let mut by_member = BTreeMap::new();
    let mut members = Vec::new();
    for (id, rev) in latest_reviews_by_author(pr) {
        if rev.state != "COMMENTED" {
            continue;
        }
        let member = format!("{id}:{}", key_time(submitted(&rev)));
        members.push(member.clone());
        by_member.insert(member, rev);
    }
    (sorted_identities(members), by_member)
}

/// Go `dismissedSet`: previous APPROVED / CHANGES_REQUESTED reviews that are
/// now gone or DISMISSED. Members carry the previous review's time.
pub(super) fn dismissed_set(
    curr: &PullRequest,
    previous: Option<&PullRequest>,
) -> (Vec<String>, BTreeMap<String, Review>) {
    let Some(prev) = previous else {
        return (Vec::new(), BTreeMap::new());
    };
    let curr_latest = latest_reviews_by_author(curr);
    let mut by_member = BTreeMap::new();
    let mut members = Vec::new();
    for (id, prev_rev) in latest_reviews_by_author(prev) {
        if prev_rev.state != "APPROVED" && prev_rev.state != "CHANGES_REQUESTED" {
            continue;
        }
        if curr_latest.get(&id).is_some_and(|c| c.state != "DISMISSED") {
            continue;
        }
        let member = format!("{id}:{}", key_time(submitted(&prev_rev)));
        members.push(member.clone());
        by_member.insert(member, prev_rev);
    }
    (sorted_identities(members), by_member)
}

/// Go `identityNamePart`: the text after the first `:`.
pub(super) fn identity_name_part(identity: &str) -> &str {
    identity.split_once(':').map_or(identity, |(_, name)| name)
}

/// Go `identityDiff`: members of `current` that `previous` lacks.
pub(super) fn identity_diff(current: &[String], previous: &[String]) -> Vec<String> {
    let prev: BTreeSet<&String> = previous.iter().collect();
    sorted_identities(current.iter().filter(|id| !prev.contains(id)).cloned())
}

/// Go `reviewRequestIdentities`: `kind:login` (or slug) for each request.
pub(super) fn review_request_identities(requests: &[ReviewRequest]) -> Vec<String> {
    sorted_identities(requests.iter().filter_map(|req| {
        let name = match req.login.trim() {
            "" => req.slug.trim(),
            login => login,
        };
        (!name.is_empty()).then(|| reviewer_identity(&req.kind, name))
    }))
}

/// Go `removedRequestIdentities`: requested before, not now, and no review
/// from that login after the last poll (a review means "not removed").
pub(super) fn removed_request_identities(
    previous: &[ReviewRequest],
    curr: &PullRequest,
    last_poll_at: Option<Ts>,
) -> Vec<String> {
    let curr_ids = review_request_identities(&curr.review_requests);
    let removed = identity_diff(&review_request_identities(previous), &curr_ids);
    sorted_identities(removed.into_iter().filter(|id| {
        let login = identity_name_part(id).to_lowercase();
        !curr.latest_reviews.iter().any(|r| {
            r.author_login.trim().to_lowercase() == login
                && submitted(r).is_some_and(|s| last_poll_at.is_none_or(|t| s > t))
        })
    }))
}

/// Go `pendingCIValue`: head plus the newest pending start (or completion) time.
pub(super) fn pending_ci_value(pr: &PullRequest) -> String {
    let latest_started = pr
        .checks
        .iter()
        .filter(|c| check_category(c) == "pending")
        .filter_map(|c| c.started_at)
        .filter(|t| !t.is_zero())
        .map(|t| t.0.with_timezone(&chrono::Utc))
        .max();
    let ts = latest_started.or_else(|| latest_completed_at(&pr.checks));
    format!("{}:{}", pr.head_ref_oid, key_time(ts))
}

/// Go `gainsMember`: true when `current` has a name `previous` lacks.
pub(super) fn gains_member(current: &[String], previous: &[String]) -> bool {
    let prev: BTreeSet<&String> = previous.iter().collect();
    current.iter().any(|n| !prev.contains(n))
}

/// Go `pendingReviewerNames`: login (or slug) of each pending request, unsorted.
pub(super) fn pending_reviewer_names(requests: &[ReviewRequest]) -> Vec<String> {
    requests
        .iter()
        .filter_map(|req| {
            let name = match req.login.trim() {
                "" => req.slug.trim(),
                login => login,
            };
            (!name.is_empty()).then(|| name.to_string())
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn identity_name_part_splits_on_first_colon() {
        assert_eq!(identity_name_part("user:alice"), "alice");
        assert_eq!(identity_name_part("team:org:core"), "org:core");
        assert_eq!(identity_name_part("bare"), "bare");
    }

    #[test]
    fn sorted_identities_trims_dedupes_and_sorts() {
        let out = sorted_identities(["  b ", "a", "a", "", " "].map(String::from));
        assert_eq!(out, ["a", "b"]);
    }

    #[test]
    fn gains_member_detects_new_names_only() {
        let prev = vec!["a".to_string()];
        assert!(gains_member(&["a".into(), "b".into()], &prev));
        assert!(!gains_member(&["a".into()], &prev));
        assert!(!gains_member(&[], &prev));
    }
}
