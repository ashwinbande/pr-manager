//! The action queue drain (Go `daemon.DrainActionQueue`). Each queued custom
//! action runs verbatim from its enqueue-time snapshot, then its file is removed.
//! Order per entry: stale, then expired, then skip, then run. An entry is
//! removed only after its `actions.log` record is written.

use crate::config::Tracking;
use chrono::{DateTime, TimeDelta, Utc};
use prm_core::engine::Context;

use prm_core::hooks::{CommandResult, LogEntry, LogWriter, Meta, Runner, VIA_ACTION, VarMap};
use prm_core::hooks::{
    EXIT_NOT_RUN, QUEUE_MAX_AGE, QueuedAction, QueuedEntry, list_queued, queue_dir,
};
use prm_core::rfc3339_nano;
use std::path::Path;
use std::time::Instant;

/// Temp files older than this are crash leftovers and are swept (Go `sweepStaleQueueTemps`).
const TEMP_MAX_AGE: TimeDelta = TimeDelta::hours(1);

/// Runs the whole queue once. `stop` is checked before each entry. `logf` gets one daemon.log line each.
pub fn drain(
    dir: &Path,
    now: DateTime<Utc>,
    runner: &Runner,
    stop: &dyn Fn() -> bool,
    logf: &mut dyn FnMut(String),
) {
    let (entries, bad) = list_queued(dir);
    sweep_stale_temps(dir, now - TEMP_MAX_AGE);
    if entries.is_empty() && bad.is_empty() {
        return;
    }
    // Keep everything queued while tracking cannot be read: dropping an entry is irreversible.
    let tracking = match Tracking::load(dir) {
        Ok(t) => t,
        Err(e) => {
            logf(format!(
                "action queue: cannot read tracking ({}); {} entries stay queued",
                e.message,
                entries.len()
            ));
            return;
        }
    };
    for path in &bad {
        logf(format!(
            "action queue: dropping undecodable entry {}",
            path.display()
        ));
        let _ = std::fs::remove_file(path);
    }
    let writer = LogWriter::new(dir.join("actions.log"));
    for QueuedEntry { path, entry: q } in entries {
        if stop() {
            logf(format!(
                "action queue: shutdown requested; {} stays queued",
                q.action
            ));
            return;
        }
        let remove = || {
            let _ = std::fs::remove_file(&path);
        };
        let spent = if is_stale(dir, &tracking, &q) {
            log_outcome(&writer, &q, "stale_snapshot", "", now, logf)
        } else if now - enqueued_at(&q) > TimeDelta::from_std(QUEUE_MAX_AGE).unwrap_or_default() {
            log_outcome(&writer, &q, "expired", "", now, logf)
        } else if q.kind_of_entry == "skip" {
            let outcome = q.outcome.clone();
            let var = q.var.clone();
            log_outcome(&writer, &q, &outcome, &var, now, logf)
        } else {
            let result = execute(runner, &q);
            if result.error.contains("log append") {
                logf(format!(
                    "action queue: WARNING {:?} executed but its actions.log append failed ({}); entry consumed, not re-run",
                    q.action, result.error
                ));
            }
            completion(runner, &writer, &q, &result, logf);
            true
        };
        if spent {
            remove();
        }
    }
}

/// True when the row is gone or archived between enqueue and drain (Go `queuedActionStale`).
/// A review entry (no feature, has a URL) is stale when its PR left review.yaml.
fn is_stale(dir: &Path, tracking: &Tracking, q: &QueuedAction) -> bool {
    if q.feature.is_empty() && !q.pr_url.is_empty() {
        // shortcut: an unreadable review.yaml counts as not stale, so the entry still runs.
        return match prm_core::review::ReviewState::load(dir) {
            Ok(st) => !st.prs.contains_key(&q.pr_url),
            Err(_) => false,
        };
    }
    for feature in &tracking.features {
        if feature.name != q.feature {
            continue;
        }
        if feature.archived {
            return true;
        }
        if q.pr_url.is_empty() {
            return false;
        }
        return !feature.prs.iter().any(|p| p.url == q.pr_url);
    }
    true
}

fn enqueued_at(q: &QueuedAction) -> DateTime<Utc> {
    DateTime::parse_from_rfc3339(&q.enqueued_at)
        .map(|t| t.with_timezone(&Utc))
        .unwrap_or_default()
}

