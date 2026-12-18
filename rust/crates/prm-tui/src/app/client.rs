//! The client seam the TUI uses for every action, screen and data read.
//! Tests inject a recording fake; `ServiceFetcher` is the real
//! implementation. Custom actions (`prepare_action`, `run_prepared`) and
//! config keybindings (`run_keybinding`) run through prm-core's hooks module.

use super::keys::check_binding;
use super::pr::{PrFetcher, ServiceFetcher};
use prm_core::{BodyInput, MergeOptions, PrRef, Scope};
use std::fmt::Display;

pub use prm_core::hooks::{CommandResult, PreparedAction};
pub use prm_core::{ActionRecord as LogEntry, DaemonStatus, NotificationHistory as NotifView};

/// The entries the action log pane shows for one PR (Go `ActionLogTail(url, 50)`).
const LOG_TAIL: usize = 50;
/// Notifications the TUI keeps in memory; older fired ones are not loaded.
const NOTIF_LIMIT: usize = 500;

/// The full surface the TUI depends on, beyond diff/comments/open.
pub trait Client: PrFetcher {
    fn approve(&self, url: &str, body: &str) -> Result<(), String>;
    fn merge_preflight(&self, url: &str) -> Result<prm_core::MergePreflight, String>;
    fn merge(&self, url: &str, override_stack: bool) -> Result<(), String>;
    fn re_request(&self, url: &str) -> Result<(), String>;
    fn snooze_for(&self, url: &str, days: i64) -> Result<(), String>;
    fn unsnooze(&self, url: &str) -> Result<(), String>;
    fn mark_self_reviewed(&self, url: &str) -> Result<(), String>;
    fn unmark_self_reviewed(&self, url: &str) -> Result<(), String>;
    fn mark_team_asked(&self, url: &str) -> Result<(), String>;
    fn untrack(&self, url: &str) -> Result<(), String>;
    fn move_pr(&self, url: &str, to: &str) -> Result<(), String>;
    fn set_stack(&self, url: &str, position: i64) -> Result<(), String>;
    fn create_feature(&self, name: &str, urls: &[String]) -> Result<(), String>;
    fn add_prs(&self, feature: &str, urls: &[String]) -> Result<(), String>;
    fn archive_feature(&self, name: &str) -> Result<(), String>;
    fn unarchive_feature(&self, name: &str) -> Result<(), String>;
    fn move_feature(&self, name: &str, delta: isize) -> Result<(), String>;
    fn list_features(&self) -> Result<Vec<String>, String>;
    fn list_custom_actions(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
    ) -> Result<Vec<(String, bool, String)>, String>;
    /// The `review_actions:` list for a Review-tab row (name, confirm, label).
    fn list_review_actions(&self) -> Result<Vec<(String, bool, String)>, String>;
    /// Opens a file in the config dir (`config.yaml`, `tracking.yaml`) in the default app.
    fn open_config_file(&self, name: &str) -> Result<(), String>;
    fn notification_history(&self) -> Result<NotifView, String>;
    fn action_log(&self, url: &str) -> Result<Vec<LogEntry>, String>;
    fn daemon_status(&self) -> Result<DaemonStatus, String>;
    /// Queues a poll on the running daemon; returns its PID.
    fn poll_daemon(&self) -> Result<i32, String>;
    /// Config keybindings as (normalised key, command), or the reason they are invalid.
    fn keybindings(&self) -> Result<Vec<(String, String)>, String>;
    /// Renders a named custom action for its row. Local reads only, so the UI
    /// thread may call it. The result is what the confirm dialog shows.
    fn prepare_action(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
        name: &str,
    ) -> Result<PreparedAction, String>;
    /// Renders a named `review_actions:` entry for a Review-tab PR.
    fn prepare_review_action(&self, url: &str, name: &str) -> Result<PreparedAction, String>;
    /// Queues a prepared action for the daemon. Returns the notice text.
    /// A confirm action needs `confirmed`.
    fn run_prepared(&self, action: &PreparedAction, confirmed: bool) -> Result<String, String>;
    /// Runs a config keybinding command in a child process, as Go does.
    fn run_keybinding(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
        command: &str,
    ) -> Result<CommandResult, String>;
}

fn body_input(text: &str) -> BodyInput {
    BodyInput {
        text: Some(text.to_string()),
        file: String::new(),
    }
}

