//! tracking.yaml checks (Go `config/validate_tracking.go`, SPEC-HOOKS-V2 section 7).
//! Hard findings go to `tracking_issues` and warnings to `tracking_warnings`,
//! so they never refuse the daemon. on_merged, icon and color are config errors.

use super::actions::{self, Ctx, Unknown};
use super::names;
use super::schema;
use super::tree::Node;
use super::vars::{self, VarEntry, go_quote};
use super::{Issue, Report};
use std::collections::HashSet;

/// Checks one parsed tracking.yaml against config.yaml's global vars.
pub fn check_file(report: &mut Report, config_root: &Node, root: &Node, path: &str) {
    report.unknown_tracking_keys = schema::unknown_keys(root, &schema::tracking());
    for uk in report.unknown_tracking_keys.clone() {
        report.tracking_issues.push(Issue::new(
            &uk.path,
            uk.line,
            format!("unknown key {}", go_quote(&uk.key)),
        ));
    }
    if let Some(msg) = super::root_mapping_error(path, root) {
        report.tracking_issues.push(Issue::new(path, 0, msg));
        return;
    }
    let global = config_global_entries(config_root);
    let Some(features) = root.field("features").filter(|n| !n.is_null()) else {
        finish(report);
        return;
    };
    if !features.is_seq() {
        terr(
            report,
            "features",
            features.line,
            "features must be a list of feature entries".into(),
        );
        finish(report);
        return;
    }
    for (fi, feat) in features.items().iter().enumerate() {
        let feat_path = format!("features[{fi}]");
        if !feat.is_map() {
            terr(
                report,
                &feat_path,
                feat.line,
                "feature entry must be a mapping".into(),
            );
            continue;
        }
        check_duplicate_blocks(report, feat, &feat_path);
        check_on_merged(report, feat, &feat_path);
        check_icon_color(report, feat, &feat_path);
        let feature_vars = tracking_vars(report, feat, &format!("{feat_path}.vars"));
        let gf = vars::merge(&[&global, &feature_vars]);
        check_effective(report, &gf, &format!("{feat_path}.vars"));
        let prs = collect_prs(report, feat, &feat_path);
        let mut union: HashSet<String> = gf.iter().map(|e| e.key.clone()).collect();
        for pr in &prs {
            union.extend(pr.entries.iter().map(|e| e.key.clone()));
        }
        let gf_keys = keys_of(&gf);
        hooks(report, feat, "feature", &feat_path, &union);
        schedules(report, feat, "feature", &feat_path, &gf_keys, &union);
        actions_block(report, feat, "feature", &feat_path, &union);
        for pr in &prs {
            let gfp = vars::merge(&[&gf, &pr.entries]);
            check_effective(report, &gfp, &format!("{}.vars", pr.path));
            let pr_keys = keys_of(&gfp);
            hooks(report, pr.node, "pr", &pr.path, &pr_keys);
            schedules(report, pr.node, "pr", &pr.path, &pr_keys, &pr_keys);
            actions_block(report, pr.node, "pr", &pr.path, &pr_keys);
        }
    }
    finish(report);
}

fn finish(report: &mut Report) {
    dedupe(&mut report.tracking_issues);
    dedupe(&mut report.tracking_warnings);
}

/// Go `dedupeIssues`: the first of each (path, line, message) wins.
fn dedupe(list: &mut Vec<Issue>) {
    let mut seen = HashSet::new();
    list.retain(|i| seen.insert((i.path.clone(), i.line, i.message.clone())));
}

fn terr(report: &mut Report, path: &str, line: usize, message: String) {
    report.tracking_issues.push(Issue::new(path, line, message));
}

fn keys_of(list: &[VarEntry]) -> HashSet<String> {
    list.iter().map(|e| e.key.clone()).collect()
}

/// The global vars from config.yaml, for effective-set merges.
fn config_global_entries(root: &Node) -> Vec<VarEntry> {
    vars::literal_keys(root.field("vars"), "vars")
}

