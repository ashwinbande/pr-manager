//! Child process execution for hook commands (Go: `internal/hooks/hooks.go`
//! `execute`, `killProcessGroup`, `tailBuffer`). Each child leads its own
//! process group, so a timeout kills the whole group, not only `sh`.

use std::io::Read;
use std::os::unix::process::CommandExt;
use std::path::Path;
use std::process::{Child, Command, Stdio};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError};
use std::thread;
use std::time::{Duration, Instant};

/// Bytes kept from the end of each output stream (Go `TailBytesCap`).
pub const TAIL_CAP: usize = 4 * 1024;

/// Exit code of a command that never exited normally (Go `ExitCodeNotRun`).
pub const EXIT_NOT_RUN: i64 = -1;

/// Outcome of one child run.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Exec {
    pub exit_code: i64,
    pub timed_out: bool,
    pub duration_ms: i64,
    pub stdout_tail: String,
    pub stderr_tail: String,
    /// Spawn failure text. A non-zero exit is data, not an error.
    pub error: Option<String>,
}

/// Runs `sh -c rendered` in `dir` with exactly `env` (`K=V` entries).
/// Stdin is `/dev/null`.
pub fn run_shell(rendered: &str, dir: &Path, env: &[String], timeout: Duration) -> Exec {
    let mut cmd = Command::new("sh");
    cmd.arg("-c").arg(rendered).current_dir(dir).env_clear();
    for kv in env {
        if let Some((k, v)) = kv.split_once('=') {
            cmd.env(k, v);
        }
    }
    run_child(cmd, timeout)
}

/// Runs `cmd` as its own process group with a timeout, capturing output tails.
pub fn run_child(mut cmd: Command, timeout: Duration) -> Exec {
    cmd.stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .process_group(0);
    let start = Instant::now();
    let elapsed_ms = || start.elapsed().as_millis() as i64;
    let mut child = match cmd.spawn() {
        Ok(c) => c,
        Err(e) => {
            return Exec {
                exit_code: EXIT_NOT_RUN,
                duration_ms: elapsed_ms(),
                error: Some(format!("start hook command: {e}")),
                ..Exec::default()
            };
        }
    };
    let pid = child.id() as i32;
    let out_rx = tail_reader(child.stdout.take());
    let err_rx = tail_reader(child.stderr.take());
    let deadline = start + timeout;

    let mut timed_out = false;
    let status = loop {
        match child.try_wait() {
            Ok(Some(st)) => break Some(st),
            Ok(None) if Instant::now() < deadline => thread::sleep(Duration::from_millis(5)),
            Ok(None) => {
                timed_out = true;
                kill_group(pid, &mut child);
                break child.wait().ok();
            }
            Err(_) => break None,
        }
    };
    // Output ends when every holder of the pipe exits. A background child
    // that keeps the pipe open runs into the same timeout (as Go's Wait does).
    let stdout = collect(&out_rx, deadline, &mut timed_out, pid, &mut child);
    let stderr = collect(&err_rx, deadline, &mut timed_out, pid, &mut child);
    Exec {
        exit_code: status
            .and_then(|s| s.code())
            .map_or(EXIT_NOT_RUN, i64::from),
        timed_out,
        duration_ms: elapsed_ms(),
        stdout_tail: tail_text(&stdout),
        stderr_tail: tail_text(&stderr),
        error: None,
    }
}

/// SIGKILL to the whole process group, falling back to the child alone.
fn kill_group(pid: i32, child: &mut Child) {
    // SAFETY: a negative pid addresses the process group this child leads.
    if unsafe { libc::kill(-pid, libc::SIGKILL) } != 0 {
        let _ = child.kill();
    }
}

/// Reads a stream to EOF on a thread and sends back the bytes kept so far.
fn tail_reader<R: Read + Send + 'static>(stream: Option<R>) -> Receiver<Vec<u8>> {
    let (tx, rx) = mpsc::channel();
    thread::spawn(move || {
        let mut keep = Vec::new();
        if let Some(mut r) = stream {
            let mut buf = [0u8; 8192];
            loop {
                match r.read(&mut buf) {
                    Ok(0) | Err(_) => break,
                    Ok(n) => {
                        keep.extend_from_slice(&buf[..n]);
                        if keep.len() > 2 * TAIL_CAP {
                            keep.drain(..keep.len() - TAIL_CAP);
                        }
                    }
                }
            }
        }
        let _ = tx.send(keep);
    });
    rx
}

/// Waits for one stream until `deadline`. Past the deadline it marks the run
/// timed out, kills the group, and waits for EOF.
fn collect(
    rx: &Receiver<Vec<u8>>,
    deadline: Instant,
    timed_out: &mut bool,
    pid: i32,
    child: &mut Child,
) -> Vec<u8> {
    match rx.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
        Ok(v) => v,
        Err(RecvTimeoutError::Timeout) => {
            *timed_out = true;
            kill_group(pid, child);
            rx.recv().unwrap_or_default()
        }
        Err(RecvTimeoutError::Disconnected) => Vec::new(),
    }
}

fn tail_text(bytes: &[u8]) -> String {
    let from = bytes.len().saturating_sub(TAIL_CAP);
    String::from_utf8_lossy(&bytes[from..]).into_owned()
}
