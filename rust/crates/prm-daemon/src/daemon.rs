//! The foreground poll loop (Go `daemon.Loop.Run` and `runCycle`). Startup
//! rotates `daemon.log`, claims `daemon.pid` and checks the config. Then each
//! cycle drains the action queue, polls, and waits for the next delay. A wake
//! (SIGUSR1) or a stop (SIGTERM/SIGINT) ends the wait early.

use crate::config::Config;
use crate::cycle::{Deps, poll_once_until};
use crate::drain;
use crate::pidfile::acquire_pid_file;
use crate::poll::clamp_interval;
use chrono::{DateTime, SecondsFormat, Utc};
use prm_core::Gh;
use prm_core::hooks::{NotifyExec, Runner};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{Receiver, RecvTimeoutError};
use std::time::{Duration, Instant};

/// daemon.log rotation threshold (Go `MaxDaemonLogBytes`).
pub const MAX_LOG_BYTES: u64 = 10 << 20;
/// Rotated generations kept: `daemon.log.1` to `.3`.
const LOG_GENERATIONS: u32 = 3;

/// Makes a fresh notifier for each use. Each use owns its own `Box`.
pub type NotifyFactory = Box<dyn Fn() -> Box<dyn NotifyExec>>;

/// The loop and everything it touches. Tests and the binary fill it in.
pub struct Loop {
    pub dir: PathBuf,
    pub gh: Gh,
    pub notify: NotifyFactory,
    /// Loop log lines (stderr in the binary, which launchd sends to daemon.log).
    pub log: Box<dyn Write>,
    /// Set by SIGTERM or SIGINT. Checked before every cycle and every wait.
    pub stop: Arc<AtomicBool>,
    /// One pending token means "poll now" (SIGUSR1). Senders never block.
    pub wake: Receiver<()>,
}

impl Loop {
    /// Runs until stopped. An error means a startup failure only: the pid file is
    /// held, or the config is unreadable. A failed poll is logged and retried.
    pub fn run(&mut self) -> Result<(), String> {
        std::fs::create_dir_all(&self.dir).map_err(|e| format!("create config dir: {e}"))?;
        if let Err(e) = rotate_log(&self.dir.join("daemon.log"), MAX_LOG_BYTES) {
            self.logf(&format!("daemon.log rotation failed (continuing): {e}"));
        }
        let pid = std::process::id() as i32;
        let _claim = acquire_pid_file(&self.dir, pid)?;
        prm_core::validate::daemon_check(&self.dir)?;
        Config::load(&self.dir)?;
        self.logf(&format!(
            "pr-manager daemon started pid={pid} config_dir={}",
            self.dir.display()
        ));
        loop {
            if self.stop.load(Ordering::SeqCst) {
                self.logf("pr-manager daemon stopped");
                return Ok(());
            }
            let delay = self.cycle();
            if self.stop.load(Ordering::SeqCst) {
                self.logf("pr-manager daemon stopped (after current poll)");
                return Ok(());
            }
            if !self.wait(delay) {
                self.logf("pr-manager daemon stopped");
                return Ok(());
            }
        }
    }

    /// One drain, one poll, its hooks. Returns the wait before the next poll.
    fn cycle(&mut self) -> Duration {
        let now = Utc::now();
        let mut runner = Runner::new(&self.dir, (self.notify)());
        runner.now = Some(now);
        let stop = self.stop.clone();
        let mut lines = Vec::new();
        drain::drain(
            &self.dir,
            now,
            &runner,
            &|| stop.load(Ordering::SeqCst),
            &mut |line| lines.push(line),
        );
        for line in lines {
            self.logf(&line);
        }

        let deps = Deps {
            gh: self.gh.clone(),
            notify: (self.notify)(),
        };
        match poll_once_until(&self.dir, now, deps, Some(&self.stop)) {
            Err(failed) => {
                self.logf(&format!("poll failed: {}", failed.message));
                let delay = self.interval();
                self.logf(&format!("next poll in {}", go_duration(delay)));
                delay
            }
            Ok(cycle) => {
                for line in &cycle.hook_failures {
                    self.logf(line);
                }
                if cycle.shutdown_skipped > 0 {
                    self.logf(&format!(
                        "shutdown requested: skipping hooks for {} event(s) (dedup already persisted by the poll)",
                        cycle.shutdown_skipped
                    ));
                }
                let out = &cycle.outcome;
                let delay = if out.next_poll_delay_seconds > 0 {
                    Duration::from_secs(out.next_poll_delay_seconds as u64)
                } else {
                    self.interval()
                };
                if out.failures.is_empty() {
                    self.logf(&format!(
                        "poll ok fetched={} events={} next_poll_in={}",
                        out.fetched,
                        out.events.len(),
                        go_duration(delay)
                    ));
                } else {
                    self.logf(&format!(
                        "poll partial/failed fetched={} events={} failures={} consecutive={} next_poll_in={} poll_error={:?}",
                        out.fetched,
                        out.events.len(),
                        out.failures.len(),
                        out.consecutive_poll_failures,
                        go_duration(delay),
                        out.poll_error
                    ));
                }
                delay
            }
        }
    }

