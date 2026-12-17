//! `config` group: global vars and actions in config.yaml (Go `config_cmd.go`, `actions_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::hooks_flags as hf;
use prm_core::{Scope, VarAssignment};

const USAGE: &str = "Usage: pr-manager config <init|validate|path|set-var|unset-var|list-vars|defaults> [options]

Commands:
  init [--force]        Write starter config.yaml (hooks commented; shipped defaults execute nothing external)
  validate [--strict]   Validate config.yaml + tracking.yaml (tracking findings warn unless --strict)
  path                  Print the config.yaml path
  set-var <k> <v> [--as-list]  Set one global var (same value = noop)
  unset-var <k>         Remove one global var (missing = noop; last removal deletes vars:)
  list-vars             List global vars
  add-action            Add a global named custom action (--name, --on pr|feature, --command|--notify-body, [--confirm])
  remove-action         Remove the first global action with --name
  list-actions          List global custom actions (--on pr|feature, default pr)
  defaults ...          Manage the defaults: template block (add-hook, add-hooks, remove-hook, list-hooks, add-schedule, add-schedules, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, set-var, set-vars, unset-var, list-vars)

Global flags: --config-dir <path>, --json
";

/// Parses `args` with no value or bool flags, as Go `parseCmdFlags` with empty maps.
fn positionals(args: &[String]) -> Result<Vec<String>, String> {
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    flags::parse(args, &spec).map(|p| p.positional)
}

fn help_requested(args: &[String]) -> bool {
    args.iter().any(|a| a == "-h" || a == "--help")
}

/// `config <subcommand> ...`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.fail(
            "usage_error",
            "pr-manager config: missing subcommand (init, validate, path, set-var, unset-var, list-vars, add-action, remove-action, list-actions, defaults)".into(),
            "Run 'pr-manager config defaults --help' for usage",
            2,
        );
    };
    let rest = &args[1..];
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{USAGE}");
            0
        }
        "path" => path(ctx, rest),
        "set-var" => set_var(ctx, rest),
        "unset-var" => unset_var(ctx, rest),
        "list-vars" => list_vars(ctx, rest),
        "add-action" => add_action(ctx, rest),
        "remove-action" => remove_action(ctx, rest),
        "list-actions" => list_actions(ctx, rest),
        "defaults" => crate::config_defaults::run(ctx, rest),
        "init" => init(ctx, rest),
        "validate" => validate(ctx, rest),
        other => ctx.usage(
            format!("pr-manager config: unknown subcommand {other:?}"),
            "Run 'pr-manager config --help' for usage",
        ),
    }
}

fn path(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config path [--config-dir <path>] [--json]\n\nPrint the config.yaml path.\n"
        );
        return 0;
    }
    match positionals(args) {
        Err(e) => ctx.usage(
            format!("pr-manager config path: {e}"),
            "Run 'pr-manager config path --help' for usage",
        ),
        Ok(p) if !p.is_empty() => ctx.usage(
            format!("pr-manager config path: unexpected argument {:?}", p[0]),
            "Run 'pr-manager config path --help' for usage",
        ),
        Ok(_) => {
            let file = ctx.dir.join("config.yaml").display().to_string();
            #[derive(serde::Serialize)]
            struct Data {
                config_dir: String,
                config_path: String,
            }
            let data = Data {
                config_dir: ctx.dir.display().to_string(),
                config_path: file.clone(),
            };
            ctx.success(&data, &[], &[file])
        }
    }
}

