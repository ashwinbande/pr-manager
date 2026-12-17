//! `prm feature ...` (Go: `feature_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::hooks_flags as hf;
use crate::pr_track;
use crate::scoped::{self, Owner};
use prm_core::{AddOptions, CreateOptions, FeatureInfo, Freshness};
use serde::Serialize;

pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager feature: missing subcommand".into(),
            "Run 'pr-manager feature --help' for usage",
        );
    };
    let rest = &args[1..];
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{}", crate::group_help::FEATURE_USAGE);
            0
        }
        "list" => list(ctx, rest),
        "show" => show(ctx, rest),
        "create" => create(ctx, rest),
        "archive" => archive(ctx, rest),
        "unarchive" => unarchive(ctx, rest),
        "set-on-merged" => set_on_merged(ctx, rest),
        "apply-defaults" => apply_defaults(ctx, rest),
        other => scoped::run(ctx, Owner::Feature, other, rest).unwrap_or_else(|| {
            ctx.usage(
                format!("pr-manager feature: unknown subcommand {other:?}"),
                "Run 'pr-manager feature --help' for usage",
            )
        }),
    }
}

#[derive(Serialize)]
struct FeatureListData {
    features: Vec<FeatureInfo>,
    freshness: Freshness,
}

/// `feature show` data: the feature object with `freshness` at its end.
#[derive(Serialize)]
struct FeatureShowData<'a> {
    #[serde(flatten)]
    feature: &'a FeatureInfo,
    freshness: Freshness,
}

fn list(ctx: &Ctx, args: &[String]) -> i32 {
    let spec = Spec {
        values: &[],
        bools: &["archived"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature list: {e}"),
                "Run 'pr-manager feature list --help' for usage",
            );
        }
    };
    if let Some(extra) = parsed.positional.first() {
        return ctx.usage(
            format!("pr-manager feature list: unexpected argument {extra:?}"),
            "Run 'pr-manager feature list --help' for usage",
        );
    }
    let svc = ctx.service();
    let features = match svc.list_features(parsed.flag("archived")) {
        Ok(f) => f,
        Err(e) => return ctx.fail_core(&e),
    };
    let freshness = match prm_core::freshness_at(&ctx.dir, chrono::Utc::now()) {
        Ok(f) => f,
        Err(e) => return ctx.fail_message(&e.to_string()),
    };
    let lines: Vec<String> = features
        .iter()
        .map(|f| {
            format!(
                "{}{} ({} PRs)",
                f.name,
                if f.archived { " (archived)" } else { "" },
                f.pr_count
            )
        })
        .collect();
    let data = FeatureListData {
        features,
        freshness,
    };
    ctx.success(&data, &[], &lines)
}

fn show(ctx: &Ctx, args: &[String]) -> i32 {
    let parsed = match flags::parse(
        args,
        &Spec {
            values: &[],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature show: {e}"),
                "Run 'pr-manager feature show --help' for usage",
            );
        }
    };
    if parsed.positional.len() != 1 {
        return ctx.usage(
            "pr-manager feature show: exactly one feature name is required".into(),
            "Run 'pr-manager feature show --help' for usage",
        );
    }
    let svc = ctx.service();
    let feature = match svc.show_feature(&parsed.positional[0]) {
        Ok(f) => f,
        Err(e) => return ctx.fail_core(&e),
    };
    let freshness = match prm_core::freshness_at(&ctx.dir, chrono::Utc::now()) {
        Ok(f) => f,
        Err(e) => return ctx.fail_message(&e.to_string()),
    };
    let data = FeatureShowData {
        feature: &feature,
        freshness,
    };
    ctx.success(
        &data,
        &[],
        &[format!("{} ({} PRs)", feature.name, feature.pr_count)],
    )
}

const CREATE_VALUES: &[(&str, bool)] = &[
    ("add", true),
    ("stack", false),
    ("hook", false),
    ("schedule", false),
    ("snooze", false),
    ("snooze-until", false),
    ("on-merged", false),
    ("icon", false),
    ("color", false),
];

