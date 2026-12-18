//! `state.yaml` as the daemon reads and writes it (Go `store.State`, SPEC 4.3).
//! Field names, omitempty rules and the lock/atomic-write protocol match Go's
//! `internal/store`. Snapshots are kept as YAML values: carried entries are
//! never re-encoded, fresh fetches are encoded from `PullRequest`.

use prm_core::engine::EventValue;
use prm_core::{Time, acquire, write_atomic};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::time::Duration;

pub const STATE_FILE: &str = "state.yaml";
const LOCK_WAIT: Duration = Duration::from_secs(5);

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct State {
    pub state_version: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub generated_at: Option<Time>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub poll_error: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub poll_error_at: Option<Time>,
    #[serde(skip_serializing_if = "is_zero")]
    pub consecutive_poll_failures: i64,
    #[serde(skip_serializing_if = "is_zero")]
    pub next_poll_delay_seconds: i64,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub prs: BTreeMap<String, StatePr>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub features: BTreeMap<String, StateFeature>,
}

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct StatePr {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub snapshot: Option<serde_norway::Value>,
    #[serde(skip_serializing_if = "is_false")]
    pub baseline: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub archived: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub waiting_since: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_reminded_at: Option<Time>,
    pub unresolved_epoch: i64,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub cr_reviewers: Vec<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub event_values: BTreeMap<String, EventValue>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub schedules: BTreeMap<String, ScheduleState>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_poll_at: Option<Time>,
    #[serde(skip_serializing_if = "is_zero")]
    pub stack_blocked_by: i64,
}

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct StateFeature {
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub aggregates: BTreeMap<String, bool>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub schedules: BTreeMap<String, ScheduleState>,
}

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ScheduleState {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_fired_slot: Option<Time>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub cron: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub timezone: String,
}

fn is_zero(n: &i64) -> bool {
    *n == 0
}

fn is_false(b: &bool) -> bool {
    !*b
}

/// The `state.yaml` path under a config dir.
pub fn state_path(dir: &Path) -> PathBuf {
    dir.join(STATE_FILE)
}

impl State {
    /// Go `LoadState`: a missing or empty file is an empty state.
    pub fn load(dir: &Path) -> Result<State, String> {
        let path = state_path(dir);
        let text = match std::fs::read_to_string(&path) {
            Ok(t) => t,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(State::default()),
            Err(e) => return Err(format!("{}: {e}", path.display())),
        };
        if text.trim().is_empty() {
            return Ok(State::default());
        }
        let st: State =
            serde_norway::from_str(&text).map_err(|e| format!("{}: parse: {e}", path.display()))?;
        if st.state_version > 1 {
            return Err(format!(
                "{}: unsupported state_version {}",
                path.display(),
                st.state_version
            ));
        }
        Ok(st)
    }

    /// Go `SaveState`: the store lock, then an atomic rewrite.
    pub fn save(&self, dir: &Path) -> Result<(), String> {
        let path = state_path(dir);
        let mut out = self.clone();
        out.state_version = 1;
        let _lock = acquire(&path, LOCK_WAIT).map_err(|e| e.to_string())?;
        let text = serde_norway::to_string(&out).map_err(|e| format!("encode state: {e}"))?;
        write_atomic(&path, text.as_bytes()).map_err(|e| e.to_string())
    }
}
