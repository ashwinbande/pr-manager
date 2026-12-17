//! The `prm-daemon` process: single-instance refusal against itself and against
//! the Go daemon, SIGUSR1 polls now, SIGTERM stops cleanly, and the action queue
//! drains each entry once. Temp dirs, fake `gh`, fake `osascript`. The test
//! starts and kills only the children it spawned.

mod common;

use common::*;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, ExitStatus, Stdio};
use std::sync::OnceLock;
use std::time::{Duration, Instant};

const DEADLINE: Duration = Duration::from_secs(20);

/// A helper path that never exists: spawned daemons never show a real notification.
const NO_NOTIFY_HELPER: &str = "/nonexistent/pr-manager-notify";

/// Kills and reaps the child on drop, so a failing test leaves no process behind.
struct Guard(Child);

impl Guard {
    fn pid(&self) -> i32 {
        self.0.id() as i32
    }

    /// Waits up to `DEADLINE` for the child to exit on its own.
    fn exit_status(&mut self) -> Option<ExitStatus> {
        let until = Instant::now() + DEADLINE;
        loop {
            if let Some(status) = self.0.try_wait().expect("try_wait") {
                return Some(status);
            }
            if Instant::now() > until {
                return None;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
    }

    fn signal(&self, sig: libc::c_int) {
        // SAFETY: plain kill(2) to a child this test spawned.
        unsafe { libc::kill(self.pid(), sig) };
    }
}

impl Drop for Guard {
    fn drop(&mut self) {
        if matches!(self.0.try_wait(), Ok(None)) {
            let _ = self.0.kill();
        }
        let _ = self.0.wait();
    }
}

/// Polls `cond` until it holds, or fails after `DEADLINE`.
fn wait_until(what: &str, cond: impl Fn() -> bool) {
    let until = Instant::now() + DEADLINE;
    while !cond() {
        assert!(Instant::now() < until, "timed out waiting for: {what}");
        std::thread::sleep(Duration::from_millis(50));
    }
}

/// Writes an executable shell script at `path`.
fn script(path: &Path, body: &str) {
    std::fs::create_dir_all(path.parent().expect("parent")).expect("bin dir");
    std::fs::write(path, body).expect("script");
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o755)).expect("chmod");
}

/// A bin dir with the fake `gh` and a fake `osascript` that appends its argv to `notify.log`.
/// `PATH` for children is this dir first, so no real `gh` or notifier can run.
fn fake_tools(root: &Path) -> (PathBuf, String) {
    let bin = install_gh(root);
    let notify_log = root.join("notify.log");
    script(
        &bin.join("osascript"),
        &format!(
            "#!/bin/sh\necho \"$@\" >> '{}'\nexit 0\n",
            notify_log.display()
        ),
    );
    let path = format!(
        "{}:{}",
        bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    (bin, path)
}

/// A child daemon: `bin --config-dir <dir>`, stderr to `<root>/<tag>.err`.
fn spawn(bin: &Path, dir: &Path, path_env: &str, gh_env: &[(String, String)], tag: &str) -> Guard {
    let err = std::fs::File::create(dir.with_file_name(format!("{tag}.err"))).expect("stderr file");
    let child = Command::new(bin)
        .args(["--config-dir"])
        .arg(dir)
        .env("PATH", path_env)
        .env("PR_MANAGER_NOTIFY_HELPER", NO_NOTIFY_HELPER)
        .envs(gh_env.iter().map(|(k, v)| (k.as_str(), v.as_str())))
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(err)
        .spawn()
        .expect("spawn daemon");
    Guard(child)
}

/// True when `daemon.pid` records `pid`: the child has claimed the config dir.
fn claimed_by(dir: &Path, pid: i32) -> bool {
    std::fs::read_to_string(dir.join("daemon.pid"))
        .ok()
        .and_then(|t| t.split_whitespace().next()?.parse::<i32>().ok())
        == Some(pid)
}

fn stderr_of(root: &Path, tag: &str) -> String {
    std::fs::read_to_string(root.join(format!("{tag}.err"))).unwrap_or_default()
}

fn rust_bin() -> &'static Path {
    Path::new(env!("CARGO_BIN_EXE_prm-daemon"))
}

