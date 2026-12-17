//! `hooks test <event>`: dry-run or `--execute` of an event's hooks (Go `hooks_cmd.go` cmdHooksTest).
//! The `schedule <name>` form lives in `hooks_test_schedule.rs`.

use crate::cli::Ctx;
use crate::flags::{self, Parsed, Spec};
use crate::hooks::notify_raw_line;
use prm_core::engine::Context;
use prm_core::hooks::plain::{effective_notify_title, render_plain_pair};
use prm_core::hooks::render::{RenderError, render};
use prm_core::hooks::resolve::{Body, ResolvedRun};
use prm_core::hooks::test_plan::{TestPlan, TestSkip};
use prm_core::hooks::{
    CommandResult, NO_HOOKS_RENDERED_COMMAND, OUTCOME_SKIPPED_EMPTY, OUTCOME_SKIPPED_UNSET_VAR,
};
use prm_core::{FEATURE_EVENTS, PR_EVENTS, PrRef};
use serde::Serialize;

const USAGE: &str = "Usage: pr-manager hooks test <event> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--scope global|feature|pr|all] [--execute] [--config-dir <path>] [--json]
       pr-manager hooks test schedule <name> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--execute] [--config-dir <path>] [--json]

Render (dry-run) or run an event's hooks. --pr tests a PR event with global+feature+pr scope runs (vars G+F+P in PR context); --feature tests with no PR (PR placeholders empty, vars G+F) and is required for feature events. --pr and --feature together exit 2. --scope (default all) limits to one scope. --execute runs exactly as the daemon would and logs via=hooks-test. Schedule form: 'schedule' is special-cased as the first positional before the known-event gate; it renders/runs that schedule's own command with event=schedule_due and schedule_name set. --scope is rejected with the schedule form (schedules carry their own scope). Feature per_pr schedules fan out over universe-A PRs (snapshot OPEN non-draft).
";

/// One skipped hook in the output (Go `core.HookTestSkipped`).
#[derive(Serialize)]
struct SkipJson {
    scope: String,
    event: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    notify_body: String,
    reason: String,
}

/// One run's dry-run result (Go `hooks.CommandResult` plus `timeout_seconds`).
#[derive(Serialize, Default)]
pub(crate) struct CommandJson {
    #[serde(skip_serializing_if = "String::is_empty")]
    scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    outcome: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    var: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    notify_body: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    rendered_notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    schedule: String,
    command: String,
    rendered_command: String,
    exit_code: i64,
    timed_out: bool,
    duration_ms: i64,
    stdout_tail: String,
    stderr_tail: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    error: String,
    timeout_seconds: i64,
}

#[derive(Serialize)]
struct TestData {
    event: String,
    scope: String,
    pr_url: String,
    pr_number: i64,
    repo: String,
    feature: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    feature_pr_count: Option<usize>,
    #[serde(skip_serializing_if = "Option::is_none")]
    feature_open_count: Option<usize>,
    #[serde(skip_serializing_if = "Option::is_none")]
    feature_merged_count: Option<usize>,
    skipped: Vec<SkipJson>,
    degraded: bool,
    empty_fields: Vec<String>,
    executed: bool,
    commands: Vec<CommandJson>,
}

/// The pre-rendered form of one run, before any output is built (Go `hookTestPreRender`).
pub(crate) struct PreRender {
    rendered: String,
    rendered_title: String,
    unset_var: String,
    empty_body: bool,
}

/// Renders one run's text. An unset var is a skip, not an error; any other failure is returned.
pub(crate) fn pre_render(run: &ResolvedRun) -> Result<PreRender, String> {
    let unset = |var: String| PreRender {
        rendered: String::new(),
        rendered_title: String::new(),
        unset_var: var,
        empty_body: false,
    };
    match &run.body {
        Body::Notify { title, body } => {
            match render_plain_pair(title, body, &run.context, &run.vars) {
                Ok((rt, rb)) => Ok(PreRender {
                    empty_body: rb.trim().is_empty(),
                    rendered: rb,
                    rendered_title: rt,
                    unset_var: String::new(),
                }),
                Err(RenderError::UnsetVar { var, .. }) => Ok(unset(var)),
                Err(e) => Err(e.to_string()),
            }
        }
        Body::Command(cmd) => match render(cmd, &run.context, &run.vars) {
            Ok(rendered) => Ok(PreRender {
                rendered,
                rendered_title: String::new(),
                unset_var: String::new(),
                empty_body: false,
            }),
            Err(RenderError::UnsetVar { var, .. }) => Ok(unset(var)),
            Err(e) => Err(e.to_string()),
        },
    }
}

