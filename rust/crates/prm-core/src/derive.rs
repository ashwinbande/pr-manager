//! Port of Go `internal/engine`: CI rollup, changes-requested, stack blocking, status.

use crate::{Time, TrackedPr, nullable};
use chrono::{DateTime, Datelike, Utc};
use serde::{Deserialize, Serialize, Serializer};
use std::collections::{BTreeMap, HashSet};

/// yaml.v3 reads an unquoted number or bool into a string field.
fn scalar_string<'de, D: serde::Deserializer<'de>>(d: D) -> Result<String, D::Error> {
    use serde_norway::Value;
    match Value::deserialize(d)? {
        Value::Null => Ok(String::new()),
        Value::String(s) => Ok(s),
        Value::Number(n) => Ok(n.to_string()),
        Value::Bool(b) => Ok(b.to_string()),
        _ => Err(serde::de::Error::custom("expected a scalar")),
    }
}

/// Go writes an unset `time.Time` as the zero time.
fn time_or_zero<S: Serializer>(t: &Option<Time>, s: S) -> Result<S::Ok, S::Error> {
    match t {
        Some(t) => t.serialize(s),
        None => s.serialize_str("0001-01-01T00:00:00Z"),
    }
}

fn no_time(t: &Option<Time>) -> bool {
    t.is_none_or(Time::is_zero)
}

/// One pull request as fetched from GitHub and as stored under `snapshot:` in
/// state.yaml. Keys and their order are Go's `github.PR`.
#[derive(Debug, Default, Clone, Deserialize, Serialize)]
#[serde(default, rename_all = "camelCase")]
pub struct PullRequest {
    #[serde(deserialize_with = "nullable")]
    pub number: i64,
    #[serde(deserialize_with = "scalar_string")]
    pub title: String,
    #[serde(deserialize_with = "nullable")]
    pub url: String,
    #[serde(
        deserialize_with = "nullable",
        skip_serializing_if = "String::is_empty"
    )]
    pub author_login: String,
    #[serde(deserialize_with = "nullable")]
    pub state: String,
    #[serde(deserialize_with = "nullable")]
    pub is_draft: bool,
    #[serde(deserialize_with = "nullable")]
    pub mergeable: String,
    #[serde(deserialize_with = "nullable")]
    pub review_decision: String,
    #[serde(deserialize_with = "nullable")]
    pub head_ref_oid: String,
    #[serde(deserialize_with = "nullable")]
    pub base_ref_oid: String,
    #[serde(deserialize_with = "nullable")]
    pub base_ref_name: String,
    #[serde(deserialize_with = "nullable")]
    pub head_ref_name: String,
    #[serde(serialize_with = "time_or_zero")]
    pub updated_at: Option<Time>,
    #[serde(skip_serializing_if = "no_time")]
    pub created_at: Option<Time>,
    #[serde(skip_serializing_if = "no_time")]
    pub head_committed_at: Option<Time>,
    #[serde(deserialize_with = "nullable")]
    pub additions: i64,
    #[serde(deserialize_with = "nullable")]
    pub deletions: i64,
    #[serde(deserialize_with = "nullable")]
    pub changed_files: i64,
    #[serde(deserialize_with = "nullable")]
    pub checks: Vec<Check>,
    #[serde(deserialize_with = "nullable")]
    pub latest_reviews: Vec<Review>,
    #[serde(deserialize_with = "nullable")]
    pub review_requests: Vec<ReviewRequest>,
    #[serde(deserialize_with = "nullable")]
    pub unresolved_thread_count: i64,
    /// Unresolved threads whose last comment is not by the PR author. Absent
    /// in snapshots written by the Go daemon.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub awaiting_reply_count: Option<i64>,
}

pub(crate) use PullRequest as Snapshot;

#[derive(Debug, Default, Clone, Deserialize, Serialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Check {
    #[serde(deserialize_with = "scalar_string")]
    pub name: String,
    #[serde(deserialize_with = "nullable")]
    pub kind: String,
    #[serde(deserialize_with = "nullable")]
    pub status: String,
    #[serde(deserialize_with = "nullable")]
    pub conclusion: String,
    #[serde(deserialize_with = "nullable")]
    pub state: String,
    #[serde(serialize_with = "time_or_zero")]
    pub completed_at: Option<Time>,
    #[serde(skip_serializing_if = "no_time")]
    pub started_at: Option<Time>,
}

