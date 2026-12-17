//! `config defaults ...`: the PR-shaped defaults template in config.yaml (Go `config_defaults_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::hooks_flags as hf;
use prm_core::{Scope, VarAssignment};
use serde::{Deserialize, Serialize};

const USAGE: &str = r#"Usage: pr-manager config defaults <add-hook|add-hooks|remove-hook|list-hooks|add-schedule|add-schedules|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|set-var|set-vars|unset-var|list-vars> [options]

Commands (all write the defaults: template block, PR shape only):
  add-hook <event> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
  add-hooks --hooks '[{...}]'           Bulk add (strict JSON array, atomic, strict duplicates)
  remove-hook <event> [--index N]
  list-hooks                            List template hooks
  add-schedule <name> --cron "<expr>" [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"] | --actions '[...]')
  add-schedules --schedules '[{...}]'   Bulk add (strict JSON array, atomic, duplicate name = exit 2)
  add-schedule-action <name> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
  remove-schedule-action <name> [--index N]
  remove-schedule <name>
  list-schedules                        List template schedules
  set-var <key> <value> [--as-list]     Upsert one template var (same value = noop)
  set-vars --vars '[{...}]'             Bulk upsert (strict JSON array of {key, value[, as_list]}, atomic)
  unset-var <key>                       Remove one template var (missing = noop)
  list-vars                             List template vars

The template never fires by itself: the CLI copies it onto each
PR at pr add / feature create --add time (pr scope,
--skip-global-defaults opts out), and pr/feature apply-defaults
backfills it fill-missing. Stamps (defaults.stamps:) are
hand-edit only in v1.

Global flags: --config-dir <path>, --json
"#;

/// One `--vars` item: {key, value[, as_list]}; value is a string or a string list.
#[derive(Deserialize)]
struct VarSpec {
    key: String,
    value: serde_json::Value,
    #[serde(default)]
    as_list: bool,
}

#[derive(Serialize)]
struct BulkHooks<'a> {
    scope: &'static str,
    hooks: &'a [prm_core::HookResult],
}

#[derive(Serialize)]
struct BulkSchedules<'a> {
    scope: &'static str,
    schedules: &'a [prm_core::ScheduleResult],
}

#[derive(Serialize)]
struct BulkVars<'a> {
    scope: &'static str,
    vars: &'a [prm_core::VarResult],
}

fn help_requested(args: &[String]) -> bool {
    args.iter().any(|a| a == "-h" || a == "--help")
}

/// Go `cmdConfigDefaults` dispatch. Every subcommand gets its own handler below.
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.fail(
            "usage_error",
            "pr-manager config defaults: missing subcommand (add-hook, add-hooks, remove-hook, list-hooks, add-schedule, add-schedules, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, set-var, set-vars, unset-var, list-vars)".into(),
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
        "add-hook" => add_hook(ctx, rest),
        "add-hooks" => add_hooks(ctx, rest),
        "remove-hook" => remove_hook(ctx, rest),
        "list-hooks" => list_hooks(ctx, rest),
        "add-schedule" => add_schedule(ctx, rest),
        "add-schedules" => add_schedules(ctx, rest),
        "add-schedule-action" => add_schedule_action(ctx, rest),
        "remove-schedule-action" => remove_schedule_action(ctx, rest),
        "remove-schedule" => remove_schedule(ctx, rest),
        "list-schedules" => list_schedules(ctx, rest),
        "set-var" => set_var(ctx, rest),
        "set-vars" => set_vars(ctx, rest),
        "unset-var" => unset_var(ctx, rest),
        "list-vars" => list_vars(ctx, rest),
        other => ctx.usage(
            format!("pr-manager config defaults: unknown subcommand {other:?}"),
            "Run 'pr-manager config defaults --help' for usage",
        ),
    }
}

