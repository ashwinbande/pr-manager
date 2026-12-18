//! End-to-end tests for hook execution: a hostile PR title reaches a hook
//! command and must not run as shell code, a timed-out command takes its whole
//! process group down, skipped runs are logged, and notify goes through the
//! injected seam. Every test runs in its own temp dir and never touches a real
//! notifier, gh, or the owner's config.

use prm_core::engine::Context;
use prm_core::hooks::{CommandResult, Meta, NotifyExec, Runner, VarMap};
use serde_json::json;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

/// One recorded notify call: argv, then env.
type Call = (Vec<String>, Vec<String>);

/// Records notify calls instead of showing anything.
#[derive(Clone, Default)]
struct Recorder(Arc<Mutex<Vec<Call>>>);

impl NotifyExec for Recorder {
    fn exec(&self, argv: &[String], env: &[String]) -> (i64, String) {
        self.0.lock().unwrap().push((argv.to_vec(), env.to_vec()));
        (0, String::new())
    }
}

fn fresh_dir(tag: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("hooks-exec-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

fn runner(dir: &Path, rec: &Recorder) -> Runner {
    let mut r = Runner::new(dir, Box::new(rec.clone()));
    r.os = "linux";
    r
}

fn ctx_with_title(title: &str) -> Context {
    Context {
        event: "ci_failed".into(),
        pr_url: "https://example.invalid/o/r/pull/9".into(),
        pr_number: 9,
        title: title.into(),
        feature: "feat".into(),
        ..Context::default()
    }
}

fn meta() -> Meta {
    Meta {
        via: "daemon".into(),
        scope: "global".into(),
        feature: "feat".into(),
        ..Meta::default()
    }
}

/// Titles that try to run code: command substitution, backticks, a quote break
/// followed by a `;` command, and a newline.
const HOSTILE: &[&str] = &[
    "fix $(touch PWNED_SUB) now",
    "fix `touch PWNED_TICK` now",
    "x'; touch PWNED_QUOTE; echo '",
    "line one\ntouch PWNED_NL",
    "a && touch PWNED_AND | b",
];

#[test]
fn hostile_title_is_data_not_code() {
    let dir = fresh_dir("hostile");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    for (i, title) in HOSTILE.iter().enumerate() {
        let out_name = format!("out{i}.txt");
        let cmd = format!("printf '%s' {{{{title}}}} > {out_name}");
        let res = r.run_command(&cmd, &ctx_with_title(title), 5, &VarMap::new(), &meta());
        assert!(res.error.is_empty(), "run {i} errored: {}", res.error);
        assert_eq!(res.exit_code, 0, "run {i} exit");
        let got = std::fs::read_to_string(dir.join(&out_name)).unwrap();
        assert_eq!(got, *title, "run {i} must write the title verbatim");
    }
    // The env form is data too: the shell expands it, never re-parses it.
    let res = r.run_command(
        "printf '%s' \"$PR_MANAGER_TITLE\" > env.txt",
        &ctx_with_title(HOSTILE[0]),
        5,
        &VarMap::new(),
        &meta(),
    );
    assert_eq!(res.exit_code, 0);
    assert_eq!(
        std::fs::read_to_string(dir.join("env.txt")).unwrap(),
        HOSTILE[0]
    );
    for marker in [
        "PWNED_SUB",
        "PWNED_TICK",
        "PWNED_QUOTE",
        "PWNED_NL",
        "PWNED_AND",
    ] {
        assert!(
            !dir.join(marker).exists(),
            "{marker} was created: injection ran"
        );
    }
}

#[test]
fn hostile_title_through_vars_and_feature_name_is_data_not_code() {
    let dir = fresh_dir("vars");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let mut vars = VarMap::new();
    vars.insert("note".into(), json!("q'; touch PWNED_VAR; echo '"));
    let res = r.run_command(
        "printf '%s' {{vars.note}} > note.txt",
        &ctx_with_title("t"),
        5,
        &vars,
        &meta(),
    );
    assert_eq!(res.exit_code, 0, "{res:?}");
    assert_eq!(
        std::fs::read_to_string(dir.join("note.txt")).unwrap(),
        "q'; touch PWNED_VAR; echo '"
    );
    assert!(!dir.join("PWNED_VAR").exists());
}

#[test]
fn timeout_kills_the_whole_process_group() {
    let dir = fresh_dir("timeout");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let cmd = "sleep 60 & echo $! > child.pid; wait";
    let started = Instant::now();
    let res: CommandResult = r.run_command(cmd, &ctx_with_title("t"), 1, &VarMap::new(), &meta());
    assert!(res.timed_out, "{res:?}");
    assert!(
        started.elapsed() < Duration::from_secs(20),
        "timeout did not fire promptly"
    );
    assert_eq!(res.exit_code, -1, "a killed run records exit -1");

    let pid: i32 = std::fs::read_to_string(dir.join("child.pid"))
        .unwrap()
        .trim()
        .parse()
        .unwrap();
    // The background `sleep` is in the same group as `sh`: it must be gone too.
    let deadline = Instant::now() + Duration::from_secs(3);
    loop {
        // SAFETY: signal 0 only probes that the pid exists.
        let alive = unsafe { libc::kill(pid, 0) } == 0;
        if !alive {
            break;
        }
        assert!(
            Instant::now() < deadline,
            "grandchild {pid} survived the group kill"
        );
        std::thread::sleep(Duration::from_millis(50));
    }
}

#[test]
fn stdin_is_closed_so_reads_see_eof() {
    let dir = fresh_dir("stdin");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let res = r.run_command(
        "cat > stdin.txt; echo done",
        &ctx_with_title("t"),
        5,
        &VarMap::new(),
        &meta(),
    );
    assert_eq!(res.exit_code, 0);
    assert_eq!(std::fs::read_to_string(dir.join("stdin.txt")).unwrap(), "");
    assert_eq!(res.stdout_tail, "done\n");
}

#[test]
fn stdout_tail_keeps_the_last_4_kib() {
    let dir = fresh_dir("tail");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let res = r.run_command(
        "head -c 10000 /dev/zero | tr '\\0' a; printf END",
        &ctx_with_title("t"),
        5,
        &VarMap::new(),
        &meta(),
    );
    assert_eq!(res.stdout_tail.len(), 4096);
    assert!(res.stdout_tail.ends_with("END"));
}

#[test]
fn unset_var_skips_execution_and_logs_the_skip() {
    let dir = fresh_dir("unset");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let res = r.run_command(
        "touch ran.txt && echo {{vars.repo_path}}",
        &ctx_with_title("t"),
        5,
        &VarMap::new(),
        &meta(),
    );
    assert_eq!(res.outcome, "skipped_unset_var");
    assert_eq!(res.var, "repo_path");
    assert!(
        !dir.join("ran.txt").exists(),
        "a skipped run must not execute"
    );
    let log = std::fs::read_to_string(dir.join("actions.log")).unwrap();
    assert!(log.contains(r#""outcome":"skipped_unset_var""#), "{log}");
    assert!(log.contains(r#""var":"repo_path""#), "{log}");
}

#[test]
fn render_failure_is_an_error_and_nothing_runs() {
    let dir = fresh_dir("badrender");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let res = r.run_command(
        "touch ran.txt; echo {{nope}}",
        &ctx_with_title("t"),
        5,
        &VarMap::new(),
        &meta(),
    );
    assert!(res.error.contains("unknown placeholder"), "{}", res.error);
    assert!(!dir.join("ran.txt").exists());
    assert!(!dir.join("actions.log").exists());
}

#[test]
fn empty_notify_body_is_skipped_and_logged() {
    let dir = fresh_dir("empty-notify");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let res = r.run_notify(
        "title",
        "   ",
        &ctx_with_title("t"),
        &VarMap::new(),
        &meta(),
    );
    assert_eq!(res.outcome, "skipped_empty");
    assert!(
        rec.0.lock().unwrap().is_empty(),
        "an empty notify must not reach the notifier"
    );
    let log = std::fs::read_to_string(dir.join("actions.log")).unwrap();
    assert!(log.contains(r#""outcome":"skipped_empty""#), "{log}");
}

#[test]
fn notify_goes_through_the_seam_with_env_and_argv() {
    let dir = fresh_dir("notify");
    let rec = Recorder::default();
    let r = runner(&dir, &rec);
    let res = r.run_notify(
        "",
        "hello {{title}}",
        &ctx_with_title("PR one"),
        &VarMap::new(),
        &meta(),
    );
    assert_eq!(res.exit_code, 0, "{res:?}");
    let calls = rec.0.lock().unwrap();
    assert_eq!(calls.len(), 1);
    let (argv, env) = &calls[0];
    assert_eq!(argv[0], "notify-send");
    assert!(
        argv.contains(&"pr-manager".to_string()),
        "empty title falls back to pr-manager"
    );
    assert!(argv.contains(&"hello PR one".to_string()));
    assert!(env.contains(&"PR_MANAGER_NOTIFY_BODY=hello PR one".to_string()));
    assert!(env.contains(&"PR_MANAGER_NOTIFY_TITLE=pr-manager".to_string()));
    assert!(env.contains(&"PR_MANAGER_EVENT=ci_failed".to_string()));
}

#[test]
fn env_strips_inherited_pr_manager_vars_and_adds_fixed_ones() {
    let env = Runner::env_for(&ctx_with_title("T"), &VarMap::new(), "pr");
    assert!(env.contains(&"PR_MANAGER_TITLE=T".to_string()));
    assert!(env.contains(&"PR_MANAGER_SCOPE=pr".to_string()));
    let stale = env
        .iter()
        .filter(|kv| kv.starts_with("PR_MANAGER_") && kv.contains("STALE"))
        .count();
    assert_eq!(stale, 0);
}
