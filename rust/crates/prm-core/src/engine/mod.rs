//! Port of Go `internal/engine` event detection (`events.go`, `events_types.go`).
//! `detect` is pure: the previous snapshot and the stored state go in, and the
//! events and the new state come out. The Go comments in `events.go` hold the
//! reasoning for the D17 dedup rule and the reminder clock.

mod dims;
mod reminder;
mod review;

use crate::derive::{Sibling, derive};
use crate::{PullRequest, Reminder, Time, TrackedPr};
use chrono::{DateTime, Utc};
use reminder::update_lifecycle;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

pub(crate) type Ts = DateTime<Utc>;

/// Go `Time` to a UTC instant; Go's zero time reads as unset.
pub(crate) fn to_ts(t: Time) -> Option<Ts> {
    (!t.is_zero()).then(|| t.0.with_timezone(&Utc))
}

/// Stored two-value dedup state for one event (Go `store.EventValue`).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct EventValue {
    pub observed: String,
    pub fired: String,
}

/// Hook rendering context for one event (Go `EventContext`, JSON keys).
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Context {
    pub event: String,
    pub pr_url: String,
    pub pr_number: i64,
    pub title: String,
    pub repo: String,
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reviewer: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub reviewers: Vec<String>,
    /// PR author; set for Review-tab rows only (`{{author}}`).
    #[serde(skip_serializing_if = "String::is_empty")]
    pub author: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub failing_checks: Vec<String>,
    pub unresolved_count: i64,
    pub waiting_hours: i64,
    pub status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub from_status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub to_status: String,
    pub stack_position: i64,
    #[serde(skip_serializing_if = "is_zero")]
    pub blocked_by: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub config_dir: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub head_ref_oid: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub base_ref_oid: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub approving_reviewers: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub changes_requested_reviewers: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub schedule: String,
    #[serde(skip_serializing_if = "is_zero")]
    pub feature_pr_count: i64,
    #[serde(skip_serializing_if = "is_zero")]
    pub feature_open_count: i64,
    #[serde(skip_serializing_if = "is_zero")]
    pub feature_merged_count: i64,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub prs: Vec<String>,
}

fn is_zero(n: &i64) -> bool {
    *n == 0
}

/// One detected event (Go `Event`). `dedup_key` is empty for `reminder_due`.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct Event {
    pub event: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub dedup_key: String,
    pub context: Context,
}

/// Everything detection needs for one PR (Go `DetectInput`).
#[derive(Clone, Debug, Default)]
pub struct Input {
    pub url: String,
    pub feature: String,
    pub repo: String,
    /// `None` when the PR has no prior snapshot.
    pub previous: Option<PullRequest>,
    pub current: PullRequest,
    pub tracked: TrackedPr,
    pub require_ci: bool,
    pub feature_reminder: Option<Reminder>,
    pub config_reminder: Reminder,
    pub persisted_cr_reviewers: Vec<String>,
    pub waiting_since: Option<Time>,
    pub last_reminded_at: Option<Time>,
    pub unresolved_epoch: i64,
    pub event_values: BTreeMap<String, EventValue>,
    pub before_siblings: Vec<Sibling>,
    pub after_siblings: Vec<Sibling>,
    /// First-ever terminal snapshot: detection is silent.
    pub baseline: bool,
    /// First poll after unarchiving: `pr_added` does not fire.
    pub unarchiving: bool,
    pub last_poll_at: Option<Time>,
}

/// The per-PR derivation detection made this poll (Go `DetectResult.After`),
/// read by feature aggregates and schedule contexts.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct DerivedView {
    /// `green`, `failed`, `ci_pending` or `none`.
    pub ci: String,
    pub ready: bool,
    /// Effective changes-requested (decision not bypassed by a full re-request).
    pub changes_requested: bool,
    /// Primary status name (Go `Derived.Status`).
    pub status: String,
    pub failing_checks: Vec<String>,
    /// Lowest blocking PR number, 0 if none.
    pub blocked_by: i64,
}

/// Inputs for a schedule's PR context (Go `SchedulePRContextInput`).
pub struct SchedulePr<'a> {
    pub url: &'a str,
    pub feature: &'a str,
    pub repo: &'a str,
    pub schedule: &'a str,
    pub current: &'a PullRequest,
    pub stack: i64,
    pub derived: &'a DerivedView,
    pub waiting_since: Option<Time>,
    pub now: Ts,
}

/// Go `PRContextForSchedule`: the PR context of one fired `schedule_due` run.
pub fn context_for_schedule(input: &SchedulePr) -> Context {
    let curr = input.current;
    let waiting_hours = input
        .waiting_since
        .and_then(to_ts)
        .filter(|w| input.now > *w)
        .map_or(0, |w| (input.now - w).num_hours());
    Context {
        event: "schedule_due".into(),
        pr_url: if input.url.is_empty() {
            curr.url.clone()
        } else {
            input.url.into()
        },
        pr_number: curr.number,
        title: curr.title.clone(),
        repo: input.repo.into(),
        feature: input.feature.into(),
        reviewers: review::pending_reviewer_names(&curr.review_requests),
        failing_checks: input.derived.failing_checks.clone(),
        unresolved_count: curr.unresolved_thread_count,
        waiting_hours,
        status: input.derived.status.clone(),
        stack_position: input.stack,
        blocked_by: input.derived.blocked_by,
        head_ref_oid: curr.head_ref_oid.clone(),
        base_ref_oid: curr.base_ref_oid.clone(),
        approving_reviewers: review::approving_reviewers(curr),
        changes_requested_reviewers: crate::derive::current_cr_reviewers(curr),
        schedule: input.schedule.into(),
        ..Default::default()
    }
}

