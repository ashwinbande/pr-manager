//! config.yaml checks, one section at a time, in Go's call order (`config/validate.go`).

use super::actions::{self, Ctx, Unknown};
use super::schema;
use super::tree::Node;
use super::vars::{self, go_quote};
use super::{Issue, Report, defaults};
use super::{keys, names};
use std::collections::HashSet;

/// Every config.yaml check. `tracking` is `Some` in tracking-aware mode
/// (`config validate`), with the var keys of every tracking entry.
pub fn check_config(
    report: &mut Report,
    root: &Node,
    path: &str,
    strict: bool,
    tracking: Option<&HashSet<String>>,
) {
    if let Some(msg) = super::root_mapping_error(path, root) {
        report.errors.push(Issue::new(path, 0, msg));
        return;
    }
    if let Some(version) = root
        .field("config_version")
        .and_then(|v| v.value().parse::<i64>().ok())
        && version > 1
    {
        report.errors.push(Issue::new(
            "",
            root.line,
            format!(
                "unsupported schema version: config_version is {version} in {path}, but this build supports version 1"
            ),
        ));
    }
    report.unknown_keys = schema::unknown_keys(root, &schema::config());
    for uk in report.unknown_keys.clone() {
        let issue = Issue::new(
            &uk.path,
            uk.line,
            format!("unknown key {}", go_quote(&uk.key)),
        );
        if strict {
            report.errors.push(issue);
        } else {
            report.warnings.push(issue);
        }
    }
    repos(report, root);
    merge(report, root);
    timeouts(report, root);
    notifications_history(report, root);
    let keys = vars::global_effective_keys(root, tracking);
    let aware = tracking.is_some();
    hooks(report, root, &keys, aware);
    if let Some(seq) = root.field("actions") {
        let mut ctx = Ctx {
            report,
            tracking: false,
            unknown: Unknown::Global {
                label: "global action",
                defaults: false,
                aware,
            },
            keys: &keys,
        };
        actions::block(&mut ctx, Some(seq), "actions", "global");
    }
    if let Some(seq) = root.field("review_actions") {
        let mut ctx = Ctx {
            report,
            tracking: false,
            unknown: Unknown::Global {
                label: "global review action",
                defaults: false,
                aware,
            },
            keys: &keys,
        };
        actions::review_block(&mut ctx, Some(seq), "review_actions");
    }
    defaults::check(report, root, tracking, &keys_of_defaults(root, &keys));
    keybindings(report, root);
    global_vars(report, root);
    environment(report, root);
}

/// The global effective keys plus the `defaults.vars` keys (the copy lands them at PR scope).
fn keys_of_defaults(root: &Node, global: &HashSet<String>) -> HashSet<String> {
    let mut keys = global.clone();
    if let Some(dvars) = root
        .field("defaults")
        .and_then(|d| d.field("vars"))
        .filter(|v| v.is_map())
    {
        keys.extend(
            vars::entries(dvars, "defaults.vars", None)
                .into_iter()
                .map(|e| e.key),
        );
    }
    keys
}

/// Go `validateRepos`: a github.com `owner/repo` name and a bool `require_ci`.
fn repos(report: &mut Report, root: &Node) {
    let Some(list) = root.field("repos").filter(|n| !n.is_null()) else {
        return;
    };
    if !list.is_seq() {
        report.errors.push(Issue::new(
            "repos",
            list.line,
            "repos must be a list of {name, require_ci} entries".into(),
        ));
        return;
    }
    for (i, item) in list.items().iter().enumerate() {
        let path = format!("repos[{i}]");
        if !item.is_map() {
            report.errors.push(Issue::new(
                &path,
                item.line,
                "repo entry must be a mapping with a name".into(),
            ));
            continue;
        }
        match item.field("name") {
            None => report.errors.push(Issue::new(
                &format!("{path}.name"),
                item.line,
                "repo entry is missing its required name".into(),
            )),
            Some(n) if !n.is_scalar() => report.errors.push(Issue::new(
                &format!("{path}.name"),
                n.line,
                "repo name must be a string".into(),
            )),
            Some(n) => {
                if let Some(problem) = repo_name_problem(n.value()) {
                    report
                        .errors
                        .push(Issue::new(&format!("{path}.name"), n.line, problem));
                }
            }
        }
        if let Some(ci) = item.field("require_ci")
            && (!ci.is_scalar() || ci.kind_tag() != Some(super::tree::Tag::Bool))
        {
            report.errors.push(Issue::new(
                &format!("{path}.require_ci"),
                ci.line,
                format!(
                    "require_ci must be true or false, got {}",
                    go_quote(ci.value())
                ),
            ));
        }
    }
}

