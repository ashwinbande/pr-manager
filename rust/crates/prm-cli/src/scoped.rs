//! Vars, hooks, schedules and actions for `pr` and `feature` (Go: `vars_cmd.go`,
//! `hooks_mutation_cmd.go`, `schedules_mutation_cmd.go`, `actions_cmd.go`).
//! One set of handlers serves both owners; `Owner` picks the scope and the flags.

use crate::cli::Ctx;
use crate::flags::{self, Parsed, Spec};
use crate::hooks_flags as hf;
use prm_core::hooks::PreparedAction;
use prm_core::{ActionInput, HookResult, PrRef, Scope, Service, VarAssignment, VarResult};

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Owner {
    Pr,
    Feature,
}

/// Flags for one command. `pr` commands also take `--repo` (added by `Owner::spec`).
struct Flags<'a> {
    values: &'a [&'a str],
    bools: &'a [&'a str],
}

impl Owner {
    fn word(self) -> &'static str {
        match self {
            Owner::Pr => "pr",
            Owner::Feature => "feature",
        }
    }

    /// `pr` or `feature` plus the command name, as Go error messages print it.
    fn cmd(self, sub: &str) -> String {
        format!("{} {sub}", self.word())
    }

    /// Parses `rest` with the owner's flags. A `repo` value flag is added for `pr`.
    fn parse(self, sub: &str, rest: &[String], f: &Flags) -> Result<Parsed, (String, String)> {
        let mut values: Vec<(&str, bool)> = f.values.iter().map(|v| (*v, false)).collect();
        if self == Owner::Pr {
            values.push(("repo", false));
        }
        let spec = Spec {
            values: &values,
            bools: f.bools,
        };
        flags::parse(rest, &spec).map_err(|e| {
            (
                format!("pr-manager {}: {e}", self.cmd(sub)),
                hf::help_hint(&self.cmd(sub)),
            )
        })
    }

    /// The scope a positional target names: a PRREF for `pr`, a feature name for `feature`.
    fn scope(self, p: &Parsed, target: &str) -> Scope {
        match self {
            Owner::Pr => Scope::Pr(PrRef {
                raw: target.to_string(),
                repo: p.single("repo").to_string(),
            }),
            Owner::Feature => Scope::Feature(target.to_string()),
        }
    }
}

/// Runs a scoped subcommand. `None` when `sub` is not one of them.
pub fn run(ctx: &Ctx, owner: Owner, sub: &str, rest: &[String]) -> Option<i32> {
    let code = match sub {
        "set-var" => set_var(ctx, owner, rest),
        "unset-var" => unset_var(ctx, owner, rest),
        "list-vars" => list_vars(ctx, owner, rest),
        "add-hook" => add_hook(ctx, owner, rest),
        "remove-hook" => remove_hook(ctx, owner, rest),
        "list-hooks" => list_hooks(ctx, owner, rest),
        "add-schedule" => add_schedule(ctx, owner, rest),
        "add-schedule-action" => add_schedule_action(ctx, owner, rest),
        "remove-schedule-action" => remove_schedule_action(ctx, owner, rest),
        "remove-schedule" => remove_schedule(ctx, owner, rest),
        "list-schedules" => list_schedules(ctx, owner, rest),
        "add-action" => add_action(ctx, owner, rest),
        "remove-action" => remove_action(ctx, owner, rest),
        "run-action" => run_action(ctx, owner, rest),
        "list-actions" => list_actions(ctx, owner, rest),
        _ => return None,
    };
    Some(code)
}

/// Usage error with the standard hint for `cmd`.
fn usage(ctx: &Ctx, cmd: &str, msg: &str) -> i32 {
    ctx.usage(format!("pr-manager {cmd}: {msg}"), &hf::help_hint(cmd))
}

fn fail_pair(ctx: &Ctx, (msg, hint): (String, String)) -> i32 {
    ctx.fail("usage_error", msg, &hint, 2)
}

