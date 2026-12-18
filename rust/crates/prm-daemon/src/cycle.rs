//! One complete poll cycle as a library call (Go `daemon.runCycle` without the
//! loop, the queue drain and the pid file): poll and state write, daemon.log
//! skip lines, dropped-slot records, hook dispatch from the poll-time snapshot,
//! and `on_merged: remove`.

use crate::config::Failed;
use crate::poll::{self, Outcome};
use crate::review;
use crate::snapshot::Fired;
use chrono::{DateTime, SecondsFormat, Utc};
use prm_core::hooks::{
    Body, DEFAULT_TIMEOUT_SECONDS, LogEntry, LogWriter, Meta, NotifyExec, Runner,
};
use prm_core::{Gh, Service, rfc3339_nano};
use std::collections::BTreeSet;
use std::io::Write;
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};

/// Everything a cycle touches from outside: the `gh` program and the notifier.
pub struct Deps {
    pub gh: Gh,
    pub notify: Box<dyn NotifyExec>,
}

/// The result of one cycle.
#[derive(Debug, Default)]
pub struct Cycle {
    pub outcome: Outcome,
    /// Hook runs that failed (spawn, render or non-zero exit), one line each.
    pub hook_failures: Vec<String>,
    /// PRs removed from tracking this cycle.
    pub removed: Vec<String>,
    /// Events whose hooks were skipped because shutdown was requested.
    pub shutdown_skipped: usize,
}

/// Runs one poll cycle against `dir`. The state write happens before any hook runs.
pub fn poll_once(dir: &Path, now: DateTime<Utc>, deps: Deps) -> Result<Cycle, Failed> {
    poll_once_until(dir, now, deps, None)
}

/// `poll_once` with a shutdown flag. If `stop` is set once the state is written,
/// no hook runs and the merged removals wait for a later poll (Go shutdown rule).
pub fn poll_once_until(
    dir: &Path,
    now: DateTime<Utc>,
    deps: Deps,
    stop: Option<&AtomicBool>,
) -> Result<Cycle, Failed> {
    let mut outcome = match poll::poll(dir, now, &deps.gh) {
        Ok(outcome) => outcome,
        Err(failed) => {
            for line in &failed.skipped {
                daemon_log(dir, now, line);
            }
            return Err(failed);
        }
    };
    let mut cycle = Cycle::default();
    for line in &outcome.skipped {
        daemon_log(dir, now, line);
    }
    let review = review::discover(dir, now, &deps.gh);
    for line in &review.log {
        daemon_log(dir, now, line);
    }
    outcome.events.extend(review.fired);
    write_dropped(dir, now, &outcome);

    let mut runner = Runner::new(dir, deps.notify);
    runner.now = Some(now);
    let mut deferred = Deferred::default();
    if stop.is_some_and(|s| s.load(Ordering::SeqCst)) && !outcome.events.is_empty() {
        cycle.shutdown_skipped = outcome.events.len();
        deferred.all = true;
    } else {
        for fired in &outcome.events {
            run_event(&runner, fired, &mut cycle, &mut deferred);
        }
    }
    remove_merged(dir, now, &outcome, &deferred, &mut cycle);
    cycle.outcome = outcome;
    Ok(cycle)
}

/// Runs skipped by a failed hook keep their merged removal for a later poll.
#[derive(Default)]
struct Deferred {
    all: bool,
    urls: BTreeSet<String>,
    features: BTreeSet<String>,
}