/// Builds the Go daemon once into the target tmp dir.
fn go_daemon() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("go-pr-manager-daemon");
        let status = Command::new("go")
            .current_dir(repo_root())
            .args(["build", "-o"])
            .arg(&out)
            .arg("./cmd/pr-manager-daemon")
            .status()
            .expect("these tests need `go` on PATH");
        assert!(status.success(), "go build of cmd/pr-manager-daemon failed");
        out
    })
}

/// Config with a poll interval far above any test window, so only SIGUSR1 or startup polls run.
fn quiet_config(dir: &Path) {
    std::fs::create_dir_all(dir).expect("config dir");
    std::fs::write(
        dir.join("config.yaml"),
        "config_version: 1\npoll_interval_seconds: 3600\nrepos:\n  - name: acme/widgets\n  - name: acme/gadgets\n",
    )
    .expect("config");
}

const ONE_PR: &str = "tracking_version: 1\nfeatures:\n  - name: alpha\n    prs:\n      - url: https://github.com/acme/widgets/pull/101\n        stack: 1\n";

#[test]
fn a_second_rust_daemon_refuses_and_the_first_releases_on_sigterm() {
    let sb = Sandbox::new("proc-rust-rust");
    let dir = sb.join("cfg");
    quiet_config(&dir);
    let (_bin, path) = fake_tools(&sb.root);
    let mut first = spawn(rust_bin(), &dir, &path, &[], "first");
    wait_until("first claims daemon.pid", || claimed_by(&dir, first.pid()));

    let mut second = spawn(rust_bin(), &dir, &path, &[], "second");
    let status = second.exit_status().expect("second exits");
    assert_eq!(status.code(), Some(2), "second instance must refuse");
    let err = stderr_of(&sb.root, "second");
    assert!(err.contains("daemon already running"), "{err}");
    assert!(
        claimed_by(&dir, first.pid()),
        "the first still holds the pid file"
    );

    first.signal(libc::SIGTERM);
    let status = first.exit_status().expect("first exits on SIGTERM");
    assert_eq!(status.code(), Some(0), "SIGTERM is a clean stop");
    assert!(
        !dir.join("daemon.pid").exists(),
        "the pid file is removed on stop"
    );
    assert!(stderr_of(&sb.root, "first").contains("pr-manager daemon stopped"));
}

#[test]
fn rust_and_go_daemons_refuse_each_other_on_the_same_config_dir() {
    let sb = Sandbox::new("proc-rust-go");
    let dir = sb.join("cfg");
    quiet_config(&dir);
    let (_bin, path) = fake_tools(&sb.root);
    let go = go_daemon();

    // Go holds the pid file: Rust refuses.
    let mut go_first = spawn(go, &dir, &path, &[], "go-first");
    wait_until("go claims daemon.pid", || claimed_by(&dir, go_first.pid()));
    let mut rs = spawn(rust_bin(), &dir, &path, &[], "rs-refused");
    assert_eq!(
        rs.exit_status().and_then(|s| s.code()),
        Some(2),
        "Rust must refuse while Go runs"
    );
    assert!(stderr_of(&sb.root, "rs-refused").contains("daemon already running"));
    go_first.signal(libc::SIGKILL);
    let _ = go_first.exit_status();
    drop(go_first);

    // Rust holds the pid file (the Go pid is dead, so Rust takes it): Go refuses.
    let mut rs_holder = spawn(rust_bin(), &dir, &path, &[], "rs-holder");
    wait_until("rust claims daemon.pid", || {
        claimed_by(&dir, rs_holder.pid())
    });
    let mut go_second = spawn(go, &dir, &path, &[], "go-refused");
    assert_eq!(
        go_second.exit_status().and_then(|s| s.code()),
        Some(2),
        "Go must refuse while Rust runs"
    );
    assert!(stderr_of(&sb.root, "go-refused").contains("daemon already running"));
    rs_holder.signal(libc::SIGTERM);
    assert_eq!(rs_holder.exit_status().and_then(|s| s.code()), Some(0));
}

