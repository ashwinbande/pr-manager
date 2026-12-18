//! `prm pr` tracking writes: add, untrack, move-feature, stack, mark, snooze,
//! unsnooze, apply-defaults (Go: `pr_cmd.go`, `apply_defaults_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Parsed, Spec};
use crate::hooks_flags as hf;
use prm_core::{AddOptions, PrRef, Scope, VarAssignment, WriteError};
use std::collections::HashSet;

/// `--var`/`--as-list` pairs into assignments (Go `ParseVarAssignments`).
pub fn var_assignments(inputs: &[(String, bool)]) -> Result<Vec<VarAssignment>, WriteError> {
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for (raw, as_list) in inputs {
        let Some((key, value)) = raw.split_once('=') else {
            return Err(WriteError {
                code: "invalid_var".into(),
                message: format!("var {raw:?} is not in k=v form"),
                hint: "Pass --var k=v (or --as-list k=a,b)".into(),
                exit_code: 2,
            });
        };
        if !seen.insert(key.to_string()) {
            return Err(WriteError {
                code: "invalid_var".into(),
                message: format!("var {key:?} given more than once"),
                hint: "Pass each var key once per invocation".into(),
                exit_code: 2,
            });
        }
        out.push(VarAssignment::new(key, value, *as_list)?);
    }
    Ok(out)
}

/// Splits `--var`/`--as-list` out of `args`, then parses them. Returns the rest.
pub fn split_vars_pub(
    ctx: &Ctx,
    cmd: &str,
    args: &[String],
) -> Result<(Vec<String>, Vec<VarAssignment>), i32> {
    split_vars(ctx, cmd, args)
}

fn split_vars(
    ctx: &Ctx,
    cmd: &str,
    args: &[String],
) -> Result<(Vec<String>, Vec<VarAssignment>), i32> {
    let (rest, inputs) = flags::extract_var_flags(args)
        .map_err(|e| ctx.usage(format!("pr-manager {cmd}: {e}"), &hf::help_hint(cmd)))?;
    match var_assignments(&inputs) {
        Ok(a) => Ok((rest, a)),
        Err(e) => Err(ctx.fail_core(&e)),
    }
}

/// `--snooze` / `--snooze-until` (Go `snoozeFlagsFromValues`). Presence-keyed.
pub fn snooze_flags(
    ctx: &Ctx,
    p: &Parsed,
    cmd: &str,
) -> Result<
    (
        Option<chrono::Duration>,
        Option<chrono::DateTime<chrono::Utc>>,
    ),
    i32,
> {
    let (has_for, has_until) = (p.has("snooze"), p.has("snooze-until"));
    if has_for && has_until {
        return Err(ctx.usage(
            format!(
                "pr-manager {cmd}: pass exactly one of --snooze <dur> or --snooze-until <RFC3339>"
            ),
            &hf::help_hint(cmd),
        ));
    }
    if has_for {
        let raw = p.single("snooze");
        return match prm_core::parse_snooze_duration(raw) {
            Ok(d) => Ok((Some(d), None)),
            Err(msg) => Err(ctx.fail(
                "invalid_duration",
                msg,
                "Use e.g. --snooze 30m, --snooze 24h, --snooze 2d, --snooze 1h30m",
                2,
            )),
        };
    }
    if has_until {
        let raw = p.single("snooze-until");
        return match chrono::DateTime::parse_from_rfc3339(raw) {
            Ok(t) => Ok((None, Some(t.with_timezone(&chrono::Utc)))),
            Err(e) => Err(ctx.fail(
                "invalid_snooze",
                format!("invalid --snooze-until {raw:?}: {e}"),
                "Use RFC3339, e.g. 2026-12-13T09:00:00Z",
                2,
            )),
        };
    }
    Ok((None, None))
}

/// `--stack`: absent or empty is "decide from base branch"; otherwise an integer.
pub fn stack_flag(ctx: &Ctx, p: &Parsed, cmd: &str, hint: &str) -> Result<Option<i64>, i32> {
    let raw = p.single("stack");
    if raw.is_empty() {
        return Ok(None);
    }
    raw.parse::<i64>().map(Some).map_err(|_| {
        ctx.usage(
            format!("pr-manager {cmd}: --stack {raw:?} is not an integer"),
            hint,
        )
    })
}