/// Writes one `via="action"` record for an entry that does not run. True when the record landed.
fn log_outcome(
    writer: &LogWriter,
    q: &QueuedAction,
    outcome: &str,
    var: &str,
    now: DateTime<Utc>,
    logf: &mut dyn FnMut(String),
) -> bool {
    let mut entry = LogEntry {
        ts: rfc3339_nano(&now),
        event: "action".into(),
        pr_url: q.pr_url.clone(),
        exit_code: EXIT_NOT_RUN,
        via: VIA_ACTION.into(),
        scope: q.level.clone(),
        feature: q.feature.clone(),
        action: q.action.clone(),
        outcome: outcome.into(),
        var: var.into(),
        command: q.command.clone(),
        ..LogEntry::default()
    };
    if q.kind == "notify" {
        entry.kind = "notify".into();
        entry.notify_title = q.notify_title.clone();
        entry.notify_body = q.notify_body.clone();
    }
    match writer.append(&entry) {
        Ok(()) => true,
        Err(e) => {
            logf(format!(
                "action queue: log {:?} outcome {outcome}: {e} (entry kept queued)",
                q.action
            ));
            false
        }
    }
}

/// The queued values as a var map (every stored value is a rendered string).
fn vars_of(q: &QueuedAction) -> VarMap {
    q.vars
        .iter()
        .map(|(k, v)| (k.clone(), serde_json::Value::String(v.clone())))
        .collect()
}

/// Runs one entry from its frozen snapshot (Go `executeQueued`).
fn execute(runner: &Runner, q: &QueuedAction) -> CommandResult {
    let ctx = entry_context(q);
    let vars = vars_of(q);
    let meta = meta_of(q);
    if q.kind == "notify" {
        runner.run_rendered_notify(
            &q.notify_title,
            &q.notify_body,
            &q.rendered_title,
            &q.rendered_body,
            &ctx,
            &vars,
            &meta,
        )
    } else {
        runner.run_rendered_command(
            &q.command,
            &q.rendered_command,
            &ctx,
            q.timeout_seconds,
            &vars,
            &meta,
        )
    }
}

fn entry_context(q: &QueuedAction) -> Context {
    let mut ctx = q.context.clone();
    if ctx.event.is_empty() {
        ctx.event = "action".into();
    }
    ctx
}

fn meta_of(q: &QueuedAction) -> Meta {
    Meta {
        via: VIA_ACTION.into(),
        scope: q.level.clone(),
        feature: q.feature.clone(),
        schedule: String::new(),
        action: q.action.clone(),
    }
}

/// The completion notice (Go `notifyActionCompletion`). Command actions always notify.
/// Notify actions notify only when they fail. A sent completion notice gets one record.
fn completion(
    runner: &Runner,
    writer: &LogWriter,
    q: &QueuedAction,
    result: &CommandResult,
    logf: &mut dyn FnMut(String),
) {
    let failed = result.timed_out
        || result.exit_code != 0
        || (!result.error.is_empty() && !result.error.contains("log append"));
    if q.kind == "notify" && !failed {
        return;
    }
    let detail = if result.timed_out {
        "timed out".to_string()
    } else if !result.error.is_empty() {
        format!("failed: {}", result.error)
    } else {
        format!("exit {}", result.exit_code)
    };
    let body = format!("action {:?} finished ({detail})", q.action);
    let title = format!("pr-manager action {}", q.action);
    let vars = vars_of(q);
    let meta = meta_of(q);
    let started = Instant::now();
    let (code, err) = runner.notify_plain(&title, &body, &entry_context(q), &vars, &meta);
    if !err.is_empty() {
        logf(format!(
            "action queue: completion notification for {:?} failed: {err}",
            q.action
        ));
        return;
    }
    if code != 0 {
        logf(format!(
            "action queue: completion notification for {:?} failed: exit {code}",
            q.action
        ));
        return;
    }
    let entry = LogEntry {
        ts: rfc3339_nano(&Utc::now()),
        event: "action".into(),
        pr_url: q.pr_url.clone(),
        kind: "notify".into(),
        source: "completion".into(),
        notify_title: title.clone(),
        notify_body: body.clone(),
        rendered_notify_title: title,
        rendered_command: body,
        exit_code: 0,
        duration_ms: started.elapsed().as_millis() as i64,
        via: VIA_ACTION.into(),
        scope: q.level.clone(),
        feature: q.feature.clone(),
        action: q.action.clone(),
        ..LogEntry::default()
    };
    if let Err(e) = writer.append(&entry) {
        logf(format!(
            "action queue: WARNING completion notification for {:?} fired but its actions.log append failed ({e}); entry consumed, not re-run",
            q.action
        ));
    }
}

/// Removes `.tmp` files in the queue dir older than `before`. A fresh one may belong to a live writer.
fn sweep_stale_temps(dir: &Path, before: DateTime<Utc>) {
    let Ok(items) = std::fs::read_dir(queue_dir(dir)) else {
        return;
    };
    for item in items.flatten() {
        if !item.file_name().to_string_lossy().ends_with(".tmp") {
            continue;
        }
        let Ok(meta) = item.metadata() else { continue };
        if meta.is_dir() {
            continue;
        }
        if meta
            .modified()
            .is_ok_and(|m| DateTime::<Utc>::from(m) < before)
        {
            let _ = std::fs::remove_file(item.path());
        }
    }
}