/// `None` for a valid github.com `owner/repo`; else the reason (SPEC section 4.1).
pub fn repo_name_problem(name: &str) -> Option<String> {
    if let Some(i) = name.find("://") {
        let rest = &name[i + 3..];
        let host = rest.split('/').next().unwrap_or("");
        if host != "github.com" {
            return Some(format!(
                "invalid repo {}: host {} is not supported (v1 is github.com only); use the form <owner>/<repo>",
                go_quote(name),
                go_quote(host)
            ));
        }
        return Some(format!(
            "invalid repo {}: use the form <owner>/<repo> without scheme or host",
            go_quote(name)
        ));
    }
    if name.starts_with("github.com/") {
        return Some(format!(
            "invalid repo {}: use the form <owner>/<repo> without the github.com host",
            go_quote(name)
        ));
    }
    let parts: Vec<&str> = name.split('/').collect();
    if parts.len() != 2 {
        return Some(format!(
            "invalid repo {}: must be <owner>/<repo> (e.g. owner/my-app)",
            go_quote(name)
        ));
    }
    if parts.iter().any(|p| !valid_repo_segment(p)) {
        return Some(format!(
            "invalid repo {}: owner and repo names may only contain letters, digits, '.', '_' and '-'",
            go_quote(name)
        ));
    }
    None
}

fn valid_repo_segment(s: &str) -> bool {
    !s.is_empty()
        && s != "."
        && s != ".."
        && s.bytes()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'.' | b'_' | b'-'))
}

/// Go `validateMerge`: method is merge, squash or rebase.
fn merge(report: &mut Report, root: &Node) {
    let Some(m) = root.field("merge").filter(|n| !n.is_null()) else {
        return;
    };
    if !m.is_map() {
        report.errors.push(Issue::new(
            "merge",
            m.line,
            "merge must be a mapping".into(),
        ));
        return;
    }
    let Some(method) = m.field("method") else {
        return;
    };
    if !method.is_scalar() {
        report.errors.push(Issue::new(
            "merge.method",
            method.line,
            "merge method must be a string".into(),
        ));
        return;
    }
    if !matches!(method.value(), "merge" | "squash" | "rebase") {
        report.errors.push(Issue::new(
            "merge.method",
            method.line,
            format!(
                "invalid merge method {}: must be merge, squash or rebase",
                go_quote(method.value())
            ),
        ));
    }
}

/// Go `validateTimeouts`: `hook_defaults.timeout_seconds` is a positive int.
fn timeouts(report: &mut Report, root: &Node) {
    let Some(d) = root.field("hook_defaults").filter(|n| !n.is_null()) else {
        return;
    };
    if !d.is_map() {
        report.errors.push(Issue::new(
            "hook_defaults",
            d.line,
            "hook_defaults must be a mapping".into(),
        ));
        return;
    }
    if let Some((key, value)) = d.get("timeout_seconds") {
        let keys = HashSet::new();
        let mut ctx = scalar_ctx(report, &keys);
        ctx.positive_int("hook_defaults.timeout_seconds", key.line, value);
    }
}

/// Go `validateNotificationsHistory`: `notifications_history_days` is a positive int when present.
fn notifications_history(report: &mut Report, root: &Node) {
    if let Some((key, value)) = root.get("notifications_history_days") {
        let keys = HashSet::new();
        let mut ctx = scalar_ctx(report, &keys);
        ctx.positive_int("notifications_history_days", key.line, value);
    }
}

/// A bar for a check that only reports the positive-int shape.
fn scalar_ctx<'a>(report: &'a mut Report, keys: &'a HashSet<String>) -> Ctx<'a> {
    Ctx {
        report,
        tracking: false,
        unknown: Unknown::Entry,
        keys,
    }
}