/// The result of one detection (Go `DetectResult`), with the new lifecycle state.
#[derive(Clone, Debug, Default, PartialEq, Serialize)]
pub struct Output {
    pub events: Vec<Event>,
    #[serde(skip)]
    pub derived: DerivedView,
    pub event_values: BTreeMap<String, EventValue>,
    pub waiting_since: Option<Time>,
    pub last_reminded_at: Option<Time>,
    pub unresolved_epoch: i64,
    pub cr_reviewers: Vec<String>,
    pub stack_blocked_by: i64,
}

fn is_terminal(state: &str) -> bool {
    state == "MERGED" || state == "CLOSED"
}

fn time_out(t: Option<Ts>) -> Option<Time> {
    t.map(|t| Time(t.fixed_offset()))
}

/// Go `Detect`: runs SPEC 7.2 event detection and the SPEC 7.3 reminder clock for one PR.
pub fn detect(input: &Input, now: Ts) -> Output {
    let curr = &input.current;
    let tracked = &input.tracked;
    let after = derive(
        curr,
        tracked,
        input.require_ci,
        &input.persisted_cr_reviewers,
        &input.after_siblings,
        now,
    );
    let before = input.previous.as_ref().map(|p| {
        derive(
            p,
            tracked,
            input.require_ci,
            &input.persisted_cr_reviewers,
            &input.before_siblings,
            now,
        )
    });
    let mut epoch = input.unresolved_epoch;
    if input
        .previous
        .as_ref()
        .is_some_and(|p| curr.unresolved_thread_count < p.unresolved_thread_count)
    {
        epoch += 1;
    }
    let dims = dims::dimensions(
        input,
        &after,
        before.as_ref(),
        epoch,
        &input.event_values,
        now,
    );
    let mut values = input.event_values.clone();
    let mut out = Output {
        event_values: BTreeMap::new(),
        unresolved_epoch: epoch,
        cr_reviewers: after.updated_cr_reviewers.clone(),
        ..Output::default()
    };
    out.derived = DerivedView {
        ci: after.ci.to_string(),
        ready: after.ready,
        changes_requested: after.changes_requested,
        status: after.status.to_string(),
        failing_checks: after.failing_checks.clone(),
        blocked_by: after.blocked_by,
    };

    // Silent baseline: an already-terminal first snapshot seeds and fires nothing.
    if input.baseline || (input.previous.is_none() && is_terminal(&curr.state)) {
        for d in &dims {
            values
                .entry(d.name.to_string())
                .or_insert_with(|| EventValue {
                    observed: d.cur.clone(),
                    fired: d.cur.clone(),
                });
        }
        out.event_values = values;
        return out;
    }

    let lifecycle = update_lifecycle(input, &after, now);
    out.waiting_since = time_out(lifecycle.waiting_since);
    out.last_reminded_at = time_out(lifecycle.last_reminded_at);
    if curr.state == "OPEN" && after.stack_blocked() {
        out.stack_blocked_by = after.lowest_position_blocker;
    }
    let waiting_hours = lifecycle
        .waiting_since
        .filter(|w| now > *w)
        .map_or(0, |w| (now - w).num_hours());

    let context =
        |reviewer: String, blocked_by: i64, approvers: Vec<String>, crs: Vec<String>| Context {
            event: String::new(),
            pr_url: if input.url.is_empty() {
                curr.url.clone()
            } else {
                input.url.clone()
            },
            pr_number: curr.number,
            title: curr.title.clone(),
            repo: input.repo.clone(),
            feature: input.feature.clone(),
            reviewer,
            reviewers: review::pending_reviewer_names(&curr.review_requests),
            failing_checks: after.failing_checks.clone(),
            unresolved_count: curr.unresolved_thread_count,
            waiting_hours,
            status: after.status.to_string(),
            from_status: String::new(),
            to_status: String::new(),
            stack_position: tracked.stack,
            blocked_by,
            head_ref_oid: curr.head_ref_oid.clone(),
            base_ref_oid: curr.base_ref_oid.clone(),
            approving_reviewers: approvers,
            changes_requested_reviewers: crs,
            ..Default::default()
        };

    // Dimension events keep poll order; status_changed is deferred past reminder_due.
    let mut events = Vec::new();
    let mut deferred_status = None;
    for d in &dims {
        if !reminder::apply_d17(&mut values, d) {
            continue;
        }
        let mut ctx = context(
            d.reviewer.clone(),
            d.blocked_by,
            d.approvers.clone(),
            d.cr_reviewers.clone(),
        );
        ctx.event = d.name.to_string();
        if d.name == "status_changed" {
            ctx.from_status = d.from_status.clone();
            ctx.to_status = d.to_status.clone();
            deferred_status = Some(Event {
                event: d.name.to_string(),
                dedup_key: d.cur.clone(),
                context: ctx,
            });
            continue;
        }
        events.push(Event {
            event: d.name.to_string(),
            dedup_key: d.cur.clone(),
            context: ctx,
        });
    }
    if lifecycle.due {
        let mut ctx = context(String::new(), after.blocked_by, Vec::new(), Vec::new());
        ctx.event = "reminder_due".to_string();
        events.push(Event {
            event: "reminder_due".to_string(),
            dedup_key: String::new(),
            context: ctx,
        });
    }
    events.extend(deferred_status);

    out.events = events;
    out.event_values = values;
    out
}
