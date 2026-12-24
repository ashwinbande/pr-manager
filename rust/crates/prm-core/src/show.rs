//! One PR in full: Go's `core.ShowPR`, serialized like `pr-manager pr show --json`.

use crate::derive::{Snapshot, changes_requested, check_category};
use crate::review::{self, ReviewState};
use crate::{
    ActionsView, Error, Freshness, HooksView, Inputs, Pr, Reminder, Time, VarsView, canonical_url,
    freshness, is_zero, parse_pr_url,
};
use chrono::{DateTime, Utc};
use serde::Serialize;
use std::path::Path;

#[derive(Debug, Serialize)]
pub struct ShowView {
    pub url: String,
    pub number: i64,
    pub title: String,
    pub repo: String,
    pub feature: String,
    pub status: String,
    pub snapshot_present: bool,
    pub stack: i64,
    pub stack_total: usize,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub self_reviewed_at: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team_asked_at: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub snoozed_until: Option<Time>,
    pub snoozed: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub waiting_since: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub reminder: Option<Reminder>,
    pub snapshot: Option<SnapshotDetail>,
    pub derivation: DerivationView,
    pub stack_neighbors: StackNeighbors,
    pub freshness: Freshness,
    /// Go `PRShowView.Vars`: present only when a global, feature or PR var exists.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub vars: Option<VarsView>,
    /// Go `PRShowView.Hooks`: present only when a global, feature or PR hook exists.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub hooks: Option<HooksView>,
    /// Go `PRShowView.Actions`: present only when the effective action set is non-empty.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub actions: Option<ActionsView>,
}

#[derive(Debug, Serialize)]
pub struct SnapshotDetail {
    pub number: i64,
    pub title: String,
    pub url: String,
    pub state: String,
    pub is_draft: bool,
    pub mergeable: String,
    pub review_decision: String,
    pub head_ref_oid: String,
    pub base_ref_oid: String,
    pub base_ref_name: String,
    pub head_ref_name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub created_at: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub updated_at: Option<Time>,
    pub additions: i64,
    pub deletions: i64,
    pub changed_files: i64,
    pub ci_category: String,
    pub failing_checks: Vec<String>,
    pub checks: Vec<CheckView>,
    pub latest_reviews: Vec<ReviewView>,
    pub review_requests: Vec<ReviewRequestView>,
    pub unresolved_count: i64,
}

#[derive(Debug, Serialize)]
pub struct CheckView {
    pub name: String,
    pub category: &'static str,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub conclusion: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub state: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<Time>,
}

#[derive(Debug, Serialize)]
pub struct ReviewView {
    pub author_login: String,
    pub state: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub submitted_at: Option<Time>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub commit_oid: String,
    pub changes_requested: bool,
}

#[derive(Debug, Serialize)]
pub struct ReviewRequestView {
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub login: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub slug: String,
}

#[derive(Debug, Serialize)]
pub struct DerivationView {
    pub status: String,
    pub ci_category: String,
    pub require_ci: bool,
    pub review_decision: String,
    pub approved: bool,
    pub effective_changes_requested: bool,
    pub changes_requested_bypassed: bool,
    pub cr_reviewers: Vec<String>,
    pub persisted_cr_reviewers: Vec<String>,
    pub ready: bool,
    pub conflicting: bool,
    pub stack_blocked: bool,
    #[serde(skip_serializing_if = "is_zero")]
    pub blocked_by: i64,
    pub blocking_prs: Vec<i64>,
    pub failing_checks: Vec<String>,
}

#[derive(Debug, Serialize)]
pub struct StackNeighbor {
    pub url: String,
    pub number: i64,
    pub title: String,
    pub repo: String,
    pub feature: String,
    pub stack: i64,
    pub status: String,
}

#[derive(Debug, Default, Serialize)]
pub struct StackNeighbors {
    pub lower: Option<StackNeighbor>,
    pub higher: Option<StackNeighbor>,
}

/// The full view of the one tracked PR at `pr_url`.
pub fn show(config_dir: &Path, pr_url: &str, now: DateTime<Utc>) -> Result<ShowView, Error> {
    resolve(config_dir, None, pr_url, now)
}

/// Like [`show`], for a caller that knows the feature: the same URL may be tracked in several.
pub fn show_in(
    config_dir: &Path,
    feature: &str,
    pr_url: &str,
    now: DateTime<Utc>,
) -> Result<ShowView, Error> {
    resolve(config_dir, Some(feature), pr_url, now)
}

