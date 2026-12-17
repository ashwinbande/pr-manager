//! `daemon run|install|uninstall|restart|status|poll` (Go `daemon_cmd.go`): the poll loop and the
//! launchd job. The launchd work lives in `prm_daemon::manager`.

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use chrono::{DateTime, SecondsFormat, Utc};
use prm_daemon::manager::{
    Installed, Launchctl, Manager, Status, SystemLaunchctl, config_environment,
};
use serde::Serialize;

const USAGE: &str = "Usage: pr-manager daemon <run|install|uninstall|restart|status|poll> [options]

Commands:
  run                  Foreground poll loop (polls immediately, then per config interval/backoff; SIGUSR1 polls now)
  install              Write the launchd plist and load it (captures PATH; config environment.PATH overrides)
  uninstall            Unload the launchd service and remove the plist (tolerant if absent)
  restart              launchctl kickstart -k the loaded daemon
  status [--json]      Loaded?, PID, plist PATH, last poll, next poll estimate
  poll [--json]        Queue an immediate poll on the running daemon (SIGUSR1; async)

Global flags: --config-dir <path>, --json
";

const RUN_HELP: &str = "Usage: pr-manager daemon run [--config-dir <path>]\n\nRun the foreground poll loop: poll immediately, then every poll_interval_seconds (failure backoff up to 15m). SIGTERM/SIGINT finish the current poll and exit 0; SIGUSR1 queues one immediate poll. Refuses to start if another daemon holds daemon.pid.\n";
const INSTALL_HELP: &str = "Usage: pr-manager daemon install [--config-dir <path>] [--json]\n\nWrite ~/Library/LaunchAgents/com.pr-manager.daemon.plist (absolute path to this binary + 'daemon run', RunAtLoad/KeepAlive, logs to <config-dir>/daemon.log, PATH captured from this shell or config environment.PATH verbatim) and load it with launchctl bootstrap. Idempotent; reinstall replaces.\n";
const UNINSTALL_HELP: &str = "Usage: pr-manager daemon uninstall [--config-dir <path>] [--json]\n\nUnload the launchd service (launchctl bootout) and remove the plist. Tolerant when nothing is installed.\n";
const RESTART_HELP: &str = "Usage: pr-manager daemon restart [--config-dir <path>] [--json]\n\nRestart the loaded daemon with 'launchctl kickstart -k'. Errors when the daemon is not loaded.\n";
const STATUS_HELP: &str = "Usage: pr-manager daemon status [--config-dir <path>] [--json]\n\nReport launchd loaded state, daemon PID (daemon.pid liveness), plist PATH, last poll/error/failures, the next-poll estimate when the daemon is provably running (explicit unknown otherwise), and next_schedule (soonest upcoming schedule slot; omitted when no schedule can fire).\n";
const POLL_HELP: &str = "Usage: pr-manager daemon poll [--config-dir <path>] [--json]\n\nQueue an immediate poll on the running daemon by sending SIGUSR1 to the PID in daemon.pid. Async: this queues the poll and does not wait for the GitHub fetch; confirm via 'pr-manager daemon status' (last poll) or freshness on 'pr-manager pr list'. Exits 2 daemon_not_running when no live daemon PID is recorded.\n";

#[derive(Serialize)]
struct UninstallData {
    label: String,
    plist_path: String,
    plist_removed: bool,
    loaded: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    bootout_error: String,
}

#[derive(Serialize)]
struct RestartData {
    label: String,
    loaded: bool,
}

#[derive(Serialize)]
struct PollData {
    label: String,
    pid: i32,
    signalled: bool,
}

/// `daemon [run|install|...] ...`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager daemon: missing subcommand (run, install, uninstall, restart, status, poll)".into(),
            "Run 'pr-manager daemon --help' for usage",
        );
    };
    let rest = &args[1..];
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{USAGE}");
            0
        }
        "run" => foreground(ctx, rest),
        "install" => install(ctx, rest),
        "uninstall" => uninstall(ctx, rest),
        "restart" => restart(ctx, rest),
        "status" => status(ctx, rest),
        "poll" => poll(ctx, rest),
        other => ctx.usage(
            format!("pr-manager daemon: unknown subcommand {other:?}"),
            "Run 'pr-manager daemon --help' for usage",
        ),
    }
}

/// Checks that a leaf takes no positional arguments. Returns an exit code on a usage error.
fn no_args(ctx: &Ctx, args: &[String], name: &str) -> Option<i32> {
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    let hint = format!("Run 'pr-manager daemon {name} --help' for usage");
    match flags::parse(args, &spec) {
        Err(e) => Some(ctx.usage(format!("pr-manager daemon {name}: {e}"), &hint)),
        Ok(p) => p.positional.first().map(|extra| {
            ctx.usage(
                format!("pr-manager daemon {name}: unexpected argument {extra:?}"),
                &hint,
            )
        }),
    }
}

