//! Schedules inside one poll (Go `poll/schedule.go`, SPEC-HOOKS-V2 section 6,
//! D3/D4/D23/D27). Slots are spent in the same `state.yaml` write as the
//! snapshots, so a fired slot is at-most-once.

use crate::config::{FeatureCfg, PrCfg, Tracking};
use crate::snapshot::{Builder, Fired};
use crate::state::{ScheduleState, State};
use chrono::{DateTime, TimeDelta, Utc};
use prm_core::PullRequest;
use prm_core::engine::{DerivedView, SchedulePr, context_for_schedule};
use serde_json::Value;
use std::collections::{BTreeMap, BTreeSet};

/// One dropped-slot summary for one poll (Go `ScheduleDropped`, D27).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Dropped {
    pub feature: String,
    pub pr_url: String,
    pub schedule: String,
    /// `pr` for a PR schedule, `feature` for a feature schedule.
    pub scope: &'static str,
    pub expired: i64,
    pub superseded: i64,
}

/// Outcome of evaluating one schedule (Go `scheduleEvaluation`).
#[derive(Debug, Clone, PartialEq)]
pub struct Evaluation {
    pub fire: bool,
    pub expired: i64,
    pub superseded: i64,
    pub state: ScheduleState,
}

/// Go `parseScheduleExpiry`: `""` and `0` mean no expiry; negative or malformed is an error.
pub fn parse_expiry(raw: &str) -> Result<Option<TimeDelta>, String> {
    let s = raw.trim();
    if s.is_empty() {
        return Ok(None);
    }
    let body = s.strip_prefix('+').unwrap_or(s);
    if body.starts_with('-') {
        return Err(format!("negative expiry {raw:?}"));
    }
    if body == "0" {
        return Ok(None);
    }
    let units = [
        ("ns", 1.0),
        ("us", 1e3),
        ("µs", 1e3),
        ("ms", 1e6),
        ("s", 1e9),
        ("m", 60e9),
        ("h", 3600e9),
    ];
    let mut rest = body;
    let mut nanos = 0f64;
    if rest.is_empty() {
        return Err(format!("bad expiry {raw:?}"));
    }
    while !rest.is_empty() {
        let end = rest
            .find(|c: char| !(c.is_ascii_digit() || c == '.'))
            .unwrap_or(rest.len());
        let (num, tail) = rest.split_at(end);
        let value: f64 = num.parse().map_err(|_| format!("bad expiry {raw:?}"))?;
        let unit_end = tail
            .find(|c: char| c.is_ascii_digit() || c == '.')
            .unwrap_or(tail.len());
        let (unit, next) = tail.split_at(unit_end);
        let scale = units
            .iter()
            .find(|(name, _)| *name == unit)
            .map(|(_, scale)| *scale)
            .ok_or_else(|| format!("bad expiry {raw:?}: unknown unit {unit:?}"))?;
        nanos += value * scale;
        rest = next;
    }
    // Go: a zero duration (`0s`) is no expiry.
    Ok((nanos > 0.0).then(|| TimeDelta::nanoseconds(nanos as i64)))
}

/// Go `evaluateSchedule`. `next` yields the first slot after a cursor.
/// `stored` is `None` when the schedule has no state yet.
pub fn evaluate(
    cron: &str,
    timezone: &str,
    stored: Option<&ScheduleState>,
    now: DateTime<Utc>,
    reset: bool,
    next: &dyn Fn(DateTime<Utc>) -> Option<DateTime<Utc>>,
    expiry: Option<TimeDelta>,
) -> Evaluation {
    let (cron, timezone) = (cron.trim(), timezone.trim());
    let fresh = |slot: DateTime<Utc>| Evaluation {
        fire: false,
        expired: 0,
        superseded: 0,
        state: ScheduleState {
            last_fired_slot: Some(prm_core::Time(slot.fixed_offset())),
            cron: cron.into(),
            timezone: timezone.into(),
        },
    };
    let Some(stored) = stored.filter(|s| {
        !reset
            && s.last_fired_slot.is_some()
            && s.cron.trim() == cron
            && s.timezone.trim() == timezone
    }) else {
        // No usable watermark: baseline at now, fire nothing.
        return fresh(now);
    };
    let mut cursor = stored
        .last_fired_slot
        .as_ref()
        .map_or(now, |t| t.0.with_timezone(&Utc));
    let (mut expired, mut remaining) = (0i64, 0i64);
    let mut latest = None;
    while let Some(slot) = next(cursor) {
        if slot <= cursor || slot > now {
            break;
        }
        match expiry {
            Some(limit) if now.signed_duration_since(slot) > limit => expired += 1,
            _ => {
                remaining += 1;
                latest = Some(slot);
            }
        }
        cursor = slot;
    }
    Evaluation {
        fire: latest.is_some(),
        expired,
        superseded: (remaining - 1).max(0),
        state: ScheduleState {
            last_fired_slot: Some(prm_core::Time(cursor.fixed_offset())),
            cron: cron.into(),
            timezone: timezone.into(),
        },
    }
}

