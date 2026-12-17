//! Darwin notify routing: the bundled helper when found, osascript otherwise,
//! osascript again when the helper fails. Helper lookup rules are checked as a
//! pure function. Every notifier is a recording fake, so no banner can appear.

use prm_core::engine::Context;
use prm_core::hooks::{Meta, NotifyExec, Runner, VarMap, notify_helper_path};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};

const HELPER: &str = "/nonexistent-dir/pr-manager-notify.app/Contents/MacOS/pr-manager-notify";
const URL: &str = "https://github.com/acme/api/pull/7";

/// One recorded call: argv, then env.
type Call = (Vec<String>, Vec<String>);

/// Records each call and answers with the next scripted exit code (0 when none is left).
#[derive(Clone, Default)]
struct Scripted {
    calls: Arc<Mutex<Vec<Call>>>,
    codes: Arc<Mutex<Vec<i64>>>,
}

impl NotifyExec for Scripted {
    fn exec(&self, argv: &[String], env: &[String]) -> (i64, String) {
        self.calls
            .lock()
            .unwrap()
            .push((argv.to_vec(), env.to_vec()));
        let mut codes = self.codes.lock().unwrap();
        let code = if codes.is_empty() { 0 } else { codes.remove(0) };
        (code, String::new())
    }
}

fn fresh_dir(tag: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("notify-helper-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

fn runner(tag: &str, fake: &Scripted, helper: Option<&str>) -> Runner {
    let mut r = Runner::new(fresh_dir(tag), Box::new(fake.clone()));
    r.os = "darwin";
    r.helper = helper.map(PathBuf::from);
    r
}

fn ctx(url: &str) -> Context {
    Context {
        event: "pr_merged".into(),
        pr_url: url.into(),
        pr_number: 7,
        feature: "feat".into(),
        ..Context::default()
    }
}

fn meta() -> Meta {
    Meta {
        via: "daemon".into(),
        scope: "pr".into(),
        feature: "feat".into(),
        ..Meta::default()
    }
}

fn env_value<'a>(env: &'a [String], key: &str) -> Option<&'a str> {
    env.iter()
        .find_map(|kv| kv.strip_prefix(key)?.strip_prefix('='))
}

#[test]
fn helper_found_runs_helper_with_url_env() {
    let fake = Scripted::default();
    let r = runner("found", &fake, Some(HELPER));
    let res = r.run_notify("PR", "done", &ctx(URL), &VarMap::new(), &meta());
    let calls = fake.calls.lock().unwrap();
    assert_eq!(calls.len(), 1, "one call when the helper succeeds");
    assert_eq!(calls[0].0, vec![HELPER.to_string()]);
    assert_eq!(env_value(&calls[0].1, "PR_MANAGER_NOTIFY_URL"), Some(URL));
    assert_eq!(
        env_value(&calls[0].1, "PR_MANAGER_NOTIFY_BODY"),
        Some("done")
    );
    assert_eq!(res.exit_code, 0);
}

#[test]
fn no_helper_runs_osascript() {
    let fake = Scripted::default();
    let r = runner("none", &fake, None);
    r.run_notify("PR", "done", &ctx(URL), &VarMap::new(), &meta());
    let calls = fake.calls.lock().unwrap();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0].0[0], "osascript");
}

#[test]
fn helper_exit_2_falls_back_to_osascript_once() {
    let fake = Scripted {
        codes: Arc::new(Mutex::new(vec![2])),
        ..Scripted::default()
    };
    let r = runner("fallback", &fake, Some(HELPER));
    let res = r.run_notify("PR", "done", &ctx(URL), &VarMap::new(), &meta());
    let calls = fake.calls.lock().unwrap();
    assert_eq!(calls.len(), 2, "helper, then osascript");
    assert_eq!(calls[0].0, vec![HELPER.to_string()]);
    assert_eq!(calls[1].0[0], "osascript");
    assert_eq!(res.exit_code, 0, "the osascript result is reported");
}