#[test]
fn sigusr1_polls_now_on_a_daemon_the_test_started() {
    let sb = Sandbox::new("proc-usr1");
    let dir = sb.join("cfg");
    quiet_config(&dir);
    write_tracking_text(&dir, ONE_PR);
    let polls = scenario();
    let replies = write_replies(&sb.join("replies"), &polls[..2]);
    let gh_log = sb.join("gh.log");
    let env = vec![
        (
            "FAKE_GH_RESPONSES".to_string(),
            replies.display().to_string(),
        ),
        (
            "FAKE_GH_STATE".to_string(),
            sb.join("gh-state").display().to_string(),
        ),
        ("FAKE_GH_LOG".to_string(), gh_log.display().to_string()),
    ];
    let (_bin, path) = fake_tools(&sb.root);
    let mut daemon = spawn(rust_bin(), &dir, &path, &env, "usr1");
    let calls = || std::fs::read_to_string(&gh_log).map_or(0, |t| t.lines().count());

    wait_until("the startup poll calls gh once", || calls() >= 1);
    // Let the startup cycle finish writing before the signal.
    wait_until("the startup poll is logged", || {
        std::fs::read_to_string(dir.join("daemon.log")).is_ok_and(|t| t.contains("poll ok"))
            || stderr_of(&sb.root, "usr1").contains("poll ok")
    });
    assert_eq!(calls(), 1, "no timer poll with a 3600 s interval");

    daemon.signal(libc::SIGUSR1);
    wait_until("SIGUSR1 triggers a second poll", || calls() >= 2);
    daemon.signal(libc::SIGTERM);
    assert_eq!(daemon.exit_status().and_then(|s| s.code()), Some(0));
}

/// Writes `tracking.yaml` text into the config dir.
fn write_tracking_text(dir: &Path, text: &str) {
    std::fs::write(dir.join("tracking.yaml"), text).expect("tracking");
}

#[test]
fn a_queued_action_runs_once_and_its_file_is_removed() {
    use prm_core::hooks::{QueuedAction, enqueue};
    let sb = Sandbox::new("proc-queue");
    let dir = sb.join("cfg");
    quiet_config(&dir);
    write_tracking_text(&dir, ONE_PR);
    let marker = sb.join("marker.txt");
    let now = chrono::Utc::now();
    let entry = QueuedAction {
        schema_version: 1,
        kind_of_entry: "run".into(),
        action: "mark".into(),
        level: "feature".into(),
        on: "feature".into(),
        enqueued_at: now.to_rfc3339_opts(chrono::SecondsFormat::Nanos, true),
        kind: "command".into(),
        command: format!("echo ran >> '{}'", marker.display()),
        rendered_command: format!("echo ran >> '{}'", marker.display()),
        timeout_seconds: 30,
        feature: "alpha".into(),
        context: prm_core::engine::Context {
            event: "action".into(),
            feature: "alpha".into(),
            ..Default::default()
        },
        ..QueuedAction::default()
    };
    enqueue(&dir, &entry).expect("enqueue");
    let (_bin, path) = fake_tools(&sb.root);
    let mut daemon = spawn(rust_bin(), &dir, &path, &[], "queue");

    let queue_empty = || {
        std::fs::read_dir(dir.join("action-queue")).map_or(true, |d| {
            d.flatten()
                .all(|e| !e.file_name().to_string_lossy().ends_with(".json"))
        })
    };
    wait_until("the queue drains", queue_empty);
    let actions = std::fs::read_to_string(dir.join("actions.log")).unwrap_or_default();
    assert!(
        actions.contains("\"via\":\"action\""),
        "an action record: {actions}"
    );

    // A second drain (SIGUSR1 cycle) must not run the spent entry again.
    daemon.signal(libc::SIGUSR1);
    let until = Instant::now() + Duration::from_millis(1500);
    while Instant::now() < until {
        std::thread::sleep(Duration::from_millis(50));
    }
    let ran = std::fs::read_to_string(&marker).unwrap_or_default();
    assert_eq!(
        ran.lines().count(),
        1,
        "the action ran exactly once: {ran:?}"
    );
    let records = std::fs::read_to_string(dir.join("actions.log")).unwrap_or_default();
    let run_records = records.lines().filter(|l| l.contains("echo ran")).count();
    assert_eq!(run_records, 1, "one run record: {records}");
    daemon.signal(libc::SIGTERM);
    assert_eq!(daemon.exit_status().and_then(|s| s.code()), Some(0));
}
