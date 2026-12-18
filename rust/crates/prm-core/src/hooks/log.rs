//! Append-only `actions.log` writer (Go: `internal/hooks/log.go` `LogWriter`).
//! One JSON object per line, with Go's field names and omitempty rules. The
//! read side lives in `service/actionlog.rs`.

use crate::service::acquire;
use serde::{Deserialize, Serialize};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::time::Duration;

/// Rotation threshold (Go `DefaultMaxLogBytes`).
pub const DEFAULT_MAX_LOG_BYTES: u64 = 10 << 20;

/// Same wait as Go's `DefaultLockTimeout`.
const LOCK_TIMEOUT: Duration = Duration::from_secs(30);

/// One `actions.log` record (Go `hooks.LogEntry`). Field order is Go's.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct LogEntry {
    pub ts: String,
    pub event: String,
    pub pr_url: String,
    pub rendered_command: String,
    pub exit_code: i64,
    pub timed_out: bool,
    pub duration_ms: i64,
    pub stdout_tail: String,
    pub stderr_tail: String,
    pub via: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub scope: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub schedule: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub outcome: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub var: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub rendered_notify_title: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub expired: i64,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub superseded: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub action: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub source: String,
}

fn is_zero(n: &i64) -> bool {
    *n == 0
}

/// Go's `json.Marshal` output for one entry, without the newline. Go escapes
/// `<`, `>`, `&` and the two line separators inside strings; serde does not.
pub fn go_json_line(entry: &LogEntry) -> Result<String, String> {
    let raw = serde_json::to_string(entry).map_err(|e| format!("encode actions.log entry: {e}"))?;
    Ok(raw
        .replace('<', "\\u003c")
        .replace('>', "\\u003e")
        .replace('&', "\\u0026")
        .replace('\u{2028}', "\\u2028")
        .replace('\u{2029}', "\\u2029"))
}

/// Appends entries to one `actions.log` under the store lock.
pub struct LogWriter {
    pub path: PathBuf,
    pub max_bytes: u64,
}

impl LogWriter {
    pub fn new(path: impl Into<PathBuf>) -> Self {
        Self {
            path: path.into(),
            max_bytes: DEFAULT_MAX_LOG_BYTES,
        }
    }

    /// Appends one line, rotating first when the file is over the threshold.
    pub fn append(&self, entry: &LogEntry) -> Result<(), String> {
        let mut line = go_json_line(entry)?;
        line.push('\n');
        let dir = self.path.parent().unwrap_or(Path::new("."));
        std::fs::create_dir_all(dir).map_err(|e| format!("create actions.log dir: {e}"))?;
        let _lock =
            acquire(&self.path, LOCK_TIMEOUT).map_err(|e| format!("lock actions.log: {e}"))?;
        self.rotate_locked()?;
        let mut f = std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(&self.path)
            .map_err(|e| format!("open actions.log: {e}"))?;
        f.write_all(line.as_bytes())
            .map_err(|e| format!("append actions.log: {e}"))?;
        f.sync_all().map_err(|e| format!("sync actions.log: {e}"))
    }

    /// Shifts `actions.log` to `.1`, `.2`, `.3` once it passes `max_bytes`.
    fn rotate_locked(&self) -> Result<(), String> {
        let size = match std::fs::metadata(&self.path) {
            Ok(m) => m.len(),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(()),
            Err(e) => return Err(format!("stat actions.log: {e}")),
        };
        if size <= self.max_bytes {
            return Ok(());
        }
        let suffixed = |n: u8| PathBuf::from(format!("{}.{n}", self.path.display()));
        remove_if_exists(&suffixed(3))?;
        rename_if_exists(&suffixed(2), &suffixed(3))?;
        rename_if_exists(&suffixed(1), &suffixed(2))?;
        rename_if_exists(&self.path, &suffixed(1))
    }
}

fn remove_if_exists(path: &Path) -> Result<(), String> {
    match std::fs::remove_file(path) {
        Err(e) if e.kind() != std::io::ErrorKind::NotFound => Err(format!(
            "rotate actions.log: remove {}: {e}",
            path.display()
        )),
        _ => Ok(()),
    }
}

fn rename_if_exists(from: &Path, to: &Path) -> Result<(), String> {
    match std::fs::rename(from, to) {
        Err(e) if e.kind() != std::io::ErrorKind::NotFound => Err(format!(
            "rotate actions.log: rename {} to {}: {e}",
            from.display(),
            to.display()
        )),
        _ => Ok(()),
    }
}
