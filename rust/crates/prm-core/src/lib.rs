//! Read path over pr-manager's YAML files. The Go app is the behavior spec
//! (`internal/core/read.go`, `internal/engine/`); serialized output matches
//! `pr-manager pr list --json` field for field.

use chrono::{DateTime, FixedOffset, NaiveDate, NaiveDateTime, SecondsFormat, Utc};
use serde::{Deserialize, Deserializer, Serialize, Serializer, de::DeserializeOwned};
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::path::{Path, PathBuf};

mod github;
pub use github::{Gh, SearchHit};

mod service;
pub use service::*;

mod inbox;
pub use inbox::{Inbox, Row, RowKind, classify};

pub mod cron;
pub mod hooks;
pub mod review;
pub mod validate;
pub use cron::next_due;
mod derive;
pub mod engine;
pub use derive::{Check, PullRequest, Review, ReviewRequest, Sibling};
use derive::{Snapshot, derive};

mod show;
pub use show::{
    CheckView, DerivationView, NOT_IN_REVIEW, ReviewRequestView, ReviewView, ShowView,
    SnapshotDetail, StackNeighbor, StackNeighbors, review_show, show, show_in,
};

#[derive(Debug)]
pub struct Error(String);

impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.0)
    }
}

impl std::error::Error for Error {}

/// A timestamp that keeps its source offset and serializes like Go's `time.Time`.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Time(pub DateTime<FixedOffset>);

/// Go's zero `time.Time`.
impl Default for Time {
    fn default() -> Time {
        let t: NaiveDateTime = NaiveDate::from_ymd_opt(1, 1, 1).unwrap().into();
        Time(t.and_utc().fixed_offset())
    }
}

impl Time {
    fn utc_seconds(self) -> Time {
        let t = DateTime::from_timestamp(self.0.timestamp(), 0).unwrap_or_default();
        Time(t.fixed_offset())
    }

    fn is_zero(self) -> bool {
        self.0.naive_utc() == NaiveDate::from_ymd_opt(1, 1, 1).unwrap().into()
    }
}

/// Go's `RFC3339Nano`: trailing fractional zeros trimmed, "Z" for a zero offset.
pub fn rfc3339_nano<Tz: chrono::TimeZone>(t: &DateTime<Tz>) -> String
where
    Tz::Offset: std::fmt::Display,
{
    let full = t.to_rfc3339_opts(SecondsFormat::Nanos, true);
    let (head, rest) = full.split_at(19);
    let (frac, zone) = rest.split_at(10);
    let frac = frac.trim_end_matches('0').trim_end_matches('.');
    format!("{head}{frac}{zone}")
}

impl Serialize for Time {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&rfc3339_nano(&self.0))
    }
}

impl<'de> Deserialize<'de> for Time {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        if let Ok(t) = DateTime::parse_from_rfc3339(&s) {
            return Ok(Time(t));
        }
        // The zoneless forms yaml.v3 also accepts; both read as UTC.
        NaiveDateTime::parse_from_str(&s, "%Y-%m-%d %H:%M:%S%.f")
            .or_else(|_| NaiveDate::parse_from_str(&s, "%Y-%m-%d").map(Into::into))
            .map(|t| Time(t.and_utc().fixed_offset()))
            .map_err(|e| serde::de::Error::custom(format!("invalid timestamp {s:?}: {e}")))
    }
}

/// yaml.v3 decodes an explicit null into the zero value; serde needs to be told.
fn nullable<'de, D: Deserializer<'de>, T: Deserialize<'de> + Default>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

#[derive(Debug, Serialize)]
pub struct ListView {
    pub features: Vec<Feature>,
    pub freshness: Freshness,
}

#[derive(Debug, Serialize)]
pub struct Freshness {
    pub generated_at: Option<Time>,
    pub poll_error: String,
    pub stale: bool,
    pub poll_interval_seconds: i64,
}