/// A tracking vars block: shape, duplicate and key-charset problems are hard; secret-looking keys warn.
fn tracking_vars(report: &mut Report, entry: &Node, path: &str) -> Vec<VarEntry> {
    let Some(map) = entry.field("vars").filter(|n| !n.is_null()) else {
        return Vec::new();
    };
    if !map.is_map() {
        terr(
            report,
            path,
            map.line,
            "vars must be a mapping of var keys to values".into(),
        );
        return Vec::new();
    }
    let mut dup = Vec::new();
    let list = vars::entries(map, path, Some(&mut dup));
    report.tracking_issues.extend(dup);
    vars::check_basics(
        &list,
        &mut report.tracking_issues,
        &mut report.tracking_warnings,
    );
    list
}

/// Size, collision and total-cap checks on one effective set.
fn check_effective(report: &mut Report, list: &[VarEntry], base: &str) {
    let sizes = vars::check_sizes(list, &mut report.tracking_issues);
    vars::check_collisions_and_total(list, &sizes, base, &mut report.tracking_issues);
}

/// A duplicate `vars`, `hooks`, `schedules` or `actions` key on one entry (first block wins).
fn check_duplicate_blocks(report: &mut Report, entry: &Node, path: &str) {
    let mut seen = HashSet::new();
    for (key, _) in entry.entries() {
        if !key.is_scalar() {
            continue;
        }
        let k = key.value();
        if matches!(k, "vars" | "hooks" | "schedules" | "actions") && !seen.insert(k) {
            terr(
                report,
                &format!("{path}.{k}"),
                key.line,
                format!(
                    "duplicate block key {} on one entry (first block wins)",
                    go_quote(k)
                ),
            );
        }
    }
}

/// `on_merged` is keep or remove. A bad value is a config error (exit 2).
fn check_on_merged(report: &mut Report, feat: &Node, path: &str) {
    let Some((_, value)) = feat.get("on_merged") else {
        return;
    };
    let node = value.resolved();
    if node.is_null() {
        return;
    }
    let issue_path = format!("{path}.on_merged");
    if !node.is_scalar() {
        report.errors.push(Issue::new(
            &issue_path,
            node.line,
            "on_merged must be keep or remove".into(),
        ));
    } else if !matches!(node.value(), "" | "keep" | "remove") {
        report.errors.push(Issue::new(
            &issue_path,
            node.line,
            format!(
                "invalid on_merged {} (want keep or remove)",
                go_quote(node.value())
            ),
        ));
    }
}

/// `icon` is one emoji and `color` is a preset name (config errors).
fn check_icon_color(report: &mut Report, feat: &Node, path: &str) {
    for key in ["icon", "color"] {
        let Some(value) = feat.field(key) else {
            continue;
        };
        let node = value.resolved();
        if node.is_null() {
            continue;
        }
        let issue_path = format!("{path}.{key}");
        if !node.is_scalar() {
            report.errors.push(Issue::new(
                &issue_path,
                node.line,
                format!("{key} must be a scalar"),
            ));
            continue;
        }
        if key == "icon" {
            if !crate::service::valid_icon(node.value()) {
                report.errors.push(Issue::new(
                    &issue_path,
                    node.line,
                    format!(
                        "invalid icon {} (want a single emoji grapheme)",
                        go_quote(node.value())
                    ),
                ));
            }
        } else if !crate::service::FEATURE_COLORS.contains(&node.value())
            && !node.value().is_empty()
        {
            report.errors.push(Issue::new(
                &issue_path,
                node.line,
                format!(
                    "invalid color {} (want one of: {})",
                    go_quote(node.value()),
                    crate::service::FEATURE_COLORS.join(", ")
                ),
            ));
        }
    }
}

struct PrInfo<'a> {
    node: &'a Node,
    path: String,
    entries: Vec<VarEntry>,
}

