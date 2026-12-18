//! `doctor`: config, gh, launchd plist and queue checks (Go `doctor_cmd.go`).
//! Config validation here is the partial one from `config validate`.

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use prm_daemon::plist;
use serde::Serialize;
use std::path::{Path, PathBuf};
use std::process::Command;

const USAGE: &str = "Usage: pr-manager doctor [--config-dir <path>] [--json]\n\nCheck gh presence/auth, config validity, the installed launchd plist PATH, and report config-dir paths.\n";

#[derive(Serialize, Clone)]
struct Check {
    name: String,
    status: String,
    detail: String,
}

impl Check {
    fn new(name: &str, status: &str, detail: String) -> Check {
        Check {
            name: name.into(),
            status: status.into(),
            detail,
        }
    }
}

#[derive(Serialize)]
struct Data {
    config_dir: String,
    config_path: String,
    tracking_path: String,
    state_path: String,
    ui_path: String,
    checks: Vec<Check>,
}

/// The outcome of the checks: the report, and the failure (exit code, code, message, hint).
struct Outcome {
    data: Data,
    exit: i32,
    fail_code: &'static str,
    fail_message: String,
    hint: String,
}

/// `doctor [--json]`.
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    match flags::parse(args, &spec) {
        Err(e) => {
            return ctx.usage(
                format!("pr-manager doctor: {e}"),
                "Run 'pr-manager doctor --help' for usage",
            );
        }
        Ok(p) if !p.positional.is_empty() => {
            return ctx.usage(
                format!(
                    "pr-manager doctor: unexpected argument {:?}",
                    p.positional[0]
                ),
                "Run 'pr-manager doctor --help' for usage",
            );
        }
        Ok(_) => {}
    }
    let out = run_checks(&ctx.dir);
    if out.exit != 0 {
        if ctx.json() {
            return ctx.fail(out.fail_code, out.fail_message, &out.hint, out.exit);
        }
        print_report(&out.data);
        return out.exit;
    }
    if ctx.json() {
        return ctx.success(&out.data, &[], &[]);
    }
    print_report(&out.data);
    0
}

fn print_report(d: &Data) {
    println!("config dir: {}", d.config_dir);
    println!("config file: {}", d.config_path);
    println!("tracking file: {}", d.tracking_path);
    println!("state file: {}", d.state_path);
    println!("ui file: {}", d.ui_path);
    for c in &d.checks {
        let mut status = c.status.to_uppercase();
        if !matches!(status.as_str(), "PASS" | "FAIL" | "WARN") {
            status = "FAIL".into();
        }
        println!("{status} {}: {}", c.name, c.detail);
    }
}