/// Parses `args` for one subcommand. A usage error carries Go's `pr-manager config defaults <sub>: ...` text.
fn parse(
    ctx: &Ctx,
    sub: &str,
    args: &[String],
    values: &[(&str, bool)],
    bools: &[&str],
) -> Result<flags::Parsed, i32> {
    let spec = Spec { values, bools };
    flags::parse(args, &spec).map_err(|e| {
        ctx.usage(
            format!("pr-manager config defaults {sub}: {e}"),
            &format!("Run 'pr-manager config defaults {sub} --help' for usage"),
        )
    })
}

/// A usage error with Go's `<sub>` wording and the subcommand's help hint.
fn usage(ctx: &Ctx, sub: &str, msg: &str) -> i32 {
    ctx.usage(
        format!("pr-manager config defaults {sub}: {msg}"),
        &format!("Run 'pr-manager config defaults {sub} --help' for usage"),
    )
}

/// A bulk `--<flag> '[...]'` JSON array, decoded strictly. Errors follow Go `failSpecJSON`.
fn bulk<T: serde::de::DeserializeOwned>(
    ctx: &Ctx,
    sub: &str,
    p: &flags::Parsed,
    flag: &str,
) -> Result<T, i32> {
    if !p.has(flag) {
        return Err(usage(ctx, sub, &format!("--{flag} '[...]' is required")));
    }
    let cmd = format!("config defaults {sub}");
    let raw = p.single(flag);
    let fail = |detail: &str| {
        ctx.fail(
            "usage_error",
            format!("pr-manager {cmd}: invalid --{flag} JSON: {detail}"),
            &format!("Pass one JSON array; field names mirror the tracking.yaml shape — see 'pr-manager {cmd} --help'"),
            2,
        )
    };
    if raw.trim() == "null" {
        return Err(fail("must be a JSON array, got null"));
    }
    hf::decode_strict::<T>(raw).map_err(|e| fail(&e))
}

/// Wrong-shape help for `--flag`: Go prints the subcommand usage text, exit 0.
fn help(sub: &str) -> i32 {
    print!("{}", leaf_help(sub));
    0
}

