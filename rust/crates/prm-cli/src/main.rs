//! `prm`: the `pr` and `feature` commands over prm-core. No subcommand launches the TUI.

mod agent;
mod agent_block;
mod catalog;
mod cli;
mod completion;
mod config;
mod config_defaults;
mod daemon;
mod doctor;
mod feature;
mod flags;
mod fsutil;
mod group_help;
mod hooks;
mod hooks_flags;
mod hooks_test;
mod hooks_test_schedule;
mod notifications;
mod pr;
mod pr_github;
mod pr_track;
mod scoped;
mod skills;
mod spec;
mod stock_config;

use cli::Ctx;
use std::process::ExitCode;

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let (globals, rest) = flags::split_globals(&args);
    let ctx = Ctx::new(globals);
    let code = match rest {
        Err(msg) => ctx.fail("usage_error", msg, "Run 'pr-manager --help' for usage", 2),
        Ok(rest) => match rest.first().map(String::as_str) {
            None => launch_tui(&ctx),
            Some("pr") => pr::run(&ctx, &rest[1..]),
            Some("feature") => feature::run(&ctx, &rest[1..]),
            Some("commands") => catalog::run(&ctx, &rest[1..]),
            Some("completion") => completion::run(&ctx, &rest[1..]),
            Some("skills") => skills::run(&ctx, &rest[1..]),
            Some("agent") => agent::run(&ctx, &rest[1..]),
            Some("notifications") => notifications::run(&ctx, &rest[1..]),
            Some("config") => config::run(&ctx, &rest[1..]),
            Some("doctor") => doctor::run(&ctx, &rest[1..]),
            Some("hooks") => hooks::run(&ctx, &rest[1..]),
            Some("daemon") => daemon::run(&ctx, &rest[1..]),
            Some("help" | "-h" | "--help") => catalog::help(),
            Some("version" | "--version") => {
                println!("pr-manager {}", env!("CARGO_PKG_VERSION"));
                0
            }
            Some(other) => ctx.fail(
                "usage_error",
                format!(
                    "unknown command {}",
                    prm_core::hooks::render::go_quote(other)
                ),
                "Run 'pr-manager --help' for usage",
                2,
            ),
        },
    };
    ExitCode::from(u8::try_from(code).unwrap_or(2))
}

/// Runs the sibling `prm-tui` binary. The TUI takes only `--config-dir <dir>`.
fn launch_tui(ctx: &Ctx) -> i32 {
    let exe = std::env::current_exe().ok();
    let tui = exe
        .as_ref()
        .and_then(|p| p.parent())
        .map(|d| d.join("prm-tui"));
    let Some(tui) = tui.filter(|p| p.is_file()) else {
        return ctx.fail(
            "usage_error",
            "prm-tui binary not found next to prm".into(),
            "Build with: cargo build -p prm-tui",
            2,
        );
    };
    let mut cmd = std::process::Command::new(tui);
    if let Some(dir) = &ctx.globals.config_dir {
        cmd.arg("--config-dir").arg(dir);
    }
    match cmd.status() {
        Ok(status) => status.code().unwrap_or(1),
        Err(e) => ctx.fail("usage_error", format!("prm-tui: {e}"), "", 2),
    }
}
