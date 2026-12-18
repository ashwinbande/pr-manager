//! One poll (Go `poll/poll.go` `PollOnce`): fetch, snapshot, detection, feature
//! aggregates, schedules, garbage collection, backoff, and one `state.yaml`
//! write. Hooks do not run here; `cycle` runs them after the write.

use crate::config::{Config, Failed, FeatureCfg, PrCfg, Tracking, on_merged_remove};
use crate::features::{self, Counts, FeaturePr};
use crate::schedule::{self, Dropped};
use crate::snapshot::{Builder, Fired};
use crate::state::{ScheduleState, State, StatePr};
use chrono::{DateTime, SecondsFormat, Utc};
use prm_core::engine::{self, DerivedView, EventValue};
use prm_core::{Gh, PullRequest, Sibling, Time, TrackedPr};
use std::collections::{BTreeMap, BTreeSet};
use std::path::Path;

pub const DEFAULT_POLL_INTERVAL_SECONDS: i64 = 90;
pub const MIN_POLL_INTERVAL_SECONDS: i64 = 15;
pub const MAX_POLL_INTERVAL_SECONDS: i64 = 3600;
pub const MAX_BACKOFF_SECONDS: i64 = 15 * 60;

/// What one poll decided. The state is already written when this is returned.
#[derive(Debug, Default)]
pub struct Outcome {
    pub fetched: usize,
    pub events: Vec<Fired>,
    /// Skip lines for daemon.log (deduped within the poll).
    pub skipped: Vec<String>,
    pub dropped: Vec<Dropped>,
    /// PRs whose feature has `on_merged: remove` and whose snapshot is MERGED: (url, feature).
    pub merged_removals: Vec<(String, String)>,
    /// Failed repo (or bad URL) to message. Empty means the poll fully succeeded.
    pub failures: BTreeMap<String, String>,
    pub poll_error: String,
    pub consecutive_poll_failures: i64,
    pub next_poll_delay_seconds: i64,
}

/// Go `ParsePRURL`: `https://github.com/<owner>/<repo>/pull/<number>` only.
pub fn parse_pr_url(raw: &str) -> Result<(String, i64), String> {
    let want =
        || format!("invalid PR URL {raw:?}: want https://github.com/<owner>/<repo>/pull/<number>");
    let path = raw.strip_prefix("https://github.com/").ok_or_else(want)?;
    if path.contains(['?', '#']) {
        return Err(want());
    }
    let parts: Vec<&str> = path.split('/').collect();
    match parts.as_slice() {
        [owner, repo, "pull", number] if !owner.is_empty() && !repo.is_empty() => {
            match number.parse::<i64>() {
                Ok(n) if n > 0 => Ok((format!("{owner}/{repo}"), n)),
                _ => Err(format!(
                    "invalid PR URL {raw:?}: {number:?} is not a positive PR number"
                )),
            }
        }
        _ => Err(want()),
    }
}

/// The `owner/repo` of a PR URL, when it parses.
pub fn repo_of(url: &str) -> Option<String> {
    parse_pr_url(url).ok().map(|(repo, _)| repo)
}

/// Go `ClampPollIntervalSeconds`.
pub fn clamp_interval(seconds: i64) -> i64 {
    if seconds <= 0 {
        DEFAULT_POLL_INTERVAL_SECONDS
    } else {
        seconds.clamp(MIN_POLL_INTERVAL_SECONDS, MAX_POLL_INTERVAL_SECONDS)
    }
}

/// Go `BackoffDelaySeconds`: doubles per consecutive failure, capped at 15 min.
pub fn backoff_seconds(base: i64, consecutive_failures: i64) -> i64 {
    let mut delay = clamp_interval(base);
    for _ in 0..consecutive_failures {
        delay *= 2;
        if delay >= MAX_BACKOFF_SECONDS {
            return MAX_BACKOFF_SECONDS;
        }
    }
    delay.min(MAX_BACKOFF_SECONDS)
}

/// Go `formatPollError`: `<RFC3339 now>: <repo>: <error>; ...`, keys sorted.
fn format_poll_error(now: DateTime<Utc>, failures: &BTreeMap<String, String>) -> String {
    let parts: Vec<String> = failures.iter().map(|(k, v)| format!("{k}: {v}")).collect();
    format!(
        "{}: {}",
        now.to_rfc3339_opts(SecondsFormat::Secs, true),
        parts.join("; ")
    )
}