#[derive(Debug, Serialize)]
pub struct Feature {
    pub name: String,
    pub archived: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub icon: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub color: String,
    pub done: bool,
    pub pr_count: usize,
    pub open_count: usize,
    pub merged_count: usize,
    pub closed_count: usize,
    pub unknown_count: usize,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub worst_status: String,
    pub status_counts: BTreeMap<String, usize>,
    pub repos: Vec<Repo>,
}

#[derive(Debug, Serialize)]
pub struct Repo {
    pub repo: String,
    pub prs: Vec<Pr>,
    pub pr_count: usize,
    pub open_count: usize,
    pub merged_count: usize,
    pub closed_count: usize,
    pub unknown_count: usize,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub worst_status: String,
    pub status_counts: BTreeMap<String, usize>,
}

#[derive(Debug, Default, Clone, Serialize)]
pub struct Pr {
    pub url: String,
    pub number: i64,
    pub title: String,
    pub repo: String,
    pub feature: String,
    pub status: String,
    pub snapshot_present: bool,
    pub ci_category: String,
    pub unresolved_count: i64,
    /// Unresolved threads waiting for the author; None until a Rust poll recorded it.
    #[serde(skip)]
    pub awaiting_reply: Option<i64>,
    pub stack: i64,
    pub stack_total: usize,
    #[serde(skip_serializing_if = "is_zero")]
    pub blocked_by: i64,
    pub stack_blocked: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub blocking_prs: Vec<i64>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub reviewers: Vec<String>,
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
    pub created_at: Option<Time>,
    /// Changes requested, after the re-request bypass.
    #[serde(skip)]
    pub changes_requested: bool,
    #[serde(skip)]
    pub is_draft: bool,
    #[serde(skip)]
    pub is_open: bool,
    #[serde(skip)]
    pub reminder_timeout_hours: i64,
}

