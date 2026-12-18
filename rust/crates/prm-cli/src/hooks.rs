//! `hooks list` and `hooks log` (Go `hooks_cmd.go`). `hooks test` lives in `hooks_test.rs`.

use crate::cli::Ctx;
use crate::flags::{self, Parsed, Spec};
use chrono::{DateTime, SecondsFormat, Utc};
use prm_core::hooks::log::LogEntry;
use prm_core::{PR_EVENTS, PrRef};
use serde::Serialize;
use serde_norway::{Mapping, Value};

pub const USAGE: &str = "Usage: pr-manager hooks <list|test|log> [options]

Commands:
  list [--json]                              Configured events + their commands, in full
  test <event> (--pr <PRREF>|--feature <name>) [--scope global|feature|pr|all] [--execute]
                                             Render (dry-run) or run an event's hooks
  test schedule <name> (--pr <PRREF>|--feature <name>) [--execute]
                                             Render or run one schedule's command (no --scope)
  log [--pr <PRREF>] [--scope <scope>] [--feature <name>] [--tail N] [--json]
                                             Tail actions.log (live file only)

PRREF: full URL, <owner/repo>#<number>, or <number> with --repo <owner/repo>.
Global flags: --config-dir <path>, --json
";

const DEFAULT_TIMEOUT_SECONDS: i64 = 30;
const DEFAULT_LOG_TAIL: usize = 20;

/// `hooks [list|test|log] ...`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager hooks: missing subcommand (list, test, log)".into(),
            "Run 'pr-manager hooks --help' for usage",
        );
    };
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{USAGE}");
            0
        }
        "list" => list(ctx, &args[1..]),
        "test" => crate::hooks_test::run(ctx, &args[1..]),
        "log" => log(ctx, &args[1..]),
        other => ctx.usage(
            format!("pr-manager hooks: unknown subcommand {other:?}"),
            "Run 'pr-manager hooks --help' for usage",
        ),
    }
}

/// Reads `config.yaml` as a YAML value. A missing file reads as an empty config (Go `LoadConfig`).
pub fn load_config(ctx: &Ctx) -> Result<Value, String> {
    let path = ctx.dir.join("config.yaml");
    match std::fs::read_to_string(&path) {
        Ok(text) => match serde_norway::from_str::<Value>(&text) {
            Ok(Value::Null) => Ok(Value::Mapping(Mapping::new())),
            Ok(v) => Ok(v),
            Err(e) => Err(format!("{}: {e}", path.display())),
        },
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(Value::Mapping(Mapping::new())),
        Err(e) => Err(format!("{}: {e}", path.display())),
    }
}

/// Event names in Go `OrderedEvents` order: the poll order first, then the rest alphabetically.
pub fn ordered_events(hooks: &Mapping) -> Vec<String> {
    let mut out: Vec<String> = PR_EVENTS
        .iter()
        .filter(|e| hooks.contains_key(Value::String((**e).into())))
        .map(|e| (*e).to_string())
        .collect();
    let mut rest: Vec<String> = hooks
        .keys()
        .filter_map(|k| k.as_str().map(str::to_string))
        .filter(|k| !PR_EVENTS.contains(&k.as_str()))
        .collect();
    rest.sort();
    out.extend(rest);
    out
}

#[derive(Serialize)]
struct ListCommand {
    #[serde(skip_serializing_if = "String::is_empty")]
    kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    notify_body: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    timeout_seconds: Option<i64>,
}

#[derive(Serialize)]
struct ListEvent {
    event: String,
    commands: Vec<ListCommand>,
}

#[derive(Serialize)]
struct ListData {
    events: Vec<ListEvent>,
    hook_defaults_timeout_seconds: i64,
}

/// The shared `notify:` text line over raw templates (Go `notifyRawLine`).
pub fn notify_raw_line(title: &str, body: &str) -> String {
    let title = if title.trim().is_empty() {
        "pr-manager"
    } else {
        title
    };
    format!("notify: {title} — {body}")
}

