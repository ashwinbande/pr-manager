//! Port of Go `events_reminder.go`: the D17 two-value dedup rule and the
//! SPEC 7.3 reminder clock.

use super::dims::Dim;
use super::{EventValue, Input, Ts, to_ts};
use crate::Reminder;
use crate::derive::Derived;
use chrono::Duration;
use std::collections::BTreeMap;

/// Go `applyD17`: runs one dimension through the D17 rule. Returns whether it fires.
pub(super) fn apply_d17(values: &mut BTreeMap<String, EventValue>, dim: &Dim) -> bool {
    if !values.contains_key(dim.name) {
        values.insert(
            dim.name.to_string(),
            EventValue {
                observed: dim.cur.clone(),
                fired: dim.cur.clone(),
            },
        );
        return dim.seed_exempt && dim.cond;
    }
    let stored = values.get_mut(dim.name).expect("checked above");
    let fire = dim.cond && dim.cur != stored.fired;
    if fire || !dim.cond {
        stored.fired = dim.cur.clone();
    }
    stored.observed = dim.cur.clone();
    fire
}

pub(super) struct Lifecycle {
    pub waiting_since: Option<Ts>,
    pub last_reminded_at: Option<Ts>,
    pub due: bool,
}

impl Lifecycle {
    fn keep(input: &Input) -> Lifecycle {
        Lifecycle {
            waiting_since: input.waiting_since.and_then(to_ts),
            last_reminded_at: input.last_reminded_at.and_then(to_ts),
            due: false,
        }
    }
}

/// Go `updateReminderLifecycle` (SPEC 7.3): clear, preserve, reset, start, or keep.
pub(super) fn update_lifecycle(input: &Input, after: &Derived, now: Ts) -> Lifecycle {
    let curr = &input.current;
    let team_asked = input.tracked.team_asked_at.and_then(to_ts);
    let self_reviewed = input.tracked.self_reviewed_at.and_then(to_ts);
    let clear = after.approved
        || after.changes_requested
        || curr.is_draft
        || curr.state == "MERGED"
        || curr.state == "CLOSED";
    if clear {
        return Lifecycle {
            waiting_since: None,
            last_reminded_at: None,
            due: false,
        };
    }
    let can_run = curr.state == "OPEN"
        && !curr.is_draft
        && !after.approved
        && !after.changes_requested
        && (!curr.review_requests.is_empty() || team_asked.is_some())
        && (self_reviewed.is_some() || team_asked.is_some());
    if !can_run {
        return Lifecycle::keep(input);
    }

    let mut waiting = input.waiting_since.and_then(to_ts);
    let mut last_reminded = input.last_reminded_at.and_then(to_ts);
    match (fresh_team_asked(input, team_asked, waiting), team_asked) {
        (true, Some(ta)) => {
            waiting = Some(ta);
            last_reminded = None;
        }
        _ if waiting.is_none() => waiting = Some(now),
        _ => {}
    }

    let (timeout, repeat) = resolve_durations(input);
    let snoozed = input
        .tracked
        .snoozed_until
        .and_then(to_ts)
        .is_some_and(|s| now < s);
    if let Some(w) = waiting {
        let timed_out = now >= w + timeout;
        let repeat_open = last_reminded.is_none_or(|l| now >= l + repeat);
        if !snoozed && timed_out && repeat_open {
            return Lifecycle {
                waiting_since: waiting,
                last_reminded_at: Some(now),
                due: true,
            };
        }
    }
    Lifecycle {
        waiting_since: waiting,
        last_reminded_at: last_reminded,
        due: false,
    }
}

/// Go `freshTeamAsked`: a team-ask mark first seen by this poll, and newer
/// than the clock origin, so the clock restarts once.
fn fresh_team_asked(input: &Input, team_asked: Option<Ts>, waiting: Option<Ts>) -> bool {
    let Some(ta) = team_asked else {
        return false;
    };
    if input
        .last_poll_at
        .and_then(to_ts)
        .is_some_and(|last| ta <= last)
    {
        return false;
    }
    if waiting.is_some_and(|w| ta <= w) {
        return false;
    }
    true
}

/// Go `resolveReminderDurations`: PR, then feature, then config; 48h / 24h defaults.
fn resolve_durations(input: &Input) -> (Duration, Duration) {
    let pick = |get: fn(&Reminder) -> i64| {
        [
            input.tracked.reminder.as_ref(),
            input.feature_reminder.as_ref(),
            Some(&input.config_reminder),
        ]
        .into_iter()
        .flatten()
        .map(get)
        .find(|v| *v > 0)
    };
    let timeout = pick(|r| r.timeout_hours).unwrap_or(48);
    let repeat = pick(|r| r.repeat_hours).unwrap_or(24);
    (Duration::hours(timeout), Duration::hours(repeat))
}