fn collect_prs<'a>(report: &mut Report, feat: &'a Node, feat_path: &str) -> Vec<PrInfo<'a>> {
    let Some(prs) = feat.field("prs").filter(|n| !n.is_null()) else {
        return Vec::new();
    };
    if !prs.is_seq() {
        terr(
            report,
            &format!("{feat_path}.prs"),
            prs.line,
            "prs must be a list of PR entries".into(),
        );
        return Vec::new();
    }
    let mut out = Vec::new();
    for (pi, pr) in prs.items().iter().enumerate() {
        let pr_path = format!("{feat_path}.prs[{pi}]");
        if !pr.is_map() {
            terr(
                report,
                &pr_path,
                pr.line,
                "PR entry must be a mapping".into(),
            );
            continue;
        }
        check_duplicate_blocks(report, pr, &pr_path);
        let entries = tracking_vars(report, pr, &format!("{pr_path}.vars"));
        out.push(PrInfo {
            node: pr,
            path: pr_path,
            entries,
        });
    }
    out
}

/// Tracking-bar action context: errors to tracking issues, unknown vars warn.
fn ctx<'a>(report: &'a mut Report, keys: &'a HashSet<String>) -> Ctx<'a> {
    Ctx {
        report,
        tracking: true,
        unknown: Unknown::Entry,
        keys,
    }
}

/// `hooks:` of a feature or PR entry: event names, scopes, lists, and mode.
fn hooks(report: &mut Report, entry: &Node, scope: &str, path: &str, keys: &HashSet<String>) {
    let Some(map) = entry.field("hooks").filter(|n| !n.is_null()) else {
        return;
    };
    let hooks_path = format!("{path}.hooks");
    if !map.is_map() {
        terr(
            report,
            &hooks_path,
            map.line,
            "hooks must be a mapping of event -> list of commands".into(),
        );
        return;
    }
    let mut seen = HashSet::new();
    for (key, list) in map.entries() {
        if !key.is_scalar() {
            terr(
                report,
                &hooks_path,
                key.line,
                "hooks block has a non-scalar event key".into(),
            );
            continue;
        }
        let event = key.value();
        let event_path = format!("{hooks_path}.{event}");
        if !seen.insert(event) {
            terr(
                report,
                &event_path,
                key.line,
                format!("duplicate hook event key {} (first wins)", go_quote(event)),
            );
            continue;
        }
        if event == names::SCHEDULE_DUE {
            terr(
                report,
                &event_path,
                key.line,
                format!(
                    "{} is not a hook-bindable event at any scope (schedules carry their own actions)",
                    names::SCHEDULE_DUE
                ),
            );
        } else if names::is_review_event(event) {
            terr(
                report,
                &event_path,
                key.line,
                format!("{} is global-only (config.yaml hooks)", go_quote(event)),
            );
        } else if scope == "pr" && names::is_feature_event(event) {
            terr(
                report,
                &event_path,
                key.line,
                format!(
                    "feature event {} cannot be bound on a PR hook (feature events bind at global and feature scope only)",
                    go_quote(event)
                ),
            );
        } else if !names::is_known_hook_event(event) {
            terr(
                report,
                &event_path,
                key.line,
                format!(
                    "unknown hook event {} (known events: {})",
                    go_quote(event),
                    names::known_list()
                ),
            );
        }
        if list.is_null() {
            continue;
        }
        if !list.is_seq() {
            terr(
                report,
                &event_path,
                list.line,
                format!(
                    "hooks for event {} must be a list of commands",
                    go_quote(event)
                ),
            );
            continue;
        }
        for (idx, item) in list.items().iter().enumerate() {
            let item_path = format!("{event_path}[{idx}]");
            if !item.is_map() {
                terr(
                    report,
                    &item_path,
                    item.line,
                    "hook entry must be a mapping with a command or notify".into(),
                );
                continue;
            }
            mode_check(report, item, scope, event, &item_path);
            let mut c = ctx(report, keys);
            actions::item(&mut c, item, &item_path);
        }
    }
}