/// Go `validateHooks`: event names, hook lists, and each hook item.
fn hooks(report: &mut Report, root: &Node, keys: &HashSet<String>, aware: bool) {
    let Some(map) = root.field("hooks").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        report.errors.push(Issue::new(
            "hooks",
            map.line,
            "hooks must be a mapping of event -> list of commands".into(),
        ));
        return;
    }
    for (key, list) in map.entries() {
        let event = key.value();
        let event_path = format!("hooks.{event}");
        if !names::is_known_hook_event(event) {
            report.errors.push(Issue::new(
                &event_path,
                key.line,
                format!(
                    "unknown hook event {} (known events: {})",
                    go_quote(event),
                    names::known_list()
                ),
            ));
        }
        if list.is_null() {
            continue;
        }
        if !list.is_seq() {
            report.errors.push(Issue::new(
                &event_path,
                list.line,
                format!(
                    "hooks for event {} must be a list of commands",
                    go_quote(event)
                ),
            ));
            continue;
        }
        let mut ctx = Ctx {
            report,
            tracking: false,
            unknown: Unknown::Global {
                label: "global hook",
                defaults: false,
                aware,
            },
            keys,
        };
        for (idx, item) in list.items().iter().enumerate() {
            let item_path = format!("{event_path}[{idx}]");
            if !item.is_map() {
                ctx.err_at(
                    &item_path,
                    item,
                    "hook entry must be a mapping with a command or notify".into(),
                );
                continue;
            }
            actions::item(&mut ctx, item, &item_path);
        }
    }
}

/// Go `validateKeybindings`: keys normalise, are not reserved and do not collide.
fn keybindings(report: &mut Report, root: &Node) {
    let Some(map) = root.field("keybindings").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        report.errors.push(Issue::new(
            "keybindings",
            map.line,
            "keybindings must be a mapping of key -> shell command".into(),
        ));
        return;
    }
    let mut seen: Vec<(String, String)> = Vec::new();
    for (key, value) in map.entries() {
        let original = key.value();
        let path = format!("keybindings.{original}");
        let normalised = match keys::normalize(original) {
            Ok(n) => n,
            Err(msg) => {
                report.errors.push(Issue::new(&path, key.line, msg));
                continue;
            }
        };
        if keys::is_reserved(&normalised) {
            report.errors.push(Issue::new(
                &path,
                key.line,
                format!(
                    "keybinding {} ({normalised}) is reserved: built-in keys cannot be rebound",
                    go_quote(original)
                ),
            ));
            continue;
        }
        if let Some((_, prev)) = seen.iter().find(|(n, _)| *n == normalised) {
            report.errors.push(Issue::new(
                &path,
                key.line,
                format!(
                    "keybinding {} collides with {} after normalisation (both normalise to {})",
                    go_quote(original),
                    go_quote(prev),
                    go_quote(&normalised)
                ),
            ));
            continue;
        }
        seen.push((normalised, original.to_string()));
        if !value.is_scalar() {
            report.errors.push(Issue::new(
                &path,
                value.line,
                "keybinding command must be a string".into(),
            ));
            continue;
        }
        if value.value().trim().is_empty() {
            report.errors.push(Issue::new(
                &path,
                value.line,
                "keybinding command must not be empty".into(),
            ));
            continue;
        }
        for problem in crate::service::scan::scan_command(value.value()) {
            report.errors.push(Issue::new(&path, value.line, problem));
        }
    }
}

/// Go `validateGlobalVars`: the same var bar as a tracking entry, as errors.
fn global_vars(report: &mut Report, root: &Node) {
    let Some(map) = root.field("vars").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        report.errors.push(Issue::new(
            "vars",
            map.line,
            "vars must be a mapping of var keys to values".into(),
        ));
        return;
    }
    let mut dup = Vec::new();
    let list = vars::entries(map, "vars", Some(&mut dup));
    report.errors.extend(dup);
    vars::check_basics(&list, &mut report.errors, &mut report.warnings);
    let sizes = vars::check_sizes(&list, &mut report.errors);
    vars::check_collisions_and_total(&list, &sizes, "vars", &mut report.errors);
}

/// Go `validateEnvironment`: `PR_MANAGER_VAR_` names warn; they look like hook vars.
fn environment(report: &mut Report, root: &Node) {
    let Some(map) = root.field("environment").filter(|n| n.is_map()) else {
        return;
    };
    for (key, _) in map.entries() {
        if key.value().starts_with("PR_MANAGER_VAR_") {
            report.warnings.push(Issue::new(
                &format!("environment.{}", key.value()),
                key.line,
                format!(
                    "environment key {} starts with PR_MANAGER_VAR_: it is confusable with hook vars and has no effect on hooks (see vars:, SPEC-HOOKS-V2 section 2.1)",
                    go_quote(key.value())
                ),
            ));
        }
    }
}