#[derive(Debug, Default, Clone, Deserialize, Serialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Review {
    #[serde(deserialize_with = "nullable")]
    pub author_login: String,
    #[serde(
        deserialize_with = "nullable",
        skip_serializing_if = "String::is_empty"
    )]
    pub author_kind: String,
    #[serde(deserialize_with = "nullable")]
    pub state: String,
    #[serde(serialize_with = "time_or_zero")]
    pub submitted_at: Option<Time>,
    #[serde(deserialize_with = "nullable")]
    pub commit_oid: String,
}

#[derive(Debug, Default, Clone, Deserialize, Serialize)]
#[serde(default)]
pub struct ReviewRequest {
    #[serde(deserialize_with = "nullable")]
    pub kind: String,
    #[serde(deserialize_with = "nullable")]
    pub login: String,
    #[serde(deserialize_with = "nullable")]
    pub slug: String,
}

#[derive(Clone, Debug)]
pub struct Sibling {
    pub number: i64,
    pub position: i64,
    pub open: bool,
}

pub(crate) struct Derived {
    pub status: &'static str,
    pub ci: &'static str,
    pub changes_requested: bool,
    /// Blocking PR numbers, ascending; empty means not stack-blocked.
    pub blocking: Vec<i64>,
    /// Lowest blocking PR number, 0 if none (Go `BlockedBy`).
    pub blocked_by: i64,
    /// Blocking sibling closest to the base, 0 if none (Go `LowestPositionBlocker`).
    pub lowest_position_blocker: i64,
    pub approved: bool,
    /// Persisted CR set after maintenance, sorted (Go `UpdatedCRReviewers`).
    pub updated_cr_reviewers: Vec<String>,
    /// Failed check names, sorted (Go `FailingChecks`).
    pub failing_checks: Vec<String>,
    /// Go `isReady` (row 8): approved, CI green or none, no conflict, no open
    /// threads, not stack-blocked, not a draft.
    pub ready: bool,
}

impl Derived {
    /// Go `StackBlocked`.
    pub(crate) fn stack_blocked(&self) -> bool {
        !self.blocking.is_empty()
    }
}

pub(crate) fn check_category(c: &Check) -> &'static str {
    let status_context = match c.kind.as_str() {
        "" => !c.state.is_empty() && c.status.is_empty() && c.conclusion.is_empty(),
        "StatusContext" => true,
        "CheckRun" => false,
        _ => return "pending",
    };
    if status_context {
        match c.state.as_str() {
            "SUCCESS" => "green",
            "FAILURE" | "ERROR" => "failed",
            _ => "pending",
        }
    } else {
        match c.conclusion.as_str() {
            "FAILURE" | "TIMED_OUT" | "CANCELLED" | "STARTUP_FAILURE" | "STALE" => "failed",
            "SUCCESS" | "SKIPPED" | "NEUTRAL" if c.status == "COMPLETED" => "green",
            _ => "pending",
        }
    }
}

/// How long after a new head (or a new PR) zero checks still read as "not started yet".
const CI_START_GRACE_MINUTES: i64 = 10;

pub(crate) fn ci_rollup(pr: &Snapshot, require_ci: bool, now: DateTime<Utc>) -> &'static str {
    if pr.checks.is_empty() {
        // The later of the two: a PR can be opened long after its head commit.
        // Not `updatedAt`: every comment and approval moves it.
        let since = [pr.head_committed_at, pr.created_at]
            .into_iter()
            .flatten()
            .map(|t| t.0)
            .filter(|t| t.year() > 1)
            .max();
        return match since {
            _ if !require_ci => "none",
            Some(t) if now.signed_duration_since(t).num_minutes() >= CI_START_GRACE_MINUTES => {
                "no_ci"
            }
            _ => "ci_pending",
        };
    }
    let cats: Vec<_> = pr.checks.iter().map(check_category).collect();
    if cats.contains(&"failed") {
        "failed"
    } else if cats.contains(&"pending") {
        "ci_pending"
    } else {
        "green"
    }
}