fn resolve(
    config_dir: &Path,
    feature: Option<&str>,
    pr_url: &str,
    now: DateTime<Utc>,
) -> Result<ShowView, Error> {
    let inputs = Inputs::read(config_dir)?;
    let Some((_, _, canonical)) = parse_pr_url(pr_url) else {
        return Err(Error(format!("invalid PR URL {pr_url:?}")));
    };
    let all = inputs.prs(now);
    let tracked = inputs.tracking.features.iter().flat_map(|f| &f.prs);
    let matches: Vec<_> = all
        .iter()
        .zip(tracked)
        .filter(|(p, _)| feature.is_none_or(|f| f == p.feature))
        .filter(|(p, _)| parse_pr_url(&p.url).is_some_and(|u| u.2 == canonical))
        .collect();
    let (pr, tracked) = match matches[..] {
        [one] => one,
        [] => return Err(Error(format!("no tracked PR matches {pr_url:?}"))),
        _ => {
            let features: Vec<&str> = matches.iter().map(|m| m.0.feature.as_str()).collect();
            return Err(Error(format!(
                "PRREF {pr_url:?} is ambiguous; tracked in {}",
                features.join(", ")
            )));
        }
    };

    let entry = inputs.entry(&pr.url);
    let persisted = entry.map(|e| e.cr_reviewers.clone()).unwrap_or_default();
    let mut derivation = empty_derivation(pr, inputs.require_ci(&pr.repo), persisted);
    let snapshot = inputs
        .snapshot(&pr.url)
        .map(|s| snapshot_view(s, pr, &mut derivation));

    let mut group: Vec<&Pr> = all
        .iter()
        .filter(|p| p.feature == pr.feature && p.repo == pr.repo && p.stack > 0)
        .collect();
    group.sort_by_key(|p| p.stack);
    let neighbor = |p: &&Pr| StackNeighbor {
        url: p.url.clone(),
        number: p.number,
        title: p.title.clone(),
        repo: p.repo.clone(),
        feature: p.feature.clone(),
        stack: p.stack,
        status: p.status.clone(),
    };
    let mut stack_neighbors = StackNeighbors::default();
    if let Some(i) = group.iter().position(|p| p.url == pr.url) {
        stack_neighbors.lower = i.checked_sub(1).map(|i| neighbor(&group[i]));
        stack_neighbors.higher = group.get(i + 1).map(neighbor);
    }

    // The TUI (`show_in`) does not use these keys, so it skips the extra lookups.
    let (vars, hooks, actions) = match feature {
        None => scoped_views(config_dir, &pr.url)?,
        Some(_) => (None, None, None),
    };
    Ok(ShowView {
        vars,
        hooks,
        actions,
        url: pr.url.clone(),
        number: pr.number,
        title: pr.title.clone(),
        repo: pr.repo.clone(),
        feature: pr.feature.clone(),
        status: pr.status.clone(),
        snapshot_present: pr.snapshot_present,
        stack: pr.stack,
        stack_total: pr.stack_total,
        self_reviewed_at: tracked.self_reviewed_at,
        team_asked_at: tracked.team_asked_at,
        snoozed_until: tracked.snoozed_until,
        snoozed: pr.snoozed,
        waiting_since: entry.and_then(|e| e.waiting_since),
        reminder: tracked.reminder.clone(),
        snapshot,
        derivation,
        stack_neighbors,
        freshness: freshness(&inputs.state, &inputs.cfg, now),
    })
}

/// The error text when a URL has no review.yaml entry. Callers match on it.
pub const NOT_IN_REVIEW: &str = "is not in review.yaml";

/// The full view of one review request in review.yaml. Review PRs have no
/// feature, stack, reminder, vars, hooks or actions of their own.
pub fn review_show(config_dir: &Path, pr_url: &str, now: DateTime<Utc>) -> Result<ShowView, Error> {
    if parse_pr_url(pr_url).is_none() {
        return Err(Error(format!("invalid PR URL {pr_url:?}")));
    }
    let inputs = Inputs::read(config_dir)?;
    let canonical = canonical_url(pr_url);
    let state = ReviewState::load(config_dir).map_err(Error)?;
    let (url, entry) = state
        .prs
        .iter()
        .find(|(u, _)| canonical_url(u) == canonical)
        .ok_or_else(|| Error(format!("{pr_url:?} {NOT_IN_REVIEW}")))?;
    let snap = review::entry_snapshot(entry);
    let pr = review::review_row(&inputs, url, entry, snap.as_ref(), now);
    let mut derivation = empty_derivation(&pr, inputs.require_ci(&pr.repo), Vec::new());
    let snapshot = snap.map(|s| snapshot_view(s, &pr, &mut derivation));
    Ok(ShowView {
        url: pr.url.clone(),
        number: pr.number,
        title: pr.title.clone(),
        repo: pr.repo.clone(),
        feature: String::new(),
        status: pr.status.clone(),
        snapshot_present: pr.snapshot_present,
        stack: 0,
        stack_total: 0,
        self_reviewed_at: None,
        team_asked_at: None,
        snoozed_until: entry.snoozed_until,
        snoozed: pr.snoozed,
        waiting_since: None,
        reminder: None,
        snapshot,
        derivation,
        stack_neighbors: StackNeighbors::default(),
        freshness: freshness(&inputs.state, &inputs.cfg, now),
        vars: None,
        hooks: None,
        actions: None,
    })
}

