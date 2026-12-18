//! `hooks test schedule <name>`: dry-run or `--execute` of one schedule's actions
//! (Go `hooks_cmd.go` cmdHooksTestSchedule and printHooksTestScheduleText).

use crate::cli::Ctx;
use crate::flags::Parsed;
use crate::hooks_test::{
    CommandJson, command_result, executed_json, pre_render, print_command, set_schedule,
};
use prm_core::PrRef;
use prm_core::hooks::test_plan::TestPlan;
use serde::Serialize;

const USAGE_HINT: &str = "Run 'pr-manager hooks test --help' for usage";

/// One run's result plus the PR it ran for (Go `hooksTestScheduleCommand`).
#[derive(Serialize)]
struct ScheduleCommandJson {
    #[serde(flatten)]
    cmd: CommandJson,
    pr_url: String,
}

/// The schedule form's JSON body (Go `hooksTestScheduleData`).
#[derive(Serialize)]
struct ScheduleData {
    schedule: String,
    event: &'static str,
    scope: &'static str,
    pr_url: String,
    #[serde(skip_serializing_if = "is_zero")]
    pr_number: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    repo: String,
    feature: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    feature_pr_count: Option<usize>,
    #[serde(skip_serializing_if = "Option::is_none")]
    feature_open_count: Option<usize>,
    #[serde(skip_serializing_if = "Option::is_none")]
    feature_merged_count: Option<usize>,
    degraded: bool,
    empty_fields: Vec<String>,
    executed: bool,
    commands: Vec<ScheduleCommandJson>,
}

fn is_zero(n: &i64) -> bool {
    *n == 0
}

/// Runs the schedule form. `p.positional` holds `schedule` and the name.
pub fn run(ctx: &Ctx, p: &Parsed) -> i32 {
    if p.positional.len() != 2 {
        return ctx.usage(
            "pr-manager hooks test schedule: exactly one <schedule name> is required".into(),
            USAGE_HINT,
        );
    }
    let name = p.positional[1].clone();
    if p.values.contains_key("scope") {
        return ctx.usage(
            "pr-manager hooks test schedule: --scope does not apply with the schedule form (schedules carry their own scope)".into(),
            "Drop --scope",
        );
    }
    let pr_ref = p.single("pr").to_string();
    let feature = p.single("feature").to_string();
    if p.values.contains_key("pr") && pr_ref.is_empty() {
        return ctx.usage(
            "pr-manager hooks test schedule: --pr <PRREF> is required".into(),
            USAGE_HINT,
        );
    }
    if !pr_ref.is_empty() && !feature.is_empty() {
        return ctx.usage(
            "pr-manager hooks test schedule: --pr and --feature are mutually exclusive".into(),
            "Pass exactly one of --pr or --feature",
        );
    }
    if pr_ref.is_empty() && feature.is_empty() {
        return ctx.usage(
            "pr-manager hooks test schedule: --pr <PRREF> or --feature <name> is required".into(),
            USAGE_HINT,
        );
    }

    let svc = ctx.service();
    let plan: TestPlan = if !feature.is_empty() {
        match svc.hook_test_plan_schedule_feature(&feature, &name) {
            Ok(plan) => plan,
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
        match svc.hook_test_plan_schedule_pr(&resolved.url, &name) {
            Ok(plan) => plan,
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
        .map(|(run, pre)| {
            let mut cmd = command_result(run, pre);
            set_schedule(&mut cmd, &name);
            cmd
        })
        .collect();

    // Go runs nothing when the schedule has no actions, so no empty-run log line is written.
    let execute = p.flag("execute");
    let mut exec_failed = false;
    if execute && !plan.runs.is_empty() {
        let exe = svc.execute_test_runs(&plan.context, &plan.runs, &name);
        for (i, res) in exe.commands.iter().enumerate() {
            let run = &plan.runs[i];
            commands[i] = executed_json(res, run, run.timeout_seconds);
            set_schedule(&mut commands[i], &name);
            exec_failed |= !res.error.is_empty();
        }
    }

    let counts_shown = !feature.is_empty() || !plan.feature_counts_degraded;
    let context = &plan.context;
    let data = ScheduleData {
        schedule: name.clone(),
        event: "schedule_due",
        scope: if feature.is_empty() { "pr" } else { "feature" },
        pr_url: context.pr_url.clone(),
        pr_number: context.pr_number,
        repo: context.repo.clone(),
        feature: context.feature.clone(),
        feature_pr_count: counts_shown.then_some(plan.feature_pr_count),
        feature_open_count: counts_shown.then_some(plan.feature_open_count),
        feature_merged_count: counts_shown.then_some(plan.feature_merged_count),
        degraded: plan.degraded,
        empty_fields: plan.empty_fields.clone(),
        executed: execute,
        commands: commands
            .into_iter()
            .zip(&plan.runs)
            .map(|(cmd, run)| ScheduleCommandJson {
                cmd,
                pr_url: run.context.pr_url.clone(),
            })
            .collect(),
    };
    if ctx.json() {
        ctx.success(&data, &[], &[]);
    } else {
        print_text(&data);
    }
    // Exit 2 only when execution failed; a hook that exits non-zero is data.
    if exec_failed { 2 } else { 0 }
}

/// Text output (Go `printHooksTestScheduleText`).
fn print_text(data: &ScheduleData) {
    println!("schedule: {}", data.schedule);
    println!("event: {}", data.event);
    println!("scope: {}", data.scope);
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
    if data.commands.is_empty() {
        println!("commands: (none — no runs resolved)");
        return;
    }
    for (i, cmd) in data.commands.iter().enumerate() {
        if !cmd.pr_url.is_empty() && data.commands.len() > 1 {
            println!("pr: {}", cmd.pr_url);
        }
        print_command(i + 1, &cmd.cmd, data.executed);
    }
}