fn run_checks(dir: &Path) -> Outcome {
    let cfg_path = dir.join("config.yaml");
    let mut data = Data {
        config_dir: dir.display().to_string(),
        config_path: cfg_path.display().to_string(),
        tracking_path: dir.join("tracking.yaml").display().to_string(),
        state_path: dir.join("state.yaml").display().to_string(),
        ui_path: dir.join("ui.yaml").display().to_string(),
        checks: vec![],
    };

    // Config: exists and parses. Warnings do not fail doctor.
    let mut config_failed = false;
    let mut config_hint = String::new();
    let config_hint_text = "Run 'pr-manager config init' to create a starter config.yaml, then 'pr-manager config validate'";
    match std::fs::read_to_string(&cfg_path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            config_failed = true;
            config_hint = config_hint_text.into();
            data.checks.push(Check::new(
                "config",
                "fail",
                format!("config file not found at {}", cfg_path.display()),
            ));
        }
        Err(e) => {
            config_failed = true;
            config_hint = config_hint_text.into();
            data.checks.push(Check::new(
                "config",
                "fail",
                format!("cannot load config: {e}"),
            ));
        }
        Ok(text) => {
            let path_text = cfg_path.display().to_string();
            let doc = prm_core::validate::Doc {
                path: &path_text,
                text: &text,
            };
            match prm_core::validate::validate(doc, false) {
                Err(e) => {
                    config_failed = true;
                    config_hint = config_hint_text.into();
                    data.checks.push(Check::new(
                        "config",
                        "fail",
                        format!("cannot load config: {e}"),
                    ));
                }
                Ok(report) if report.has_errors() => {
                    config_failed = true;
                    config_hint = "Fix the config errors above (see 'pr-manager config validate') and re-run 'pr-manager doctor'".into();
                    let details: Vec<String> = report
                        .errors
                        .iter()
                        .map(|e| prm_core::validate::format_file_issue(&path_text, e))
                        .collect();
                    data.checks.push(Check::new(
                        "config",
                        "fail",
                        format!("config is invalid: {}", details.join("; ")),
                    ));
                }
                Ok(report) => {
                    let mut detail = format!("{path_text} is valid");
                    if !report.warnings.is_empty() {
                        detail.push_str(&format!(" ({} warning(s))", report.warnings.len()));
                    }
                    data.checks.push(Check::new("config", "pass", detail));
                }
            }
        }
    }

    // gh presence and auth.
    let gh_path = find_on_path("gh");
    let mut gh_failed = false;
    let mut gh_hint = String::new();
    match &gh_path {
        None => {
            gh_failed = true;
            gh_hint = "Install the GitHub CLI (https://cli.github.com) so 'gh' is on PATH, then run 'gh auth login'".into();
            data.checks.push(Check::new(
                "gh present",
                "fail",
                "gh not found on PATH".into(),
            ));
            data.checks.push(Check::new(
                "gh authed",
                "fail",
                "not checked: gh is not present".into(),
            ));
        }
        Some(p) => {
            data.checks
                .push(Check::new("gh present", "pass", p.display().to_string()));
            match check_gh_auth() {
                Err(detail) => {
                    gh_failed = true;
                    gh_hint = "Run 'gh auth login' to authenticate the GitHub CLI".into();
                    data.checks.push(Check::new("gh authed", "fail", detail));
                }
                Ok(detail) => data.checks.push(Check::new("gh authed", "pass", detail)),
            }
        }
    }

    // Launchd: the plist PATH must contain the gh directory; the program must exist.
    let plist_path = plist::plist_path_for_home(&std::env::home_dir().unwrap_or_default());
    let plist_check = plist_path_check(&plist_path, gh_path.as_deref());
    let plist_failed = plist_check.1;
    data.checks.push(plist_check.0);
    let binary_check = binary_check(&plist_path);
    let binary_failed = binary_check.1;
    data.checks.push(binary_check.0);

    data.checks.push(queue_check(dir));

    let details = {
        data.checks
            .iter()
            .filter(|c| c.status == "fail")
            .map(|c| format!("{}: {}", c.name, c.detail))
            .collect::<Vec<_>>()
            .join("; ")
    };
    let mut out = Outcome {
        exit: 0,
        fail_code: "",
        fail_message: String::new(),
        hint: String::new(),
        data,
    };
    if config_failed {
        out.exit = 2;
        out.fail_code = "config_invalid";
        out.hint = config_hint;
    } else if plist_failed {
        out.exit = 2;
        out.fail_code = "daemon_plist_path_invalid";
        out.hint = "Run 'pr-manager daemon install' again so the installed plist PATH is recaptured, then re-run 'pr-manager doctor'".into();
    } else if binary_failed {
        out.exit = 2;
        out.fail_code = "daemon_binary_missing";
        out.hint = "Run 'pr-manager daemon install' again so the installed plist points at an existing daemon binary, then re-run 'pr-manager doctor'".into();
    } else if gh_failed {
        out.exit = 3;
        out.fail_code = if gh_path.is_none() {
            "gh_missing"
        } else {
            "gh_auth_failed"
        };
        out.hint = gh_hint;
    }
    if out.exit != 0 {
        out.fail_message = details;
    }
    out
}

/// The first `name` on PATH, as Go `exec.LookPath`.
fn find_on_path(name: &str) -> Option<PathBuf> {
    let path = std::env::var_os("PATH")?;
    std::env::split_paths(&path)
        .map(|d| d.join(name))
        .find(|p| p.is_file())
}

/// `gh auth status`: the "Logged in" line on success, else the condensed output.
fn check_gh_auth() -> Result<String, String> {
    let out = Command::new("gh").args(["auth", "status"]).output();
    let out = match out {
        Ok(o) => o,
        Err(e) => return Err(format!("gh auth status failed: {e}")),
    };
    let text = format!(
        "{}{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    if !out.status.success() {
        let detail = condense(&text);
        return Err(if detail.is_empty() {
            format!(
                "gh auth status failed: exit status {}",
                out.status.code().unwrap_or(1)
            )
        } else {
            format!("gh auth status failed: {detail}")
        });
    }
    if let Some(line) = text
        .lines()
        .map(str::trim)
        .find(|l| l.contains("Logged in"))
    {
        return Ok(line.to_string());
    }
    let detail = condense(&text);
    if !detail.is_empty() {
        return Ok(detail.split("; ").next().unwrap_or_default().to_string());
    }
    Ok("gh auth status succeeded".into())
}

/// Go `condenseOutput`: trimmed lines joined with "; ".
fn condense(s: &str) -> String {
    let s = s.trim();
    if s.is_empty() {
        return String::new();
    }
    s.split('\n').map(str::trim).collect::<Vec<_>>().join("; ")
}

/// Go `PATHContains`: a cleaned entry of the colon-separated PATH equals `dir`.
fn path_contains(path_env: &str, dir: &Path) -> bool {
    path_env
        .split(':')
        .any(|e| !e.is_empty() && Path::new(e) == dir)
}