pub fn pr_ref(p: &Parsed, raw: &str) -> PrRef {
    PrRef {
        raw: raw.to_string(),
        repo: p.single("repo").to_string(),
    }
}

const ADD_VALUES: &[(&str, bool)] = &[
    ("feature", false),
    ("stack", false),
    ("hook", false),
    ("schedule", false),
    ("snooze", false),
    ("snooze-until", false),
];

pub fn add(ctx: &Ctx, args: &[String]) -> i32 {
    let (rest, assignments) = match split_vars(ctx, "pr add", args) {
        Ok(v) => v,
        Err(code) => return code,
    };
    let spec = Spec {
        values: ADD_VALUES,
        bools: &["self-reviewed", "skip-global-defaults"],
    };
    let p = match flags::parse(&rest, &spec) {
        Ok(p) => p,
        Err(e) => return ctx.usage(format!("pr-manager pr add: {e}"), &hf::help_hint("pr add")),
    };
    if p.positional.is_empty() {
        return ctx.usage(
            "pr-manager pr add: at least one PR URL is required".into(),
            &hf::help_hint("pr add"),
        );
    }
    let stack = match stack_flag(
        ctx,
        &p,
        "pr add",
        "Use --stack 0 for independent, a positive 1-based position (single URL), or omit --stack",
    ) {
        Ok(s) => s,
        Err(code) => return code,
    };
    let hooks = match hf::hook_specs(&p, "pr add") {
        Ok(h) => h,
        Err(e) => return ctx.fail("usage_error", e.0, &e.1, 2),
    };
    let schedules = match hf::schedule_specs(&p, "pr add") {
        Ok(s) => s,
        Err(e) => return ctx.fail("usage_error", e.0, &e.1, 2),
    };
    let (snooze_for, snooze_until) = match snooze_flags(ctx, &p, "pr add") {
        Ok(v) => v,
        Err(code) => return code,
    };
    let strict = p.has("hook") || p.has("schedule");
    let opts = AddOptions {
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
    };
    let svc = ctx.service();
    match svc.add_prs(p.single("feature"), &p.positional, opts) {
        Ok(r) => {
            let lines: Vec<String> = r
                .added
                .iter()
                .map(|pr| format!("Added {} to feature {:?}", pr.url, r.feature))
                .collect();
            ctx.success(&r, &r.warnings, &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn untrack(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[("repo", false)],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr untrack: {e}"),
                &hf::help_hint("pr untrack"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr untrack: exactly one PRREF is required".into(),
            &hf::help_hint("pr untrack"),
        );
    }
    let svc = ctx.service();
    let r = pr_ref(&p, &p.positional[0]);
    let peek = match svc.resolve(&r) {
        Ok(e) => e,
        Err(e) => return ctx.fail_core(&e),
    };
    let confirmed = ctx.confirm(&format!(
        "Untrack {} from feature {:?}? GitHub is not touched.",
        peek.url, peek.feature
    ));
    match svc.untrack(&r, confirmed) {
        Ok(res) => ctx.success(
            &res,
            &[],
            &[format!(
                "Untracked {} from feature {:?}",
                res.pr.url, res.pr.feature
            )],
        ),
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn move_feature(ctx: &Ctx, args: &[String]) -> i32 {
    let spec = Spec {
        values: &[("feature", false), ("repo", false)],
        bools: &[],
    };
    let p = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr move-feature: {e}"),
                &hf::help_hint("pr move-feature"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr move-feature: exactly one PRREF is required".into(),
            &hf::help_hint("pr move-feature"),
        );
    }
    let svc = ctx.service();
    match svc.move_pr(&pr_ref(&p, &p.positional[0]), p.single("feature")) {
        Ok(r) => {
            let line = if r.noop {
                format!(
                    "{} is already in feature {:?} (no change)",
                    r.pr.url, r.to_feature
                )
            } else {
                format!(
                    "Moved {} from feature {:?} to {:?} (stack {})",
                    r.pr.url, r.from_feature, r.to_feature, r.pr.stack
                )
            };
            ctx.success(&r, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn stack(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[("repo", false)],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr stack: {e}"),
                &hf::help_hint("pr stack"),
            );
        }
    };
    if p.positional.len() != 2 {
        return ctx.usage(
            "pr-manager pr stack: a PRREF and a position are required".into(),
            &hf::help_hint("pr stack"),
        );
    }
    let raw = &p.positional[1];
    let Ok(position) = raw.parse::<i64>() else {
        return ctx.usage(
            format!("pr-manager pr stack: position {raw:?} is not an integer"),
            "Positions are 1-based within the feature+repo group; 0 unstacks the PR",
        );
    };
    let svc = ctx.service();
    match svc.set_stack(&pr_ref(&p, &p.positional[0]), position) {
        Ok(r) => {
            let line = if r.noop {
                format!(
                    "{} is already at stack {} (no change)",
                    r.pr.url, r.pr.stack
                )
            } else {
                format!("Set stack of {} to {}", r.pr.url, r.pr.stack)
            };
            ctx.success(&r, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn mark(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(kind) = args.first() else {
        return ctx.usage(
            "pr-manager pr mark: missing mark name (self-reviewed, team-asked)".into(),
            "Run 'pr-manager pr mark --help' for usage",
        );
    };
    let rest = &args[1..];
    match kind.as_str() {
        "help" | "-h" | "--help" => {
            print!("{}", crate::group_help::PR_MARK_USAGE);
            0
        }
        "self-reviewed" => mark_self_reviewed(ctx, rest),
        "team-asked" => mark_team_asked(ctx, rest),
        other => ctx.usage(
            format!("pr-manager pr mark: unknown mark {other:?} (self-reviewed, team-asked)"),
            "Run 'pr-manager pr mark --help' for usage",
        ),
    }
}

fn mark_self_reviewed(ctx: &Ctx, args: &[String]) -> i32 {
    let spec = Spec {
        values: &[("repo", false)],
        bools: &["unset"],
    };
    let p = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr mark self-reviewed: {e}"),
                &hf::help_hint("pr mark self-reviewed"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr mark self-reviewed: exactly one PRREF is required".into(),
            &hf::help_hint("pr mark self-reviewed"),
        );
    }
    let unset = p.flag("unset");
    let svc = ctx.service();
    let r = pr_ref(&p, &p.positional[0]);
    let res = if unset {
        svc.unmark_self_reviewed(&r)
    } else {
        svc.mark_self_reviewed(&r)
    };
    match res {
        Ok(res) => {
            let line = match (unset, res.noop) {
                (false, false) => format!("Marked {} self-reviewed", res.pr.url),
                (true, false) => format!("Cleared self-reviewed on {}", res.pr.url),
                (true, true) => format!("{} is not marked self-reviewed (no change)", res.pr.url),
                (false, true) => format!("{} is already self-reviewed (no change)", res.pr.url),
            };
            ctx.success(&res, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn mark_team_asked(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[("repo", false)],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr mark team-asked: {e}"),
                &hf::help_hint("pr mark team-asked"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr mark team-asked: exactly one PRREF is required".into(),
            &hf::help_hint("pr mark team-asked"),
        );
    }
    let svc = ctx.service();
    match svc.mark_team_asked(&pr_ref(&p, &p.positional[0])) {
        Ok(r) => {
            let line = if r.noop {
                format!(
                    "{} was already marked team-asked within the last minute (no change)",
                    r.pr.url
                )
            } else {
                format!("Marked team asked on {}", r.pr.url)
            };
            ctx.success(&r, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn snooze(ctx: &Ctx, args: &[String]) -> i32 {
    let spec = Spec {
        values: &[("repo", false), ("for", false), ("until", false)],
        bools: &[],
    };
    let p = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr snooze: {e}"),
                &hf::help_hint("pr snooze"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr snooze: exactly one PRREF is required".into(),
            &hf::help_hint("pr snooze"),
        );
    }
    let (for_raw, until_raw) = (p.single("for"), p.single("until"));
    if for_raw.is_empty() == until_raw.is_empty() {
        return ctx.usage(
            "pr-manager pr snooze: pass exactly one of --for <dur> or --until <RFC3339>".into(),
            &hf::help_hint("pr snooze"),
        );
    }
    let svc = ctx.service();
    let r = pr_ref(&p, &p.positional[0]);
    let res = if !for_raw.is_empty() {
        let d = match prm_core::parse_snooze_duration(for_raw) {
            Ok(d) => d,
            Err(msg) => {
                return ctx.fail(
                    "invalid_duration",
                    msg,
                    "Use e.g. --for 30m, --for 24h, --for 2d, --for 1w or --for 1h30m",
                    2,
                );
            }
        };
        svc.snooze_for(&r, d)
    } else {
        let until = match chrono::DateTime::parse_from_rfc3339(until_raw) {
            Ok(t) => t.with_timezone(&chrono::Utc),
            Err(e) => {
                return ctx.fail(
                    "invalid_snooze",
                    format!("invalid --until {until_raw:?}: {e}"),
                    "Use RFC3339, e.g. 2026-12-13T09:00:00Z",
                    2,
                );
            }
        };
        svc.snooze_until(&r, until)
    };
    match res {
        Ok(res) => {
            let until = res
                .pr
                .snoozed_until
                .map(|t| {
                    t.0.with_timezone(&chrono::Utc)
                        .to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
                })
                .unwrap_or_default();
            let line = if res.noop {
                format!(
                    "{} is already snoozed until {until} (no change)",
                    res.pr.url
                )
            } else {
                format!("Snoozed {} until {until}", res.pr.url)
            };
            ctx.success(&res, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn unsnooze(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[("repo", false)],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr unsnooze: {e}"),
                &hf::help_hint("pr unsnooze"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr unsnooze: exactly one PRREF is required".into(),
            &hf::help_hint("pr unsnooze"),
        );
    }
    let svc = ctx.service();
    match svc.unsnooze(&pr_ref(&p, &p.positional[0])) {
        Ok(r) => {
            let line = if r.noop {
                format!("{} is not snoozed (no change)", r.pr.url)
            } else {
                format!("Unsnoozed {}", r.pr.url)
            };
            ctx.success(&r, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

pub fn apply_defaults(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match flags::parse(
        args,
        &Spec {
            values: &[("repo", false)],
            bools: &[],
        },
    ) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager pr apply-defaults: {e}"),
                &hf::help_hint("pr apply-defaults"),
            );
        }
    };
    if p.positional.len() != 1 {
        return ctx.usage(
            "pr-manager pr apply-defaults: exactly one PRREF is required".into(),
            &hf::help_hint("pr apply-defaults"),
        );
    }
    let svc = ctx.service();
    match svc.apply_defaults(&Scope::Pr(pr_ref(&p, &p.positional[0]))) {
        Ok(r) => {
            let mut lines = vec![];
            if r.noop {
                lines.push("defaults already applied (no change)".to_string());
            }
            ctx.success(&r, &[], &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

/// Shared with `feature apply-defaults`.
pub fn apply_defaults_feature(ctx: &Ctx, name: &str) -> i32 {
    let svc = ctx.service();
    match svc.apply_defaults(&Scope::Feature(name.to_string())) {
        Ok(r) => {
            let mut lines = vec![];
            if r.noop {
                lines.push(format!(
                    "defaults already applied to feature {name:?} (no change)"
                ));
            }
            ctx.success(&r, &[], &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn var_inputs_need_k_eq_v_and_unique_keys() {
        let bad = var_assignments(&[("nokey".into(), false)]).unwrap_err();
        assert_eq!(bad.code, "invalid_var");
        assert_eq!(bad.message, "var \"nokey\" is not in k=v form");
        let dup = var_assignments(&[("a=1".into(), false), ("a=2".into(), false)]).unwrap_err();
        assert_eq!(dup.message, "var \"a\" given more than once");
        assert_eq!(var_assignments(&[("a=1".into(), false)]).unwrap().len(), 1);
    }
}