/// A feature hook's `mode`: `""`, `per_pr` or `feature`; `per_pr` never on a feature event.
fn mode_check(report: &mut Report, item: &Node, scope: &str, event: &str, item_path: &str) {
    if scope != "feature" {
        return;
    }
    let Some(mode) = item.field("mode") else {
        return;
    };
    let path = format!("{item_path}.mode");
    if !mode.is_scalar() {
        terr(
            report,
            &path,
            mode.line,
            "hook mode must be a string".into(),
        );
        return;
    }
    match mode.value() {
        "" | "feature" => {}
        "per_pr" => {
            if names::is_feature_event(event) {
                terr(
                    report,
                    &path,
                    mode.line,
                    format!(
                        "mode: per_pr on feature-event hook {} is not allowed (feature-event hooks always run once per feature)",
                        go_quote(event)
                    ),
                );
            }
        }
        other => terr(
            report,
            &path,
            mode.line,
            format!(
                "invalid hook mode {} (want per_pr or feature)",
                go_quote(other)
            ),
        ),
    }
}

/// `schedules:` of an entry: names, shape and actions. Cron is not checked here.
fn schedules(
    report: &mut Report,
    entry: &Node,
    scope: &str,
    path: &str,
    feature_keys: &HashSet<String>,
    per_pr_keys: &HashSet<String>,
) {
    let Some(map) = entry.field("schedules").filter(|n| !n.is_null()) else {
        return;
    };
    let sched_path = format!("{path}.schedules");
    if !map.is_map() {
        terr(
            report,
            &sched_path,
            map.line,
            "schedules must be a mapping of name -> schedule".into(),
        );
        return;
    }
    let mut seen = HashSet::new();
    for (key, sched) in map.entries() {
        if !key.is_scalar() {
            terr(
                report,
                &sched_path,
                key.line,
                "schedules block has a non-scalar schedule name".into(),
            );
            continue;
        }
        let name = key.value();
        let this_path = format!("{sched_path}.{name}");
        if !seen.insert(name) {
            terr(
                report,
                &this_path,
                key.line,
                format!("duplicate schedule name {} (first wins)", go_quote(name)),
            );
            continue;
        }
        if sched.is_null() {
            continue;
        }
        if !sched.is_map() {
            terr(
                report,
                &this_path,
                sched.line,
                "schedule entry must be a mapping".into(),
            );
            continue;
        }
        let effective = if scope == "feature"
            && sched
                .field("mode")
                .is_some_and(|m| m.is_scalar() && m.value() == "per_pr")
        {
            per_pr_keys
        } else {
            feature_keys
        };
        let actions_path = format!("{this_path}.actions");
        match sched.field("actions") {
            None => terr(report, &actions_path, sched.line, no_action_msg()),
            Some(a) if a.is_null() => terr(report, &actions_path, sched.line, no_action_msg()),
            Some(a) if !a.is_seq() => terr(
                report,
                &actions_path,
                a.line,
                "schedule actions must be a list of actions".into(),
            ),
            Some(a) if a.items().is_empty() => terr(report, &actions_path, a.line, no_action_msg()),
            Some(a) => {
                for (idx, item) in a.items().iter().enumerate() {
                    let item_path = format!("{actions_path}[{idx}]");
                    if !item.is_map() {
                        terr(
                            report,
                            &item_path,
                            item.line,
                            "schedule action must be a mapping with a command or notify".into(),
                        );
                        continue;
                    }
                    let mut c = ctx(report, effective);
                    actions::item(&mut c, item, &item_path);
                }
            }
        }
    }
}

fn no_action_msg() -> String {
    "schedule entry must have at least one action (actions: is missing or empty)".into()
}

/// `actions:` of a feature or PR entry, as a named action block.
fn actions_block(
    report: &mut Report,
    entry: &Node,
    scope: &str,
    path: &str,
    keys: &HashSet<String>,
) {
    let mut c = ctx(report, keys);
    actions::block(
        &mut c,
        entry.field("actions"),
        &format!("{path}.actions"),
        scope,
    );
}
