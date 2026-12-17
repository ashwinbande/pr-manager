//! Daemon facts for the TUI: the pidfile, `state.yaml` poll fields and the
//! poll-now signal (Go: `internal/core/tui_ops.go` DaemonStatus/PollDaemon
//! and `internal/daemon` ReadPIDFile/Poll). Read-only except `poll_daemon`,
//! which sends SIGUSR1 to a live daemon only.

use super::{Result, Service, WriteError};
use chrono::{DateTime, Utc};

/// What the daemon screen shows (Go `core.DaemonStatusView`).
#[derive(Debug, Clone, Default, PartialEq)]
pub struct DaemonStatus {
    /// PID from the pidfile, when one parses.
    pub pid: Option<i32>,
    /// Why the pidfile could not be read or parsed ("" when fine).
    pub pid_error: String,
    /// The pidfile PID is alive.
    pub running: bool,
    /// The last successful poll (`generated_at`), when any.
    pub last_poll: Option<DateTime<Utc>>,
    pub poll_error: String,
    pub consecutive_failures: i64,
    pub poll_interval_seconds: i64,
}

/// Go's `poll.ClampPollIntervalSeconds`: absent or non-positive is 90s, else [15, 3600].
pub(crate) fn clamp_poll_interval(seconds: i64) -> i64 {
    match seconds {
        s if s <= 0 => 90,
        s => s.clamp(15, 3600),
    }
}

/// Go's `store.PIDAlive`: a signal-0 probe; EPERM also means alive.
fn pid_alive(pid: i32) -> bool {
    if pid <= 0 {
        return false;
    }
    // SAFETY: signal 0 only checks that the process exists; nothing is sent.
    if unsafe { libc::kill(pid, 0) } == 0 {
        return true;
    }
    std::io::Error::last_os_error().raw_os_error() == Some(libc::EPERM)
}

/// Reads the pidfile. `Ok(None)` when there is no file; the error text when
/// the file is unreadable or holds no positive PID.
fn read_pid(path: &std::path::Path) -> std::result::Result<Option<i32>, String> {
    let text = match std::fs::read_to_string(path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(format!("read {}: {e}", path.display())),
    };
    let Some(first) = text.split_whitespace().next() else {
        return Err(format!("parse {}: empty pidfile", path.display()));
    };
    match first.parse::<i32>() {
        Ok(p) if p > 0 => Ok(Some(p)),
        _ => Err(format!(
            "parse {}: {:?} is not a PID",
            path.display(),
            text.trim()
        )),
    }
}

impl Service {
    /// Go: `core.Service.CheckDaemonRunning`. `daemon_not_running` unless the
    /// pidfile records a live PID.
    pub fn check_daemon_running(&self) -> Result<()> {
        if self.daemon_status()?.running {
            return Ok(());
        }
        Err(WriteError::usage(
            "daemon_not_running",
            "daemon is not running; the action was not queued",
            "Start the daemon with 'pr-manager daemon start', then retry",
        ))
    }

    /// Go: `core.Service.DaemonStatus`. A malformed `state.yaml` is an error;
    /// a bad pidfile is reported in `pid_error`.
    pub fn daemon_status(&self) -> Result<DaemonStatus> {
        let mut out = DaemonStatus::default();
        match read_pid(&self.dir.join("daemon.pid")) {
            Ok(Some(pid)) => {
                out.pid = Some(pid);
                out.running = pid_alive(pid);
            }
            Ok(None) => {}
            Err(e) => out.pid_error = e,
        }
        // A bad config.yaml reads as the default interval, as in Go.
        let cfg: crate::Config = read_optional(&self.dir.join("config.yaml")).unwrap_or_default();
        out.poll_interval_seconds = clamp_poll_interval(cfg.poll_interval_seconds);
        let state: crate::State = read_optional(&self.dir.join("state.yaml"))?;
        out.last_poll = state.generated_at.map(|t| t.0.with_timezone(&Utc));
        out.poll_error = state.poll_error;
        out.consecutive_failures = state.consecutive_poll_failures;
        Ok(out)
    }

    /// Go: `core.Service.PollDaemon`. Sends SIGUSR1 to the live daemon and
    /// returns its PID. A missing, stale or unparseable pidfile is an error.
    pub fn poll_daemon(&self) -> Result<i32> {
        let path = self.dir.join("daemon.pid");
        let not_running = |m: String| {
            WriteError::usage(
                "daemon_not_running",
                format!("daemon not running: {m}"),
                "Start the daemon with 'pr-manager daemon install', then try again",
            )
        };
        let pid = match read_pid(&path) {
            Ok(Some(pid)) => pid,
            Ok(None) => return Err(not_running(format!("no pidfile at {}", path.display()))),
            Err(e) => return Err(not_running(e)),
        };
        if !pid_alive(pid) {
            return Err(not_running(format!(
                "pid {pid} in {} is not alive (stale pidfile)",
                path.display()
            )));
        }
        // SAFETY: plain kill(2) with a live pid read from the pidfile.
        if unsafe { libc::kill(pid, libc::SIGUSR1) } != 0 {
            return Err(not_running(format!(
                "pid {pid} died before it could be signalled"
            )));
        }
        Ok(pid)
    }
}

/// A YAML file as `T`; a missing file reads as the default.
fn read_optional<T: serde::de::DeserializeOwned + Default>(path: &std::path::Path) -> Result<T> {
    match std::fs::read_to_string(path) {
        Ok(text) if text.trim().is_empty() => Ok(T::default()),
        Ok(text) => serde_norway::from_str(&text).map_err(|e| WriteError {
            code: String::new(),
            message: format!("{}: {e}", path.display()),
            hint: String::new(),
            exit_code: 3,
        }),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(T::default()),
        Err(e) => Err(WriteError {
            code: String::new(),
            message: format!("read {}: {e}", path.display()),
            hint: String::new(),
            exit_code: 3,
        }),
    }
}