/// The derivation of a PR before its snapshot is applied: every field empty.
fn empty_derivation(pr: &Pr, require_ci: bool, persisted: Vec<String>) -> DerivationView {
    DerivationView {
        status: pr.status.clone(),
        ci_category: "unknown".into(),
        require_ci,
        review_decision: String::new(),
        approved: false,
        effective_changes_requested: false,
        changes_requested_bypassed: false,
        cr_reviewers: Vec::new(),
        persisted_cr_reviewers: persisted,
        ready: false,
        conflicting: false,
        stack_blocked: false,
        blocked_by: 0,
        blocking_prs: Vec::new(),
        failing_checks: Vec::new(),
    }
}

/// The `pr show` snapshot block, and the snapshot-derived fields of `derivation`.
fn snapshot_view(s: Snapshot, pr: &Pr, derivation: &mut DerivationView) -> SnapshotDetail {
    let utc = |t: Option<Time>| t.filter(|t| !t.is_zero()).map(Time::utc_seconds);
    let cr = changes_requested(&s, &derivation.persisted_cr_reviewers);
    let mut failing: Vec<String> = s
        .checks
        .iter()
        .filter(|c| check_category(c) == "failed" && !c.name.trim().is_empty())
        .map(|c| c.name.clone())
        .collect();
    failing.sort();
    let approved = s.review_decision == "APPROVED";
    derivation.ci_category = pr.ci_category.clone();
    derivation.review_decision = s.review_decision.clone();
    derivation.approved = approved;
    derivation.effective_changes_requested = cr.effective;
    derivation.changes_requested_bypassed = cr.bypassed;
    derivation.cr_reviewers = cr.set;
    derivation.conflicting = s.mergeable == "CONFLICTING";
    derivation.ready = approved
        && matches!(pr.ci_category.as_str(), "green" | "none" | "no_ci")
        && !derivation.conflicting
        && s.unresolved_thread_count == 0
        && !pr.stack_blocked
        && !s.is_draft;
    derivation.stack_blocked = pr.stack_blocked;
    derivation.blocked_by = pr.blocked_by;
    derivation.blocking_prs = pr.blocking_prs.clone();
    derivation.failing_checks = failing.clone();
    SnapshotDetail {
        number: s.number,
        ci_category: pr.ci_category.clone(),
        failing_checks: failing,
        checks: s
            .checks
            .iter()
            .map(|c| CheckView {
                name: c.name.clone(),
                category: check_category(c),
                kind: c.kind.clone(),
                status: c.status.clone(),
                conclusion: c.conclusion.clone(),
                state: c.state.clone(),
                completed_at: utc(c.completed_at),
            })
            .collect(),
        latest_reviews: s
            .latest_reviews
            .iter()
            .map(|r| ReviewView {
                author_login: r.author_login.clone(),
                state: r.state.clone(),
                submitted_at: utc(r.submitted_at),
                commit_oid: r.commit_oid.clone(),
                changes_requested: r.state == "CHANGES_REQUESTED",
            })
            .collect(),
        review_requests: s
            .review_requests
            .iter()
            .map(|r| ReviewRequestView {
                kind: r.kind.clone(),
                login: r.login.clone(),
                slug: r.slug.clone(),
            })
            .collect(),
        created_at: utc(s.created_at),
        updated_at: utc(s.updated_at),
        title: s.title,
        url: s.url,
        state: s.state,
        is_draft: s.is_draft,
        mergeable: s.mergeable,
        review_decision: s.review_decision,
        head_ref_oid: s.head_ref_oid,
        base_ref_oid: s.base_ref_oid,
        base_ref_name: s.base_ref_name,
        head_ref_name: s.head_ref_name,
        additions: s.additions,
        deletions: s.deletions,
        changed_files: s.changed_files,
        unresolved_count: s.unresolved_thread_count,
    }
}

/// `vars`, `hooks` and `actions` of `pr show`, in that order.
type ScopedViews = (Option<VarsView>, Option<HooksView>, Option<ActionsView>);

/// The `vars`, `hooks` and `actions` keys of `pr show`, each kept only when it has entries.
fn scoped_views(config_dir: &Path, url: &str) -> Result<ScopedViews, Error> {
    let svc = crate::Service::new(config_dir.to_path_buf());
    let scope = crate::Scope::Pr(crate::PrRef {
        raw: url.to_string(),
        repo: String::new(),
    });
    let vars = svc.list_vars(&scope).map_err(|e| Error(e.to_string()))?;
    let has_vars = [&vars.global, &vars.feature_vars, &vars.pr_vars]
        .iter()
        .any(|m| m.as_ref().is_some_and(|m| !m.is_empty()));
    let hooks = svc.list_hooks(&scope).map_err(|e| Error(e.to_string()))?;
    let has_hooks = hooks.scopes.iter().any(|s| !s.events.is_empty());
    let actions = svc
        .list_actions(&scope, "pr")
        .map_err(|e| Error(e.to_string()))?;
    let has_actions = !actions.actions.is_empty();
    Ok((
        has_vars.then_some(vars),
        has_hooks.then_some(hooks),
        has_actions.then_some(actions),
    ))
}