fn is_help(args: &[String]) -> bool {
    args.iter().any(|a| a == "-h" || a == "--help")
}

/// The launchd manager for this config dir, with the real launchctl.
fn with_manager<T>(ctx: &Ctx, f: impl FnOnce(&Manager) -> T) -> Result<T, String> {
    let home = std::env::home_dir().ok_or("cannot find the home directory")?;
    let launchctl: &dyn Launchctl = &SystemLaunchctl;
    let m = Manager {
        config_dir: ctx.dir.clone(),
        home,
        uid: prm_daemon::manager::current_uid(),
        binary: String::new(),
        captured_path: std::env::var("PATH").unwrap_or_default(),
        environment: config_environment(&ctx.dir),
        launchctl,
    };
    Ok(f(&m))
}

fn foreground(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!("{RUN_HELP}");
        return 0;
    }
    if let Some(code) = no_args(ctx, args, "run") {
        return code;
    }
    match prm_daemon::foreground::run(ctx.dir.clone()) {
        Ok(()) => ctx.success(
            &serde_json::json!({"stopped": true}),
            &[],
            &["daemon stopped".to_string()],
        ),
        Err(e) if e.starts_with("daemon already running") => ctx.fail(
            "daemon_already_running",
            e,
            "Stop the running daemon (SIGTERM the PID in daemon.pid) first; if that PID is dead, the stale pidfile is replaced automatically",
            2,
        ),
        Err(e) => ctx.fail("daemon_failed", e, "", 2),
    }
}

fn install(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!("{INSTALL_HELP}");
        return 0;
    }
    if let Some(code) = no_args(ctx, args, "install") {
        return code;
    }
    if let Err(e) = crate::hooks::load_config(ctx) {
        return ctx.fail(
            "config_invalid",
            e,
            "Fix config.yaml first; nothing was installed",
            2,
        );
    }
    let result = with_manager(ctx, |m| m.install());
    let data: Installed = match result {
        Ok(Ok(data)) => data,
        Ok(Err(e)) | Err(e) => {
            return ctx.fail(
                "daemon_install_failed",
                e,
                "Check launchctl output above; the plist may have been written even if loading failed",
                2,
            );
        }
    };
    let lines = [
        format!("installed {}", data.label),
        format!("plist: {}", data.plist_path),
        format!("binary: {}", data.binary_path),
        format!("program: {}", data.program_arguments.join(" ")),
        format!("PATH: {}", data.plist_environment_path),
        "loaded: yes".to_string(),
    ];
    let warnings: Vec<String> = if data.binary_warning.is_empty() {
        Vec::new()
    } else {
        vec![data.binary_warning.clone()]
    };
    ctx.success(&data, &warnings, &lines)
}

fn uninstall(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!("{UNINSTALL_HELP}");
        return 0;
    }
    if let Some(code) = no_args(ctx, args, "uninstall") {
        return code;
    }
    let result = with_manager(ctx, |m| m.uninstall());
    let r = match result {
        Ok(Ok(r)) => r,
        Ok(Err(e)) | Err(e) => return ctx.fail("daemon_uninstall_failed", e, "", 2),
    };
    let plist_path = r.plist_path.display().to_string();
    let data = UninstallData {
        label: prm_daemon::plist::LABEL.into(),
        plist_path: plist_path.clone(),
        plist_removed: r.plist_removed,
        loaded: false,
        bootout_error: r.bootout_error.unwrap_or_default(),
    };
    let line = if r.plist_removed {
        format!("uninstalled {} (plist removed: {plist_path})", data.label)
    } else {
        format!(
            "uninstalled {} (no plist at {plist_path}; nothing to remove)",
            data.label
        )
    };
    ctx.success(&data, &[], &[line])
}

fn restart(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!("{RESTART_HELP}");
        return 0;
    }
    if let Some(code) = no_args(ctx, args, "restart") {
        return code;
    }
    match with_manager(ctx, |m| m.restart()) {
        Ok(Ok(())) => {}
        Ok(Err(e)) | Err(e) => {
            return ctx.fail(
                "daemon_not_loaded",
                e,
                "Run 'pr-manager daemon install' first",
                2,
            );
        }
    }
    let label = prm_daemon::plist::LABEL.to_string();
    let data = RestartData {
        label: label.clone(),
        loaded: true,
    };
    ctx.success(&data, &[], &[format!("restarted {label}")])
}

fn poll(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!("{POLL_HELP}");
        return 0;
    }
    if let Some(code) = no_args(ctx, args, "poll") {
        return code;
    }
    match with_manager(ctx, |m| m.poll()) {
        Ok(Ok(p)) => {
            let data = PollData {
                label: prm_daemon::plist::LABEL.into(),
                pid: p.pid,
                signalled: true,
            };
            ctx.success(
                &data,
                &[],
                &[format!("signalled daemon pid {}; poll queued", p.pid)],
            )
        }
        Ok(Err(e)) if e.not_running => ctx.fail(
            "daemon_not_running",
            e.message,
            "Run 'pr-manager daemon install' first, or start 'pr-manager daemon run'",
            2,
        ),
        Ok(Err(e)) => ctx.fail(
            "daemon_poll_failed",
            e.message,
            "Run 'pr-manager daemon status' to check the daemon PID",
            2,
        ),
        Err(e) => ctx.fail("daemon_poll_failed", e, "", 2),
    }
}

