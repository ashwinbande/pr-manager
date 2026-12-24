//! Port of Go `events_dimensions.go`: one condition and one current value per
//! D17 event, in SPEC-HOOKS-V2 poll order. Reminder-due and the D17 rule live in
//! `reminder.rs` and `mod.rs`. Read the Go comments for the per-event rules.

use super::review::{
    approving_reviewers, commented_set, dismissed_set, gains_member, identity_diff,
    identity_name_part, key_time, latest_completed_at, latest_review_with_state, pending_ci_value,
    removed_request_identities, review_request_identities,
};
use super::{EventValue, Input, to_ts};
use crate::derive::{
    Derived, ci_rollup, current_cr_reviewers, failing_check_names, latest_reviews_by_author,
    pick_latest_review, review_identity, submitted,
};
use std::collections::BTreeMap;

/// One D17 event's poll result: whether its condition holds and the current
/// dimension value. The other fields are the event context, used only when it fires.
pub(super) struct Dim {
    pub name: &'static str,
    pub cond: bool,
    pub cur: String,
    /// `pr_added` only: an absent stored value fires instead of seeding silently.
    pub seed_exempt: bool,
    pub reviewer: String,
    pub blocked_by: i64,
    pub approvers: Vec<String>,
    pub cr_reviewers: Vec<String>,
    pub from_status: String,
    pub to_status: String,
}

fn dim(name: &'static str, cond: bool, cur: String, blocked_by: i64) -> Dim {
    Dim {
        name,
        cond,
        cur,
        seed_exempt: false,
        reviewer: String::new(),
        blocked_by,
        approvers: Vec::new(),
        cr_reviewers: Vec::new(),
        from_status: String::new(),
        to_status: String::new(),
    }
}

fn join(items: &[String]) -> String {
    items.join(",")
}