/// The dry-run result of one pre-rendered run (Go `hookTestCommandResult`).
pub(crate) fn command_result(run: &ResolvedRun, pre: &PreRender) -> CommandJson {
    let mut cr = CommandJson {
        scope: run.scope.into(),
        feature: run.feature.clone(),
        exit_code: -1,
        timeout_seconds: run.timeout_seconds,
        rendered_command: pre.rendered.clone(),
        ..CommandJson::default()
    };
    match &run.body {
        Body::Notify { title, body } => {
            cr.kind = "notify".into();
            cr.notify_title = title.clone();
            cr.notify_body = body.clone();
            if !pre.unset_var.is_empty() {
                cr.outcome = OUTCOME_SKIPPED_UNSET_VAR.into();
                cr.var = pre.unset_var.clone();
                cr.rendered_command.clear();
            } else if pre.empty_body {
                cr.outcome = OUTCOME_SKIPPED_EMPTY.into();
                cr.rendered_command.clear();
                if !pre.rendered_title.trim().is_empty() {
                    cr.rendered_notify_title = pre.rendered_title.clone();
                }
            } else {
                cr.rendered_notify_title = effective_notify_title(&pre.rendered_title);
            }
        }
        Body::Command(cmd) => {
            cr.command = cmd.clone();
            if !pre.unset_var.is_empty() {
                cr.outcome = OUTCOME_SKIPPED_UNSET_VAR.into();
                cr.var = pre.unset_var.clone();
            }
        }
    }
    cr
}

fn skip_json(s: &TestSkip) -> SkipJson {
    let mut out = SkipJson {
        scope: s.scope.into(),
        event: s.event.clone(),
        command: String::new(),
        kind: String::new(),
        notify_title: String::new(),
        notify_body: String::new(),
        reason: s.reason.clone(),
    };
    match &s.body {
        Body::Notify { title, body } => {
            out.kind = "notify".into();
            out.notify_title = title.clone();
            out.notify_body = body.clone();
        }
        Body::Command(cmd) => out.command = cmd.clone(),
    }
    out
}