/// Executes one event's snapshot runs, or logs the no-hooks record when it has none.
fn run_event(runner: &Runner, fired: &Fired, cycle: &mut Cycle, deferred: &mut Deferred) {
    let mut ctx = fired.event.context.clone();
    if ctx.event.is_empty() {
        ctx.event = fired.event.event.clone();
    }
    if fired.runs.is_empty() {
        if let Err(e) = runner.log_no_hooks(&ctx, prm_core::hooks::VIA_DAEMON) {
            cycle
                .hook_failures
                .push(format!("hook event {}: log: {e}", fired.event.event));
        }
        return;
    }
    for run in &fired.runs {
        let mut run_ctx = run.context.clone();
        if run_ctx.event.is_empty() {
            run_ctx.event = fired.event.event.clone();
        }
        let meta = Meta {
            via: prm_core::hooks::VIA_DAEMON.into(),
            scope: run.scope.into(),
            feature: run.feature.clone(),
            schedule: run.schedule.clone(),
            action: String::new(),
        };
        let timeout = if run.timeout > 0 {
            run.timeout
        } else {
            DEFAULT_TIMEOUT_SECONDS
        };
        let result = match &run.body {
            Body::Command(template) => {
                runner.run_command(template, &run_ctx, timeout, &run.vars, &meta)
            }
            Body::Notify { title, body } => {
                runner.run_notify(title, body, &run_ctx, &run.vars, &meta)
            }
        };
        let failed =
            !result.error.is_empty() || (result.outcome.is_empty() && result.exit_code != 0);
        if !result.error.is_empty() {
            cycle.hook_failures.push(format!(
                "hook {} {:?}: {}",
                fired.event.event, result.command, result.error
            ));
        } else if result.outcome.is_empty() && result.exit_code != 0 {
            cycle.hook_failures.push(format!(
                "hook {} {:?}: exit {}",
                fired.event.event, result.command, result.exit_code
            ));
        }
        if failed {
            if !fired.event.context.pr_url.is_empty() {
                deferred.urls.insert(fired.event.context.pr_url.clone());
            } else if !run.feature.is_empty() {
                deferred.features.insert(run.feature.clone());
            } else {
                deferred.all = true;
            }
        }
    }
}

/// Go `logScheduleDropped`: one actions.log record per dropped-slot summary.
fn write_dropped(dir: &Path, now: DateTime<Utc>, outcome: &Outcome) {
    if outcome.dropped.is_empty() {
        return;
    }
    let writer = LogWriter::new(dir.join("actions.log"));
    for d in &outcome.dropped {
        let entry = LogEntry {
            ts: rfc3339_nano(&now),
            event: "schedule_due".into(),
            pr_url: d.pr_url.clone(),
            exit_code: prm_core::hooks::EXIT_NOT_RUN,
            via: prm_core::hooks::VIA_DAEMON.into(),
            scope: d.scope.into(),
            feature: d.feature.clone(),
            schedule: d.schedule.clone(),
            outcome: "dropped".into(),
            expired: d.expired,
            superseded: d.superseded,
            ..LogEntry::default()
        };
        if let Err(e) = writer.append(&entry) {
            daemon_log(
                dir,
                now,
                &format!("schedule dropped-slot log for {:?}: {e}", d.schedule),
            );
        }
    }
}

/// Go `applyMergedRemovals`: candidates whose hooks did not fail (or were not skipped) are removed.
fn remove_merged(
    dir: &Path,
    now: DateTime<Utc>,
    outcome: &Outcome,
    deferred: &Deferred,
    cycle: &mut Cycle,
) {
    let svc = Service::new(dir);
    for (url, feature) in &outcome.merged_removals {
        if deferred.all || deferred.urls.contains(url) || deferred.features.contains(feature) {
            daemon_log(
                dir,
                now,
                &format!(
                    "merged-remove deferred for {url} (feature {feature:?}): its hooks were skipped or failed this poll; will retry next poll"
                ),
            );
            continue;
        }
        match svc.remove_merged_pr(url, feature) {
            Ok(true) => {
                daemon_log(
                    dir,
                    now,
                    &format!("merged-remove removed {url} from tracking"),
                );
                cycle.removed.push(url.clone());
            }
            Ok(false) => daemon_log(
                dir,
                now,
                &format!(
                    "merged-remove skipped {url} (feature {feature:?}): no longer matches removal precondition (moved, archived, or on_merged changed)"
                ),
            ),
            Err(e) => daemon_log(
                dir,
                now,
                &format!("merged-remove {url} (feature {feature:?}): {e}"),
            ),
        }
    }
}

/// Go `logf`: `<RFC3339 now> <line>` appended to daemon.log. A write failure is ignored.
fn daemon_log(dir: &Path, now: DateTime<Utc>, line: &str) {
    let path = dir.join("daemon.log");
    if let Ok(mut f) = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)
    {
        let _ = writeln!(
            f,
            "{} {line}",
            now.to_rfc3339_opts(SecondsFormat::Secs, true)
        );
    }
}
