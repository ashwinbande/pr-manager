//! The action queue: one JSON file per enqueued custom action, in
//! `<config>/action-queue/` (Go: `internal/daemon/action_queue.go`). The TUI
//! writes entries; the daemon drains them. Files are 0600 because they carry
//! rendered values.

use super::VarMap;
use crate::engine::Context;
use chrono::{DateTime, FixedOffset, Utc};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::io::Write;
use std::os::unix::fs::{DirBuilderExt, OpenOptionsExt};
use std::path::{Path, PathBuf};

/// Entries older than this are dropped unexecuted at drain (Go `QueueMaxAge`).
pub const QUEUE_MAX_AGE: std::time::Duration = std::time::Duration::from_secs(24 * 60 * 60);

/// One enqueued action (Go `daemon.QueuedAction`). Fields are frozen at enqueue time.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct QueuedAction {
    pub schema_version: i64,
    /// `run` or `skip`.
    #[serde(rename = "type")]
    pub kind_of_entry: String,
    pub action: String,
    /// Winning level: `global`, `feature` or `pr`.
    pub level: String,
    /// Row kind the action is bound to: `pr` or `feature`.
    pub on: String,
    /// RFC 3339 with nanoseconds, UTC.
    pub enqueued_at: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub rendered_command: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub rendered_title: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub rendered_body: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub timeout_seconds: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub pr_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub feature: String,
    pub context: Context,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub vars: BTreeMap<String, String>,
    /// Skip entries only: `skipped_unset_var` or `skipped_empty`.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub outcome: String,
    /// Skip entries only: the first missing var.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub var: String,
}

fn is_zero(n: &i64) -> bool {
    *n == 0
}

/// Resolved var values as the string map a queue entry stores.
pub fn stored_vars(vars: &VarMap) -> BTreeMap<String, String> {
    vars.iter()
        .filter_map(|(k, v)| super::render_var_value(v).ok().map(|s| (k.clone(), s)))
        .collect()
}

/// `<config>/action-queue`.
pub fn queue_dir(config_dir: &Path) -> PathBuf {
    config_dir.join("action-queue")
}

/// Writes one entry atomically: a 0600 temp file, then a rename. Returns the
/// final path. The file name sorts by enqueue time, then carries a random suffix.
pub fn enqueue(config_dir: &Path, entry: &QueuedAction) -> Result<PathBuf, String> {
    let mut entry = entry.clone();
    if entry.schema_version == 0 {
        entry.schema_version = 1;
    }
    let when = DateTime::parse_from_rfc3339(&entry.enqueued_at)
        .map_err(|e| format!("enqueued_at: {e}"))?
        .with_timezone(&Utc);
    let mut data = serde_json::to_vec(&entry).map_err(|e| format!("encode queued action: {e}"))?;
    data.push(b'\n'); // Go writes json.Marshal output plus a newline.
    let dir = queue_dir(config_dir);
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(&dir)
        .map_err(|e| format!("create action queue dir: {e}"))?;
    let name = format!(
        "{}-{}-{}.json",
        when.format("%Y%m%dT%H%M%S%.6fZ"),
        entry.action,
        random_hex()
    );
    let final_path = dir.join(&name);
    let tmp = dir.join(format!(".{name}.tmp"));
    let mut f = std::fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(0o600)
        .open(&tmp)
        .map_err(|e| format!("write queued action: {e}"))?;
    f.write_all(&data)
        .and_then(|()| f.sync_all())
        .map_err(|e| format!("write queued action: {e}"))?;
    std::fs::rename(&tmp, &final_path).map_err(|e| format!("write queued action: {e}"))?;
    Ok(final_path)
}

fn random_hex() -> String {
    let mut buf = [0u8; 4];
    if let Ok(mut f) = std::fs::File::open("/dev/urandom") {
        use std::io::Read;
        let _ = f.read_exact(&mut buf);
    }
    buf.iter().map(|b| format!("{b:02x}")).collect()
}

/// One readable queue file.
#[derive(Debug, Clone, PartialEq)]
pub struct QueuedEntry {
    pub path: PathBuf,
    pub entry: QueuedAction,
}

/// Every readable entry, oldest first (by enqueue time, then action name),
/// plus the paths that failed to parse.
pub fn list_queued(config_dir: &Path) -> (Vec<QueuedEntry>, Vec<PathBuf>) {
    let Ok(read) = std::fs::read_dir(queue_dir(config_dir)) else {
        return (Vec::new(), Vec::new());
    };
    let mut good = Vec::new();
    let mut bad = Vec::new();
    for item in read.flatten() {
        let path = item.path();
        let name = item.file_name().to_string_lossy().into_owned();
        if !name.ends_with(".json") || name.starts_with('.') {
            continue;
        }
        match std::fs::read(&path)
            .ok()
            .and_then(|b| serde_json::from_slice::<QueuedAction>(&b).ok())
        {
            Some(entry) => good.push(QueuedEntry { path, entry }),
            None => bad.push(path),
        }
    }
    good.sort_by(|a, b| {
        let ta = DateTime::<FixedOffset>::parse_from_rfc3339(&a.entry.enqueued_at).ok();
        let tb = DateTime::<FixedOffset>::parse_from_rfc3339(&b.entry.enqueued_at).ok();
        ta.cmp(&tb)
            .then_with(|| a.entry.action.cmp(&b.entry.action))
    });
    (good, bad)
}