fn target_line(url: &str, feature: &str) -> String {
    if !url.is_empty() {
        url.to_string()
    } else if !feature.is_empty() {
        feature.to_string()
    } else {
        "global config".to_string()
    }
}

pub(crate) fn var_line(r: &VarResult, verb: &str) -> String {
    let target = target_line(&r.url, &r.feature);
    if verb == "set" {
        if r.noop {
            return format!("Var {} on {target} unchanged (no change)", r.key);
        }
        let v = crate::config::var_value_text(&r.value);
        return format!("Set var {}={v} on {target}", r.key);
    }
    if r.noop {
        return format!("Var {} on {target} not set (no change)", r.key);
    }
    format!("Unset var {} on {target}", r.key)
}

fn hook_line(r: &HookResult, verb: &str) -> String {
    let target = if r.url.is_empty() { &r.feature } else { &r.url };
    if r.noop {
        return format!("Hook {verb} on {target} already present (no change)");
    }
    let payload = if r.kind == "notify" {
        format!("notify: {} — {}", r.notify_title, r.notify_body)
    } else {
        r.command.clone()
    };
    let mut extra = String::new();
    if let Some(t) = r.timeout_seconds {
        extra += &format!(" (timeout {t}s)");
    }
    if !r.mode.is_empty() {
        extra += &format!(" (mode {})", r.mode);
    }
    format!("{verb} hook {payload} [{}]{extra} on {target}", r.event)
}

// --- vars --------------------------------------------------------------------