fn set_var(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config set-var <key> <value> [--as-list] [--config-dir <path>] [--json]\n\nSet one global var in config.yaml (node edit; comments preserved). Scalar string; --as-list comma-splits into a string list.\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &["as-list"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config set-var: {e}"),
                "Run 'pr-manager config set-var --help' for usage",
            );
        }
    };
    if parsed.positional.len() != 2 {
        return ctx.usage(
            "pr-manager config set-var: a key and a value are required".into(),
            "Run 'pr-manager config set-var --help' for usage",
        );
    }
    let assignment = match VarAssignment::new(
        &parsed.positional[0],
        &parsed.positional[1],
        parsed.flag("as-list"),
    ) {
        Ok(a) => a,
        Err(e) => return ctx.fail_core(&e),
    };
    match ctx.service().set_var(&Scope::Global, &assignment) {
        Ok(r) => ctx.success(&r, &[], &[crate::scoped::var_line(&r, "set")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn unset_var(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config unset-var <key> [--config-dir <path>] [--json]\n\nRemove one global var from config.yaml. A missing key is a noop (exit 0); removing the last var deletes the vars: key.\n"
        );
        return 0;
    }
    let p = match positionals(args) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config unset-var: {e}"),
                "Run 'pr-manager config unset-var --help' for usage",
            );
        }
    };
    if p.len() != 1 {
        return ctx.usage(
            "pr-manager config unset-var: exactly one key is required".into(),
            "Run 'pr-manager config unset-var --help' for usage",
        );
    }
    match ctx.service().unset_var(&Scope::Global, &p[0]) {
        Ok(r) => ctx.success(&r, &[], &[crate::scoped::var_line(&r, "unset")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_vars(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config list-vars [--config-dir <path>] [--json]\n\nList the global vars in config.yaml.\n"
        );
        return 0;
    }
    match positionals(args) {
        Err(e) => ctx.usage(
            format!("pr-manager config list-vars: {e}"),
            "Run 'pr-manager config list-vars --help' for usage",
        ),
        Ok(p) if !p.is_empty() => ctx.usage(
            format!(
                "pr-manager config list-vars: unexpected argument {:?}",
                p[0]
            ),
            "Run 'pr-manager config list-vars --help' for usage",
        ),
        Ok(_) => match ctx.service().list_vars(&Scope::Global) {
            Ok(view) => {
                let lines = vec!["global:".to_string()];
                let lines = section_lines(lines, view.global.as_ref());
                ctx.success(&view, &[], &lines)
            }
            Err(e) => ctx.fail_core(&e),
        },
    }
}

const ACTION_VALUES: &[(&str, bool)] = &[
    ("name", false),
    ("on", false),
    ("command", false),
    ("notify-body", false),
    ("notify-title", false),
    ("timeout", false),
];

fn add_action(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config add-action --name <name> --on pr|feature (--command \"<shell>\" [--timeout <s>] [--confirm] | --notify-body \"<text>\" [--notify-title \"<title>\"] [--confirm]) [--config-dir <path>] [--json]\n\nAdd a global named custom action to config.yaml. Identical action = noop; same name with a different action = exit 2.\n"
        );
        return 0;
    }
    let spec = Spec {
        values: ACTION_VALUES,
        bools: &["confirm"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config add-action: {e}"),
                "Run 'pr-manager config add-action --help' for usage",
            );
        }
    };
    let cmd = "config add-action";
    let (input, has_kind) = match hf::action_input(&parsed, cmd, parsed.flag("confirm")) {
        Ok(v) => v,
        Err((msg, hint)) => return ctx.fail("usage_error", msg, &hint, 2),
    };
    if !has_kind {
        return ctx.usage(
            format!(
                "pr-manager {cmd}: --command \"<shell>\" or --notify-body \"<text>\" is required"
            ),
            &hf::help_hint(cmd),
        );
    }
    match ctx.service().add_action(&Scope::Global, &input) {
        Ok(r) => ctx.success(&r, &[], &[crate::scoped::action_mutation_line(&r, "Added")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_action(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config remove-action --name <name> [--config-dir <path>] [--json]\n\nRemove the first global action with this name. Removing the last action deletes the actions block.\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[("name", false)],
        bools: &[],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config remove-action: {e}"),
                "Run 'pr-manager config remove-action --help' for usage",
            );
        }
    };
    let name = parsed.single("name");
    if name.is_empty() {
        return ctx.usage(
            "pr-manager config remove-action: --name is required".into(),
            &hf::help_hint("config remove-action"),
        );
    }
    match ctx.service().remove_action(&Scope::Global, name) {
        Ok(r) => ctx.success(
            &r,
            &[],
            &[crate::scoped::action_mutation_line(&r, "Removed")],
        ),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_actions(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config list-actions [--on pr|feature] [--config-dir <path>] [--json]\n\nList global custom actions (default on: pr rows).\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[("on", false)],
        bools: &[],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config list-actions: {e}"),
                "Run 'pr-manager config list-actions --help' for usage",
            );
        }
    };
    let on = match parsed.single("on") {
        "" => "pr",
        v => v,
    };
    if on != "pr" && on != "feature" {
        return ctx.usage(
            format!("pr-manager config list-actions: invalid --on {on:?} (want pr or feature)"),
            &hf::help_hint("config list-actions"),
        );
    }
    match ctx.service().list_actions(&Scope::Global, on) {
        Ok(view) => {
            let lines = actions_lines(&view.actions);
            ctx.success(&view, &[], &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

#[derive(serde::Serialize)]
struct InitData {
    path: String,
    config_dir: String,
    overwritten: bool,
    warnings: Vec<&'static str>,
}

/// `config init [--force]`: writes the starter config.yaml (Go `config.Init`).
fn init(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config init [--force] [--config-dir <path>] [--json]\n\nWrite the starter config.yaml (all hook/keybinding examples commented out).\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &["force"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config init: {e}"),
                "Run 'pr-manager config init --help' for usage",
            );
        }
    };
    if let Some(extra) = parsed.positional.first() {
        return ctx.usage(
            format!("pr-manager config init: unexpected argument {extra:?}"),
            "Run 'pr-manager config init --help' for usage",
        );
    }
    let path = ctx.dir.join("config.yaml");
    let overwritten = path.exists();
    if overwritten && !parsed.flag("force") {
        return ctx.fail(
            "config_exists",
            format!(
                "config.yaml already exists: {} (re-run with --force to overwrite it)",
                path.display()
            ),
            "Pass --force to overwrite the existing config.yaml",
            2,
        );
    }
    let written = std::fs::create_dir_all(&ctx.dir)
        .map_err(|e| e.to_string())
        .and_then(|()| {
            prm_core::write_atomic(&path, crate::stock_config::STOCK_CONFIG.as_bytes())
                .map_err(|e| e.to_string())
        });
    if let Err(e) = written {
        return ctx.fail("config_init_failed", e, "", 2);
    }
    let path_text = path.display().to_string();
    let note = crate::stock_config::NO_EXTERNAL_COMMANDS;
    let verb = if overwritten { "Overwrote" } else { "Created" };
    let data = InitData {
        path: path_text.clone(),
        config_dir: ctx.dir.display().to_string(),
        overwritten,
        warnings: vec![note],
    };
    ctx.success(
        &data,
        &[],
        &[format!("{verb} {path_text}"), note.to_string()],
    )
}

/// The `config validate` JSON data (Go `configValidateData`).
#[derive(serde::Serialize)]
struct ValidateData {
    path: String,
    valid: bool,
    strict: bool,
    warnings: Vec<prm_core::validate::Issue>,
    errors: Vec<prm_core::validate::Issue>,
    unknown_keys: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    tracking_issues: Vec<prm_core::validate::Issue>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    tracking_warnings: Vec<prm_core::validate::Issue>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    unknown_tracking_keys: Vec<String>,
}

/// `config validate [--strict]`: config.yaml plus tracking.yaml (Go `cmdConfigValidate`).
fn validate(ctx: &Ctx, args: &[String]) -> i32 {
    if help_requested(args) {
        print!(
            "Usage: pr-manager config validate [--strict] [--config-dir <path>] [--json]\n\nValidate config.yaml and tracking.yaml. Unknown keys and tracking.yaml findings are warnings (exit 0) unless --strict makes them errors (exit 2); config.yaml errors always exit 2.\n"
        );
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &["strict"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager config validate: {e}"),
                "Run 'pr-manager config validate --help' for usage",
            );
        }
    };
    if let Some(extra) = parsed.positional.first() {
        return ctx.usage(
            format!("pr-manager config validate: unexpected argument {extra:?}"),
            "Run 'pr-manager config validate --help' for usage",
        );
    }
    let path = ctx.dir.join("config.yaml");
    let strict = parsed.flag("strict");
    let text = match std::fs::read_to_string(&path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return ctx.fail(
                "config_not_found",
                format!(
                    "{p}: open {p}: no such file or directory",
                    p = path.display()
                ),
                "Run 'pr-manager config init' to create a starter config.yaml",
                2,
            );
        }
        Err(e) => {
            return ctx.fail(
                "config_invalid",
                format!("read {}: {e}", path.display()),
                "Fix the YAML at the reported line; pr-manager never rewrites a malformed config.yaml",
                2,
            );
        }
    };
    let tracking_path = ctx.dir.join("tracking.yaml");
    let tracking_text = match std::fs::read_to_string(&tracking_path) {
        Ok(t) => Some(t),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => None,
        Err(e) => {
            return ctx.fail(
                "config_invalid",
                format!("{}: {e}", tracking_path.display()),
                "Fix the YAML at the reported line; pr-manager never rewrites a malformed tracking.yaml",
                2,
            );
        }
    };
    let cfg_path = path.display().to_string();
    let trk_path = tracking_path.display().to_string();
    let tracking = tracking_text.as_deref().map(|t| prm_core::validate::Doc {
        path: &trk_path,
        text: t,
    });
    let report = match prm_core::validate::validate_all(
        prm_core::validate::Doc {
            path: &cfg_path,
            text: &text,
        },
        tracking,
        strict,
    ) {
        Ok(r) => r,
        Err(e) => {
            return ctx.fail(
                "config_invalid",
                e,
                "Fix the YAML at the reported line; pr-manager never rewrites a malformed config.yaml",
                2,
            );
        }
    };
    let fmt_cfg =
        |i: &prm_core::validate::Issue| prm_core::validate::format_file_issue(&cfg_path, i);
    let fmt_trk =
        |i: &prm_core::validate::Issue| prm_core::validate::format_file_issue(&trk_path, i);
    let strict_tracking_fail = strict && !report.tracking_issues.is_empty();
    if report.has_errors() || strict_tracking_fail {
        let hint = "Fix the errors above and re-run 'pr-manager config validate'";
        if ctx.json() {
            let mut messages: Vec<String> = report.errors.iter().map(fmt_cfg).collect();
            if strict {
                messages.extend(report.tracking_issues.iter().map(fmt_trk));
            }
            return ctx.fail("config_invalid", messages.join("; "), hint, 2);
        }
        let trk_severity = if strict { "error" } else { "warning" };
        for w in &report.warnings {
            eprintln!("warning: {}", fmt_cfg(w));
        }
        for w in &report.tracking_warnings {
            eprintln!("warning: {}", fmt_trk(w));
        }
        for e in &report.tracking_issues {
            eprintln!("{trk_severity}: {}", fmt_trk(e));
        }
        for e in &report.errors {
            eprintln!("error: {}", fmt_cfg(e));
        }
        eprintln!("hint: {hint}");
        return 2;
    }
    let names = |list: &[prm_core::validate::UnknownKey]| -> Vec<String> {
        list.iter().map(|k| k.path.clone()).collect()
    };
    let data = ValidateData {
        path: cfg_path.clone(),
        valid: true,
        strict,
        warnings: report.warnings.clone(),
        errors: report.errors.clone(),
        unknown_keys: names(&report.unknown_keys),
        tracking_issues: report.tracking_issues.clone(),
        tracking_warnings: report.tracking_warnings.clone(),
        unknown_tracking_keys: names(&report.unknown_tracking_keys),
    };
    if ctx.json() {
        return ctx.success(&data, &[], &[]);
    }
    for w in &report.warnings {
        eprintln!("warning: {}", fmt_cfg(w));
    }
    for w in &report.tracking_warnings {
        eprintln!("warning: {}", fmt_trk(w));
    }
    for e in &report.tracking_issues {
        eprintln!("warning: {}", fmt_trk(e));
    }
    let mode = if strict { "strict" } else { "default" };
    ctx.success(
        &data,
        &[],
        &[format!("config OK: {cfg_path} is valid ({mode} mode)")],
    )
}