/// Go `eventDimensions`. `prior` is the stored state before this poll.
pub(super) fn dimensions(
    input: &Input,
    after: &Derived,
    before: Option<&Derived>,
    epoch: i64,
    prior: &BTreeMap<String, EventValue>,
    now: super::Ts,
) -> Vec<Dim> {
    let curr = &input.current;
    let prev = input.previous.as_ref();
    let blocked = after.blocked_by;
    let (prev_decision, prev_mergeable, prev_title, prev_base, prev_head) = match prev {
        Some(p) => (
            p.review_decision.as_str(),
            p.mergeable.as_str(),
            p.title.as_str(),
            p.base_ref_name.as_str(),
            p.head_ref_oid.as_str(),
        ),
        None => ("", "", "", "", ""),
    };
    let prev_count = prev.map_or(0, |p| p.unresolved_thread_count);
    let prev_is_draft = prev.is_some_and(|p| p.is_draft);
    let prev_failing = prev
        .map(|p| failing_check_names(&p.checks))
        .unwrap_or_default();
    let prev_ci = match prev {
        Some(p) => ci_rollup(p, input.require_ci, now),
        None => ci_rollup(&Default::default(), input.require_ci, now),
    };
    let is_open = curr.state == "OPEN";

    // review_approved
    let approvers = approving_reviewers(curr);
    let approved_rev = latest_review_with_state(curr, "APPROVED");
    let approved_cur = if curr.review_decision == "APPROVED" {
        let at = approved_rev.as_ref().and_then(submitted);
        format!("{}:{}", join(&approvers), key_time(at))
    } else {
        String::new()
    };
    let mut approved = dim(
        "review_approved",
        prev_decision != "APPROVED" && curr.review_decision == "APPROVED",
        approved_cur,
        blocked,
    );
    approved.reviewer = approved_rev.map(|r| r.author_login).unwrap_or_default();
    approved.approvers = approvers.clone();

    // review_changes_requested: fires for a latest CR review that is new this poll.
    let mut cr = dim("review_changes_requested", false, String::new(), blocked);
    if let Some(rev) = latest_review_with_state(curr, "CHANGES_REQUESTED") {
        cr.cur = format!(
            "{}:{}:{}",
            rev.author_login,
            key_time(submitted(&rev)),
            rev.commit_oid
        );
        cr.reviewer = rev.author_login.clone();
        let is_new = match prev {
            Some(p) => match latest_reviews_by_author(p).get(&review_identity(&rev)) {
                Some(pr) => {
                    !(pr.state == "CHANGES_REQUESTED"
                        && submitted(pr) == submitted(&rev)
                        && pr.commit_oid == rev.commit_oid)
                }
                None => true,
            },
            None => true,
        };
        cr.cond = is_new;
        if is_new {
            cr.cr_reviewers = current_cr_reviewers(curr);
        }
    }

    // pr_merged / pr_closed
    let terminal = |state: &str| if curr.state == state { "terminal" } else { "" };
    let merged = dim(
        "pr_merged",
        prev.is_some_and(|p| curr.state == "MERGED" && p.state != "MERGED"),
        terminal("MERGED").to_string(),
        blocked,
    );
    let closed = dim(
        "pr_closed",
        prev.is_some_and(|p| curr.state == "CLOSED" && p.state != "CLOSED"),
        terminal("CLOSED").to_string(),
        blocked,
    );

    // ready_to_merge
    // Time alone can end the no-CI grace period, so prefer the status stored at the last
    // poll over one re-derived with this poll's clock.
    let before_status = prior
        .get("status_changed")
        .map(|v| v.observed.as_str())
        .unwrap_or_else(|| before.map_or("", |b| b.status));
    let ready_cur = if after.status == "ready_to_merge" {
        curr.head_ref_oid.clone()
    } else {
        String::new()
    };

    // stack_unblocked: the blocker that was just removed is the dedup key.
    let stack_cond = before.is_some_and(|b| b.stack_blocked() && !after.stack_blocked()) && is_open;
    let mut stack_blocked_by = blocked;
    let mut stack_cur = String::new();
    if stack_cond {
        let b = before.expect("stack_cond implies before");
        let removed = if b.lowest_position_blocker != 0 {
            b.lowest_position_blocker
        } else {
            b.blocked_by
        };
        stack_cur = format!("{}:{removed}", curr.head_ref_oid);
        stack_blocked_by = removed;
    }

    // ci_passed / ci_failed / ci_pending
    let ci_passed_cur = if after.ci == "green" {
        format!(
            "{}:{}",
            curr.head_ref_oid,
            key_time(latest_completed_at(&curr.checks))
        )
    } else {
        String::new()
    };
    let (mut ci_failed_cur, mut ci_failed_cond) = (String::new(), false);
    if after.ci == "failed" {
        ci_failed_cur = format!("{}:{}", curr.head_ref_oid, join(&after.failing_checks));
        let fresh = match prev {
            None => true,
            Some(p) => p.head_ref_oid != curr.head_ref_oid || prev_ci != "failed",
        };
        ci_failed_cond = fresh || gains_member(&after.failing_checks, &prev_failing);
    }
    let ci_pending_cur = if after.ci == "ci_pending" {
        pending_ci_value(curr)
    } else {
        String::new()
    };

    let conflict_cur = if curr.mergeable == "CONFLICTING" {
        format!("{}:{}", curr.head_ref_oid, curr.base_ref_oid)
    } else {
        String::new()
    };

    // conflict_resolved keeps its stored value across UNKNOWN polls (MED-3).
    let stored_conflict = prior
        .get("conflict_resolved")
        .map(|v| v.observed.clone())
        .unwrap_or_default();
    let conflict_resolved_cur = match curr.mergeable.as_str() {
        "MERGEABLE" => format!("{}:{}", curr.head_ref_oid, curr.base_ref_oid),
        "CONFLICTING" => "conflicting".to_string(),
        _ => stored_conflict.clone(),
    };
    let conflict_resolved_cond = prev.is_some()
        && curr.mergeable == "MERGEABLE"
        && (prev_mergeable == "CONFLICTING" || stored_conflict == "conflicting");

    // B4 always-value and sentinel curs
    let pr_added_cur = if is_open {
        if input.url.is_empty() {
            curr.url.clone()
        } else {
            input.url.clone()
        }
    } else {
        String::new()
    };
    let draft_cur = if curr.is_draft { "true" } else { "" }.to_string();
    let ready_for_review_cur = if !curr.is_draft && is_open {
        "true"
    } else {
        ""
    }
    .to_string();
    let new_commits_cur = if is_open && !curr.head_ref_oid.is_empty() {
        curr.head_ref_oid.clone()
    } else {
        String::new()
    };
    let became_blocker = if after.lowest_position_blocker != 0 {
        after.lowest_position_blocker
    } else {
        after.blocked_by
    };
    let became_cond = before.is_some_and(|b| b.blocked_by == 0) && after.blocked_by != 0 && is_open;
    let became_cur = if is_open && after.blocked_by != 0 {
        format!("{}:{became_blocker}", curr.head_ref_oid)
    } else {
        String::new()
    };
    let became_blocked_by = if became_cond { became_blocker } else { blocked };

    // B5 review activity
    let (commented_members, commented_by) = commented_set(curr);
    let mut commented_reviewer = String::new();
    let mut commented_cond = false;
    if let Some(p) = prev {
        let (prev_members, _) = commented_set(p);
        if gains_member(&commented_members, &prev_members) {
            commented_cond = true;
            let gained: Vec<_> = commented_members
                .iter()
                .filter(|m| !prev_members.contains(m))
                .filter_map(|m| commented_by.get(m).cloned())
                .collect();
            commented_reviewer = pick_latest_review(&gained)
                .map(|r| r.author_login)
                .unwrap_or_default();
        }
    }
    let (dismissed_members, dismissed_by) = dismissed_set(curr, prev);
    let stored_dismissed: Vec<String> = prior
        .get("review_dismissed")
        .map(|v| {
            v.observed
                .split(',')
                .map(str::trim)
                .filter(|m| !m.is_empty())
                .map(String::from)
                .collect()
        })
        .unwrap_or_default();
    let dismissed_cond = prev.is_some() && gains_member(&dismissed_members, &stored_dismissed);
    let mut dismissed_reviewer = String::new();
    if dismissed_cond {
        let gained: Vec<_> = dismissed_members
            .iter()
            .filter(|m| !stored_dismissed.contains(m))
            .filter_map(|m| dismissed_by.get(m).cloned())
            .collect();
        dismissed_reviewer = pick_latest_review(&gained)
            .map(|r| r.author_login)
            .unwrap_or_default();
    }
    let requested_curr = review_request_identities(&curr.review_requests);
    let (requested_cond, requested_reviewer) = match prev {
        Some(p) => {
            let gained = identity_diff(
                &requested_curr,
                &review_request_identities(&p.review_requests),
            );
            match gained.first() {
                Some(first) => (true, identity_name_part(first).to_string()),
                None => (false, String::new()),
            }
        }
        None => (false, String::new()),
    };
    let removed = match prev {
        Some(p) => {
            removed_request_identities(&p.review_requests, curr, input.last_poll_at.and_then(to_ts))
        }
        None => Vec::new(),
    };
    let removed_reviewer = removed
        .first()
        .map(|id| identity_name_part(id).to_string())
        .unwrap_or_default();
    let threads_resolved_cond =
        prev.is_some() && prev_count > 0 && curr.unresolved_thread_count == 0;
    let count_cur = format!(
        "{}:{}:{epoch}",
        curr.head_ref_oid, curr.unresolved_thread_count
    );
    let ci_pending_cond = prev.is_some() && after.ci == "ci_pending" && prev_ci != "ci_pending";

    // B6 manual flags and status: compare against the stored Observed values.
    let flag_cur = |ts: Option<crate::Time>| {
        ts.and_then(to_ts)
            .map(|t| key_time(Some(t)))
            .unwrap_or_default()
    };
    let self_cur = flag_cur(input.tracked.self_reviewed_at);
    let team_cur = flag_cur(input.tracked.team_asked_at);
    let self_stored = prior.get("self_reviewed");
    let team_stored = prior.get("team_asked");
    let self_cond = self_stored.is_some_and(|v| self_cur != v.observed);
    let team_cond = team_stored.is_some_and(|v| team_cur != v.observed);
    let status_stored = prior.get("status_changed");
    let status_prev = status_stored
        .map(|v| v.observed.clone())
        .unwrap_or_default();
    let status_cond = status_stored.is_some() && after.status != status_prev;

    let mut pr_added = dim(
        "pr_added",
        prev.is_none() && !input.baseline && !input.unarchiving && is_open,
        pr_added_cur,
        blocked,
    );
    pr_added.seed_exempt = true;

    let mut review_commented = dim(
        "review_commented",
        commented_cond,
        join(&commented_members),
        blocked,
    );
    review_commented.reviewer = commented_reviewer;
    let mut review_dismissed = dim(
        "review_dismissed",
        dismissed_cond,
        join(&dismissed_members),
        blocked,
    );
    review_dismissed.reviewer = dismissed_reviewer;
    let mut reviewer_requested = dim(
        "reviewer_requested",
        requested_cond,
        join(&requested_curr),
        blocked,
    );
    reviewer_requested.reviewer = requested_reviewer;
    let mut reviewer_removed = dim(
        "reviewer_removed",
        !removed.is_empty(),
        join(&removed),
        blocked,
    );
    reviewer_removed.reviewer = removed_reviewer;

    let stack_unblocked = dim("stack_unblocked", stack_cond, stack_cur, stack_blocked_by);
    let became = dim(
        "became_stack_blocked",
        became_cond,
        became_cur,
        became_blocked_by,
    );

    let mut status = dim(
        "status_changed",
        status_cond,
        after.status.to_string(),
        blocked,
    );
    status.from_status = status_prev;
    status.to_status = after.status.to_string();

    vec![
        pr_added,
        merged,
        closed,
        dim(
            "draft_entered",
            prev.is_some() && !prev_is_draft && curr.is_draft,
            draft_cur,
            blocked,
        ),
        dim(
            "ready_for_review",
            prev.is_some() && prev_is_draft && !curr.is_draft && is_open,
            ready_for_review_cur,
            blocked,
        ),
        dim(
            "new_commits",
            prev.is_some()
                && is_open
                && !curr.head_ref_oid.is_empty()
                && curr.head_ref_oid != prev_head,
            new_commits_cur,
            blocked,
        ),
        dim(
            "pr_conflicted",
            curr.mergeable == "CONFLICTING" && prev_mergeable != "CONFLICTING",
            conflict_cur,
            blocked,
        ),
        dim(
            "conflict_resolved",
            conflict_resolved_cond,
            conflict_resolved_cur,
            blocked,
        ),
        dim("ci_failed", ci_failed_cond, ci_failed_cur, blocked),
        dim("ci_pending", ci_pending_cond, ci_pending_cur, blocked),
        dim(
            "ci_passed",
            after.ci == "green" && prev_ci != "green",
            ci_passed_cur,
            blocked,
        ),
        approved,
        cr,
        review_commented,
        review_dismissed,
        reviewer_requested,
        reviewer_removed,
        dim(
            "new_unresolved_comment",
            curr.unresolved_thread_count > prev_count,
            count_cur.clone(),
            blocked,
        ),
        dim(
            "threads_resolved",
            threads_resolved_cond,
            count_cur,
            blocked,
        ),
        became,
        stack_unblocked,
        dim(
            "ready_to_merge",
            before_status != "ready_to_merge" && after.status == "ready_to_merge",
            ready_cur,
            blocked,
        ),
        dim(
            "title_changed",
            prev.is_some() && prev_title != curr.title,
            curr.title.clone(),
            blocked,
        ),
        dim(
            "base_retargeted",
            prev.is_some() && prev_base != curr.base_ref_name,
            curr.base_ref_name.clone(),
            blocked,
        ),
        dim("self_reviewed", self_cond, self_cur, blocked),
        dim("team_asked", team_cond, team_cur, blocked),
        status,
    ]
}
