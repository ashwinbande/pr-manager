//! Read side of `actions.log` (Go: `internal/hooks/log.go` ReadTail and
//! `internal/core/notifications.go` NotificationHistory). The file is JSON
//! Lines, one object per command run. Blank and unparseable lines are skipped.

use super::{Result, Service, WriteError};
use chrono::{DateTime, FixedOffset, Utc};
use serde::Deserialize;
use std::collections::VecDeque;
use std::io::BufRead;

/// One `actions.log` record, with the fields the TUI reads (Go `hooks.LogEntry`).
#[derive(Debug, Clone, Default, PartialEq, Deserialize)]
#[serde(default)]
pub struct ActionRecord {
    #[serde(deserialize_with = "crate::nullable")]
    pub ts: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub event: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub pr_url: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub rendered_command: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub exit_code: i64,
    #[serde(deserialize_with = "crate::nullable")]
    pub timed_out: bool,
    #[serde(deserialize_with = "crate::nullable")]
    pub stdout_tail: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub stderr_tail: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub via: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub feature: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub kind: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub outcome: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub rendered_notify_title: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub source: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub action: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub scope: String,
    #[serde(deserialize_with = "crate::nullable")]
    pub schedule: String,
}

impl ActionRecord {
    /// Go's `normalizeKind`: a missing kind is a command.
    fn is_notify(&self) -> bool {
        self.kind == "notify"
    }
}

/// One fired notification in history (Go `core.Notification`).
#[derive(Debug, Clone, PartialEq)]
pub struct Notification {
    pub ts: DateTime<FixedOffset>,
    pub title: String,
    pub body: String,
    pub pr_url: String,
    pub feature: String,
    pub source: String,
    pub action: String,
    pub event: String,
    pub scope: String,
    pub schedule: String,
    pub via: String,
}

/// The notification history view (Go `core.NotificationHistoryView`).
#[derive(Debug, Clone, PartialEq)]
pub struct NotificationHistory {
    /// Newest first.
    pub notifications: Vec<Notification>,
    pub history_days: i64,
}

/// Default retention window in days (Go `config.DefaultNotificationsHistoryDays`).
const DEFAULT_HISTORY_DAYS: i64 = 3;

/// Parses one record; `None` skips the line (bad JSON or a bad timestamp).
fn parse_line(line: &[u8]) -> Option<ActionRecord> {
    let text = std::str::from_utf8(line).ok()?.trim();
    if text.is_empty() {
        return None;
    }
    let rec: ActionRecord = serde_json::from_str(text).ok()?;
    if !rec.ts.is_empty() {
        DateTime::parse_from_rfc3339(&rec.ts).ok()?;
    }
    Some(rec)
}

/// Streams `path` and keeps the records `keep` accepts. With `last`, only the
/// newest `last` are kept. A missing file reads as an empty log.
fn read_records(
    path: &std::path::Path,
    keep: impl Fn(&ActionRecord) -> bool,
    last: Option<usize>,
) -> Result<Vec<ActionRecord>> {
    let file = match std::fs::File::open(path) {
        Ok(f) => f,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(e) => return Err(io_error(path, &e)),
    };
    let mut reader = std::io::BufReader::new(file);
    let mut out = VecDeque::new();
    let mut buf = Vec::new();
    loop {
        buf.clear();
        match reader.read_until(b'\n', &mut buf) {
            Ok(0) => break,
            Ok(_) => {}
            Err(e) => return Err(io_error(path, &e)),
        }
        let Some(rec) = parse_line(&buf) else {
            continue;
        };
        if !keep(&rec) {
            continue;
        }
        out.push_back(rec);
        if last.is_some_and(|n| out.len() > n) {
            out.pop_front();
        }
    }
    Ok(out.into())
}

fn io_error(path: &std::path::Path, e: &std::io::Error) -> WriteError {
    WriteError {
        code: String::new(),
        message: format!("read {}: {e}", path.display()),
        hint: String::new(),
        exit_code: 3,
    }
}

impl Service {
    /// The last `n` records for `pr_url` (exact match), oldest first.
    pub fn action_log_tail(&self, pr_url: &str, n: usize) -> Result<Vec<ActionRecord>> {
        read_records(
            &self.dir.join("actions.log"),
            |r| r.pr_url == pr_url,
            Some(n),
        )
    }

    /// Every fired notification in the retention window, newest first.
    /// Go: `core.Service.NotificationHistory`.
    pub fn notification_history(&self) -> Result<NotificationHistory> {
        self.notification_history_limited(None)
    }

    /// As `notification_history`, keeping only the newest `limit` fired ones.
    pub fn notification_history_limited(
        &self,
        limit: Option<usize>,
    ) -> Result<NotificationHistory> {
        let days = self.history_days()?;
        let now = self.now();
        let since = now
            .checked_sub_days(chrono::Days::new(days.unsigned_abs()))
            .unwrap_or(DateTime::<Utc>::MIN_UTC);
        let records = read_records(
            &self.dir.join("actions.log"),
            |r| {
                is_fired(r)
                    && DateTime::parse_from_rfc3339(&r.ts)
                        .map(|t| t.with_timezone(&Utc) >= since)
                        .unwrap_or(false)
            },
            limit,
        )?;
        let notifications = records
            .into_iter()
            .rev()
            .filter_map(|r| {
                let ts = DateTime::parse_from_rfc3339(&r.ts).ok()?;
                Some(Notification {
                    ts,
                    title: r.rendered_notify_title,
                    body: r.rendered_command,
                    pr_url: r.pr_url,
                    feature: r.feature,
                    source: if r.source.is_empty() {
                        "notify".into()
                    } else {
                        r.source
                    },
                    action: r.action,
                    event: r.event,
                    scope: r.scope,
                    schedule: r.schedule,
                    via: r.via,
                })
            })
            .collect();
        Ok(NotificationHistory {
            notifications,
            history_days: days,
        })
    }

    /// `notifications_history_days` from config.yaml. Missing config or key is
    /// the default; a present value must be a positive integer.
    fn history_days(&self) -> Result<i64> {
        let path = self.dir.join("config.yaml");
        let text = match std::fs::read_to_string(&path) {
            Ok(t) => t,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                return Ok(DEFAULT_HISTORY_DAYS);
            }
            Err(e) => return Err(io_error(&path, &e)),
        };
        let root: serde_norway::Value = serde_norway::from_str(&text).map_err(|e| WriteError {
            code: String::new(),
            message: format!("{}: {e}", path.display()),
            hint: "Fix config.yaml; run 'pr-manager config validate'".into(),
            exit_code: 3,
        })?;
        match root.get("notifications_history_days") {
            None => Ok(DEFAULT_HISTORY_DAYS),
            Some(v) => v.as_i64().filter(|d| *d > 0).ok_or_else(|| {
                WriteError::usage(
                    "config_invalid",
                    format!("notifications_history_days: must be a positive integer, got {v:?}"),
                    "Fix config.yaml; run 'pr-manager config validate'",
                )
            }),
        }
    }
}

/// Go's `hooks.IsFiredNotification`: a notify record whose notifier exited 0.
fn is_fired(r: &ActionRecord) -> bool {
    r.is_notify()
        && r.outcome.is_empty()
        && r.exit_code == 0
        && !r.timed_out
        && r.via != "hooks-test"
}
