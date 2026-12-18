//! Desktop notification execution behind an injectable seam (Go:
//! `internal/hooks/notify.go`). Tests inject a fake `NotifyExec`; the real
//! one runs `osascript` or `notify-send` under a 10 s cap.

use super::exec::{EXIT_NOT_RUN, run_child};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::Once;
use std::time::Duration;

const LSREGISTER: &str = "/System/Library/Frameworks/CoreServices.framework/Versions/A/Frameworks/LaunchServices.framework/Versions/A/Support/lsregister";

/// Time cap for one notification (Go `notifyTimeout`).
pub const NOTIFY_TIMEOUT: Duration = Duration::from_secs(10);

/// AppleScript that shows the notification. The text comes from env vars, so
/// it never reaches the script source (Go `notifyDarwinScript`).
pub const DARWIN_SCRIPT: &str = r#"display notification (system attribute "PR_MANAGER_NOTIFY_BODY") with title (system attribute "PR_MANAGER_NOTIFY_TITLE")"#;

/// Runs one notification argv with `env` (`K=V`). Returns (exit code, error text,
/// empty when none).
pub trait NotifyExec {
    fn exec(&self, argv: &[String], env: &[String]) -> (i64, String);

    /// Called before a bundled helper runs. Only the real notifier registers the
    /// bundle with LaunchServices (Go `registerNotifyBundle`); fakes do nothing.
    fn prepare_helper(&self, _bundle: &Path) {}
}

/// The bundled helper binary, or `None` (Go `notifyHelperBinary`). A non-empty
/// `helper_env` (`PR_MANAGER_NOTIFY_HELPER`) is the only candidate: it counts
/// when it names a non-directory. Otherwise the helper is
/// `pr-manager-notify.app` beside the executable, after symlinks resolve.
pub fn notify_helper_path(helper_env: Option<&str>, exe: Option<&Path>) -> Option<PathBuf> {
    let is_file = |p: &Path| p.metadata().is_ok_and(|m| !m.is_dir());
    if let Some(p) = helper_env.filter(|p| !p.is_empty()) {
        let p = PathBuf::from(p);
        return is_file(&p).then_some(p);
    }
    let exe = exe?;
    let exe = exe.canonicalize().unwrap_or_else(|_| exe.to_path_buf());
    let p = exe
        .parent()?
        .join("pr-manager-notify.app/Contents/MacOS/pr-manager-notify");
    is_file(&p).then_some(p)
}

/// The bundle root of a helper path: three levels up from `Contents/MacOS/<binary>`.
pub fn helper_bundle(helper: &Path) -> Option<&Path> {
    helper.parent()?.parent()?.parent()
}

/// The argv that shows a notification on `os` (Go `execNotify` switch).
pub fn notify_argv(os: &str, title: &str, body: &str) -> Result<Vec<String>, String> {
    match os {
        "darwin" => Ok(vec!["osascript".into(), "-e".into(), DARWIN_SCRIPT.into()]),
        "linux" => Ok(vec![
            "notify-send".into(),
            "-a".into(),
            "pr-manager".into(),
            title.into(),
            body.into(),
        ]),
        _ => Err(format!("notify unsupported on {os}")),
    }
}

/// The real notifier: runs the argv in `dir` with stdin closed, under `NOTIFY_TIMEOUT`.
pub struct SystemNotify {
    pub dir: PathBuf,
}

impl NotifyExec for SystemNotify {
    fn prepare_helper(&self, bundle: &Path) {
        static REGISTER: Once = Once::new();
        REGISTER.call_once(|| {
            if Path::new(LSREGISTER).exists() {
                let _ = Command::new(LSREGISTER).arg("-f").arg(bundle).status();
            }
        });
    }

    fn exec(&self, argv: &[String], env: &[String]) -> (i64, String) {
        let Some((program, args)) = argv.split_first() else {
            return (EXIT_NOT_RUN, "notify: empty argv".into());
        };
        let mut cmd = Command::new(program);
        cmd.args(args).current_dir(&self.dir).env_clear();
        for kv in env {
            if let Some((k, v)) = kv.split_once('=') {
                cmd.env(k, v);
            }
        }
        let out = run_child(cmd, NOTIFY_TIMEOUT);
        if out.timed_out {
            return (EXIT_NOT_RUN, "notify timed out after 10s".into());
        }
        (out.exit_code, out.error.unwrap_or_default())
    }
}
