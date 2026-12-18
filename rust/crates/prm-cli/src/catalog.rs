//! `commands`: the machine-readable command catalog, derived from the spec table (Go
//! `completion_cmd.go`, `buildCommandsCatalog`). Also `help` and `version`.

use crate::cli::Ctx;
use crate::spec::{SPEC, TAKES_VALUE};
use serde::Serialize;

pub const COMMANDS_USAGE: &str = "Usage: pr-manager commands [--json]

Print the machine-readable catalog of every pr-manager command: path,
description, positional arguments, flags (with takes_value), effect
(group|read|local-write|github-write|local-action), and requires_yes.
Text mode prints a table; --json uses the schema_version:1 envelope with
data {commands, global_flags, exit_codes}. Agents: discover the command
surface here instead of guessing.
";

#[derive(Serialize)]
pub struct Flag {
    pub name: &'static str,
    pub takes_value: bool,
}

#[derive(Serialize)]
pub struct Command {
    pub path: &'static str,
    pub description: &'static str,
    pub arguments: &'static str,
    pub flags: Vec<Flag>,
    pub effect: &'static str,
    pub requires_yes: bool,
}

#[derive(Serialize)]
pub struct ExitCode {
    pub code: u8,
    pub meaning: &'static str,
}

#[derive(Serialize)]
pub struct Catalog {
    pub commands: Vec<Command>,
    pub global_flags: Vec<Flag>,
    pub exit_codes: Vec<ExitCode>,
}

/// The catalog's global flags. `--override-stack` is parsed globally but only `pr merge` honours it.
const GLOBAL_FLAGS: &[(&str, bool)] = &[
    ("--json", false),
    ("--config-dir", true),
    ("--yes", false),
    ("--override-stack", false),
    ("--help", false),
];

const EXIT_CODES: &[(u8, &str)] = &[
    (0, "success (including idempotent no-ops)"),
    (
        1,
        "already_exists: skills add without --force on an existing file",
    ),
    (2, "usage/config/validation error"),
    (3, "GitHub/gh failure (auth, network, API)"),
    (
        4,
        "blocked by safeguard (ci_not_green, conflicting, unresolved_threads, stack_blocked, confirmation_required)",
    ),
    (
        5,
        "daemon stale (--require-fresh on pr list/show when freshness.stale is true)",
    ),
];

/// Go `catalogTakesValue`: `--as-list` is a bare toggle on the `set-var` commands only.
fn takes_value(path: &str, flag: &str) -> bool {
    if flag == "--as-list" && path.ends_with("set-var") {
        return false;
    }
    TAKES_VALUE.contains(&flag)
}

pub fn build() -> Catalog {
    let commands = SPEC
        .iter()
        .map(|n| Command {
            path: n.path,
            description: n.desc,
            arguments: n.args,
            flags: n
                .flags
                .iter()
                .map(|f| Flag {
                    name: f,
                    takes_value: takes_value(n.path, f),
                })
                .collect(),
            effect: n.effect,
            requires_yes: n.requires_yes,
        })
        .collect();
    Catalog {
        commands,
        global_flags: GLOBAL_FLAGS
            .iter()
            .map(|(name, takes_value)| Flag {
                name,
                takes_value: *takes_value,
            })
            .collect(),
        exit_codes: EXIT_CODES
            .iter()
            .map(|(code, meaning)| ExitCode {
                code: *code,
                meaning,
            })
            .collect(),
    }
}

/// Text table, as Go prints it: one line per path, then the global flags and exit codes.
fn text_lines(cat: &Catalog) -> Vec<String> {
    let mut out = Vec::new();
    for cmd in &cat.commands {
        let path = if cmd.path.is_empty() {
            "(root)"
        } else {
            cmd.path
        };
        let mut line = format!("{path:<28} {:<13} {}", cmd.effect, cmd.description);
        if !cmd.arguments.is_empty() {
            line.push_str(&format!("  args: {}", cmd.arguments));
        }
        if cmd.requires_yes {
            line.push_str("  [requires --yes]");
        }
        out.push(line);
    }
    let globals: Vec<String> = cat
        .global_flags
        .iter()
        .map(|f| {
            if f.takes_value {
                format!("{} <value>", f.name)
            } else {
                f.name.to_string()
            }
        })
        .collect();
    out.push(format!("global flags: {}", globals.join(", ")));
    let codes: Vec<String> = cat
        .exit_codes
        .iter()
        .map(|e| format!("{} {}", e.code, e.meaning))
        .collect();
    out.push(format!("exit codes: {}", codes.join("; ")));
    out
}

/// `commands [--json]`. Any other argument is a usage error (Go `parseBoolFlags` with no bool flags).
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{COMMANDS_USAGE}");
        return 0;
    }
    if let Some(arg) = args.first() {
        let msg = match arg.strip_prefix("--") {
            Some(rest) => format!(
                "pr-manager commands: unknown flag --{}",
                rest.split('=').next().unwrap_or(rest)
            ),
            None => format!("pr-manager commands: unexpected argument {arg:?}"),
        };
        return ctx.usage(msg, "Run 'pr-manager commands --help' for usage");
    }
    let cat = build();
    ctx.success(&cat, &[], &text_lines(&cat))
}

/// The root usage text (Go `usage` in main.go).
pub const USAGE: &str = "pr-manager - Personal PR Tracker TUI/CLI

Usage:
  pr-manager <command> [options]
  pr-manager --help
  pr-manager --version

Commands:
  help        Show this help
  version     Show the pr-manager version
  config      Manage config.yaml: init, validate, path, set-var, unset-var, list-vars, add-action, remove-action, list-actions, defaults (add-hook, add-hooks, remove-hook, list-hooks, add-schedule, add-schedules, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, set-var, set-vars, unset-var, list-vars)
  doctor      Check gh, auth, and config validity
  feature     Manage features: create, list, show, archive, unarchive, set-on-merged, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, add-action, remove-action, list-actions, run-action, apply-defaults
  pr          Track PRs: list, show, add, apply-defaults, untrack, move-feature, stack, mark, snooze, unsnooze, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, add-action, remove-action, list-actions, run-action, open, diff, re-request, approve, comment, comments, reply, merge
  hooks       Inspect hooks: list, test, log
  notifications Notification history: list
  review      PRs that need my review: list, list-actions, run-action
  daemon      Background poll loop: run, install, uninstall, restart, status, poll
  completion  Print shell completion: bash, zsh, fish
  commands    Print the machine-readable command catalog (see --json)
  skills      Built-in agent skills: list, search, read, add
  agent       Install agent snippet: setup

Global flags (all commands): --config-dir <path>, --json, --yes
With no command, pr-manager launches the TUI (SPEC section 9).
";

/// `help`: the root usage text, exit 0.
pub fn help() -> i32 {
    print!("{USAGE}");
    0
}