#[test]
fn no_pr_url_sets_empty_url_env() {
    let fake = Scripted::default();
    let r = runner("no-url", &fake, Some(HELPER));
    r.run_notify("PR", "done", &ctx(""), &VarMap::new(), &meta());
    let calls = fake.calls.lock().unwrap();
    assert_eq!(env_value(&calls[0].1, "PR_MANAGER_NOTIFY_URL"), Some(""));
}

#[test]
fn queued_notify_and_completion_carry_the_url() {
    let fake = Scripted::default();
    let r = runner("queued", &fake, Some(HELPER));
    r.run_rendered_notify(
        "PR",
        "done",
        "PR",
        "done",
        &ctx(URL),
        &VarMap::new(),
        &meta(),
    );
    r.notify_plain(
        "pr-manager action x",
        "finished",
        &ctx(URL),
        &VarMap::new(),
        &meta(),
    );
    let calls = fake.calls.lock().unwrap();
    assert_eq!(calls.len(), 2);
    for (_, env) in calls.iter() {
        assert_eq!(env_value(env, "PR_MANAGER_NOTIFY_URL"), Some(URL));
    }
}

#[test]
fn helper_lookup_env_is_the_only_candidate_when_set() {
    let root = fresh_dir("lookup-env");
    let bin = root.join("bin");
    let bundle = bin.join("pr-manager-notify.app/Contents/MacOS/pr-manager-notify");
    std::fs::create_dir_all(bundle.parent().unwrap()).unwrap();
    std::fs::write(&bundle, b"x").unwrap();
    let exe = bin.join("prm");
    std::fs::write(&exe, b"x").unwrap();
    let file = root.join("custom-helper");
    std::fs::write(&file, b"x").unwrap();

    assert_eq!(
        notify_helper_path(Some(file.to_str().unwrap()), Some(&exe)),
        Some(file.clone()),
        "env naming a file wins"
    );
    assert_eq!(
        notify_helper_path(Some(root.join("missing").to_str().unwrap()), Some(&exe)),
        None,
        "env naming a missing path means no helper, even with a bundle beside the exe"
    );
    assert_eq!(
        notify_helper_path(Some(root.to_str().unwrap()), Some(&exe)),
        None,
        "env naming a directory means no helper"
    );
    assert_eq!(
        notify_helper_path(Some(""), Some(&exe)),
        Some(bundle.clone()),
        "empty env falls through to the bundle beside the exe"
    );
}

#[test]
fn helper_lookup_beside_exe_resolves_symlinks_first() {
    let root = fresh_dir("lookup-link");
    let bin = root.join("bin");
    let bundle = bin.join("pr-manager-notify.app/Contents/MacOS/pr-manager-notify");
    std::fs::create_dir_all(bundle.parent().unwrap()).unwrap();
    std::fs::write(&bundle, b"x").unwrap();
    let exe = bin.join("prm");
    std::fs::write(&exe, b"x").unwrap();
    let farm = root.join("farm");
    std::fs::create_dir_all(&farm).unwrap();
    let link = farm.join("prm");
    std::os::unix::fs::symlink(&exe, &link).unwrap();

    assert_eq!(notify_helper_path(None, Some(&link)), Some(bundle));
    assert_eq!(notify_helper_path(None, None), None);
    assert_eq!(notify_helper_path(None, Some(&farm.join("prm-none"))), None);
}

#[test]
fn blank_body_skips_helper_and_uses_osascript() {
    // The helper reads an empty body as a click launch and waits, so it must not run.
    for body in ["", "   "] {
        let fake = Scripted::default();
        let r = runner("blank", &fake, Some(HELPER));
        r.notify_plain("PR", body, &ctx(URL), &VarMap::new(), &meta());
        let calls = fake.calls.lock().unwrap();
        assert_eq!(calls.len(), 1, "body {body:?}: one call");
        assert_eq!(calls[0].0[0], "osascript", "body {body:?}: no helper");
    }
}