/// The state string of a stored snapshot, when non-empty.
fn snapshot_state(entry: &StatePr) -> Option<String> {
    entry.snapshot.as_ref().and_then(schedule::state_of)
}

/// The stored snapshot decoded as a PR, when it has a state (Go `SnapshotPR`).
fn snapshot_pr(entry: &StatePr) -> Option<PullRequest> {
    let v = entry.snapshot.as_ref()?;
    let pr: PullRequest = serde_norway::from_value(v.clone()).ok()?;
    (!pr.state.is_empty()).then_some(pr)
}

fn snapshot_draft(entry: &StatePr) -> bool {
    entry
        .snapshot
        .as_ref()
        .and_then(|s| s.get("isDraft"))
        .and_then(|d| d.as_bool())
        .unwrap_or(false)
}

fn is_terminal(state: &str) -> bool {
    state == "MERGED" || state == "CLOSED"
}

/// Go `stackSiblings`: this repo's tracked PRs in the feature, plus a synthetic
/// OPEN blocker when `synthetic` is set and not already listed.
fn stack_siblings(
    feature: &FeatureCfg,
    repo: &str,
    states: &BTreeMap<String, StatePr>,
    synthetic: i64,
) -> Vec<Sibling> {
    let mut out = Vec::new();
    let mut seen = BTreeSet::new();
    for pr in &feature.prs {
        let Ok((r, number)) = parse_pr_url(&pr.url) else {
            continue;
        };
        if r != repo {
            continue;
        }
        let state = states
            .get(&pr.url)
            .and_then(snapshot_state)
            .unwrap_or_default();
        out.push(Sibling {
            number,
            position: pr.stack,
            open: state == "OPEN",
        });
        seen.insert(number);
    }
    if synthetic != 0 && !seen.contains(&synthetic) {
        out.push(Sibling {
            number: synthetic,
            position: -1,
            open: true,
        });
    }
    out
}

/// Go `pruneScheduleStates`: drops stored schedule state whose name is no longer configured.
fn prune_schedules(states: &mut BTreeMap<String, ScheduleState>, current: &serde_json::Value) {
    states.retain(|name, _| current.get(name).is_some());
}

/// Counts for one feature from the post-poll snapshots (Go `countsByFeature`).
fn feature_counts(next: &State, feature: &FeatureCfg) -> Counts {
    let states: Vec<(String, String, bool)> = feature
        .prs
        .iter()
        .map(|pr| {
            let entry = next.prs.get(&pr.url);
            let state = entry.and_then(snapshot_state).unwrap_or_default();
            let draft = entry.is_some_and(snapshot_draft);
            (pr.url.clone(), state, draft)
        })
        .collect();
    features::counts(states.iter().map(|(u, s, d)| (u.as_str(), s.as_str(), *d)))
}