fn is_zero(n: &i64) -> bool {
    *n == 0
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Config {
    #[serde(deserialize_with = "nullable")]
    config_version: i64,
    #[serde(deserialize_with = "nullable")]
    poll_interval_seconds: i64,
    #[serde(deserialize_with = "nullable")]
    repos: Vec<RepoConfig>,
    #[serde(deserialize_with = "nullable")]
    reminder: Reminder,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct RepoConfig {
    #[serde(deserialize_with = "nullable")]
    name: String,
    require_ci: Option<bool>,
}

#[derive(Default, Clone, Deserialize, Serialize, Debug)]
#[serde(default)]
pub struct Reminder {
    #[serde(deserialize_with = "nullable", skip_serializing_if = "is_zero")]
    pub timeout_hours: i64,
    #[serde(deserialize_with = "nullable", skip_serializing_if = "is_zero")]
    pub repeat_hours: i64,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Tracking {
    #[serde(deserialize_with = "nullable")]
    tracking_version: i64,
    #[serde(deserialize_with = "nullable")]
    features: Vec<TrackedFeature>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct TrackedFeature {
    #[serde(deserialize_with = "nullable")]
    name: String,
    #[serde(deserialize_with = "nullable")]
    archived: bool,
    #[serde(deserialize_with = "nullable")]
    icon: String,
    #[serde(deserialize_with = "nullable")]
    color: String,
    reminder: Option<Reminder>,
    #[serde(deserialize_with = "nullable")]
    prs: Vec<TrackedPr>,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct TrackedPr {
    #[serde(deserialize_with = "nullable")]
    pub url: String,
    #[serde(deserialize_with = "nullable")]
    pub stack: i64,
    pub self_reviewed_at: Option<Time>,
    pub team_asked_at: Option<Time>,
    pub snoozed_until: Option<Time>,
    pub reminder: Option<Reminder>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct State {
    #[serde(deserialize_with = "nullable")]
    state_version: i64,
    generated_at: Option<Time>,
    #[serde(deserialize_with = "nullable")]
    poll_error: String,
    #[serde(deserialize_with = "nullable")]
    consecutive_poll_failures: i64,
    #[serde(deserialize_with = "nullable")]
    prs: HashMap<String, StatePr>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct StatePr {
    // Untyped here so one bad snapshot cannot fail the whole file.
    snapshot: serde_norway::Value,
    waiting_since: Option<Time>,
    #[serde(deserialize_with = "nullable")]
    cr_reviewers: Vec<String>,
}

/// A missing, empty or comments-only file reads as the default.
fn read_yaml<T: DeserializeOwned + Default>(path: &Path) -> Result<T, Error> {
    let fail = |e: &dyn std::fmt::Display| Error(format!("{}: {e}", path.display()));
    let text = match std::fs::read_to_string(path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(T::default()),
        Err(e) => return Err(fail(&e)),
    };
    if text.trim().is_empty() {
        return Ok(T::default());
    }
    let doc: Option<T> = serde_norway::from_str(&text).map_err(|e| fail(&e))?;
    Ok(doc.unwrap_or_default())
}

fn check_version(dir: &Path, file: &str, v: i64) -> Result<(), Error> {
    if v > 1 {
        return Err(Error(format!(
            "unsupported schema version {v} in {}, this build supports version 1",
            dir.join(file).display()
        )));
    }
    Ok(())
}

/// `$PR_MANAGER_CONFIG_DIR` (with `~` expanded), else `~/.config/pr-manager`.
pub fn default_config_dir() -> PathBuf {
    let home = std::env::home_dir().unwrap_or_default();
    match std::env::var("PR_MANAGER_CONFIG_DIR") {
        Ok(d) if d == "~" => home,
        Ok(d) if !d.is_empty() => match d.strip_prefix("~/") {
            Some(rest) => home.join(rest),
            None => d.into(),
        },
        _ => home.join(".config/pr-manager"),
    }
}

/// Returns (`owner/repo`, number, canonical URL), or None for anything but a github.com PR URL.
fn parse_pr_url(raw: &str) -> Option<(String, i64, String)> {
    let raw = raw.trim();
    let (scheme, rest) = raw.split_once("://")?;
    let (host, path) = rest.split_once('/')?;
    if !scheme.eq_ignore_ascii_case("https")
        || !host.eq_ignore_ascii_case("github.com")
        || path.contains(['?', '#'])
    {
        return None;
    }
    let [owner, name, "pull", number] = path.split('/').collect::<Vec<_>>()[..] else {
        return None;
    };
    let valid = |s: &str| {
        !matches!(s, "" | "." | "..")
            && s.chars()
                .all(|c| c.is_ascii_alphanumeric() || "._-".contains(c))
    };
    let n: i64 = number.parse().ok().filter(|n| *n > 0)?;
    if !valid(owner) || !valid(name) {
        return None;
    }
    let repo = format!("{owner}/{name}");
    let canonical = format!("https://github.com/{repo}/pull/{n}");
    Some((repo, n, canonical))
}

fn repo_and_number(url: &str) -> (String, i64) {
    parse_pr_url(url).map_or_else(Default::default, |(repo, n, _)| (repo, n))
}

/// The canonical form of a PR URL; anything unparseable is returned as is.
pub(crate) fn canonical_url(raw: &str) -> String {
    parse_pr_url(raw).map_or_else(|| raw.to_string(), |(_, _, c)| c)
}

const UNKNOWN: &str = "unknown";

/// Open statuses in precedence order: the first one present is the worst.
const OPEN_STATUSES: [&str; 10] = [
    "draft",
    "conflict",
    "ci_failed",
    "changes_requested",
    "ci_pending",
    "ready_to_merge",
    "approved",
    "awaiting_review",
    "pending_team_ask",
    "self_review",
];

#[derive(Default)]
struct Rollup {
    total: usize,
    open: usize,
    merged: usize,
    closed: usize,
    unknown: usize,
    worst: String,
    counts: BTreeMap<String, usize>,
}

fn rollup<'a>(prs: impl Iterator<Item = &'a Pr>) -> Rollup {
    let mut counts: BTreeMap<String, usize> = OPEN_STATUSES
        .iter()
        .chain(&["merged", "closed", UNKNOWN])
        .map(|s| (s.to_string(), 0))
        .collect();
    let mut total = 0;
    for pr in prs {
        total += 1;
        *counts.entry(pr.status.clone()).or_default() += 1;
    }
    let worst = OPEN_STATUSES.iter().find(|s| counts[**s] > 0);
    Rollup {
        total,
        open: OPEN_STATUSES.iter().map(|s| counts[*s]).sum(),
        merged: counts["merged"],
        closed: counts["closed"],
        unknown: counts[UNKNOWN],
        worst: worst.map_or_else(String::new, |s| s.to_string()),
        counts,
    }
}

fn freshness(state: &State, cfg: &Config, now: DateTime<Utc>) -> Freshness {
    let interval = match cfg.poll_interval_seconds {
        s if s <= 0 => 90,
        s => s.clamp(15, 3600),
    };
    let generated_at = state.generated_at.map(Time::utc_seconds);
    let stale = !state.poll_error.is_empty()
        || generated_at.is_none_or(|t| {
            now.signed_duration_since(t.0) > chrono::Duration::seconds(3 * interval)
        });
    Freshness {
        generated_at,
        poll_error: state.poll_error.clone(),
        stale,
        poll_interval_seconds: interval,
    }
}

struct Inputs {
    tracking: Tracking,
    state: State,
    cfg: Config,
}

impl Inputs {
    fn read(dir: &Path) -> Result<Inputs, Error> {
        let tracking: Tracking = read_yaml(&dir.join("tracking.yaml"))?;
        check_version(dir, "tracking.yaml", tracking.tracking_version)?;
        let state: State = read_yaml(&dir.join("state.yaml"))?;
        check_version(dir, "state.yaml", state.state_version)?;
        let cfg: Config = read_yaml(&dir.join("config.yaml"))?;
        check_version(dir, "config.yaml", cfg.config_version)?;
        Ok(Inputs {
            tracking,
            state,
            cfg,
        })
    }

    fn entry(&self, url: &str) -> Option<&StatePr> {
        self.state.prs.get(url).or_else(|| {
            let (_, _, canonical) = parse_pr_url(url)?;
            self.state.prs.get(&canonical)
        })
    }

    fn snapshot(&self, url: &str) -> Option<Snapshot> {
        Snapshot::deserialize(&self.entry(url)?.snapshot)
            .ok()
            .filter(|s| !s.state.is_empty())
    }

    fn require_ci(&self, repo: &str) -> bool {
        let found = self.cfg.repos.iter().rfind(|r| r.name == repo);
        found.and_then(|r| r.require_ci).unwrap_or(true)
    }

    /// Every tracked PR, derived, in tracking order (archived features included).
    fn prs(&self, now: DateTime<Utc>) -> Vec<Pr> {
        let tracking = &self.tracking;
        let mut totals: HashMap<(&str, String), usize> = HashMap::new();
        for f in &tracking.features {
            for p in &f.prs {
                *totals
                    .entry((&f.name, repo_and_number(&p.url).0))
                    .or_default() += 1;
            }
        }

        let snapshots: HashMap<&str, Snapshot> = tracking
            .features
            .iter()
            .flat_map(|f| &f.prs)
            .filter_map(|p| Some((p.url.as_str(), self.snapshot(&p.url)?)))
            .collect();

        let mut all: Vec<Pr> = Vec::new();
        for f in &tracking.features {
            for tracked in &f.prs {
                let entry = self.entry(&tracked.url);
                let timeout = [
                    tracked.reminder.as_ref(),
                    f.reminder.as_ref(),
                    Some(&self.cfg.reminder),
                ]
                .into_iter()
                .flatten()
                .map(|r| r.timeout_hours)
                .find(|h| *h > 0)
                .unwrap_or(48);
                let stack_total = totals[&(f.name.as_str(), repo_and_number(&tracked.url).0)];
                let waiting_since = entry.and_then(|e| e.waiting_since);
                let mut pr = new_pr(tracked, &f.name, stack_total, timeout, waiting_since, now);
                if let Some(snap) = snapshots.get(tracked.url.as_str()) {
                    let siblings: Vec<Sibling> = f
                        .prs
                        .iter()
                        .filter_map(|sib| {
                            let (sib_repo, sib_number, _) = parse_pr_url(&sib.url)?;
                            (sib_repo == pr.repo).then(|| Sibling {
                                number: sib_number,
                                position: sib.stack,
                                open: snapshots
                                    .get(sib.url.as_str())
                                    .is_some_and(|s| s.state == "OPEN"),
                            })
                        })
                        .collect();
                    let require_ci = self.require_ci(&pr.repo);
                    apply_snapshot(
                        &mut pr,
                        snap,
                        tracked,
                        require_ci,
                        &entry.expect("snapshot implies entry").cr_reviewers,
                        &siblings,
                        now,
                    );
                }
                all.push(pr);
            }
        }
        all
    }
}

/// A tracked PR before its snapshot is read. `timeout` 0 means no reminder timing.
fn new_pr(
    tracked: &TrackedPr,
    feature: &str,
    stack_total: usize,
    timeout: i64,
    waiting_since: Option<Time>,
    now: DateTime<Utc>,
) -> Pr {
    let (repo, number) = repo_and_number(&tracked.url);
    Pr {
        url: tracked.url.clone(),
        number,
        title: String::new(),
        feature: feature.to_string(),
        status: UNKNOWN.into(),
        snapshot_present: false,
        ci_category: UNKNOWN.into(),
        unresolved_count: 0,
        awaiting_reply: None,
        stack: tracked.stack,
        stack_total,
        blocked_by: 0,
        stack_blocked: false,
        blocking_prs: Vec::new(),
        reviewers: Vec::new(),
        self_reviewed_at: tracked.self_reviewed_at,
        team_asked_at: tracked.team_asked_at,
        snoozed_until: tracked.snoozed_until,
        snoozed: tracked.snoozed_until.is_some_and(|t| now < t.0),
        waiting_since,
        created_at: None,
        changes_requested: false,
        is_draft: false,
        is_open: false,
        reminder_timeout_hours: timeout,
        repo,
    }
}

/// Fills the snapshot-derived fields of `pr`.
fn apply_snapshot(
    pr: &mut Pr,
    snap: &Snapshot,
    tracked: &TrackedPr,
    require_ci: bool,
    persisted: &[String],
    siblings: &[Sibling],
    now: DateTime<Utc>,
) {
    let d = derive(snap, tracked, require_ci, persisted, siblings, now);
    pr.title = snap.title.clone();
    pr.status = d.status.into();
    pr.snapshot_present = true;
    pr.ci_category = d.ci.into();
    pr.unresolved_count = snap.unresolved_thread_count;
    pr.awaiting_reply = snap.awaiting_reply_count;
    pr.stack_blocked = !d.blocking.is_empty();
    pr.blocked_by = d.blocking.first().copied().unwrap_or(0);
    pr.blocking_prs = d.blocking;
    pr.created_at = snap
        .created_at
        .filter(|t| !t.is_zero())
        .map(Time::utc_seconds);
    pr.changes_requested = d.changes_requested;
    pr.is_draft = snap.is_draft;
    pr.is_open = snap.state == "OPEN";
    let mut seen = HashSet::new();
    let requested = snap.review_requests.iter().map(|r| {
        if r.login.is_empty() {
            &r.slug
        } else {
            &r.login
        }
    });
    let reviewed = snap.latest_reviews.iter().map(|r| &r.author_login);
    pr.reviewers = requested
        .chain(reviewed)
        .filter(|s| !s.is_empty() && seen.insert(s.as_str()))
        .cloned()
        .collect();
}

/// The freshness block every read carries (Go: `Service.Freshness`).
pub fn freshness_at(config_dir: &Path, now: DateTime<Utc>) -> Result<Freshness, Error> {
    let Inputs { state, cfg, .. } = Inputs::read(config_dir)?;
    Ok(freshness(&state, &cfg, now))
}

/// `pr list` filters (Go: `core.PRListFilter`). Empty fields do not filter.
#[derive(Debug, Default, Clone)]
pub struct ListFilter {
    pub feature: String,
    pub repo: String,
    pub status: String,
    pub open_only: bool,
    /// Leave out PRs that are visible in the Review tab (TUI only; off for the CLI).
    pub hide_review: bool,
}

/// Loads the list view from `config_dir`, as `pr-manager pr list` with no filters.
pub fn load(config_dir: &Path, now: DateTime<Utc>) -> Result<ListView, Error> {
    load_filtered(config_dir, now, &ListFilter::default())
}

/// The TUI's list view: `load`, with PRs visible in Review left out of the other tabs.
pub fn load_for_tui(config_dir: &Path, now: DateTime<Utc>) -> Result<ListView, Error> {
    let filter = ListFilter {
        hide_review: true,
        ..ListFilter::default()
    };
    load_filtered(config_dir, now, &filter)
}

/// `load` with `pr list` filters. A named feature may be archived.
pub fn load_filtered(
    config_dir: &Path,
    now: DateTime<Utc>,
    filter: &ListFilter,
) -> Result<ListView, Error> {
    let inputs = Inputs::read(config_dir)?;
    let mut all = inputs.prs(now);
    if filter.hide_review {
        // PRs shown in Review are left out of the other tabs while visible.
        let in_review = review::visible_urls(config_dir, now);
        all.retain(|p| !in_review.contains(&canonical_url(&p.url)));
    }
    let Inputs {
        tracking,
        state,
        cfg,
    } = inputs;

    // Config repo order, then tracked repos (archived included) by first appearance.
    let mut order: Vec<String> = Vec::new();
    let tracked_repos = tracking
        .features
        .iter()
        .flat_map(|f| &f.prs)
        .map(|p| repo_and_number(&p.url).0);
    for repo in cfg
        .repos
        .iter()
        .map(|r| r.name.clone())
        .chain(tracked_repos)
    {
        if !repo.is_empty() && !order.contains(&repo) {
            order.push(repo);
        }
    }

    let mut features = Vec::new();
    for f in tracking.features.iter().filter(|f| {
        if filter.feature.is_empty() {
            !f.archived
        } else {
            f.name == filter.feature
        }
    }) {
        let visible: Vec<&Pr> = all
            .iter()
            .filter(|p| p.feature == f.name)
            .filter(|p| filter.repo.is_empty() || p.repo == filter.repo)
            .filter(|p| filter.status.is_empty() || p.status == filter.status)
            .filter(|p| !filter.open_only || !matches!(p.status.as_str(), "merged" | "closed"))
            .collect();
        if visible.is_empty() && !f.prs.is_empty() {
            continue;
        }
        // Known repos in `order`, then any leftovers (unparseable URLs) sorted.
        let present: BTreeSet<&String> = visible.iter().map(|p| &p.repo).collect();
        let known = order.iter().filter(|r| present.contains(r));
        let leftover = present.iter().copied().filter(|r| !order.contains(r));
        let repos = known
            .chain(leftover)
            .map(|repo| {
                let mut prs: Vec<Pr> = visible
                    .iter()
                    .filter(|p| p.repo == *repo)
                    .map(|p| (*p).clone())
                    .collect();
                prs.sort_by_key(|p| p.stack);
                let r = rollup(prs.iter());
                Repo {
                    repo: repo.clone(),
                    prs,
                    pr_count: r.total,
                    open_count: r.open,
                    merged_count: r.merged,
                    closed_count: r.closed,
                    unknown_count: r.unknown,
                    worst_status: r.worst,
                    status_counts: r.counts,
                }
            })
            .collect();
        let r = rollup(visible.iter().copied());
        features.push(Feature {
            name: f.name.clone(),
            archived: f.archived,
            icon: f.icon.trim().to_string(),
            color: f.color.clone(),
            done: r.total >= 1 && r.open == 0 && r.unknown == 0,
            pr_count: r.total,
            open_count: r.open,
            merged_count: r.merged,
            closed_count: r.closed,
            unknown_count: r.unknown,
            worst_status: r.worst,
            status_counts: r.counts,
            repos,
        });
    }

    Ok(ListView {
        features,
        freshness: freshness(&state, &cfg, now),
    })
}