fn state_rank(state: &str) -> usize {
    [
        "APPROVED",
        "CHANGES_REQUESTED",
        "COMMENTED",
        "DISMISSED",
        "PENDING",
    ]
    .iter()
    .position(|s| *s == state)
    .unwrap_or(5)
}

pub(crate) struct ChangesRequested {
    pub effective: bool,
    pub bypassed: bool,
    /// Persisted set after maintenance, sorted (Go `updated`).
    pub updated: Vec<String>,
    /// Persisted set plus current CR reviewers, sorted (Go `set`).
    pub set: Vec<String>,
}

/// Go `ReviewerIdentity`: `kind:login`, lower-cased; an empty kind reads as `user`.
pub(crate) fn reviewer_identity(kind: &str, login: &str) -> String {
    let kind = kind.trim().to_lowercase();
    let kind = if kind.is_empty() {
        "user".to_string()
    } else {
        kind
    };
    format!("{kind}:{}", login.trim().to_lowercase())
}

pub(crate) fn review_identity(r: &Review) -> String {
    reviewer_identity(&r.author_kind, &r.author_login)
}

pub(crate) fn submitted(r: &Review) -> Option<DateTime<Utc>> {
    r.submitted_at
        .filter(|t| !t.is_zero())
        .map(|t| t.0.with_timezone(&Utc))
}

/// Go `reviewRanksBefore`: newest submission first, unsubmitted last, then identity, then state.
fn ranks_before(a: &Review, b: &Review) -> bool {
    let (sa, sb) = (submitted(a), submitted(b));
    if sa.is_none() != sb.is_none() {
        return sa.is_some();
    }
    if sa != sb {
        return sa > sb;
    }
    let (ia, ib) = (review_identity(a), review_identity(b));
    if ia != ib {
        return ia < ib;
    }
    state_rank(&a.state) < state_rank(&b.state)
}

/// Go `pickLatestReview`: the best review among `revs`, skipping blank logins.
pub(crate) fn pick_latest_review(revs: &[Review]) -> Option<Review> {
    let mut best: Option<Review> = None;
    for rev in revs {
        let mut r = rev.clone();
        r.author_login = r.author_login.trim().to_string();
        if r.author_login.is_empty() {
            continue;
        }
        if best.as_ref().is_none_or(|b| ranks_before(&r, b)) {
            best = Some(r);
        }
    }
    best
}

/// Go `latestReviewsByAuthor`: one review per identity, keyed by identity.
pub(crate) fn latest_reviews_by_author(pr: &Snapshot) -> BTreeMap<String, Review> {
    let mut groups: BTreeMap<String, Vec<Review>> = BTreeMap::new();
    for rev in &pr.latest_reviews {
        let login = rev.author_login.trim();
        if login.is_empty() {
            continue;
        }
        let mut r = rev.clone();
        r.author_login = login.to_string();
        groups.entry(review_identity(&r)).or_default().push(r);
    }
    groups
        .into_iter()
        .filter_map(|(id, revs)| pick_latest_review(&revs).map(|best| (id, best)))
        .collect()
}

/// Go `sortLogins`: by lower-case login, then by the login as written.
pub(crate) fn sort_logins(logins: &mut [String]) {
    logins.sort_by(|a, b| (a.to_lowercase(), a).cmp(&(b.to_lowercase(), b)));
}

/// Go `CurrentCRReviewers`: logins whose latest review is CHANGES_REQUESTED.
pub(crate) fn current_cr_reviewers(pr: &Snapshot) -> Vec<String> {
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    for rev in latest_reviews_by_author(pr).values() {
        if rev.state == "CHANGES_REQUESTED" && seen.insert(rev.author_login.to_lowercase()) {
            out.push(rev.author_login.clone());
        }
    }
    sort_logins(&mut out);
    out
}