/// Runs one poll and writes `state.yaml`. Errors are load or save failures only;
/// a failed repo is recorded in `Outcome::failures`, never returned.
pub fn poll(dir: &Path, now: DateTime<Utc>, gh: &Gh) -> Result<Outcome, Failed> {
    let cfg =
        Config::load(dir).map_err(|e| Failed::plain(format!("poll: load config.yaml: {e}")))?;
    let tracking = Tracking::load(dir)?;
    let skips = tracking.skipped.clone();
    let fail = |message: String| Failed {
        message,
        skipped: skips.clone(),
    };
    let prior = State::load(dir).map_err(|e| fail(format!("poll: load state.yaml: {e}")))?;
    let now_time = Time(now.fixed_offset());
    let mut out = Outcome {
        skipped: tracking.skipped.clone(),
        ..Outcome::default()
    };

    // Tracked URLs in order. A duplicate is broken tracking: stop before any fetch or write.
    let mut tracked_urls = BTreeSet::new();
    let mut tracked_features = BTreeSet::new();
    let mut archived_by_url: BTreeMap<String, bool> = BTreeMap::new();
    let mut pr_cfg: BTreeMap<String, &PrCfg> = BTreeMap::new();
    let mut ordered: Vec<String> = Vec::new();
    for feature in &tracking.features {
        tracked_features.insert(feature.name.clone());
        for pr in &feature.prs {
            if !tracked_urls.insert(pr.url.clone()) {
                return Err(fail(format!(
                    "poll: tracking.yaml lists {} more than once (feature {:?})",
                    pr.url, feature.name
                )));
            }
            archived_by_url.insert(pr.url.clone(), feature.archived);
            pr_cfg.insert(pr.url.clone(), pr);
            ordered.push(pr.url.clone());
        }
    }
    // Unarchive signal: the prior poll stamped the PR archived and it is not archived now.
    let mut unarchiving_prs = BTreeSet::new();
    let mut unarchiving_features = BTreeSet::new();
    for feature in tracking.features.iter().filter(|f| !f.archived) {
        for pr in &feature.prs {
            if prior.prs.get(&pr.url).is_some_and(|e| e.archived) {
                unarchiving_prs.insert(pr.url.clone());
                unarchiving_features.insert(feature.name.clone());
            }
        }
    }

    // Fetch set, grouped by repo in first-appearance order.
    let mut groups: Vec<(String, Vec<(String, i64)>)> = Vec::new();
    for url in &ordered {
        if archived_by_url[url] {
            continue; // D19: archived PRs are not fetched
        }
        let (repo, number) = match parse_pr_url(url) {
            Ok(x) => x,
            Err(e) => {
                out.failures.insert(url.clone(), e);
                continue;
            }
        };
        if prior
            .prs
            .get(url)
            .and_then(snapshot_state)
            .is_some_and(|s| s != "OPEN")
        {
            continue; // terminal snapshots are never refetched
        }
        match groups.iter_mut().find(|(r, _)| *r == repo) {
            Some((_, refs)) => refs.push((url.clone(), number)),
            None => groups.push((repo, vec![(url.clone(), number)])),
        }
    }

    // Start from the prior state; carried entries keep their lifecycle fields.
    let mut next = State {
        state_version: 1,
        generated_at: prior.generated_at,
        poll_error: prior.poll_error.clone(),
        poll_error_at: prior.poll_error_at,
        prs: prior.prs.clone(),
        features: prior.features.clone(),
        ..State::default()
    };

    let mut fetched: BTreeMap<String, PullRequest> = BTreeMap::new();
    let mut baseline: BTreeSet<String> = BTreeSet::new();
    for (repo, refs) in &groups {
        let numbers: Vec<i64> = refs.iter().map(|(_, n)| *n).collect();
        let prs = match gh.fetch_prs(repo, &numbers) {
            Ok(prs) => prs,
            Err(e) => {
                out.failures.insert(repo.clone(), e.to_string());
                continue;
            }
        };
        let mut by_number: BTreeMap<i64, PullRequest> = BTreeMap::new();
        for pr in prs {
            by_number.entry(pr.number).or_insert(pr);
        }
        let missing = numbers
            .iter()
            .filter(|n| !by_number.contains_key(n))
            .count();
        if missing > 0 {
            out.failures.insert(
                repo.clone(),
                format!("{repo}: fetch returned {} of {} PRs (missing snapshots treated as failure, prior state kept)", numbers.len() - missing, numbers.len()),
            );
            continue;
        }
        for (url, number) in refs {
            let pr = by_number[number].clone();
            let prior_entry = prior.prs.get(url);
            let has_snapshot = prior_entry.and_then(snapshot_state).is_some();
            let is_baseline = !has_snapshot && is_terminal(&pr.state);
            let mut entry = prior_entry.cloned().unwrap_or_default();
            entry.snapshot = Some(
                serde_norway::to_value(&pr).map_err(|e| fail(format!("encode snapshot: {e}")))?,
            );
            entry.last_poll_at = Some(now_time);
            if is_baseline {
                entry.baseline = true;
                baseline.insert(url.clone());
            }
            next.prs.insert(url.clone(), entry);
            fetched.insert(url.clone(), pr);
            out.fetched += 1;
        }
    }

    // GC: untracked PRs and features go; schedule state for removed names goes.
    next.prs.retain(|u, _| tracked_urls.contains(u));
    next.features
        .retain(|name, _| tracked_features.contains(name));
    for (url, entry) in next.prs.iter_mut() {
        let current = pr_cfg
            .get(url)
            .map_or(serde_json::Value::Null, |p| p.schedules.clone());
        prune_schedules(&mut entry.schedules, &current);
    }
    for feature in &tracking.features {
        if let Some(state) = next.features.get_mut(&feature.name) {
            prune_schedules(&mut state.schedules, &feature.schedules);
        }
    }

    // Archived stamp (D19, settle rule): see the Go comment in poll.go.
    for feature in &tracking.features {
        for pr in &feature.prs {
            let Some(entry) = next.prs.get_mut(&pr.url) else {
                if feature.archived {
                    next.prs.insert(
                        pr.url.clone(),
                        StatePr {
                            archived: true,
                            ..StatePr::default()
                        },
                    );
                }
                continue;
            };
            if feature.archived {
                entry.archived = true;
                continue;
            }
            let was_fetched = fetched.contains_key(&pr.url);
            let prior_entry = prior.prs.get(&pr.url);
            let settled = was_fetched
                || prior_entry.is_none_or(|p| {
                    !p.archived || snapshot_state(p).is_none_or(|s| is_terminal(&s))
                });
            entry.archived = !settled;
        }
    }

    // Detection, PR by PR in tracking order.
    let counts: BTreeMap<String, Counts> = tracking
        .features
        .iter()
        .map(|f| (f.name.clone(), feature_counts(&next, f)))
        .collect();
    let mut builder = Builder::new(&cfg, counts);
    builder.scan_bindable(&tracking);
    let mut events: Vec<Fired> = Vec::new();
    let mut derived: BTreeMap<String, DerivedView> = BTreeMap::new();
    for feature in tracking.features.iter().filter(|f| !f.archived) {
        for pr in &feature.prs {
            let Some(current) = fetched.get(&pr.url) else {
                continue;
            };
            let Some(repo) = repo_of(&pr.url) else {
                continue;
            };
            let prior_entry = prior.prs.get(&pr.url).cloned().unwrap_or_default();
            let unarchiving = unarchiving_prs.contains(&pr.url);
            let mut previous = snapshot_pr(&prior_entry);
            let (mut crs, mut waiting, mut reminded, mut epoch) = (
                prior_entry.cr_reviewers.clone(),
                prior_entry.waiting_since,
                prior_entry.last_reminded_at,
                prior_entry.unresolved_epoch,
            );
            let mut values: BTreeMap<String, EventValue> = prior_entry.event_values.clone();
            let mut last_poll = prior_entry.last_poll_at;
            if unarchiving {
                previous = None;
                crs = Vec::new();
                waiting = None;
                reminded = None;
                epoch = 0;
                values = BTreeMap::new();
                last_poll = Some(now_time);
            }
            let tracked = TrackedPr {
                url: pr.url.clone(),
                stack: pr.stack,
                self_reviewed_at: pr.self_reviewed_at,
                team_asked_at: pr.team_asked_at,
                snoozed_until: pr.snoozed_until,
                reminder: pr.reminder.clone(),
            };
            let detected = engine::detect(
                &engine::Input {
                    url: pr.url.clone(),
                    feature: feature.name.clone(),
                    repo: repo.clone(),
                    previous,
                    current: current.clone(),
                    tracked,
                    require_ci: cfg.require_ci(&repo),
                    feature_reminder: feature.reminder.clone(),
                    config_reminder: cfg.reminder.clone(),
                    persisted_cr_reviewers: crs,
                    waiting_since: waiting,
                    last_reminded_at: reminded,
                    unresolved_epoch: epoch,
                    event_values: values,
                    before_siblings: stack_siblings(
                        feature,
                        &repo,
                        &prior.prs,
                        prior_entry.stack_blocked_by,
                    ),
                    after_siblings: stack_siblings(feature, &repo, &next.prs, 0),
                    baseline: baseline.contains(&pr.url),
                    unarchiving,
                    last_poll_at: last_poll,
                },
                now,
            );
            let entry = next.prs.entry(pr.url.clone()).or_default();
            entry.waiting_since = detected.waiting_since;
            entry.last_reminded_at = detected.last_reminded_at;
            entry.unresolved_epoch = detected.unresolved_epoch;
            entry.event_values = detected.event_values;
            entry.cr_reviewers = detected.cr_reviewers;
            entry.stack_blocked_by = detected.stack_blocked_by;
            derived.insert(pr.url.clone(), detected.derived.clone());
            for ev in detected.events {
                events.push(builder.resolve_pr(ev, feature, pr));
            }
        }
    }

    // Feature aggregates, after every PR's detection and before the write.
    for feature in &tracking.features {
        let inputs: Vec<FeaturePr> = feature
            .prs
            .iter()
            .map(|pr| FeaturePr {
                url: pr.url.clone(),
                self_reviewed: pr.self_reviewed_at.is_some(),
                team_asked: pr.team_asked_at.is_some(),
                current: next.prs.get(&pr.url).and_then(snapshot_pr),
                prior: prior.prs.get(&pr.url).and_then(snapshot_pr),
                derived: derived.get(&pr.url).cloned().unwrap_or_default(),
                fetched: fetched.contains_key(&pr.url),
            })
            .collect();
        if unarchiving_features.contains(&feature.name)
            && let Some(state) = next.features.get_mut(&feature.name)
        {
            state.aggregates.clear();
        }
        let prior_aggs = next
            .features
            .get(&feature.name)
            .map(|s| s.aggregates.clone())
            .unwrap_or_default();
        let detection = features::detect(&feature.name, feature.archived, &inputs, &prior_aggs);
        let Some(aggregates) = detection.aggregates else {
            continue;
        };
        next.features
            .entry(feature.name.clone())
            .or_default()
            .aggregates = aggregates;
        for ev in detection.events {
            events.push(builder.resolve_feature(ev, feature));
        }
    }

    // Schedules: slots spent here land in the same write.
    let mut dropped: Vec<Dropped> = Vec::new();
    {
        let mut pass = schedule::Pass {
            tracking: &tracking,
            next: &mut next,
            prior: &prior,
            now,
            fetched: &fetched,
            derived: &derived,
            unarchiving_prs: &unarchiving_prs,
            unarchiving_features: &unarchiving_features,
            builder: &mut builder,
            events: &mut events,
            dropped: &mut dropped,
        };
        schedule::run(&mut pass);
    }
    out.dropped = dropped;

    // Merged-removal candidates: every MERGED PR in an on_merged=remove, non-archived feature.
    for feature in tracking
        .features
        .iter()
        .filter(|f| !f.archived && on_merged_remove(&f.on_merged))
    {
        for pr in &feature.prs {
            if next.prs.get(&pr.url).and_then(snapshot_state).as_deref() == Some("MERGED") {
                out.merged_removals
                    .push((pr.url.clone(), feature.name.clone()));
            }
        }
    }

    out.skipped.extend(std::mem::take(&mut builder.skipped));
    out.events = events;

    // Backoff bookkeeping (Go PollOnce tail).
    let base = clamp_interval(cfg.poll_interval_seconds);
    if out.failures.is_empty() {
        next.generated_at = Some(now_time);
        next.poll_error = String::new();
        next.poll_error_at = None;
        next.consecutive_poll_failures = 0;
        next.next_poll_delay_seconds = 0;
    } else {
        next.poll_error_at = Some(now_time);
        next.poll_error = format_poll_error(now, &out.failures);
        next.consecutive_poll_failures = prior.consecutive_poll_failures + 1;
        next.next_poll_delay_seconds = backoff_seconds(base, next.consecutive_poll_failures);
    }
    out.poll_error = next.poll_error.clone();
    out.consecutive_poll_failures = next.consecutive_poll_failures;
    out.next_poll_delay_seconds = next.next_poll_delay_seconds;

    next.save(dir)
        .map_err(|e| fail(format!("poll: save state.yaml: {e}")))?;
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pr_url_must_be_the_canonical_form() {
        assert_eq!(
            parse_pr_url("https://github.com/acme/widgets/pull/101"),
            Ok(("acme/widgets".into(), 101))
        );
        for bad in [
            "http://github.com/acme/widgets/pull/101",
            "https://github.com/acme/widgets/pull/0",
            "https://github.com/acme/widgets/pull/x",
            "https://github.com/acme/widgets/issues/1",
            "https://github.com/acme/widgets/pull/1?x=1",
            "https://github.com/acme/widgets/pull/1/files",
        ] {
            assert!(parse_pr_url(bad).is_err(), "{bad} must be rejected");
        }
    }

    #[test]
    fn interval_clamps_and_backoff_doubles_to_the_cap() {
        assert_eq!(clamp_interval(0), DEFAULT_POLL_INTERVAL_SECONDS);
        assert_eq!(clamp_interval(5), MIN_POLL_INTERVAL_SECONDS);
        assert_eq!(clamp_interval(99_999), MAX_POLL_INTERVAL_SECONDS);
        assert_eq!(backoff_seconds(90, 0), 90);
        assert_eq!(backoff_seconds(90, 1), 180);
        assert_eq!(backoff_seconds(90, 2), 360);
        assert_eq!(backoff_seconds(90, 50), MAX_BACKOFF_SECONDS);
    }
}