fn str_of(v: &Value, key: &str) -> String {
    v.get(key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

fn sorted_names(schedules: &Value) -> Vec<String> {
    let mut names: Vec<String> = schedules
        .as_object()
        .map(|m| m.keys().cloned().collect())
        .unwrap_or_default();
    names.sort();
    names
}

/// Everything one poll's schedule pass reads and writes.
pub struct Pass<'a> {
    pub tracking: &'a Tracking,
    pub next: &'a mut State,
    pub prior: &'a State,
    pub now: DateTime<Utc>,
    pub fetched: &'a BTreeMap<String, PullRequest>,
    pub derived: &'a BTreeMap<String, DerivedView>,
    pub unarchiving_prs: &'a BTreeSet<String>,
    pub unarchiving_features: &'a BTreeSet<String>,
    pub builder: &'a mut Builder,
    pub events: &'a mut Vec<Fired>,
    pub dropped: &'a mut Vec<Dropped>,
}

/// Parses one schedule's cron, timezone and expiry; a failure records a skip.
struct Parsed {
    next: Box<dyn Fn(DateTime<Utc>) -> Option<DateTime<Utc>>>,
    expiry: Option<TimeDelta>,
}

fn parse_schedule(
    builder: &mut Builder,
    feature: &str,
    pr_url: &str,
    name: &str,
    cfg: &Value,
) -> Option<Parsed> {
    let cron = str_of(cfg, "cron");
    let tz = str_of(cfg, "timezone");
    let schedule = match prm_core::cron::parse(&cron, &tz) {
        Ok(s) => s,
        Err(e) => {
            builder.skip(format!(
                "{feature} {pr_url} schedules {name}: bad cron/timezone: {e}: schedule skipped"
            ));
            return None;
        }
    };
    let expiry = match parse_expiry(&str_of(cfg, "expiry")) {
        Ok(x) => x,
        Err(e) => {
            builder.skip(format!(
                "{feature} {pr_url} schedules {name}: bad expiry: {e}: schedule skipped"
            ));
            return None;
        }
    };
    Some(Parsed {
        next: Box::new(move |c| schedule.next(&c)),
        expiry,
    })
}

fn record(
    pass: &mut Pass,
    feature: &str,
    pr_url: &str,
    name: &str,
    scope: &'static str,
    ev: &Evaluation,
) {
    if ev.expired == 0 && ev.superseded == 0 {
        return;
    }
    pass.dropped.push(Dropped {
        feature: feature.into(),
        pr_url: pr_url.into(),
        schedule: name.into(),
        scope,
        expired: ev.expired,
        superseded: ev.superseded,
    });
}

/// Go `runSchedules`: every feature's schedules, then its PRs', in tracking order.
pub fn run(pass: &mut Pass) {
    let features = pass.tracking.features.clone();
    for feature in &features {
        if feature.archived {
            continue; // D19: archived entries evaluate nothing
        }
        evaluate_feature(pass, feature);
        for pr in &feature.prs {
            evaluate_pr(pass, feature, pr);
        }
    }
}

fn evaluate_feature(pass: &mut Pass, feature: &FeatureCfg) {
    if feature.schedules.as_object().is_none_or(|m| m.is_empty()) {
        return;
    }
    for pr in &feature.prs {
        if pass.fetched.contains_key(&pr.url) {
            continue;
        }
        let terminal = pass
            .prior
            .prs
            .get(&pr.url)
            .and_then(|e| e.snapshot.as_ref())
            .and_then(state_of);
        if terminal.is_some_and(|s| s == "MERGED" || s == "CLOSED") {
            continue;
        }
        return; // suppressed this poll: no slot moves, no records
    }
    let reset = pass.unarchiving_features.contains(&feature.name);
    for name in sorted_names(&feature.schedules) {
        let cfg = &feature.schedules[&name];
        let mode = str_of(cfg, "mode");
        if !matches!(mode.as_str(), "" | "feature" | "per_pr") {
            pass.builder.skip(format!(
                "{} schedules {name}: invalid schedule mode {mode:?}: schedule skipped",
                feature.name
            ));
            continue;
        }
        let Some(parsed) = parse_schedule(pass.builder, &feature.name, "", &name, cfg) else {
            continue;
        };
        let stored = pass
            .next
            .features
            .get(&feature.name)
            .and_then(|f| f.schedules.get(&name))
            .cloned();
        let ev = evaluate(
            &str_of(cfg, "cron"),
            &str_of(cfg, "timezone"),
            stored.as_ref(),
            pass.now,
            reset,
            &*parsed.next,
            parsed.expiry,
        );
        let entry = pass.next.features.entry(feature.name.clone()).or_default();
        entry.schedules.insert(name.clone(), ev.state.clone());
        record(pass, &feature.name, "", &name, "feature", &ev);
        if !ev.fire {
            continue;
        }
        if mode == "per_pr" {
            fan_out(pass, feature, &name, cfg);
            continue;
        }
        let ctx = prm_core::engine::Context {
            event: "schedule_due".into(),
            feature: feature.name.clone(),
            schedule: name.clone(),
            ..Default::default()
        };
        let actions = actions_of(cfg);
        pass.events.push(
            pass.builder
                .schedule_event_feature(ctx, feature, &name, &actions),
        );
    }
}

/// D4: one run per universe-A PR (fresh, OPEN, not a draft), sharing the feature's slot.
fn fan_out(pass: &mut Pass, feature: &FeatureCfg, name: &str, cfg: &Value) {
    let actions = actions_of(cfg);
    for pr in &feature.prs {
        let Some(snap) = pass.fetched.get(&pr.url) else {
            continue;
        };
        if snap.state != "OPEN" || snap.is_draft {
            continue;
        }
        let Some(derived) = pass.derived.get(&pr.url) else {
            pass.builder.skip(format!("{} {} schedules {name}: fetched PR has no derived result this poll: schedule run skipped", feature.name, pr.url));
            continue;
        };
        let Some(repo) = crate::poll::repo_of(&pr.url) else {
            continue;
        };
        let Some(entry_waiting) = pass.next.prs.get(&pr.url).map(|e| e.waiting_since) else {
            pass.builder.skip(format!(
                "{} {} schedules {name}: no state entry for fetched PR: schedule run skipped",
                feature.name, pr.url
            ));
            continue;
        };
        let ctx = pr_context(pass, feature, pr, name, &repo, snap, derived, entry_waiting);
        pass.events.push(
            pass.builder
                .schedule_event_pr(ctx, feature, pr, name, &actions, true),
        );
    }
}

fn evaluate_pr(pass: &mut Pass, feature: &FeatureCfg, pr: &PrCfg) {
    if pr.schedules.as_object().is_none_or(|m| m.is_empty()) {
        return;
    }
    let Some(snap) = pass.fetched.get(&pr.url) else {
        return;
    };
    if snap.state == "MERGED" || snap.state == "CLOSED" {
        return; // terminal: slot frozen (D23)
    }
    let Some(repo) = crate::poll::repo_of(&pr.url) else {
        return;
    };
    let reset = pass.unarchiving_prs.contains(&pr.url);
    for name in sorted_names(&pr.schedules) {
        let cfg = &pr.schedules[&name];
        if !str_of(cfg, "mode").is_empty() {
            pass.builder.skip(format!(
                "{} {} schedules {name}: PR schedule with mode: schedule skipped",
                feature.name, pr.url
            ));
            continue;
        }
        let Some(parsed) = parse_schedule(pass.builder, &feature.name, &pr.url, &name, cfg) else {
            continue;
        };
        let Some(entry) = pass.next.prs.get(&pr.url) else {
            continue;
        };
        let Some(derived) = pass.derived.get(&pr.url) else {
            pass.builder.skip(format!("{} {} schedules {name}: fetched PR has no derived result this poll: schedule skipped", feature.name, pr.url));
            continue;
        };
        let waiting = entry.waiting_since;
        let stored = entry.schedules.get(&name).cloned();
        let ev = evaluate(
            &str_of(cfg, "cron"),
            &str_of(cfg, "timezone"),
            stored.as_ref(),
            pass.now,
            reset,
            &*parsed.next,
            parsed.expiry,
        );
        let snap = snap.clone();
        let derived = derived.clone();
        if let Some(entry) = pass.next.prs.get_mut(&pr.url) {
            entry.schedules.insert(name.clone(), ev.state.clone());
        }
        record(pass, &feature.name, &pr.url, &name, "pr", &ev);
        if !ev.fire {
            continue;
        }
        let ctx = pr_context(pass, feature, pr, &name, &repo, &snap, &derived, waiting);
        let actions = actions_of(cfg);
        pass.events.push(
            pass.builder
                .schedule_event_pr(ctx, feature, pr, &name, &actions, false),
        );
    }
}

#[allow(clippy::too_many_arguments)]
fn pr_context(
    pass: &Pass,
    feature: &FeatureCfg,
    pr: &PrCfg,
    name: &str,
    repo: &str,
    snap: &PullRequest,
    derived: &DerivedView,
    waiting_since: Option<prm_core::Time>,
) -> prm_core::engine::Context {
    context_for_schedule(&SchedulePr {
        url: &pr.url,
        feature: &feature.name,
        repo,
        schedule: name,
        current: snap,
        stack: pr.stack,
        derived,
        waiting_since,
        now: pass.now,
    })
}

/// The `actions:` list of one schedule (missing or non-list is empty).
fn actions_of(cfg: &Value) -> Vec<Value> {
    cfg.get("actions")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default()
}

/// The `state` of a stored snapshot, when it has a non-empty one.
pub fn state_of(snapshot: &serde_norway::Value) -> Option<String> {
    snapshot
        .get("state")
        .and_then(|s| s.as_str())
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;

    #[test]
    fn expiry_forms() {
        assert_eq!(parse_expiry("").unwrap(), None);
        assert_eq!(parse_expiry("0").unwrap(), None);
        assert_eq!(parse_expiry("90m").unwrap(), Some(TimeDelta::minutes(90)));
        assert_eq!(parse_expiry("1h30m").unwrap(), Some(TimeDelta::minutes(90)));
        assert!(parse_expiry("-1h").is_err());
        assert!(parse_expiry("soon").is_err());
    }

    #[test]
    fn first_sight_baselines_at_now_and_fires_nothing() {
        let now = Utc.with_ymd_and_hms(2026, 12, 17, 10, 0, 0).unwrap();
        let every_slot = |from: DateTime<Utc>| Some(from + TimeDelta::minutes(30));
        let ev = evaluate("*/30 * * * *", "", None, now, false, &every_slot, None);
        assert!(!ev.fire);
        assert_eq!(
            ev.state.last_fired_slot.map(|t| t.0.with_timezone(&Utc)),
            Some(now)
        );
    }

    #[test]
    fn due_slots_fire_the_latest_and_count_the_rest_as_superseded() {
        let watermark = Utc.with_ymd_and_hms(2026, 12, 17, 10, 0, 0).unwrap();
        let stored = ScheduleState {
            last_fired_slot: Some(prm_core::Time(watermark.fixed_offset())),
            cron: "*/30 * * * *".into(),
            timezone: String::new(),
        };
        let now = watermark + TimeDelta::minutes(90);
        let every_slot = |from: DateTime<Utc>| Some(from + TimeDelta::minutes(30));
        let ev = evaluate(
            "*/30 * * * *",
            "",
            Some(&stored),
            now,
            false,
            &every_slot,
            None,
        );
        assert!(ev.fire);
        assert_eq!(
            ev.superseded, 2,
            "three due slots: one fires, two are superseded"
        );
        assert_eq!(
            ev.state.last_fired_slot.map(|t| t.0.with_timezone(&Utc)),
            Some(now)
        );
    }
}