pub(crate) fn changes_requested(pr: &Snapshot, persisted: &[String]) -> ChangesRequested {
    let latest = latest_reviews_by_author(pr);
    let decided = pr.review_decision == "CHANGES_REQUESTED";
    // Go `maintainCRReviewers`: keyed by lower-case login, first-seen casing wins.
    let mut updated: BTreeMap<String, String> = BTreeMap::new();
    for login in persisted {
        let login = login.trim();
        if !login.is_empty() {
            updated
                .entry(login.to_lowercase())
                .or_insert_with(|| login.to_string());
        }
    }
    for rev in latest.values() {
        let key = rev.author_login.to_lowercase();
        match rev.state.as_str() {
            "APPROVED" => {
                updated.remove(&key);
            }
            "CHANGES_REQUESTED" if decided => {
                updated
                    .entry(key)
                    .or_insert_with(|| rev.author_login.clone());
            }
            _ => {}
        }
    }
    let mut set = updated.clone();
    for login in current_cr_reviewers(pr) {
        set.entry(login.to_lowercase()).or_insert(login);
    }
    let requested: HashSet<String> = pr
        .review_requests
        .iter()
        .map(|r| r.login.trim().to_lowercase())
        .filter(|l| !l.is_empty())
        .collect();
    let bypassed = decided && !set.is_empty() && set.keys().all(|k| requested.contains(k));
    ChangesRequested {
        effective: decided && !bypassed,
        bypassed,
        updated: updated.into_values().collect(),
        set: set.into_values().collect(),
    }
}

pub(crate) fn derive(
    pr: &Snapshot,
    tracked: &TrackedPr,
    require_ci: bool,
    persisted: &[String],
    siblings: &[Sibling],
    now: DateTime<Utc>,
) -> Derived {
    let ci = ci_rollup(pr, require_ci, now);
    let cr = changes_requested(pr, persisted);
    // Go `AnalyzeStack`: siblings closer to the base (lower position) block.
    let mut blocking: Vec<i64> = Vec::new();
    let mut lowest_position_blocker = 0;
    let mut best_position = 0;
    if tracked.stack > 0 {
        for s in siblings {
            if s.position == 0 || s.position >= tracked.stack || !s.open {
                continue;
            }
            blocking.push(s.number);
            if blocking.len() == 1
                || s.position < best_position
                || (s.position == best_position && s.number < lowest_position_blocker)
            {
                best_position = s.position;
                lowest_position_blocker = s.number;
            }
        }
    }
    blocking.sort();
    let approved = pr.review_decision == "APPROVED";
    let ready = approved
        && matches!(ci, "green" | "none" | "no_ci")
        && pr.mergeable != "CONFLICTING"
        && pr.unresolved_thread_count == 0
        && blocking.is_empty()
        && !pr.is_draft;
    let status = match () {
        _ if pr.state == "MERGED" => "merged",
        _ if pr.state == "CLOSED" => "closed",
        _ if pr.is_draft => "draft",
        _ if pr.mergeable == "CONFLICTING" => "conflict",
        _ if ci == "failed" => "ci_failed",
        _ if cr.effective => "changes_requested",
        _ if ci == "ci_pending" => "ci_pending",
        _ if approved && pr.unresolved_thread_count == 0 && blocking.is_empty() => "ready_to_merge",
        _ if approved => "approved",
        _ if !pr.review_requests.is_empty() || tracked.team_asked_at.is_some() => "awaiting_review",
        _ if tracked.self_reviewed_at.is_some() => "pending_team_ask",
        _ => "self_review",
    };
    Derived {
        status,
        ci,
        changes_requested: cr.effective,
        blocked_by: blocking.first().copied().unwrap_or(0),
        blocking,
        lowest_position_blocker,
        approved,
        updated_cr_reviewers: cr.updated,
        failing_checks: failing_check_names(&pr.checks),
        ready,
    }
}

/// Go `failingCheckNames`: sorted names of failed checks.
pub(crate) fn failing_check_names(checks: &[Check]) -> Vec<String> {
    let mut names: Vec<String> = checks
        .iter()
        .filter(|c| check_category(c) == "failed" && !c.name.trim().is_empty())
        .map(|c| c.name.clone())
        .collect();
    names.sort();
    names
}