/// `hooks test [schedule] ...`. `args` starts after `hooks test`.
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[
            ("pr", false),
            ("repo", false),
            ("feature", false),
            ("scope", false),
        ],
        bools: &["execute"],
    };
    let p: Parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager hooks test: {e}"),
                "Run 'pr-manager hooks test --help' for usage",
            );
        }
    };
    if p.positional.first().map(String::as_str) == Some("schedule") {
        return crate::hooks_test_schedule::run(ctx, &p);
    }
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager hooks test: exactly one <event> is required".into(),
            "Run 'pr-manager hooks test --help' for usage",
        );
    }
    let event = p.positional[0].clone();
    let known = PR_EVENTS.contains(&event.as_str()) || FEATURE_EVENTS.contains(&event.as_str());
    if !known {
        let names: Vec<&str> = PR_EVENTS
            .iter()
            .chain(FEATURE_EVENTS.iter())
            .copied()
            .collect();
        return ctx.fail(
            "unknown_event",
            format!(
                "unknown hook event {event:?}; known events: {}",
                names.join(", ")
            ),
            "Pass a SPEC section 7.2 PR event or feature event name",
            2,
        );
    }
    let pr_ref = p.single("pr").to_string();
    let feature = p.single("feature").to_string();
    if p.values.contains_key("pr") && pr_ref.is_empty() {
        return ctx.usage(
            "pr-manager hooks test: --pr <PRREF> is required".into(),
            "Run 'pr-manager hooks test --help' for usage",
        );
    }
    if !pr_ref.is_empty() && !feature.is_empty() {
        return ctx.usage(
            "pr-manager hooks test: --pr and --feature are mutually exclusive".into(),
            "Pass exactly one of --pr or --feature",
        );
    }
    let scope = match p.single("scope") {
        "" => "all".to_string(),
        s => s.to_string(),
    };
    if !matches!(scope.as_str(), "global" | "feature" | "pr" | "all") {
        return ctx.usage(
            format!(
                "pr-manager hooks test: invalid --scope {scope:?} (want global, feature, pr or all)"
            ),
            "Run 'pr-manager hooks test --help' for usage",
        );
    }
    if FEATURE_EVENTS.contains(&event.as_str()) && feature.is_empty() {
        return ctx.usage(
            format!("pr-manager hooks test: feature event {event:?} needs --feature <name> (PR placeholders render empty)"),
            "Pass --feature <name> without --pr",
        );
    }
    if pr_ref.is_empty() && feature.is_empty() {
        return ctx.usage(
            "pr-manager hooks test: --pr <PRREF> or --feature <name> is required".into(),
            "Run 'pr-manager hooks test --help' for usage",
        );
    }
    if !feature.is_empty() && scope == "pr" {
        return ctx.fail(
            "invalid_scope",
            "--scope pr does not apply with --feature (a feature test has no PR scope)".into(),
            "Pass --scope global, --scope feature or --scope all with --feature",
            2,
        );
    }

    let svc = ctx.service();
    let (plan, feature_form): (TestPlan, bool) = if !feature.is_empty() {
        match svc.hook_test_plan_feature(&feature, &event, &scope) {
            Ok(plan) => (plan, true),
            Err(e) => return ctx.fail_core(&e),
        }
    } else {
        let resolved = match svc.resolve(&PrRef {
            raw: pr_ref.clone(),
            repo: p.single("repo").into(),
        }) {
            Ok(entry) => entry,
            Err(e) => return ctx.fail_core(&e),
        };
        match svc.hook_test_plan_pr(&resolved.url, &event, &scope) {
            Ok(plan) => (plan, false),
            Err(e) => return ctx.fail_core(&e),
        }
    };

    let mut pres = Vec::with_capacity(plan.runs.len());
    for run in &plan.runs {
        match pre_render(run) {
            Ok(pre) => pres.push(pre),
            Err(msg) => {
                return ctx.fail(
                    "hook_render_failed",
                    msg,
                    "Fix the command (bare placeholders only) and re-run",
                    2,
                );
            }
        }
    }
    let mut commands: Vec<CommandJson> = plan
        .runs
        .iter()
        .zip(&pres)
        .map(|(run, pre)| command_result(run, pre))
        .collect();
    let execute = p.flag("execute");
    let mut exec_failed = false;
    if execute {
        let exe = svc.execute_test_runs(&plan.context, &plan.runs, "");
        if plan.runs.is_empty() {
            exec_failed = !exe.error.is_empty();
        }
        for (i, res) in exe.commands.iter().enumerate() {
            let timeout = commands[i].timeout_seconds;
            commands[i] = executed_json(res, &plan.runs[i], timeout);
            exec_failed |= !res.error.is_empty();
        }
    }
    let counts_shown = feature_form || !plan.feature_counts_degraded;
    let ctx_out: &Context = &plan.context;
    let data = TestData {
        event: event.clone(),
        scope: scope.clone(),
        pr_url: ctx_out.pr_url.clone(),
        pr_number: ctx_out.pr_number,
        repo: ctx_out.repo.clone(),
        feature: ctx_out.feature.clone(),
        feature_pr_count: counts_shown.then_some(plan.feature_pr_count),
        feature_open_count: counts_shown.then_some(plan.feature_open_count),
        feature_merged_count: counts_shown.then_some(plan.feature_merged_count),
        skipped: plan.skipped.iter().map(skip_json).collect(),
        degraded: plan.degraded,
        empty_fields: plan.empty_fields.clone(),
        executed: execute,
        commands,
    };
    if ctx.json() {
        ctx.success(&data, &[], &[]);
    } else {
        print_text(&data);
    }
    // Exit 2 only when execution failed (a spawn or log error); a hook that exits non-zero is data.
    if exec_failed { 2 } else { 0 }
}

/// One executed run's JSON (Go `hooksTestCommand` after `--execute`): the runner's
/// result, with the run's scope filled in when the runner left it empty.
pub(crate) fn executed_json(
    res: &CommandResult,
    run: &ResolvedRun,
    timeout_seconds: i64,
) -> CommandJson {
    CommandJson {
        scope: run.scope.into(),
        feature: run.feature.clone(),
        schedule: String::new(),
        outcome: res.outcome.clone(),
        var: res.var.clone(),
        kind: res.kind.clone(),
        notify_title: res.notify_title.clone(),
        notify_body: res.notify_body.clone(),
        rendered_notify_title: res.rendered_notify_title.clone(),
        command: res.command.clone(),
        rendered_command: res.rendered_command.clone(),
        exit_code: res.exit_code,
        timed_out: res.timed_out,
        duration_ms: res.duration_ms,
        stdout_tail: res.stdout_tail.clone(),
        stderr_tail: res.stderr_tail.clone(),
        error: res.error.clone(),
        timeout_seconds,
    }
}

