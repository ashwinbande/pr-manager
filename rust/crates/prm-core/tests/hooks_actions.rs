//! Custom actions through the Service: prepare on a feature row, the confirm
//! gate, and the queue write when the daemon is alive. Each test owns a temp
//! config dir. The "daemon" is this test process: its pid goes into daemon.pid,
//! so no real daemon is touched and nothing signals a process.

use prm_core::Service;
use std::path::{Path, PathBuf};

fn fresh_dir(tag: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("hooks-actions-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    std::fs::write(
        dir.join("config.yaml"),
        r#"actions:
  - name: note
    on: feature
    command: "printf '%s' {{feature}} > note.txt"
  - name: ping
    on: feature
    confirm: true
    command: "echo {{vars.target}}"
  - name: quiet
    on: feature
    notify:
      title: "{{feature}}"
      body: "{{vars.missing}}"
"#,
    )
    .unwrap();
    std::fs::write(
        dir.join("tracking.yaml"),
        "features:\n  - name: feat\n    prs: []\n",
    )
    .unwrap();
    dir
}

/// A stand-in daemon: a `sleep` this test starts and owns. Queueing signals the
/// pid in daemon.pid (to poll), so it must never be the test process itself.
/// The child is killed when the guard drops.
struct FakeDaemon(std::process::Child);

impl Drop for FakeDaemon {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

fn write_live_daemon_pid(dir: &Path) -> FakeDaemon {
    let child = std::process::Command::new("sleep")
        .arg("60")
        .spawn()
        .unwrap();
    std::fs::write(dir.join("daemon.pid"), format!("{}\n", child.id())).unwrap();
    FakeDaemon(child)
}

#[test]
fn feature_action_renders_and_queues_when_daemon_is_alive() {
    let dir = fresh_dir("queue");
    let _daemon = write_live_daemon_pid(&dir);
    let svc = Service::new(&dir);
    let p = svc.prepare_action_for_feature("feat", "note").unwrap();
    assert_eq!(p.rendered, "printf '%s' 'feat' > note.txt");
    assert!(!p.skipped());
    let receipt = svc.run_prepared_action(&p, false).unwrap();
    assert_eq!(receipt.name, "note");
    assert_eq!(receipt.level, "global");
    let (queued, bad) = prm_core::hooks::list_queued(&dir);
    assert!(bad.is_empty());
    assert_eq!(queued.len(), 1);
    assert_eq!(
        queued[0].entry.rendered_command,
        "printf '%s' 'feat' > note.txt"
    );
    assert_eq!(queued[0].entry.kind_of_entry, "run");
}

#[test]
fn queueing_refuses_when_the_daemon_is_not_running() {
    let dir = fresh_dir("nodaemon");
    let svc = Service::new(&dir);
    let p = svc.prepare_action_for_feature("feat", "note").unwrap();
    let err = svc.run_prepared_action(&p, false).unwrap_err();
    assert_eq!(err.code, "daemon_not_running");
    assert!(!dir.join("action-queue").exists(), "nothing may be queued");
}

#[test]
fn confirm_action_needs_confirmation_and_shows_the_rendered_text() {
    let dir = fresh_dir("confirm");
    let _daemon = write_live_daemon_pid(&dir);
    let config = std::fs::read_to_string(dir.join("config.yaml")).unwrap();
    std::fs::write(
        dir.join("config.yaml"),
        config + "vars:\n  target: 'x; touch PWNED_CONFIRM'\n",
    )
    .unwrap();
    let svc = Service::new(&dir);
    let p = svc.prepare_action_for_feature("feat", "ping").unwrap();
    assert!(p.confirm);
    assert_eq!(
        p.rendered, "echo 'x; touch PWNED_CONFIRM'",
        "the dialog shows the escaped command"
    );
    let err = svc.run_prepared_action(&p, false).unwrap_err();
    assert_eq!(err.code, "confirmation_required");
    assert!(!dir.join("action-queue").exists());
    svc.run_prepared_action(&p, true).unwrap();
    assert!(!dir.join("PWNED_CONFIRM").exists());
}

#[test]
fn unset_var_action_is_a_skip_that_queues_a_marker() {
    let dir = fresh_dir("skip");
    let _daemon = write_live_daemon_pid(&dir);
    let svc = Service::new(&dir);
    let p = svc.prepare_action_for_feature("feat", "quiet").unwrap();
    assert!(p.skipped());
    assert_eq!(
        p.entry.outcome, "skipped_unset_var",
        "a notify body with an unset var skips"
    );
    assert_eq!(p.entry.var, "missing");
    let receipt = svc.run_prepared_action(&p, false).unwrap();
    assert_eq!(receipt.outcome, "skipped_unset_var");
    assert_eq!(receipt.var, "missing");
}

#[test]
fn unknown_action_lists_the_available_names() {
    let dir = fresh_dir("unknown");
    let svc = Service::new(&dir);
    let err = svc.prepare_action_for_feature("feat", "nope").unwrap_err();
    assert_eq!(err.code, "action_not_found");
    assert!(err.message.contains("note, ping, quiet"), "{}", err.message);
}

#[test]
fn hook_test_on_an_untracked_pr_runs_nothing() {
    // Resolution needs a tracked PR. An untracked URL must fail, not run anything.
    let dir = fresh_dir("hooktest");
    let svc = Service::new(&dir);
    assert!(
        svc.hook_test("https://example.invalid/o/r/pull/1", "ci_failed")
            .is_err()
    );
    assert!(!dir.join("actions.log").exists());
}
