//! Which hook commands and custom actions apply to one row, and in what order
//! (Go: `internal/poll/snapshot.go` `resolve`, `internal/core/actions.go`
//! `EffectiveActions`, `internal/store/types.go` `EffectiveTimeoutSeconds`).

use super::VarMap;
use super::runner::DEFAULT_TIMEOUT_SECONDS;
use super::vars::merge_vars;
use crate::engine::Context;
use serde_norway::Value;
use std::collections::{BTreeMap, HashSet};

/// The body of one hook or action: a command, or a notify with a title and body.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Body {
    Command(String),
    Notify { title: String, body: String },
}

/// One hook command resolved for one event on one row (Go `engine.ResolvedRun`).
#[derive(Debug, Clone, PartialEq)]
pub struct ResolvedRun {
    /// `global`, `feature` or `pr`.
    pub scope: &'static str,
    pub feature: String,
    pub body: Body,
    pub timeout_seconds: i64,
    pub vars: VarMap,
    pub context: Context,
}

/// Why a hook entry was not resolved (Go skip reasons, without the logging).
pub type SkipReason = String;

/// A hook entry as read from YAML: `(body, timeout, mode)`.
#[derive(Debug, Clone)]
pub(crate) struct HookEntry {
    pub(crate) body: Result<Body, SkipReason>,
    pub(crate) timeout: Option<i64>,
    pub(crate) mode: String,
}