/// Exact Go help text for one leaf (copied from config_defaults_cmd.go).
fn leaf_help(sub: &str) -> &'static str {
    match sub {
        "add-hook" => {
            "Usage: pr-manager config defaults add-hook <event> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--mode <m>] [--config-dir <path>] [--json]\n\nAppend one PR-shaped hook to the defaults template. PR events only (feature events and schedule_due rejected); --mode is rejected (defaults use PR shape). Identical hook = noop.\n"
        }
        "add-hooks" => {
            "Usage: pr-manager config defaults add-hooks --hooks '[{...}]' [--config-dir <path>] [--json]\n\nBulk-add hooks to the defaults template from one strict JSON array (same item shape as pr add --hook, pr scope only). Atomic: any invalid or duplicate (in-array or already present) item fails everything.\n"
        }
        "remove-hook" => {
            "Usage: pr-manager config defaults remove-hook <event> [--index N] [--config-dir <path>] [--json]\n\nRemove one template hook. --index required when the event has more than one. Removing the last hook of an event deletes it; an emptied template deletes defaults:.\n"
        }
        "list-hooks" => {
            "Usage: pr-manager config defaults list-hooks [--config-dir <path>] [--json]\n\nList the defaults template hooks (never live global hooks).\n"
        }
        "add-schedule" => {
            "Usage: pr-manager config defaults add-schedule <name> --cron \"<expr>\" [--tz <zone>] [--expiry <dur>] (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"] | --actions '[...]') [--config-dir <path>] [--json]\n\nAdd one PR-shaped schedule to the defaults template (no --mode). Existing name = exit 2.\n"
        }
        "add-schedules" => {
            "Usage: pr-manager config defaults add-schedules --schedules '[{...}]' [--config-dir <path>] [--json]\n\nBulk-add schedules to the defaults template from one strict JSON array (same item shape as pr add --schedule, pr scope only). Atomic: any invalid item or duplicate name fails everything.\n"
        }
        "add-schedule-action" => {
            "Usage: pr-manager config defaults add-schedule-action <name> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--config-dir <path>] [--json]\n\nAppend one action to a template schedule (unknown schedule = exit 2; identical action = noop).\n"
        }
        "remove-schedule-action" => {
            "Usage: pr-manager config defaults remove-schedule-action <name> [--index N] [--config-dir <path>] [--json]\n\nRemove one action from a template schedule (last action rejected).\n"
        }
        "remove-schedule" => {
            "Usage: pr-manager config defaults remove-schedule <name> [--config-dir <path>] [--json]\n\nRemove one template schedule (absent name = exit 2).\n"
        }
        "list-schedules" => {
            "Usage: pr-manager config defaults list-schedules [--config-dir <path>] [--json]\n\nList the defaults template schedules.\n"
        }
        "set-var" => {
            "Usage: pr-manager config defaults set-var <key> <value> [--as-list] [--config-dir <path>] [--json]\n\nUpsert one defaults template var (scalar; --as-list comma-splits; same value = noop).\n"
        }
        "set-vars" => {
            "Usage: pr-manager config defaults set-vars --vars '[{...}]' [--config-dir <path>] [--json]\n\nBulk-upsert template vars from one strict JSON array of {\"key\":..., \"value\":...[, \"as_list\":true]} (value string = scalar or comma-split list with as_list; string array = list). Atomic: any invalid item, duplicate key, or env collision fails everything.\n"
        }
        "unset-var" => {
            "Usage: pr-manager config defaults unset-var <key> [--config-dir <path>] [--json]\n\nRemove one template var (missing = noop; last removal deletes the subkey).\n"
        }
        "list-vars" => {
            "Usage: pr-manager config defaults list-vars [--config-dir <path>] [--json]\n\nList the defaults template vars.\n"
        }
        _ => "",
    }
}

fn fail_pair(ctx: &Ctx, (msg, hint): (String, String)) -> i32 {
    ctx.fail("usage_error", msg, &hint, 2)
}

const HOOK_VALUES: &[(&str, bool)] = &[
    ("command", false),
    ("notify-body", false),
    ("notify-title", false),
    ("timeout", false),
    ("mode", false),
];