/// The plist and its PATH, classed as Go `doctorPlistCheck`. Returns (check, failed).
fn plist_path_check(plist_path: &Path, gh: Option<&Path>) -> (Check, bool) {
    const NAME: &str = "daemon plist PATH";
    let shown = plist_path.display();
    let text = match std::fs::read_to_string(plist_path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return (
                Check::new(
                    NAME,
                    "warn",
                    format!(
                        "daemon not installed (no plist at {shown}); run 'pr-manager daemon install' to run the background daemon"
                    ),
                ),
                false,
            );
        }
        Err(e) => return (unparseable(NAME, &shown, &e.to_string()), true),
        Ok(t) => t,
    };
    let info = match plist::parse(&text) {
        Err(e) => return (unparseable(NAME, &shown, &e), true),
        Ok(i) => i,
    };
    let Some(gh) = gh.and_then(Path::parent) else {
        return (
            Check::new(
                NAME,
                "warn",
                format!(
                    "daemon installed (plist {shown}) but gh is not on the current shell PATH, so its directory cannot be checked against the plist PATH"
                ),
            ),
            false,
        );
    };
    let gh_dir = gh.display();
    let Some(plist_env) = info.environment.get("PATH").filter(|p| !p.is_empty()) else {
        return (
            Check::new(
                NAME,
                "fail",
                format!(
                    "installed plist at {shown} has no EnvironmentVariables.PATH; the launchd daemon may not find gh (in {gh_dir}); fix: run 'pr-manager daemon install' again"
                ),
            ),
            true,
        );
    };
    if !path_contains(plist_env, gh) {
        return (
            Check::new(
                NAME,
                "fail",
                format!(
                    "plist PATH {plist_env:?} does not contain gh directory {gh_dir} (gh resolved from the current shell); the launchd daemon cannot find gh; fix: run 'pr-manager daemon install' again"
                ),
            ),
            true,
        );
    }
    (
        Check::new(
            NAME,
            "pass",
            format!("plist {shown} PATH contains gh directory {gh_dir}"),
        ),
        false,
    )
}

fn unparseable(name: &str, shown: &impl std::fmt::Display, err: &str) -> Check {
    Check::new(
        name,
        "fail",
        format!(
            "installed plist at {shown} is unparseable: {err}; fix: run 'pr-manager daemon install' again"
        ),
    )
}

/// The plist's program must exist and not be a directory (Go `doctorBinaryCheck`).
fn binary_check(plist_path: &Path) -> (Check, bool) {
    const NAME: &str = "daemon binary";
    let shown = plist_path.display();
    let text = match std::fs::read_to_string(plist_path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return (
                Check::new(
                    NAME,
                    "warn",
                    format!(
                        "daemon not installed (no plist at {shown}); run 'pr-manager daemon install' to run the background daemon"
                    ),
                ),
                false,
            );
        }
        Err(e) => return (unparseable(NAME, &shown, &e.to_string()), true),
        Ok(t) => t,
    };
    let info = match plist::parse(&text) {
        Err(e) => return (unparseable(NAME, &shown, &e), true),
        Ok(i) => i,
    };
    let Some(program) = info.program_arguments.first().filter(|p| !p.is_empty()) else {
        return (
            Check::new(
                NAME,
                "fail",
                format!(
                    "installed plist at {shown} has no ProgramArguments; fix: run 'pr-manager daemon install' again"
                ),
            ),
            true,
        );
    };
    match std::fs::metadata(program) {
        Err(e) => (
            Check::new(
                NAME,
                "fail",
                format!(
                    "installed plist program {program} does not exist ({e}); the launchd daemon cannot start; fix: run 'pr-manager daemon install' again"
                ),
            ),
            true,
        ),
        Ok(m) if m.is_dir() => (
            Check::new(
                NAME,
                "fail",
                format!(
                    "installed plist program {program} is a directory, not an executable binary; fix: run 'pr-manager daemon install' again"
                ),
            ),
            true,
        ),
        Ok(_) => (
            Check::new(NAME, "pass", format!("plist program {program} exists")),
            false,
        ),
    }
}

/// Queued manual actions: pass when empty, warn when any wait or are unreadable.
fn queue_check(dir: &Path) -> Check {
    const NAME: &str = "action queue";
    let (entries, bad) = prm_core::hooks::queue::list_queued(dir);
    let now = chrono::Utc::now();
    let expired = entries
        .iter()
        .filter(|e| {
            chrono::DateTime::parse_from_rfc3339(&e.entry.enqueued_at)
                .map(|t| {
                    now.signed_duration_since(t)
                        > chrono::Duration::seconds(
                            prm_core::hooks::queue::QUEUE_MAX_AGE.as_secs() as i64
                        )
                })
                .unwrap_or(false)
        })
        .count();
    let (n, bad_n) = (entries.len(), bad.len());
    if n == 0 && bad_n == 0 {
        return Check::new(NAME, "pass", "empty".into());
    }
    if expired > 0 || bad_n > 0 {
        return Check::new(
            NAME,
            "warn",
            format!(
                "{n} queued ({expired} expired, {bad_n} undecodable); a running daemon drains them at its next poll — check 'pr-manager daemon status'"
            ),
        );
    }
    Check::new(
        NAME,
        "warn",
        format!("{n} queued; the daemon drains them at its next poll"),
    )
}