/// Executed-run text lines (Go `printHooksTestText`, execute branch).
fn print_executed(cmd: &CommandJson, n: usize) {
    let mut status = format!(
        "exit={} duration={}ms timeout={}s",
        cmd.exit_code, cmd.duration_ms, cmd.timeout_seconds
    );
    if cmd.timed_out {
        status.push_str(" timed_out=true");
    }
    let mut display = cmd.rendered_command.clone();
    if cmd.kind == "notify" {
        match cmd.outcome.as_str() {
            OUTCOME_SKIPPED_UNSET_VAR => {
                display = format!(
                    "{} (skipped_unset_var: {})",
                    notify_raw_line(&cmd.notify_title, &cmd.notify_body),
                    cmd.var
                );
                status.push_str(&format!(" unset_var={}", cmd.var));
            }
            OUTCOME_SKIPPED_EMPTY => {
                display = format!(
                    "{} (skipped_empty)",
                    notify_raw_line(&cmd.notify_title, &cmd.notify_body)
                );
            }
            _ => {
                display = format!(
                    "notify: {} — {}",
                    cmd.rendered_notify_title, cmd.rendered_command
                );
            }
        }
    } else if cmd.outcome == OUTCOME_SKIPPED_UNSET_VAR {
        display = cmd.command.clone();
        status.push_str(&format!(" unset_var={}", cmd.var));
    }
    println!("{n}. {display} [{status}]");
    if !cmd.stdout_tail.is_empty() {
        println!("   stdout: {}", cmd.stdout_tail.replace('\n', "\n   "));
    }
    if !cmd.stderr_tail.is_empty() {
        println!("   stderr: {}", cmd.stderr_tail.replace('\n', "\n   "));
    }
    if !cmd.error.is_empty() {
        println!("   error: {}", cmd.error);
    }
}

/// Dry-run text output (Go `printHooksTestText` with execute=false).
fn print_text(data: &TestData) {
    println!("event: {}", data.event);
    if !data.pr_url.is_empty() {
        println!(
            "pr: #{} {} ({}, feature {:?})",
            data.pr_number, data.pr_url, data.repo, data.feature
        );
    } else {
        println!(
            "feature: {:?} (prs={} open={} merged={})",
            data.feature,
            data.feature_pr_count.unwrap_or(0),
            data.feature_open_count.unwrap_or(0),
            data.feature_merged_count.unwrap_or(0)
        );
    }
    if data.scope != "all" {
        println!("scope: {}", data.scope);
    }
    if data.degraded {
        if !data.pr_url.is_empty() {
            println!(
                "degraded: no snapshot (PR never polled); empty GitHub fields: {}",
                data.empty_fields.join(", ")
            );
        } else {
            println!("degraded: some PRs never polled (counts from state may be incomplete)");
        }
    }
    if data.executed {
        println!("mode: execute (running as the daemon would, via=hooks-test)");
    } else {
        println!("mode: dry-run (nothing executed; pass --execute to run)");
    }
    if !data.skipped.is_empty() {
        println!("skipped: {}", data.skipped.len());
        for sk in &data.skipped {
            let display = if sk.kind == "notify" {
                notify_raw_line(&sk.notify_title, &sk.notify_body)
            } else {
                sk.command.clone()
            };
            println!("  - [{}] {display} ({})", sk.scope, sk.reason);
        }
    }
    if data.commands.is_empty() {
        println!("commands: (none configured for this event)");
        if data.executed {
            println!("logged: {NO_HOOKS_RENDERED_COMMAND}");
        }
        return;
    }
    for (i, cmd) in data.commands.iter().enumerate() {
        print_command(i + 1, cmd, data.executed);
    }
}

/// Sets the schedule name on one run's result (Go `hookTestCommandResult` with a schedule).
pub(crate) fn set_schedule(cmd: &mut CommandJson, name: &str) {
    cmd.schedule = name.into();
}

/// One run's text line(s) (Go `printHooksTestText` loop body).
pub(crate) fn print_command(n: usize, cmd: &CommandJson, executed: bool) {
    if executed {
        print_executed(cmd, n);
        return;
    }
    if cmd.kind == "notify" {
        match cmd.outcome.as_str() {
            OUTCOME_SKIPPED_UNSET_VAR => println!(
                "{n}. {} (skipped_unset_var: {})",
                notify_raw_line(&cmd.notify_title, &cmd.notify_body),
                cmd.var
            ),
            OUTCOME_SKIPPED_EMPTY => println!(
                "{n}. {} (skipped_empty)",
                notify_raw_line(&cmd.notify_title, &cmd.notify_body)
            ),
            _ => println!(
                "{n}. notify: {} — {}",
                cmd.rendered_notify_title, cmd.rendered_command
            ),
        }
        return;
    }
    if cmd.outcome == OUTCOME_SKIPPED_UNSET_VAR {
        println!("{n}. {} (unset var: {} — would skip)", cmd.command, cmd.var);
        return;
    }
    println!("{n}. {}", cmd.rendered_command);
}