fn text(item: &Value, key: &str) -> String {
    item.get(key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

fn read_hook(item: &Value) -> HookEntry {
    let command = text(item, "command");
    let notify = item.get("notify").filter(|n| n.is_mapping());
    let body = match (command.trim().is_empty(), notify) {
        (false, None) => Ok(Body::Command(command)),
        (true, Some(n)) => Ok(Body::Notify {
            title: text(n, "title"),
            body: text(n, "body"),
        }),
        _ => Err("exactly one of command or notify is required".to_string()),
    };
    HookEntry {
        body,
        timeout: item.get("timeout_seconds").and_then(Value::as_i64),
        mode: text(item, "mode"),
    }
}

/// Entries of `hooks[event]` on one scope block, in config order.
pub(crate) fn hooks_of(block: &Value, event: &str) -> Vec<HookEntry> {
    block
        .get("hooks")
        .and_then(|h| h.get(event))
        .and_then(Value::as_sequence)
        .map(|items| items.iter().map(read_hook).collect())
        .unwrap_or_default()
}

/// Actions of one schedule (Go `ScheduleConfig.Actions`), in list order.
pub(crate) fn actions_of(schedule: &Value) -> Vec<HookEntry> {
    schedule
        .get("actions")
        .and_then(Value::as_sequence)
        .map(|items| items.iter().map(read_hook).collect())
        .unwrap_or_default()
}

/// Go `store.EffectiveTimeoutSeconds`: the hook's value, then the default, then 30.
pub fn effective_timeout(hook_timeout: Option<i64>, config: &Value) -> i64 {
    let positive = |v: i64| (v > 0).then_some(v);
    hook_timeout
        .and_then(positive)
        .or_else(|| {
            config
                .get("hook_defaults")
                .and_then(|d| d.get("timeout_seconds"))
                .and_then(Value::as_i64)
                .and_then(positive)
        })
        .unwrap_or(DEFAULT_TIMEOUT_SECONDS)
}

/// The runs one PR's event resolves to, in order: global hooks, then feature
/// hooks, then PR hooks (Go `snapshotBuilder.resolve`).
///
/// - Global and PR hooks take no `mode`.
/// - A feature hook with mode `feature` runs once per feature and event.
///   `fired` remembers that across calls. Any other feature hook runs per PR.
/// - Invalid entries are dropped and reported in the returned skip list.
///
/// `pr_ctx` feeds every run except feature-mode runs, which use `feature_ctx`.
pub fn resolve_pr_event(
    config: &Value,
    feature_name: &str,
    feature: &Value,
    pr: &Value,
    event: &str,
    (pr_ctx, feature_ctx): (&Context, &Context),
    fired: &mut HashSet<String>,
) -> (Vec<ResolvedRun>, Vec<SkipReason>) {
    let mut runs = Vec::new();
    let mut skips = Vec::new();
    let vars_pr = merge_vars(&[&vars_of(config), &vars_of(feature), &vars_of(pr)]);
    let vars_feature = merge_vars(&[&vars_of(config), &vars_of(feature)]);
    let timeout = |h: &HookEntry| effective_timeout(h.timeout, config);
    let mut push = |scope: &'static str,
                    h: &HookEntry,
                    ctx: &Context,
                    vars: &VarMap,
                    skips: &mut Vec<SkipReason>| {
        match &h.body {
            Ok(body) => runs.push(ResolvedRun {
                scope,
                feature: feature_name.into(),
                body: body.clone(),
                timeout_seconds: timeout(h),
                vars: vars.clone(),
                context: ctx.clone(),
            }),
            Err(reason) => skips.push(format!("{event} at {scope} scope: {reason}; hook skipped")),
        }
    };
    for h in hooks_of(config, event) {
        if !h.mode.is_empty() {
            skips.push(format!(
                "global hook with mode {:?}: mode is only valid on feature hooks; hook skipped",
                h.mode
            ));
            continue;
        }
        push("global", &h, pr_ctx, &vars_pr, &mut skips);
    }
    for (ordinal, h) in hooks_of(feature, event).iter().enumerate() {
        match h.mode.as_str() {
            "" | "per_pr" => push("feature", h, pr_ctx, &vars_pr, &mut skips),
            "feature" => {
                if fired.insert(format!("{feature_name}\u{0}{event}\u{0}{ordinal}")) {
                    push("feature", h, feature_ctx, &vars_feature, &mut skips);
                }
            }
            other => skips.push(format!(
                "invalid hook mode {other:?} at ordinal {ordinal}: hook skipped"
            )),
        }
    }
    for h in hooks_of(pr, event) {
        if !h.mode.is_empty() {
            skips.push(format!(
                "PR hook with mode {:?}: mode is only valid on feature hooks; hook skipped",
                h.mode
            ));
            continue;
        }
        push("pr", &h, pr_ctx, &vars_pr, &mut skips);
    }
    (runs, skips)
}

/// Var values at one YAML scope (`vars:` mapping), as the JSON map hooks render from.
pub fn vars_of(block: &Value) -> VarMap {
    block
        .get("vars")
        .map(crate::service::var_map)
        .unwrap_or_default()
}

/// One custom action on a row, after the cascade (Go `EffectiveAction`).
#[derive(Debug, Clone, PartialEq)]
pub struct EffectiveAction {
    pub name: String,
    /// The winning level: `global`, `feature` or `pr`.
    pub level: &'static str,
    pub on: String,
    pub confirm: bool,
    pub body: Body,
    pub timeout_seconds: Option<i64>,
}

/// Names a runnable action may carry: the same rule as config validation.
fn valid_name(name: &str) -> bool {
    !name.is_empty()
        && name
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'-')
}

/// The action list for one row. A later level replaces an earlier one with
/// the same name. An action whose `on` differs from the row, or which is not a
/// command xor notify, is dropped at its level (Go `EffectiveActions`). Sorted by name.
pub fn effective_actions(
    global: &Value,
    feature: &Value,
    pr: Option<&Value>,
    on_row: &str,
) -> Vec<EffectiveAction> {
    let mut by_name: BTreeMap<String, EffectiveAction> = BTreeMap::new();
    let mut apply = |block: &Value, level: &'static str| {
        let Some(items) = block.get("actions").and_then(Value::as_sequence) else {
            return;
        };
        let mut seen = HashSet::new();
        for item in items {
            let name = text(item, "name");
            if name.is_empty() || !seen.insert(name.clone()) {
                continue;
            }
            let on = text(item, "on");
            if on != on_row && matches!(on.as_str(), "pr" | "feature") {
                continue;
            }
            by_name.remove(&name);
            let HookEntry { body, timeout, .. } = read_hook(item);
            let runnable =
                valid_name(&name) && matches!(on.as_str(), "pr" | "feature") && on == on_row;
            if let (true, Ok(body)) = (runnable, body) {
                by_name.insert(
                    name.clone(),
                    EffectiveAction {
                        name,
                        level,
                        on,
                        confirm: item
                            .get("confirm")
                            .and_then(Value::as_bool)
                            .unwrap_or(false),
                        body,
                        timeout_seconds: timeout,
                    },
                );
            }
        }
    };
    apply(global, "global");
    apply(feature, "feature");
    if let Some(pr) = pr {
        apply(pr, "pr");
    }
    by_name.into_values().collect()
}

/// The global `review_actions:` list for Review-tab rows. No cascade; `on` is `review`.
/// Invalid items are dropped, as in `effective_actions`. Sorted by name.
pub fn review_actions(global: &Value) -> Vec<EffectiveAction> {
    let Some(items) = global.get("review_actions").and_then(Value::as_sequence) else {
        return Vec::new();
    };
    let mut by_name: BTreeMap<String, EffectiveAction> = BTreeMap::new();
    let mut seen = HashSet::new();
    for item in items {
        let name = text(item, "name");
        if name.is_empty() || !seen.insert(name.clone()) {
            continue;
        }
        let HookEntry { body, timeout, .. } = read_hook(item);
        if let (true, Ok(body)) = (valid_name(&name), body) {
            by_name.insert(
                name.clone(),
                EffectiveAction {
                    name,
                    level: "global",
                    on: "review".into(),
                    confirm: item
                        .get("confirm")
                        .and_then(Value::as_bool)
                        .unwrap_or(false),
                    body,
                    timeout_seconds: timeout,
                },
            );
        }
    }
    by_name.into_values().collect()
}

/// The action with this name, if the row has one.
pub fn find_effective_action(list: &[EffectiveAction], name: &str) -> Option<EffectiveAction> {
    list.iter().find(|a| a.name == name).cloned()
}
