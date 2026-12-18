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
mod review;
mod scoped;
mod skills;
mod spec;
mod stock_config;

use cli::Ctx;
use std::path::{Path, PathBuf};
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
            Some("review") => review::run(&ctx, &rest[1..]),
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
    let Some(tui) = std::env::current_exe().ok().and_then(|exe| tui_path(&exe)) else {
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

/// Resolves symlinks first, so a `prm` link elsewhere still finds its own `prm-tui`.
fn tui_path(exe: &Path) -> Option<PathBuf> {
    let real = std::fs::canonicalize(exe).unwrap_or_else(|_| exe.to_path_buf());
    let tui = real.parent()?.join("prm-tui");
    tui.is_file().then_some(tui)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn scratch(tag: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("prm-tui-path-{}-{tag}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn tui_path_follows_symlink_to_real_dir() {
        let a = scratch("a");
        let b = scratch("b");
        fs::write(a.join("prm"), "").unwrap();
        fs::write(a.join("prm-tui"), "").unwrap();
        let link = b.join("pr-manager");
        std::os::unix::fs::symlink(a.join("prm"), &link).unwrap();
        let expected = fs::canonicalize(a.join("prm-tui")).unwrap();
        assert_eq!(tui_path(&link), Some(expected));
        let _ = fs::remove_dir_all(&a);
        let _ = fs::remove_dir_all(&b);
    }

    #[test]
    fn tui_path_none_without_prm_tui() {
        let a = scratch("c");
        fs::write(a.join("prm"), "").unwrap();
        assert_eq!(tui_path(&a.join("prm")), None);
        let _ = fs::remove_dir_all(&a);
    }
}