fn add_hook(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "add-hook";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, HOOK_VALUES, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "an event is required");
    }
    let cmd = "config defaults add-hook";
    let (input, has_kind) = match hf::hook_input(&p, cmd, true) {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if !has_kind {
        return usage(
            ctx,
            SUB,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    match ctx
        .service()
        .add_hook(&Scope::Defaults, &p.positional[0], &input)
    {
        Ok(r) => ctx.success(&r, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn add_hooks(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "add-hooks";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[("hooks", false)], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if let Some(extra) = p.positional.first() {
        return usage(ctx, SUB, &format!("unexpected argument {extra:?}"));
    }
    let specs: Vec<prm_core::HookSpec> = match bulk(ctx, SUB, &p, "hooks") {
        Ok(s) => s,
        Err(code) => return code,
    };
    match ctx.service().add_default_hooks(&specs) {
        Ok(results) => ctx.success(
            &BulkHooks {
                scope: "defaults",
                hooks: &results,
            },
            &[],
            &[],
        ),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_hook(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "remove-hook";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[("index", false)], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "an event is required");
    }
    let index = match hf::index(&p, "config defaults remove-hook") {
        Ok(i) => i,
        Err(e) => return fail_pair(ctx, e),
    };
    match ctx
        .service()
        .remove_hook(&Scope::Defaults, &p.positional[0], index)
    {
        Ok(r) => ctx.success(&r, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_hooks(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "list-hooks";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if let Some(extra) = p.positional.first() {
        return usage(ctx, SUB, &format!("unexpected argument {extra:?}"));
    }
    match ctx.service().list_hooks(&Scope::Defaults) {
        Ok(view) => ctx.success(&view, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

const SCHEDULE_VALUES: &[(&str, bool)] = &[
    ("cron", false),
    ("tz", false),
    ("expiry", false),
    ("timeout", false),
    ("command", false),
    ("notify-body", false),
    ("notify-title", false),
    ("actions", false),
];

fn add_schedule(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "add-schedule";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, SCHEDULE_VALUES, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "a schedule name is required");
    }
    let cmd = "config defaults add-schedule";
    let (mut input, mut has_kind) = match hf::schedule_input(&p, cmd) {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if let Err(e) = hf::schedule_actions(&p, cmd, &mut input, has_kind) {
        return fail_pair(ctx, e);
    }
    if !input.actions.is_empty() {
        has_kind = true;
    }
    if !has_kind {
        return usage(
            ctx,
            SUB,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    if !p.has("cron") {
        return usage(ctx, SUB, "--cron \"<expr>\" is required");
    }
    match ctx
        .service()
        .add_schedule(&Scope::Defaults, &p.positional[0], &input)
    {
        Ok(r) => ctx.success(&r, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn add_schedules(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "add-schedules";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[("schedules", false)], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if let Some(extra) = p.positional.first() {
        return usage(ctx, SUB, &format!("unexpected argument {extra:?}"));
    }
    let specs: Vec<prm_core::ScheduleSpec> = match bulk(ctx, SUB, &p, "schedules") {
        Ok(s) => s,
        Err(code) => return code,
    };
    match ctx.service().add_default_schedules(&specs) {
        Ok(results) => ctx.success(
            &BulkSchedules {
                scope: "defaults",
                schedules: &results,
            },
            &[],
            &[],
        ),
        Err(e) => ctx.fail_core(&e),
    }
}

fn add_schedule_action(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "add-schedule-action";
    if help_requested(args) {
        return help(SUB);
    }
    let values = [
        ("command", false),
        ("notify-body", false),
        ("notify-title", false),
        ("timeout", false),
    ];
    let p = match parse(ctx, SUB, args, &values, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "a schedule name is required");
    }
    let (action, has_kind) = match hf::hook_input(&p, "config defaults add-schedule-action", false)
    {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if !has_kind {
        return usage(
            ctx,
            SUB,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    match ctx
        .service()
        .add_schedule_action(&Scope::Defaults, &p.positional[0], &action)
    {
        Ok(r) => ctx.success(&r, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_schedule_action(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "remove-schedule-action";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[("index", false)], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "a schedule name is required");
    }
    let index = match hf::index(&p, "config defaults remove-schedule-action") {
        Ok(i) => i,
        Err(e) => return fail_pair(ctx, e),
    };
    match ctx
        .service()
        .remove_schedule_action(&Scope::Defaults, &p.positional[0], index)
    {
        Ok(r) => ctx.success(&r, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_schedule(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "remove-schedule";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "a schedule name is required");
    }
    match ctx
        .service()
        .remove_schedule(&Scope::Defaults, &p.positional[0])
    {
        Ok(r) => ctx.success(&r, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_schedules(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "list-schedules";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if let Some(extra) = p.positional.first() {
        return usage(ctx, SUB, &format!("unexpected argument {extra:?}"));
    }
    match ctx.service().list_schedules(&Scope::Defaults) {
        Ok(view) => ctx.success(&view, &[], &[]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn set_var(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "set-var";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[], &["as-list"]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 2 {
        return usage(ctx, SUB, "a key and a value are required");
    }
    let assignment = match VarAssignment::new(&p.positional[0], &p.positional[1], p.flag("as-list"))
    {
        Ok(a) => a,
        Err(e) => return ctx.fail_core(&e),
    };
    match ctx.service().set_var(&Scope::Defaults, &assignment) {
        Ok(r) => ctx.success(&r, &[], &[defaults_var_line(&r, "Set")]),
        Err(e) => ctx.fail_core(&e),
    }
}

/// Go `defaultsVarAssignment`: a string (scalar, or comma list with as_list), or a non-empty string array.
fn var_assignment(spec: &VarSpec) -> Result<VarAssignment, String> {
    use serde_json::Value;
    match &spec.value {
        Value::String(s) if spec.as_list => {
            VarAssignment::new(&spec.key, s, true).map_err(|e| e.to_string())
        }
        // Go unmarshals null into a string without error when as_list is set.
        Value::Null if spec.as_list => {
            VarAssignment::new(&spec.key, "", true).map_err(|e| e.to_string())
        }
        Value::Null => Err(format!(
            "var {:?}: value must be a string or a non-empty list of strings, got null",
            spec.key
        )),
        Value::Array(items) => {
            let mut list = Vec::with_capacity(items.len());
            for item in items {
                match item {
                    Value::String(s) => list.push(s.clone()),
                    _ => {
                        return Err(format!(
                            "var {:?}: value must be a string or a list of strings",
                            spec.key
                        ));
                    }
                }
            }
            if list.is_empty() {
                return Err(format!("var {:?}: value list must not be empty", spec.key));
            }
            Ok(VarAssignment::from_list(&spec.key, list))
        }
        Value::String(s) => VarAssignment::new(&spec.key, s, false).map_err(|e| e.to_string()),
        _ => Err(format!(
            "var {:?}: value must be a string or a list of strings",
            spec.key
        )),
    }
}

fn set_vars(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "set-vars";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[("vars", false)], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if let Some(extra) = p.positional.first() {
        return usage(ctx, SUB, &format!("unexpected argument {extra:?}"));
    }
    let specs: Vec<VarSpec> = match bulk(ctx, SUB, &p, "vars") {
        Ok(s) => s,
        Err(code) => return code,
    };
    let mut list = Vec::with_capacity(specs.len());
    for spec in &specs {
        match var_assignment(spec) {
            Ok(a) => list.push(a),
            Err(msg) => {
                return usage(ctx, SUB, &msg);
            }
        }
    }
    match ctx.service().set_vars(&Scope::Defaults, &list) {
        Ok(results) => ctx.success(
            &BulkVars {
                scope: "defaults",
                vars: &results,
            },
            &[],
            &[],
        ),
        Err(e) => ctx.fail_core(&e),
    }
}

fn unset_var(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "unset-var";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if p.positional.len() != 1 {
        return usage(ctx, SUB, "a key is required");
    }
    match ctx.service().unset_var(&Scope::Defaults, &p.positional[0]) {
        Ok(r) => ctx.success(&r, &[], &[defaults_var_line(&r, "Unset")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_vars(ctx: &Ctx, args: &[String]) -> i32 {
    const SUB: &str = "list-vars";
    if help_requested(args) {
        return help(SUB);
    }
    let p = match parse(ctx, SUB, args, &[], &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    if let Some(extra) = p.positional.first() {
        return usage(ctx, SUB, &format!("unexpected argument {extra:?}"));
    }
    match ctx.service().list_vars(&Scope::Defaults) {
        Ok(view) => {
            let lines =
                crate::config::section_lines(vec!["defaults vars:".into()], view.vars.as_ref());
            ctx.success(&view, &[], &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

/// Text line for a defaults var set or unset (Go `defaultsVarLine`).
fn defaults_var_line(r: &prm_core::VarResult, verb: &str) -> String {
    let k = &r.key;
    if verb == "Unset" {
        if r.noop {
            return format!("Defaults var {k} not set (no change)");
        }
        return format!("Unset defaults var {k}");
    }
    if r.noop {
        return format!("Defaults var {k} unchanged (no change)");
    }
    format!(
        "Set defaults var {k}={}",
        crate::config::var_value_text(&r.value)
    )
}
