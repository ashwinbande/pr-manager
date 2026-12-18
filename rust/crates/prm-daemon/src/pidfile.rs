//! `daemon.pid`: the single-instance claim, shared with the Go daemon (Go
//! `daemon.AcquirePIDFile`, `ReadPIDFile`, `removePIDFileIfOurs`). The claim is
//! serialised by `daemon.pid.lock` (the store lock protocol) and written atomically.
//! A live recorded PID refuses, including a PID equal to ours. A dead or
//! unreadable one is replaced.

use prm_core::{acquire, pid_alive, write_atomic};
use std::path::{Path, PathBuf};
use std::time::Duration;

/// How long a claim waits on another process holding the lock (Go `DefaultLockTimeout`).
const LOCK_TIMEOUT: Duration = Duration::from_secs(30);

/// The pid file this process holds. Dropping it removes the file if it still records our pid.
#[derive(Debug)]
pub struct PidFile {
    path: PathBuf,
    pid: i32,
}

/// The PID a pid file records. `None` when the file is absent or does not hold a positive PID.
pub fn recorded_pid(path: &Path) -> Option<i32> {
    let text = std::fs::read_to_string(path).ok()?;
    text.split_whitespace()
        .next()?
        .parse::<i32>()
        .ok()
        .filter(|p| *p > 0)
}

/// Claims `<dir>/daemon.pid` for `pid`. Refuses with Go's `daemon already running` text.
pub fn acquire_pid_file(dir: &Path, pid: i32) -> Result<PidFile, String> {
    std::fs::create_dir_all(dir).map_err(|e| format!("daemon: create config dir: {e}"))?;
    let path = dir.join("daemon.pid");
    let lock = acquire(&path, LOCK_TIMEOUT)
        .map_err(|e| format!("daemon: lock pidfile {}: {e}", path.display()))?;
    if let Some(held) = recorded_pid(&path)
        && pid_alive(held)
    {
        return Err(format!(
            "daemon already running: pid {held} is already running (recorded in {})",
            path.display()
        ));
    }
    write_atomic(&path, format!("{pid}\n").as_bytes())
        .map_err(|e| format!("daemon: write pidfile {}: {e}", path.display()))?;
    drop(lock);
    Ok(PidFile { path, pid })
}

impl Drop for PidFile {
    fn drop(&mut self) {
        // A successor's pid file is never removed (Go `removePIDFileIfOurs`).
        if recorded_pid(&self.path) == Some(self.pid) {
            let _ = std::fs::remove_file(&self.path);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn dir(tag: &str) -> PathBuf {
        let d = std::env::temp_dir().join(format!("pidfile-{tag}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&d);
        d
    }

    #[test]
    fn a_live_recorded_pid_refuses_and_a_dead_one_is_replaced() {
        let d = dir("refuse");
        std::fs::create_dir_all(&d).expect("dir");
        // Our own pid is alive, so it refuses even though it is our pid (Go: pid reuse is not told apart).
        std::fs::write(d.join("daemon.pid"), format!("{}\n", std::process::id())).expect("pid");
        let err = acquire_pid_file(&d, 999_999).expect_err("live pid refuses");
        assert!(err.starts_with("daemon already running: pid "), "{err}");
        // A pid that cannot exist is replaced.
        std::fs::write(d.join("daemon.pid"), "2147483646\n").expect("pid");
        let held = acquire_pid_file(&d, std::process::id() as i32).expect("dead pid is replaced");
        assert_eq!(
            recorded_pid(&d.join("daemon.pid")),
            Some(std::process::id() as i32)
        );
        drop(held);
        assert!(!d.join("daemon.pid").exists(), "released by its holder");
    }

    #[test]
    fn a_successor_pid_file_survives_our_release() {
        let d = dir("successor");
        std::fs::create_dir_all(&d).expect("dir");
        let ours = acquire_pid_file(&d, 4_242_000).expect("claim");
        std::fs::write(d.join("daemon.pid"), "4242001\n").expect("successor");
        drop(ours);
        assert_eq!(recorded_pid(&d.join("daemon.pid")), Some(4242001));
    }
}
