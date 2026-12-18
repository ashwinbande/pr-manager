//! `prm pr ...` (Go: `pr_cmd.go`, `pr_read_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::pr_github;
use crate::pr_track;
use crate::scoped::{self, Owner};
use prm_core::{ListFilter, PrRef};

const LIST_STATUSES: [&str; 13] = [
    "merged",
    "closed",
    "draft",
    "conflict",
    "ci_failed",
    "changes_requested",
    "ci_pending",
    "ready_to_merge",
    "approved",
    "awaiting_review",
    "pending_team_ask",
    "self_review",
    "unknown",
];

const STALE_HINT: &str = "daemon state is stale; run 'pr-manager daemon status' (and 'pr-manager doctor' if needed) — do not present this data as current";

pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager pr: missing subcommand".into(),
            "Run 'pr-manager pr --help' for usage",
        );
    };
    let rest = &args[1..];
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{}", crate::group_help::PR_USAGE);
            0
        }
        "list" => list(ctx, rest),
        "show" => show(ctx, rest),
        "add" => pr_track::add(ctx, rest),
        "untrack" => pr_track::untrack(ctx, rest),
        "move-feature" => pr_track::move_feature(ctx, rest),
        "stack" => pr_track::stack(ctx, rest),
        "mark" => pr_track::mark(ctx, rest),
        "snooze" => pr_track::snooze(ctx, rest),
        "unsnooze" => pr_track::unsnooze(ctx, rest),
        "apply-defaults" => pr_track::apply_defaults(ctx, rest),
        other => scoped::run(ctx, Owner::Pr, other, rest)
            .or_else(|| pr_github::run(ctx, other, rest))
            .unwrap_or_else(|| {
                ctx.usage(
                    format!("pr-manager pr: unknown subcommand {other:?}"),
                    "Run 'pr-manager pr --help' for usage",
                )
            }),
    }
}

/// Exit 5 with a stale-state envelope on stderr (Go `printStaleHint`).
pub fn stale_exit(ctx: &Ctx) -> i32 {
    if ctx.json() {
        return ctx.fail("stale_state", "daemon state is stale".into(), STALE_HINT, 5);
    }
    eprintln!("hint: {STALE_HINT}");
    5
}

fn list(ctx: &Ctx, args: &[String]) -> i32 {
    let spec = Spec {
        values: &[("feature", false), ("repo", false), ("status", false)],
        bools: &["open-only", "require-fresh"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr list: {e}"),
                "Run 'pr-manager pr list --help' for usage",
            );
        }
    };
    if let Some(extra) = parsed.positional.first() {
        return ctx.usage(
            format!("pr-manager pr list: unexpected argument {extra:?}"),
            "Run 'pr-manager pr list --help' for usage",
        );
    }
    let status = parsed.single("status").trim().to_lowercase();
    if !status.is_empty() && !LIST_STATUSES.contains(&status.as_str()) {
        return ctx.fail(
            "invalid_status",
            format!(
                "unknown derived status {:?}; valid statuses: {}",
                parsed.single("status"),
                LIST_STATUSES.join(", ")
            ),
            "Pass a SPEC section 7.1 status (or \"unknown\" for never-polled PRs) to --status",
            2,
        );
    }
    let repo = parsed.single("repo").trim().to_string();
    if !repo.is_empty() && !prm_core::valid_repo_name(&repo) {
        return ctx.usage(
            format!(
                "invalid --repo {:?}: want <owner>/<repo>",
                parsed.single("repo")
            ),
            "",
        );
    }
    let feature = parsed.single("feature").trim().to_string();
    let svc = ctx.service();
    if !feature.is_empty()
        && let Err(e) = svc.show_feature(&feature)
    {
        return ctx.fail_core(&e);
    }
    let filter = ListFilter {
        feature,
        repo,
        status,
        open_only: parsed.flag("open-only"),
        hide_review: false,
    };
    let view = match prm_core::load_filtered(&ctx.dir, chrono::Utc::now(), &filter) {
        Ok(v) => v,
        Err(e) => return ctx.fail_message(&e.to_string()),
    };
    let lines = list_text(&view);
    let code = ctx.success(&view, &[], &lines);
    if parsed.flag("require-fresh") && view.freshness.stale {
        return stale_exit(ctx);
    }
    code
}

fn list_text(view: &prm_core::ListView) -> Vec<String> {
    let mut lines = Vec::new();
    for f in &view.features {
        lines.push(format!("{} ({} PRs)", f.name, f.pr_count));
        for r in &f.repos {
            for p in &r.prs {
                lines.push(format!("  {}#{} {} {}", p.repo, p.number, p.status, p.url));
            }
        }
    }
    lines
}

fn show(ctx: &Ctx, args: &[String]) -> i32 {
    let spec = Spec {
        values: &[("repo", false)],
        bools: &["require-fresh"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr show: {e}"),
                "Run 'pr-manager pr show --help' for usage",
            );
        }
    };
    if parsed.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr show: exactly one PRREF is required".into(),
            "Run 'pr-manager pr show --help' for usage",
        );
    }
    let svc = ctx.service();
    let r = PrRef {
        raw: parsed.positional[0].clone(),
        repo: parsed.single("repo").to_string(),
    };
    let entry = match svc.resolve(&r) {
        Ok(e) => e,
        Err(e) => return ctx.fail_core(&e),
    };
    let view = match prm_core::show(&ctx.dir, &entry.url, chrono::Utc::now()) {
        Ok(v) => v,
        Err(e) => return ctx.fail_message(&e.to_string()),
    };
    let lines = vec![format!("{} {} {}", view.url, view.status, view.title)];
    let code = ctx.success(&view, &[], &lines);
    if parsed.flag("require-fresh") && view.freshness.stale {
        return stale_exit(ctx);
    }
    code
}