fn create(ctx: &Ctx, args: &[String]) -> i32 {
    let (rest, assignments) = match pr_track::split_vars_pub(ctx, "feature create", args) {
        Ok(v) => v,
        Err(code) => return code,
    };
    let spec = Spec {
        values: CREATE_VALUES,
        bools: &["self-reviewed", "skip-global-defaults"],
    };
    let p = match flags::parse(&rest, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature create: {e}"),
                &hf::help_hint("feature create"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager feature create: exactly one feature name is required (quote names with spaces)".into(),
            &hf::help_hint("feature create"),
        );
    }
    let stack = match pr_track::stack_flag(
        ctx,
        &p,
        "feature create",
        "Use --stack 0 for independent, a positive 1-based position (single --add), or omit --stack",
    ) {
        Ok(s) => s,
        Err(code) => return code,
    };
    let hooks = match hf::hook_specs(&p, "feature create") {
        Ok(h) => h,
        Err(e) => return ctx.fail("usage_error", e.0, &e.1, 2),
    };
    let schedules = match hf::schedule_specs(&p, "feature create") {
        Ok(s) => s,
        Err(e) => return ctx.fail("usage_error", e.0, &e.1, 2),
    };
    let (snooze_for, snooze_until) = match pr_track::snooze_flags(ctx, &p, "feature create") {
        Ok(v) => v,
        Err(code) => return code,
    };
    let strict = p.has("hook") || p.has("schedule");
    let opts = CreateOptions {
        add: AddOptions {
            vars: assignments,
            stack,
            hooks: hooks.unwrap_or_default(),
            schedules: schedules.unwrap_or_default(),
            self_reviewed: p.flag("self-reviewed"),
            snooze_for,
            snooze_until,
            strict_add: strict,
            with_defaults: !p.flag("skip-global-defaults"),
            ..Default::default()
        },
        on_merged: p.single("on-merged").to_string(),
        icon: p.single("icon").to_string(),
        color: p.single("color").to_string(),
    };
    let svc = ctx.service();
    let urls = p.values.get("add").cloned().unwrap_or_default();
    match svc.create_feature(&p.positional[0], &urls, opts) {
        Ok(r) => {
            let name = &r.feature.name;
            let lines = vec![if r.noop {
                format!("Feature {name:?} already exists (no change)")
            } else {
                format!("Created feature {name:?}")
            }];
            ctx.success(&r, &r.warnings, &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn archive(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature archive: {e}"),
                &hf::help_hint("feature archive"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager feature archive: exactly one feature name is required".into(),
            &hf::help_hint("feature archive"),
        );
    }
    let name = &p.positional[0];
    let svc = ctx.service();
    // Peek first: archiving an archived feature is a no-op with no prompt.
    let peek = match svc.show_feature(name) {
        Ok(f) => f,
        Err(e) => return ctx.fail_core(&e),
    };
    let confirmed = if peek.archived {
        ctx.globals.yes
    } else {
        ctx.confirm(&format!("Archive feature {name:?}?"))
    };
    match svc.archive_feature(name, confirmed) {
        Ok(r) => {
            let line = if r.noop {
                format!("Feature {name:?} is already archived (no change)")
            } else {
                format!("Archived feature {name:?}")
            };
            ctx.success(&r, &r.warnings, &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn unarchive(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature unarchive: {e}"),
                &hf::help_hint("feature unarchive"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager feature unarchive: exactly one feature name is required".into(),
            &hf::help_hint("feature unarchive"),
        );
    }
    let name = &p.positional[0];
    let svc = ctx.service();
    match svc.unarchive_feature(name) {
        Ok(r) => {
            let line = if r.noop {
                format!("Feature {name:?} is not archived (no change)")
            } else {
                format!("Unarchived feature {name:?}")
            };
            ctx.success(&r, &r.warnings, &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn set_on_merged(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature set-on-merged: {e}"),
                &hf::help_hint("feature set-on-merged"),
            );
        }
    };
    if p.positional.len() != 2 {
        return ctx.usage(
            "pr-manager feature set-on-merged: exactly a feature name and keep|remove are required"
                .into(),
            &hf::help_hint("feature set-on-merged"),
        );
    }
    let (name, value) = (&p.positional[0], &p.positional[1]);
    let svc = ctx.service();
    match svc.set_on_merged(name, value) {
        Ok(r) => {
            let line = if r.noop {
                format!("Feature {name:?} already on_merged={value} (no change)")
            } else {
                format!("Feature {name:?} on_merged={value}")
            };
            ctx.success(&r, &r.warnings, &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn apply_defaults(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager feature apply-defaults: {e}"),
                &hf::help_hint("feature apply-defaults"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager feature apply-defaults: exactly one feature name is required".into(),
            &hf::help_hint("feature apply-defaults"),
        );
    }
    pr_track::apply_defaults_feature(ctx, &p.positional[0])
}