fn str_of(v: &Value, key: &str) -> String {
    v.get(key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

fn list(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!(
            "Usage: pr-manager hooks list [--config-dir <path>] [--json]\n\nList configured hook events and their commands in full (the owner's own config).\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    match flags::parse(args, &spec) {
        Err(e) => {
            return ctx.usage(
                format!("pr-manager hooks list: {e}"),
                "Run 'pr-manager hooks list --help' for usage",
            );
        }
        Ok(p) if !p.positional.is_empty() => {
            return ctx.usage(
                format!(
                    "pr-manager hooks list: unexpected argument {:?}",
                    p.positional[0]
                ),
                "Run 'pr-manager hooks list --help' for usage",
            );
        }
        Ok(_) => {}
    }
    let cfg = match load_config(ctx) {
        Ok(c) => c,
        Err(e) => {
            return ctx.fail(
                "config_invalid",
                e,
                "Fix the YAML in config.yaml; nothing was run",
                2,
            );
        }
    };
    let hook_map = cfg
        .get("hooks")
        .and_then(Value::as_mapping)
        .cloned()
        .unwrap_or_default();
    let mut timeout = cfg
        .get("hook_defaults")
        .and_then(|d| d.get("timeout_seconds"))
        .and_then(Value::as_i64)
        .unwrap_or(0);
    if timeout <= 0 {
        timeout = DEFAULT_TIMEOUT_SECONDS;
    }
    let mut events = Vec::new();
    for event in ordered_events(&hook_map) {
        let items = hook_map
            .get(event.as_str())
            .and_then(Value::as_sequence)
            .cloned()
            .unwrap_or_default();
        let commands = items
            .iter()
            .map(|item| match item.get("notify") {
                Some(notify) => ListCommand {
                    kind: "notify".into(),
                    command: String::new(),
                    notify_title: str_of(notify, "title"),
                    notify_body: str_of(notify, "body"),
                    timeout_seconds: Some(0),
                },
                None => ListCommand {
                    kind: String::new(),
                    command: str_of(item, "command"),
                    notify_title: String::new(),
                    notify_body: String::new(),
                    timeout_seconds: item.get("timeout_seconds").and_then(Value::as_i64),
                },
            })
            .collect();
        events.push(ListEvent { event, commands });
    }
    let data = ListData {
        events,
        hook_defaults_timeout_seconds: timeout,
    };
    if ctx.json() {
        return ctx.success(&data, &[], &[]);
    }
    if data.events.is_empty() {
        println!("(no hooks configured)");
    }
    for ev in &data.events {
        println!("{}:", ev.event);
        if ev.commands.is_empty() {
            println!("  (no commands)");
        }
        for cmd in &ev.commands {
            if cmd.kind == "notify" {
                println!(
                    "  - {}",
                    notify_raw_line(&cmd.notify_title, &cmd.notify_body)
                );
                continue;
            }
            let suffix = match cmd.timeout_seconds {
                Some(t) => format!(" (timeout {t}s)"),
                None => String::new(),
            };
            println!("  - {}{suffix}", cmd.command);
        }
    }
    0
}

#[derive(Serialize)]
struct LogData<'a> {
    entries: &'a [LogEntry],
    #[serde(skip_serializing_if = "String::is_empty")]
    pr_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    feature: String,
    tail: usize,
}

/// Go `normalizeScope`: a line without a scope reads as its effective scope.
fn normalize_scope(e: &LogEntry) -> String {
    if !e.scope.is_empty() {
        e.scope.clone()
    } else if e.via == "keybinding" {
        "keybinding".into()
    } else {
        "global".into()
    }
}

/// Reads `actions.log` and keeps the last `tail` matching entries, oldest first (Go `ReadTailFiltered`).
/// Reads the whole file (Go reads backwards in chunks); the result is the same.
fn read_log(path: &std::path::Path, filter: &Filter, tail: usize) -> Result<Vec<LogEntry>, String> {
    let text = match std::fs::read_to_string(path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(e) => return Err(format!("open actions.log: {e}")),
    };
    let mut kept: Vec<LogEntry> = Vec::new();
    for line in text.lines() {
        let line = line.trim();
        if line.is_empty() {
            continue;
        }
        let Ok(mut entry) = serde_json::from_str::<LogEntry>(line) else {
            continue;
        };
        entry.scope = normalize_scope(&entry);
        if entry.kind.is_empty() {
            entry.kind = "command".into();
        }
        if !filter.pr_url.is_empty() && entry.pr_url != filter.pr_url {
            continue;
        }
        if !filter.scope.is_empty() && entry.scope != filter.scope {
            continue;
        }
        if !filter.feature.is_empty() && entry.feature != filter.feature {
            continue;
        }
        kept.push(entry);
    }
    let start = kept.len().saturating_sub(tail);
    Ok(kept.split_off(start))
}

struct Filter {
    pr_url: String,
    scope: String,
    feature: String,
}

/// Go `indentTail`: continuation lines of captured output are indented.
fn indent_tail(tail: &str) -> String {
    tail.replace('\n', "\n   ")
}

fn log(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!(
            "Usage: pr-manager hooks log [--pr <PRREF>] [--repo <owner/repo>] [--scope global|feature|pr|keybinding|none] [--feature <name>] [--tail N] [--config-dir <path>] [--json]\n\nPrint the last N actions.log entries (live file only), optionally filtered to one tracked PR, one normalized scope, or one feature. A missing scope in old lines reads as global, except keybinding lines (via=keybinding). Default tail is 20.\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[
            ("pr", false),
            ("repo", false),
            ("tail", false),
            ("scope", false),
            ("feature", false),
        ],
        bools: &[],
    };
    let p: Parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager hooks log: {e}"),
                "Run 'pr-manager hooks log --help' for usage",
            );
        }
    };
    if let Some(extra) = p.positional.first() {
        return ctx.usage(
            format!("pr-manager hooks log: unexpected argument {extra:?}"),
            "Run 'pr-manager hooks log --help' for usage",
        );
    }
    let mut tail = DEFAULT_LOG_TAIL;
    let raw_tail = p.single("tail");
    if !raw_tail.is_empty() {
        match raw_tail.parse::<i64>() {
            Ok(n) if n > 0 => tail = n as usize,
            _ => {
                return ctx.usage(
                    format!("pr-manager hooks log: invalid --tail {raw_tail:?} (want a positive integer)"),
                    "Run 'pr-manager hooks log --help' for usage",
                );
            }
        }
    }
    let mut pr_url = String::new();
    let pr_ref = p.single("pr");
    if !pr_ref.is_empty() {
        match ctx.service().resolve(&PrRef {
            raw: pr_ref.into(),
            repo: p.single("repo").into(),
        }) {
            Ok(entry) => pr_url = entry.url,
            Err(e) => return ctx.fail_core(&e),
        }
    } else if !p.single("repo").is_empty() {
        return ctx.usage(
            "pr-manager hooks log: --repo only makes sense with --pr <number>".into(),
            "Run 'pr-manager hooks log --help' for usage",
        );
    }
    let scope = p.single("scope").to_string();
    if !matches!(
        scope.as_str(),
        "" | "global" | "feature" | "pr" | "keybinding" | "none"
    ) {
        return ctx.usage(
            format!("pr-manager hooks log: invalid --scope {scope:?} (want global, feature, pr, keybinding or none)"),
            "Run 'pr-manager hooks log --help' for usage",
        );
    }
    let feature = p.single("feature").to_string();
    let filter = Filter {
        pr_url: pr_url.clone(),
        scope: scope.clone(),
        feature: feature.clone(),
    };
    let entries = match read_log(&ctx.dir.join("actions.log"), &filter, tail) {
        Ok(e) => e,
        Err(e) => return ctx.fail("hooks_log_failed", e, "", 2),
    };
    if ctx.json() {
        let data = LogData {
            entries: &entries,
            pr_url,
            scope,
            feature,
            tail,
        };
        return ctx.success(&data, &[], &[]);
    }
    if entries.is_empty() {
        println!("(no actions.log entries)");
        return 0;
    }
    for e in &entries {
        let display = if e.kind == "notify" {
            format!(
                "notify: {} — {}",
                e.rendered_notify_title, e.rendered_command
            )
        } else {
            e.rendered_command.clone()
        };
        let ts = DateTime::parse_from_rfc3339(&e.ts)
            .map(|t| {
                t.with_timezone(&Utc)
                    .to_rfc3339_opts(SecondsFormat::Secs, true)
            })
            .unwrap_or_else(|_| e.ts.clone());
        println!(
            "{ts} {} {} exit={} duration={}ms via={} {display}",
            e.event, e.pr_url, e.exit_code, e.duration_ms, e.via
        );
        if e.timed_out {
            println!("  timed_out: true");
        }
        if !e.stdout_tail.is_empty() {
            println!("  stdout: {}", indent_tail(&e.stdout_tail));
        }
        if !e.stderr_tail.is_empty() {
            println!("  stderr: {}", indent_tail(&e.stderr_tail));
        }
    }
    0
}