/// The text a person needs from a core error. A failed `gh` call reports its
/// full command line (with any temp body file) before gh's own message; only
/// gh's message is shown.
pub(super) fn gh_error(e: impl Display) -> String {
    let text = e.to_string();
    if !text.starts_with("gh ") {
        return text;
    }
    if let Some((_, rest)) = text.split_once(": exit status ") {
        return match rest.split_once(": ") {
            Some((_, detail)) if !detail.trim().is_empty() => detail.trim().to_string(),
            _ => format!(
                "gh failed (exit status {})",
                rest.split(": ").next().unwrap_or(rest)
            ),
        };
    }
    text.split_once(": ")
        .map_or(text.clone(), |(_, rest)| rest.to_string())
}

impl Client for ServiceFetcher {
    fn approve(&self, url: &str, body: &str) -> Result<(), String> {
        self.0
            .approve_pr(&PrRef::url(url), &body_input(body))
            .map_err(gh_error)
            .map(|_| ())
    }
    fn merge_preflight(&self, url: &str) -> Result<prm_core::MergePreflight, String> {
        self.0.merge_preflight(&PrRef::url(url)).map_err(gh_error)
    }
    fn merge(&self, url: &str, override_stack: bool) -> Result<(), String> {
        let opts = MergeOptions {
            confirmed: true,
            override_stack,
            ..Default::default()
        };
        self.0
            .merge_pr(&PrRef::url(url), &opts)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn re_request(&self, url: &str) -> Result<(), String> {
        self.0
            .re_request(&PrRef::url(url))
            .map_err(gh_error)
            .map(|_| ())
    }
    fn snooze_for(&self, url: &str, days: i64) -> Result<(), String> {
        let d = chrono::Duration::try_days(days)
            .ok_or_else(|| "snooze days out of range".to_string())?;
        self.0
            .snooze_for(&PrRef::url(url), d)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn unsnooze(&self, url: &str) -> Result<(), String> {
        self.0
            .unsnooze(&PrRef::url(url))
            .map_err(gh_error)
            .map(|_| ())
    }
    fn mark_self_reviewed(&self, url: &str) -> Result<(), String> {
        self.0
            .mark_self_reviewed(&PrRef::url(url))
            .map_err(gh_error)
            .map(|_| ())
    }
    fn unmark_self_reviewed(&self, url: &str) -> Result<(), String> {
        self.0
            .unmark_self_reviewed(&PrRef::url(url))
            .map_err(gh_error)
            .map(|_| ())
    }
    fn mark_team_asked(&self, url: &str) -> Result<(), String> {
        self.0
            .mark_team_asked(&PrRef::url(url))
            .map_err(gh_error)
            .map(|_| ())
    }
    fn untrack(&self, url: &str) -> Result<(), String> {
        self.0
            .untrack(&PrRef::url(url), true)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn move_pr(&self, url: &str, to: &str) -> Result<(), String> {
        self.0
            .move_pr(&PrRef::url(url), to)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn set_stack(&self, url: &str, position: i64) -> Result<(), String> {
        self.0
            .set_stack(&PrRef::url(url), position)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn create_feature(&self, name: &str, urls: &[String]) -> Result<(), String> {
        self.0
            .create_feature(name, urls, Default::default())
            .map_err(gh_error)
            .map(|_| ())
    }
    fn add_prs(&self, feature: &str, urls: &[String]) -> Result<(), String> {
        self.0
            .add_prs(feature, urls, Default::default())
            .map_err(gh_error)
            .map(|_| ())
    }
    fn archive_feature(&self, name: &str) -> Result<(), String> {
        self.0
            .archive_feature(name, true)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn unarchive_feature(&self, name: &str) -> Result<(), String> {
        self.0.unarchive_feature(name).map_err(gh_error).map(|_| ())
    }
    fn move_feature(&self, name: &str, delta: isize) -> Result<(), String> {
        self.0
            .move_feature(name, delta)
            .map_err(gh_error)
            .map(|_| ())
    }
    fn list_features(&self) -> Result<Vec<String>, String> {
        self.0
            .list_features(false)
            .map(|fs| fs.into_iter().map(|f| f.name).collect())
            .map_err(gh_error)
    }
    fn list_custom_actions(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
    ) -> Result<Vec<(String, bool, String)>, String> {
        let (scope, on_row) = match (url, feature) {
            (Some(u), _) => (Scope::Pr(PrRef::url(u)), "pr"),
            (None, Some(f)) => (Scope::Feature(f.to_string()), "feature"),
            (None, None) => (Scope::Global, "pr"),
        };
        self.0
            .list_actions(&scope, on_row)
            .map(|v| {
                v.actions
                    .into_iter()
                    .map(|a| (a.name, a.confirm, a.label))
                    .collect()
            })
            .map_err(gh_error)
    }
    fn list_review_actions(&self) -> Result<Vec<(String, bool, String)>, String> {
        self.0
            .list_review_actions()
            .map(|v| {
                v.actions
                    .into_iter()
                    .map(|a| (a.name, a.confirm, a.label))
                    .collect()
            })
            .map_err(gh_error)
    }
    fn open_config_file(&self, name: &str) -> Result<(), String> {
        let path = self.0.dir().join(name);
        match std::process::Command::new("open").arg(&path).status() {
            Ok(s) if s.success() => Ok(()),
            Ok(s) => Err(format!("open {name} failed: {s}")),
            Err(e) => Err(format!("open {name} failed: {e}")),
        }
    }
    fn notification_history(&self) -> Result<NotifView, String> {
        self.0
            .notification_history_limited(Some(NOTIF_LIMIT))
            .map_err(gh_error)
    }
    fn action_log(&self, url: &str) -> Result<Vec<LogEntry>, String> {
        self.0.action_log_tail(url, LOG_TAIL).map_err(gh_error)
    }
    fn daemon_status(&self) -> Result<DaemonStatus, String> {
        self.0.daemon_status().map_err(gh_error)
    }
    fn poll_daemon(&self) -> Result<i32, String> {
        self.0.poll_daemon().map_err(gh_error)
    }
    fn keybindings(&self) -> Result<Vec<(String, String)>, String> {
        let path = self.0.dir().join("config.yaml");
        let text = match std::fs::read_to_string(&path) {
            Ok(t) => t,
            // No config.yaml means no custom keys, not an error.
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(e) => return Err(e.to_string()),
        };
        let v: serde_norway::Value = serde_norway::from_str(&text).map_err(|e| e.to_string())?;
        let map = match v.get("keybindings") {
            None | Some(serde_norway::Value::Null) => return Ok(Vec::new()),
            Some(serde_norway::Value::Mapping(m)) => m,
            Some(_) => return Err("keybindings must be a mapping of key -> shell command".into()),
        };
        let mut out: Vec<(String, String, String)> = Vec::new();
        for (k, val) in map {
            let key = k.as_str().ok_or("keybinding keys must be strings")?;
            let cmd = val.as_str().ok_or("keybinding command must be a string")?;
            let norm = check_binding(key)?;
            if let Some((_, prev, _)) = out.iter().find(|(n, _, _)| *n == norm) {
                return Err(format!(
                    "keybinding {key:?} collides with {prev:?} after normalisation (both normalise to {norm:?})"
                ));
            }
            out.push((norm, key.to_string(), cmd.to_string()));
        }
        Ok(out.into_iter().map(|(n, _, c)| (n, c)).collect())
    }
    fn prepare_action(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
        name: &str,
    ) -> Result<PreparedAction, String> {
        let r = match (url, feature) {
            (Some(u), _) => self.0.prepare_action_for_pr(u, name),
            (None, Some(f)) => self.0.prepare_action_for_feature(f, name),
            (None, None) => return Err("custom actions need a PR or feature row".into()),
        };
        r.map_err(gh_error)
    }
    fn prepare_review_action(&self, url: &str, name: &str) -> Result<PreparedAction, String> {
        self.0
            .prepare_action_for_review(url, name)
            .map_err(gh_error)
    }
    fn run_prepared(&self, action: &PreparedAction, confirmed: bool) -> Result<String, String> {
        let receipt = self
            .0
            .run_prepared_action(action, confirmed)
            .map_err(gh_error)?;
        if receipt.outcome.is_empty() {
            return Ok(format!(
                "action {} queued for {}",
                receipt.name, receipt.level
            ));
        }
        let detail = if receipt.var.is_empty() {
            receipt.outcome
        } else {
            format!("{} {}", receipt.outcome, receipt.var)
        };
        Ok(format!("action {} skipped: {detail}", receipt.name))
    }
    fn run_keybinding(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
        command: &str,
    ) -> Result<CommandResult, String> {
        self.0
            .run_keybinding(command, url, feature.unwrap_or_default(), "")
            .map_err(gh_error)
    }
}

#[cfg(test)]
mod client_tests;