/// `YYYY-MM-DDTHH:MM:SSZ` in UTC, no fraction (Go's status text format).
fn secs(t: &DateTime<Utc>) -> String {
    t.to_rfc3339_opts(SecondsFormat::Secs, true)
}

fn status(ctx: &Ctx, args: &[String]) -> i32 {
    if is_help(args) {
        print!("{STATUS_HELP}");
        return 0;
    }
    if let Some(code) = no_args(ctx, args, "status") {
        return code;
    }
    let st = match with_manager(ctx, |m| m.status()) {
        Ok(Ok(st)) => st,
        Ok(Err(e)) | Err(e) => return ctx.fail("daemon_status_failed", e, "", 2),
    };
    if ctx.json() {
        return ctx.success(&st, &[], &[]);
    }
    println!("{}", status_text(&st));
    0
}

/// The text form of `daemon status` (Go `renderDaemonStatusText`).
fn status_text(st: &Status) -> String {
    let mut lines: Vec<String> = Vec::new();
    lines.push(format!("daemon: {}", st.label));
    lines.push(format!("config dir: {}", st.config_dir));
    let installed = if st.installed {
        "installed"
    } else {
        "not installed"
    };
    lines.push(format!("plist: {} ({installed})", st.plist_path));
    if !st.plist_error.is_empty() {
        lines.push(format!("plist error: {}", st.plist_error));
    }
    if !st.binary_path.is_empty() {
        lines.push(format!("binary: {}", st.binary_path));
    } else if st.installed {
        lines.push("binary: unknown (no ProgramArguments in plist)".into());
    } else {
        lines.push("binary: unknown (daemon not installed)".into());
    }
    if !st.binary_warning.is_empty() {
        lines.push(format!("warning: {}", st.binary_warning));
    }
    lines.push(
        if st.loaded {
            "loaded: yes"
        } else {
            "loaded: no"
        }
        .into(),
    );
    match (st.pid_file_pid, st.running) {
        (Some(pid), true) => lines.push(format!("pid: {pid} (running, from {})", st.pid_file)),
        (Some(pid), false) => lines.push(format!(
            "pid: {pid} (stale, not alive, from {})",
            st.pid_file
        )),
        (None, _) if !st.pid_file_error.is_empty() => lines.push(format!(
            "pid: unknown ({} unparseable: {})",
            st.pid_file, st.pid_file_error
        )),
        (None, _) => lines.push(format!("pid: unknown (no pidfile at {})", st.pid_file)),
    }
    if !st.plist_environment_path.is_empty() {
        lines.push(format!("plist PATH: {}", st.plist_environment_path));
    } else if st.installed && !st.plist_error.is_empty() {
        lines.push(format!(
            "plist PATH: unknown (plist unreadable: {})",
            st.plist_error
        ));
    } else if st.installed {
        lines.push("plist PATH: unknown (no EnvironmentVariables.PATH in plist)".into());
    } else {
        lines.push("plist PATH: unknown (daemon not installed)".into());
    }
    lines.push(format!("daemon log: {}", st.daemon_log_path));
    match &st.last_poll_at {
        Some(t) => lines.push(format!("last poll: {}", secs(&t.0.with_timezone(&Utc)))),
        None => lines.push("last poll: unknown (never polled successfully)".into()),
    }
    if st.poll_error.is_empty() {
        lines.push("poll_error: \"\" (healthy)".into());
    } else {
        lines.push(format!("poll_error: {}", st.poll_error));
    }
    lines.push(format!(
        "consecutive poll failures: {}",
        st.consecutive_poll_failures
    ));
    lines.push(format!(
        "next poll delay seconds: {} (poll interval {}s)",
        st.next_poll_delay_seconds, st.poll_interval_seconds
    ));
    match &st.next_poll_at {
        Some(t) => lines.push(format!(
            "next poll: {} (estimate)",
            secs(&t.0.with_timezone(&Utc))
        )),
        None => lines.push(format!(
            "next poll: unknown ({})",
            st.next_poll_unknown_reason
        )),
    }
    if let Some(ns) = &st.next_schedule {
        let owner = if ns.pr_url.is_empty() {
            format!("feature {:?}", ns.feature)
        } else {
            ns.pr_url.clone()
        };
        lines.push(format!(
            "next schedule: {} ({} {owner}) at {}",
            ns.name,
            ns.scope,
            secs(&ns.next_due.0.with_timezone(&Utc))
        ));
    }
    if !st.state_error.is_empty() {
        lines.push(format!("state error: {}", st.state_error));
    }
    lines.join("\n")
}