fn set_var(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("set-var");
    let f = Flags {
        values: &[],
        bools: &["as-list"],
    };
    let p = match owner.parse("set-var", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 3 {
        let what = match owner {
            Owner::Pr => "a PRREF, a key, and a value are required",
            Owner::Feature => "a feature name, a key, and a value are required",
        };
        return usage(ctx, &cmd, what);
    }
    let a = match VarAssignment::new(&p.positional[1], &p.positional[2], p.flag("as-list")) {
        Ok(a) => a,
        Err(e) => return ctx.fail_core(&e),
    };
    let svc = ctx.service();
    match svc.set_var(&owner.scope(&p, &p.positional[0]), &a) {
        Ok(r) => ctx.success(&r, &[], &[var_line(&r, "set")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn unset_var(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("unset-var");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("unset-var", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and a key are required",
            Owner::Feature => "a feature name and a key are required",
        };
        return usage(ctx, &cmd, what);
    }
    let svc = ctx.service();
    match svc.unset_var(&owner.scope(&p, &p.positional[0]), &p.positional[1]) {
        Ok(r) => ctx.success(&r, &[], &[var_line(&r, "unset")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_vars(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("list-vars");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("list-vars", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 1 {
        let what = match owner {
            Owner::Pr => "exactly one PRREF is required",
            Owner::Feature => "exactly one feature name is required",
        };
        return usage(ctx, &cmd, what);
    }
    let svc = ctx.service();
    match svc.list_vars(&owner.scope(&p, &p.positional[0])) {
        Ok(view) => ctx.success(&view, &[], &[format!("{} {}", view.scope, view.url)]),
        Err(e) => ctx.fail_core(&e),
    }
}

// --- hooks -------------------------------------------------------------------

const HOOK_VALUES: &[&str] = &["command", "notify-body", "notify-title", "timeout", "mode"];

fn add_hook(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("add-hook");
    let f = Flags {
        values: HOOK_VALUES,
        bools: &[],
    };
    let p = match owner.parse("add-hook", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and an event are required",
            Owner::Feature => "a feature name and an event are required",
        };
        return usage(ctx, &cmd, what);
    }
    let (input, has_kind) = match hf::hook_input(&p, &cmd, true) {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if !has_kind {
        return usage(
            ctx,
            &cmd,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    let svc = ctx.service();
    match svc.add_hook(&owner.scope(&p, &p.positional[0]), &p.positional[1], &input) {
        Ok(r) => ctx.success(&r, &[], &[hook_line(&r, "Added")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_hook(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("remove-hook");
    let f = Flags {
        values: &["index"],
        bools: &[],
    };
    let p = match owner.parse("remove-hook", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and an event are required",
            Owner::Feature => "a feature name and an event are required",
        };
        return usage(ctx, &cmd, what);
    }
    let index = match hf::index(&p, &cmd) {
        Ok(i) => i,
        Err(e) => return fail_pair(ctx, e),
    };
    let svc = ctx.service();
    match svc.remove_hook(&owner.scope(&p, &p.positional[0]), &p.positional[1], index) {
        Ok(r) => ctx.success(&r, &[], &[hook_line(&r, "Removed")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_hooks(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("list-hooks");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("list-hooks", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 1 {
        let what = match owner {
            Owner::Pr => "exactly one PRREF is required",
            Owner::Feature => "exactly one feature name is required",
        };
        return usage(ctx, &cmd, what);
    }
    let svc = ctx.service();
    match svc.list_hooks(&owner.scope(&p, &p.positional[0])) {
        Ok(view) => ctx.success(&view, &[], &[format!("{} hooks", view.scope)]),
        Err(e) => ctx.fail_core(&e),
    }
}

// --- schedules ---------------------------------------------------------------

fn schedule_values(owner: Owner) -> Vec<&'static str> {
    match owner {
        Owner::Pr => vec![
            "cron",
            "tz",
            "expiry",
            "timeout",
            "command",
            "notify-body",
            "notify-title",
            "actions",
        ],
        Owner::Feature => vec![
            "cron",
            "tz",
            "expiry",
            "timeout",
            "command",
            "notify-body",
            "notify-title",
            "mode",
            "actions",
        ],
    }
}

fn add_schedule(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("add-schedule");
    let values = schedule_values(owner);
    let f = Flags {
        values: &values,
        bools: &[],
    };
    let p = match owner.parse("add-schedule", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and a schedule name are required",
            Owner::Feature => "a feature name and a schedule name are required",
        };
        return usage(ctx, &cmd, what);
    }
    let (mut input, mut has_kind) = match hf::schedule_input(&p, &cmd) {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if let Err(e) = hf::schedule_actions(&p, &cmd, &mut input, has_kind) {
        return fail_pair(ctx, e);
    }
    if !input.actions.is_empty() {
        has_kind = true;
    }
    if !has_kind {
        return usage(
            ctx,
            &cmd,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    if !p.has("cron") {
        return usage(ctx, &cmd, "--cron \"<expr>\" is required");
    }
    let svc = ctx.service();
    match svc.add_schedule(&owner.scope(&p, &p.positional[0]), &p.positional[1], &input) {
        Ok(r) => ctx.success(&r, &[], &[schedule_line(&r, "Added")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn schedule_line(r: &prm_core::ScheduleResult, verb: &str) -> String {
    let target = if r.url.is_empty() { &r.feature } else { &r.url };
    if r.noop {
        return format!("Schedule action already present on {target} (no change)");
    }
    format!("{verb} schedule {} ({}) on {target}", r.name, r.cron)
}

fn add_schedule_action(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("add-schedule-action");
    let f = Flags {
        values: &["command", "notify-body", "notify-title", "timeout"],
        bools: &[],
    };
    let p = match owner.parse("add-schedule-action", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and a schedule name are required",
            Owner::Feature => "a feature name and a schedule name are required",
        };
        return usage(ctx, &cmd, what);
    }
    let (action, has_kind) = match hf::hook_input(&p, &cmd, false) {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if !has_kind {
        return usage(
            ctx,
            &cmd,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    let svc = ctx.service();
    match svc.add_schedule_action(
        &owner.scope(&p, &p.positional[0]),
        &p.positional[1],
        &action,
    ) {
        Ok(r) => ctx.success(&r, &[], &[schedule_line(&r, "Added")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_schedule_action(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("remove-schedule-action");
    let f = Flags {
        values: &["index"],
        bools: &[],
    };
    let p = match owner.parse("remove-schedule-action", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and a schedule name are required",
            Owner::Feature => "a feature name and a schedule name are required",
        };
        return usage(ctx, &cmd, what);
    }
    let index = match hf::index(&p, &cmd) {
        Ok(i) => i,
        Err(e) => return fail_pair(ctx, e),
    };
    let svc = ctx.service();
    match svc.remove_schedule_action(&owner.scope(&p, &p.positional[0]), &p.positional[1], index) {
        Ok(r) => ctx.success(&r, &[], &[schedule_line(&r, "Removed")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn remove_schedule(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("remove-schedule");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("remove-schedule", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and a schedule name are required",
            Owner::Feature => "a feature name and a schedule name are required",
        };
        return usage(ctx, &cmd, what);
    }
    let svc = ctx.service();
    match svc.remove_schedule(&owner.scope(&p, &p.positional[0]), &p.positional[1]) {
        Ok(r) => ctx.success(&r, &[], &[schedule_line(&r, "Removed")]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_schedules(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("list-schedules");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("list-schedules", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 1 {
        let what = match owner {
            Owner::Pr => "exactly one PRREF is required",
            Owner::Feature => "exactly one feature name is required",
        };
        return usage(ctx, &cmd, what);
    }
    let svc = ctx.service();
    match svc.list_schedules(&owner.scope(&p, &p.positional[0])) {
        Ok(view) => ctx.success(&view, &[], &[format!("{} schedules", view.schedules.len())]),
        Err(e) => ctx.fail_core(&e),
    }
}

// --- actions -----------------------------------------------------------------

const ACTION_VALUES: &[&str] = &[
    "name",
    "on",
    "command",
    "notify-body",
    "notify-title",
    "timeout",
];

fn add_action(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("add-action");
    let f = Flags {
        values: ACTION_VALUES,
        bools: &["confirm"],
    };
    let p = match owner.parse("add-action", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 1 {
        let what = match owner {
            Owner::Pr => "a PRREF is required",
            Owner::Feature => "a feature <name> is required",
        };
        return usage(ctx, &cmd, what);
    }
    let (input, has_kind): (ActionInput, bool) = match hf::action_input(&p, &cmd, p.flag("confirm"))
    {
        Ok(v) => v,
        Err(e) => return fail_pair(ctx, e),
    };
    if !has_kind {
        return usage(
            ctx,
            &cmd,
            "--command \"<shell>\" or --notify-body \"<text>\" is required",
        );
    }
    let svc = ctx.service();
    match svc.add_action(&owner.scope(&p, &p.positional[0]), &input) {
        Ok(r) => ctx.success(&r, &[], &[action_mutation_line(&r, "Added")]),
        Err(e) => ctx.fail_core(&e),
    }
}

/// Mirrors Go `actionMutationLine`: `<verb> action <name> (on: <on>, <kind>) "<payload>"`.
pub(crate) fn action_mutation_line(r: &prm_core::ActionResult, verb: &str) -> String {
    let notify = r.kind == "notify";
    let kind = if notify { "notify" } else { "command" };
    let payload = if notify { &r.notify_body } else { &r.command };
    let mut line = format!(
        "{verb} action {} (on: {}, {kind}) {}",
        r.name,
        r.on,
        prm_core::hooks::render::go_quote(payload)
    );
    if r.noop {
        line.push_str(" (already present, noop)");
    }
    line
}

fn remove_action(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("remove-action");
    let f = Flags {
        values: &["name"],
        bools: &[],
    };
    let p = match owner.parse("remove-action", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 1 {
        let what = match owner {
            Owner::Pr => "a PRREF is required",
            Owner::Feature => "a feature <name> is required",
        };
        return usage(ctx, &cmd, what);
    }
    let name = p.single("name");
    if name.is_empty() {
        return usage(ctx, &cmd, "--name is required");
    }
    let svc = ctx.service();
    match svc.remove_action(&owner.scope(&p, &p.positional[0]), name) {
        Ok(r) => ctx.success(&r, &[], &[action_mutation_line(&r, "Removed")]),
        Err(e) => ctx.fail_core(&e),
    }
}

/// Go `ActionRunReceipt` JSON keys.
#[derive(serde::Serialize)]
struct RunReceipt {
    action: String,
    level: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pr_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    feature: String,
    queued: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    outcome: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    var: String,
}

fn run_action(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("run-action");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("run-action", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 2 {
        let what = match owner {
            Owner::Pr => "a PRREF and an <action> are required",
            Owner::Feature => "a feature <name> and an <action> are required",
        };
        return usage(ctx, &cmd, what);
    }
    let svc = ctx.service();
    // Liveness first, then prepare once: the confirm preview is the enqueued snapshot.
    if let Err(e) = svc.check_daemon_running() {
        return ctx.fail_core(&e);
    }
    let name = &p.positional[1];
    let prepared = match owner.scope(&p, &p.positional[0]) {
        Scope::Pr(r) => svc
            .resolve(&r)
            .and_then(|e| svc.prepare_action_for_pr(&e.url, name)),
        _ => svc.prepare_action_for_feature(&p.positional[0], name),
    };
    let prepared = match prepared {
        Ok(v) => v,
        Err(e) => return ctx.fail_core(&e),
    };
    queue_prepared(ctx, &svc, prepared)
}

/// Confirms, queues a prepared action and prints its receipt. Shared by `pr run-action`,
/// `feature run-action` and `review run-action`.
pub(crate) fn queue_prepared(ctx: &Ctx, svc: &Service, prepared: PreparedAction) -> i32 {
    let mut confirmed = ctx.globals.yes;
    if !confirmed && ctx.interactive() && prepared.confirm && !prepared.skipped() {
        confirmed = ctx.confirm(&format!(
            "run action {:?}? {}",
            prepared.name, prepared.rendered
        ));
    }
    let (pr_url, feature) = (
        prepared.entry.pr_url.clone(),
        prepared.entry.feature.clone(),
    );
    match svc.run_prepared_action(&prepared, confirmed) {
        Ok(r) => {
            let row = if pr_url.is_empty() {
                feature.clone()
            } else {
                pr_url.clone()
            };
            let line = if r.outcome.is_empty() {
                format!("action {} ({}, {row}) queued", r.name, r.level)
            } else {
                format!(
                    "action {} ({}, {row}) skipped: {}",
                    r.name, r.level, r.outcome
                )
            };
            let view = RunReceipt {
                action: r.name,
                level: r.level,
                pr_url,
                feature,
                queued: true,
                outcome: r.outcome,
                var: r.var,
            };
            ctx.success(&view, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn list_actions(ctx: &Ctx, owner: Owner, rest: &[String]) -> i32 {
    let cmd = owner.cmd("list-actions");
    let f = Flags {
        values: &[],
        bools: &[],
    };
    let p = match owner.parse("list-actions", rest, &f) {
        Ok(p) => p,
        Err(e) => return fail_pair(ctx, e),
    };
    if p.positional.len() != 1 {
        let what = match owner {
            Owner::Pr => "a PRREF is required",
            Owner::Feature => "a feature <name> is required",
        };
        return usage(ctx, &cmd, what);
    }
    let on_row = match owner {
        Owner::Pr => "pr",
        Owner::Feature => "feature",
    };
    let svc = ctx.service();
    match svc.list_actions(&owner.scope(&p, &p.positional[0]), on_row) {
        Ok(view) => ctx.success(&view, &[], &[format!("{} actions", view.actions.len())]),
        Err(e) => ctx.fail_core(&e),
    }
}