    /// The configured poll interval, clamped. A config that cannot load uses the default (Go `NextDelay`).
    fn interval(&self) -> Duration {
        let secs = Config::load(&self.dir).map_or(0, |c| c.poll_interval_seconds);
        Duration::from_secs(clamp_interval(secs) as u64)
    }

    /// Waits for `delay`, a wake or a stop. False only when a stop was requested.
    fn wait(&self, delay: Duration) -> bool {
        let deadline = Instant::now() + delay;
        loop {
            if self.stop.load(Ordering::SeqCst) {
                return false;
            }
            let left = deadline.saturating_duration_since(Instant::now());
            if left.is_zero() {
                return true;
            }
            // Short slices, so a stop set by the signal thread is seen promptly.
            let slice = left.min(Duration::from_millis(100));
            match self.wake.recv_timeout(slice) {
                Ok(()) => return true,
                Err(RecvTimeoutError::Timeout) => {}
                Err(RecvTimeoutError::Disconnected) => std::thread::sleep(slice),
            }
        }
    }

    fn logf(&mut self, line: &str) {
        let now: DateTime<Utc> = Utc::now();
        let _ = writeln!(
            self.log,
            "{} {line}",
            now.to_rfc3339_opts(SecondsFormat::Secs, true)
        );
    }
}

/// Rotates `path` to `path.1` when it exceeds `max` bytes. Shifts `.1` to `.2` and `.2` to `.3`. The oldest is dropped.
pub fn rotate_log(path: &Path, max: u64) -> std::io::Result<()> {
    let size = match std::fs::metadata(path) {
        Ok(m) => m.len(),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(e) => return Err(e),
    };
    if size <= max {
        return Ok(());
    }
    let generation = |n: u32| PathBuf::from(format!("{}.{n}", path.display()));
    let _ = std::fs::remove_file(generation(LOG_GENERATIONS));
    for n in (1..LOG_GENERATIONS).rev() {
        match std::fs::rename(generation(n), generation(n + 1)) {
            Ok(()) => {}
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
            Err(e) => return Err(e),
        }
    }
    std::fs::rename(path, generation(1))
}

/// Go's `time.Duration.String` for whole seconds: `90s`, `1m30s`, `1h0m0s`.
pub fn go_duration(d: Duration) -> String {
    let s = d.as_secs();
    let (h, m, sec) = (s / 3600, (s % 3600) / 60, s % 60);
    if h > 0 {
        format!("{h}h{m}m{sec}s")
    } else if m > 0 {
        format!("{m}m{sec}s")
    } else {
        format!("{sec}s")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn durations_print_like_go() {
        assert_eq!(go_duration(Duration::from_secs(0)), "0s");
        assert_eq!(go_duration(Duration::from_secs(90)), "1m30s");
        assert_eq!(go_duration(Duration::from_secs(3600)), "1h0m0s");
        assert_eq!(go_duration(Duration::from_secs(3725)), "1h2m5s");
    }

    #[test]
    fn rotation_keeps_three_generations_and_drops_the_oldest() {
        let d = std::env::temp_dir().join(format!("rotate-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&d);
        std::fs::create_dir_all(&d).expect("dir");
        let log = d.join("daemon.log");
        for (name, body) in [
            ("daemon.log", "new-0123456789"),
            ("daemon.log.1", "one"),
            ("daemon.log.2", "two"),
            ("daemon.log.3", "three"),
        ] {
            std::fs::write(d.join(name), body).expect("write");
        }
        rotate_log(&log, 5).expect("rotate");
        assert!(!log.exists());
        assert_eq!(
            std::fs::read_to_string(d.join("daemon.log.1")).expect("1"),
            "new-0123456789"
        );
        assert_eq!(
            std::fs::read_to_string(d.join("daemon.log.2")).expect("2"),
            "one"
        );
        assert_eq!(
            std::fs::read_to_string(d.join("daemon.log.3")).expect("3"),
            "two"
        );
        std::fs::write(&log, "small").expect("small");
        rotate_log(&log, 5).expect("no-op");
        assert!(log.exists(), "a file under the limit is not rotated");
    }
}