/// Appends one `  key=value` line per var, sorted, or `  (none)` when empty (Go `printVarsViewText` section).
pub fn section_lines(
    mut lines: Vec<String>,
    vars: Option<&std::collections::BTreeMap<String, serde_json::Value>>,
) -> Vec<String> {
    match vars {
        Some(m) if !m.is_empty() => {
            for (k, v) in m {
                lines.push(format!("  {k}={}", var_value_text(v)));
            }
        }
        _ => lines.push("  (none)".into()),
    }
    lines
}

/// A var value as text (Go `formatVarValue`): strings as-is, lists comma-joined.
pub fn var_value_text(v: &serde_json::Value) -> String {
    match v {
        serde_json::Value::Null => String::new(),
        serde_json::Value::String(s) => s.clone(),
        serde_json::Value::Array(items) => items
            .iter()
            .map(var_value_text)
            .collect::<Vec<_>>()
            .join(","),
        other => other.to_string(),
    }
}

/// Action rows as text (Go `printActionsView`).
pub fn actions_lines(actions: &[prm_core::ActionListEntry]) -> Vec<String> {
    if actions.is_empty() {
        return vec!["no actions for this row".into()];
    }
    actions
        .iter()
        .map(|a| {
            let notify = a.kind == "notify";
            let kind = if notify { "notify" } else { "command" };
            let payload = if notify { &a.notify_body } else { &a.command };
            let confirm = if a.confirm { " confirm" } else { "" };
            format!(
                "{} [{}] (on: {}, {kind}{confirm}) {}",
                a.name,
                a.level,
                a.on,
                prm_core::hooks::render::go_quote(payload)
            )
        })
        .collect()
}
