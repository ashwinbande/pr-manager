//! Poll-time hook snapshot (Go `poll/snapshot.go`, SPEC-HOOKS-V2 section 4).
//! Every event the poll returns carries its resolved runs, so hooks execute
//! exactly what was resolved from this poll's config and tracking.

use crate::config::{Config, FeatureCfg, PrCfg};
use crate::features::{self, Counts};
use prm_core::engine::{Context, Event};
use prm_core::hooks::{Body, DEFAULT_TIMEOUT_SECONDS, VarMap, merge_vars, render_var_value};
use serde_json::Value;
use std::collections::{BTreeMap, HashSet};

/// One resolved run (Go `engine.ResolvedRun`).
#[derive(Debug, Clone, PartialEq)]
pub struct Run {
    /// `global`, `feature` or `pr`: the scope of the entry that owns the run.
    pub scope: &'static str,
    pub feature: String,
    /// Owning schedule name; empty for hooks.
    pub schedule: String,
    pub body: Body,
    pub timeout: i64,
    pub vars: VarMap,
    pub context: Context,
}

/// A detected event with its resolved runs (Go `engine.Event` with `Runs`).
#[derive(Debug, Clone, PartialEq)]
pub struct Fired {
    pub event: Event,
    pub runs: Vec<Run>,
}

/// Per-poll resolution state: feature-mode dedupe and deduplicated skip records.
pub struct Builder {
    pub config: Value,
    counts: BTreeMap<String, Counts>,
    fired: HashSet<String>,
    reported: HashSet<String>,
    /// One line per skipped unit, deduped within the poll.
    pub skipped: Vec<String>,
}

/// Go `hookKindSkipReason`: exactly one of command or notify is required.
fn kind_problem(hook: &Value) -> Option<&'static str> {
    let has_command = hook
        .get("command")
        .and_then(Value::as_str)
        .is_some_and(|c| !c.trim().is_empty());
    let has_notify = hook.get("notify").is_some_and(Value::is_object);
    match (has_command, has_notify) {
        (true, true) => Some("has both command and notify"),
        (false, false) => Some("has neither command nor notify"),
        _ => None,
    }
}

/// `hooks[event]` from one scope's hooks mapping, in config order, with ordinals.
fn hook_list<'a>(hooks: &'a Value, event: &str) -> Vec<(usize, &'a Value)> {
    hooks
        .get(event)
        .and_then(Value::as_array)
        .map(|items| items.iter().enumerate().collect())
        .unwrap_or_default()
}

/// One scope's `vars` mapping as a var map (absent or non-mapping is empty).
fn vars_of(vars: &Value) -> VarMap {
    vars.as_object()
        .map(|m| m.iter().map(|(k, v)| (k.clone(), v.clone())).collect())
        .unwrap_or_default()
}

fn mode_of(hook: &Value) -> &str {
    hook.get("mode").and_then(Value::as_str).unwrap_or("")
}

/// Go `EffectiveTimeoutSeconds`: the hook's value, then `hook_defaults`, then 30.
fn timeout_for(hook_timeout: Option<i64>, config: &Value) -> i64 {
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

/// Go `resolvedRunForAction`: a notify carries no timeout; a command resolves like a hook's.
fn run_for(
    scope: &'static str,
    feature: &str,
    schedule: &str,
    hook: &Value,
    config: &Value,
    context: Context,
    vars: VarMap,
) -> Run {
    let (body, timeout) = if let Some(notify) = hook.get("notify").filter(|n| n.is_object()) {
        let text = |k: &str| {
            notify
                .get(k)
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_string()
        };
        (
            Body::Notify {
                title: text("title"),
                body: text("body"),
            },
            0,
        )
    } else {
        let hook_timeout = hook.get("timeout_seconds").and_then(Value::as_i64);
        let command = hook
            .get("command")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string();
        (Body::Command(command), timeout_for(hook_timeout, config))
    };
    Run {
        scope,
        feature: feature.into(),
        schedule: schedule.into(),
        body,
        timeout,
        vars,
        context,
    }
}

/// Go `scheduleRuns` context naming: feature and schedule for the run.
pub fn stamp_counts(c: &Counts, ctx: Context) -> Context {
    features::stamp(c, ctx)
}

impl Builder {
    pub fn new(config: &Config, counts: BTreeMap<String, Counts>) -> Builder {
        Builder {
            config: config.raw.clone(),
            counts,
            fired: HashSet::new(),
            reported: HashSet::new(),
            skipped: Vec::new(),
        }
    }

    /// Records one skip line, once per poll.
    pub fn skip(&mut self, unit: String) {
        if self.reported.insert(unit.clone()) {
            self.skipped.push(unit);
        }
    }

    fn counts_for(&self, feature: &str) -> Counts {
        self.counts.get(feature).cloned().unwrap_or_default()
    }

    /// The global `vars` mapping as a var map.
    fn config_vars(&self) -> VarMap {
        vars_of(self.config.get("vars").unwrap_or(&Value::Null))
    }

    /// The global `hooks` mapping (empty when absent).
    fn global_hooks(&self) -> Value {
        self.config.get("hooks").cloned().unwrap_or(Value::Null)
    }

    /// Go `mergedChecked`: merge nearer-wins, drop invalid vars, record each drop once.
    fn merged_checked(&mut self, feature: &str, pr_url: &str, scopes: &[VarMap]) -> VarMap {
        let refs: Vec<&VarMap> = scopes.iter().collect();
        let (kept, dropped) = drop_invalid_vars(merge_vars(&refs));
        for (key, reason) in dropped {
            self.skip(format!(
                "{feature} {pr_url} vars {key}: dropped invalid var: {reason}"
            ));
        }
        kept
    }

    /// Go `DropInvalidVars` silently (feature contexts): the drops are not recorded.
    fn merged_silent(scopes: &[VarMap]) -> VarMap {
        let refs: Vec<&VarMap> = scopes.iter().collect();
        drop_invalid_vars(merge_vars(&refs)).0
    }

    /// Go `snapshotBuilder.scanBindable`: static skips for hook keys that can never bind.
    pub fn scan_bindable(&mut self, tracking: &crate::config::Tracking) {
        let scan = |scope: &str, feature: &str, pr_url: &str, hooks: &Value| {
            let Some(hooks) = hooks.as_object() else {
                return Vec::new();
            };
            let mut reasons = Vec::new();
            let mut events: Vec<&String> = hooks.keys().collect();
            events.sort();
            for event in events {
                let reason = if event == "schedule_due" {
                    format!(
                        "schedule_due is not a hook-bindable event at {scope} scope: hook skipped"
                    )
                } else if event == crate::review::EVENT && scope != "global" {
                    format!(
                        "{event} is a global-only event (review requests): hook skipped at {scope} scope"
                    )
                } else if scope == "pr" && is_feature_event(event) {
                    format!("feature event {event:?} cannot be bound on a PR hook: hook skipped")
                } else if !is_known_event(event) {
                    format!("unknown hook event {event:?} at {scope} scope: hook skipped")
                } else {
                    continue;
                };
                reasons.push(format!("{feature} {pr_url} hooks {event}: {reason}"));
            }
            reasons
        };
        let mut lines = scan("global", "", "", &self.global_hooks());
        for feature in &tracking.features {
            lines.extend(scan("feature", &feature.name, "", &feature.hooks));
            for pr in &feature.prs {
                lines.extend(scan("pr", &feature.name, &pr.url, &pr.hooks));
            }
        }
        for line in lines {
            self.skip(line);
        }
    }

    /// Go `snapshotBuilder.resolve`: runs for one PR event, in global, feature, PR order.
    pub fn resolve_pr(&mut self, mut ev: Event, feature: &FeatureCfg, pr: &PrCfg) -> Fired {
        ev.context = stamp_counts(&self.counts_for(&feature.name), ev.context);
        let name = ev.event.clone();
        let global_hooks = self.global_hooks();
        let global_vars = self.config_vars();
        let merged_pr = self.merged_checked(
            &feature.name,
            &pr.url,
            &[global_vars, vars_of(&feature.vars), vars_of(&pr.vars)],
        );
        let config = self.config.clone();
        let mut runs = Vec::new();
        for (ordinal, hook) in hook_list(&global_hooks, &name) {
            if let Some(problem) = kind_problem(hook) {
                self.skip(format!(
                    "global {name} hooks[{ordinal}]: {problem}: skipped"
                ));
                continue;
            }
            if !mode_of(hook).is_empty() {
                self.skip(format!(
                    "global {name} hooks[{ordinal}]: global hook with mode: skipped"
                ));
                continue;
            }
            runs.push(run_for(
                "global",
                &feature.name,
                "",
                hook,
                &config,
                ev.context.clone(),
                merged_pr.clone(),
            ));
        }
        for (ordinal, hook) in hook_list(&feature.hooks, &name) {
            if let Some(problem) = kind_problem(hook) {
                self.skip(format!(
                    "{} {name} hooks[{ordinal}]: {problem}: skipped",
                    feature.name
                ));
                continue;
            }
            match mode_of(hook) {
                "" | "per_pr" => {
                    runs.push(run_for(
                        "feature",
                        &feature.name,
                        "",
                        hook,
                        &config,
                        ev.context.clone(),
                        merged_pr.clone(),
                    ));
                }
                "feature" => {
                    let key = format!("{}\u{0}{name}\u{0}{ordinal}", feature.name);
                    if self.fired.insert(key) {
                        let fctx = stamp_counts(
                            &self.counts_for(&feature.name),
                            Context {
                                event: name.clone(),
                                feature: feature.name.clone(),
                                ..Context::default()
                            },
                        );
                        let vars = self.merged_checked(
                            &feature.name,
                            "",
                            &[self.config_vars(), vars_of(&feature.vars)],
                        );
                        runs.push(run_for(
                            "feature",
                            &feature.name,
                            "",
                            hook,
                            &config,
                            fctx,
                            vars,
                        ));
                    }
                }
                other => self.skip(format!(
                    "{} {name} hooks[{ordinal}]: invalid hook mode {other:?}: skipped",
                    feature.name
                )),
            }
        }
        for (ordinal, hook) in hook_list(&pr.hooks, &name) {
            if let Some(problem) = kind_problem(hook) {
                self.skip(format!(
                    "{} {name} hooks[{ordinal}]: {problem}: skipped",
                    feature.name
                ));
                continue;
            }
            if !mode_of(hook).is_empty() {
                self.skip(format!(
                    "{} {name} hooks[{ordinal}]: PR hook with mode: skipped",
                    feature.name
                ));
                continue;
            }
            runs.push(run_for(
                "pr",
                &feature.name,
                "",
                hook,
                &config,
                ev.context.clone(),
                merged_pr.clone(),
            ));
        }
        Fired { event: ev, runs }
    }

    /// Runs for one review-request event: global hooks only, no feature or PR scope.
    pub fn resolve_review(&mut self, ev: Event) -> Fired {
        let name = ev.event.clone();
        let url = ev.context.pr_url.clone();
        let global_vars = self.config_vars();
        let vars = self.merged_checked("", &url, &[global_vars]);
        let config = self.config.clone();
        let mut runs = Vec::new();
        for (ordinal, hook) in hook_list(&self.global_hooks(), &name) {
            if let Some(problem) = kind_problem(hook) {
                self.skip(format!(
                    "global {name} hooks[{ordinal}]: {problem}: skipped"
                ));
                continue;
            }
            if !mode_of(hook).is_empty() {
                self.skip(format!(
                    "global {name} hooks[{ordinal}]: global hook with mode: skipped"
                ));
                continue;
            }
            runs.push(run_for(
                "global",
                "",
                "",
                hook,
                &config,
                ev.context.clone(),
                vars.clone(),
            ));
        }
        Fired { event: ev, runs }
    }

    /// Go `snapshotBuilder.resolveFeature`: runs for one feature event (global and feature scopes).
    pub fn resolve_feature(&mut self, ev: Event, feature: &FeatureCfg) -> Fired {
        let name = ev.event.clone();
        let global_hooks = self.global_hooks();
        let merged = Self::merged_silent(&[self.config_vars(), vars_of(&feature.vars)]);
        let config = self.config.clone();
        let mut runs = Vec::new();
        for (ordinal, hook) in hook_list(&global_hooks, &name) {
            if let Some(problem) = kind_problem(hook) {
                self.skip(format!(
                    "global {name} hooks[{ordinal}]: {problem}: skipped"
                ));
                continue;
            }
            if !mode_of(hook).is_empty() {
                self.skip(format!(
                    "global {name} hooks[{ordinal}]: global hook with mode: skipped"
                ));
                continue;
            }
            runs.push(run_for(
                "global",
                &feature.name,
                "",
                hook,
                &config,
                ev.context.clone(),
                merged.clone(),
            ));
        }
        for (ordinal, hook) in hook_list(&feature.hooks, &name) {
            if let Some(problem) = kind_problem(hook) {
                self.skip(format!(
                    "{} {name} hooks[{ordinal}]: {problem}: skipped",
                    feature.name
                ));
                continue;
            }
            match mode_of(hook) {
                "" | "feature" => runs.push(run_for("feature", &feature.name, "", hook, &config, ev.context.clone(), merged.clone())),
                "per_pr" => self.skip(format!("{} {name} hooks[{ordinal}]: per_pr is not valid on feature-event hooks: skipped", feature.name)),
                other => self.skip(format!("{} {name} hooks[{ordinal}]: invalid hook mode {other:?}: skipped", feature.name)),
            }
        }
        Fired { event: ev, runs }
    }

    /// Go `scheduleRuns`: one run per action, kind-checked per action.
    #[allow(clippy::too_many_arguments)]
    pub fn schedule_runs(
        &mut self,
        scope: &'static str,
        feature: &str,
        schedule: &str,
        actions: &[Value],
        ctx: &Context,
        vars: &VarMap,
        config: &Value,
    ) -> Vec<Run> {
        let mut runs = Vec::new();
        for (ordinal, action) in actions.iter().enumerate() {
            if let Some(problem) = kind_problem(action) {
                self.skip(format!(
                    "{feature} schedule {schedule} actions[{ordinal}]: {problem}: skipped"
                ));
                continue;
            }
            runs.push(run_for(
                scope,
                feature,
                schedule,
                action,
                config,
                ctx.clone(),
                vars.clone(),
            ));
        }
        runs
    }

    /// Go `resolveSchedulePR` / `resolveSchedulePerPR`: merged PR vars, counts stamped.
    pub fn schedule_event_pr(
        &mut self,
        ctx: Context,
        feature: &FeatureCfg,
        pr: &PrCfg,
        schedule: &str,
        actions: &[Value],
        per_pr_fan_out: bool,
    ) -> Fired {
        let ctx = stamp_counts(&self.counts_for(&feature.name), ctx);
        let vars = self.merged_checked(
            &feature.name,
            &pr.url,
            &[
                self.config_vars(),
                vars_of(&feature.vars),
                vars_of(&pr.vars),
            ],
        );
        let config = self.config.clone();
        let scope = if per_pr_fan_out { "feature" } else { "pr" };
        let runs = self.schedule_runs(
            scope,
            &feature.name,
            schedule,
            actions,
            &ctx,
            &vars,
            &config,
        );
        Fired {
            event: Event {
                event: "schedule_due".into(),
                dedup_key: String::new(),
                context: ctx,
            },
            runs,
        }
    }

    /// Go `resolveScheduleFeature`: pure feature context, G+F vars, silent drops.
    pub fn schedule_event_feature(
        &mut self,
        ctx: Context,
        feature: &FeatureCfg,
        schedule: &str,
        actions: &[Value],
    ) -> Fired {
        let ctx = stamp_counts(&self.counts_for(&feature.name), ctx);
        let vars = Self::merged_silent(&[self.config_vars(), vars_of(&feature.vars)]);
        let config = self.config.clone();
        let runs = self.schedule_runs(
            "feature",
            &feature.name,
            schedule,
            actions,
            &ctx,
            &vars,
            &config,
        );
        Fired {
            event: Event {
                event: "schedule_due".into(),
                dedup_key: String::new(),
                context: ctx,
            },
            runs,
        }
    }
}

/// Go `config.DropInvalidVars`: bad keys, unrenderable or oversize values,
/// env-name collisions (all colliding keys drop), then the 256 KiB total cap
/// (largest first). Returns the survivors and the drops (key, reason).
pub fn drop_invalid_vars(vars: VarMap) -> (VarMap, Vec<(String, String)>) {
    const TOTAL_CAP: usize = 256 << 10;
    let mut dropped = Vec::new();
    let mut sizes: BTreeMap<String, usize> = BTreeMap::new();
    for (key, value) in &vars {
        if !prm_core::is_valid_var_key(key) {
            dropped.push((
                key.clone(),
                format!("invalid var key {key:?} (want [A-Za-z0-9_-]+)"),
            ));
            continue;
        }
        match render_var_value(value) {
            Ok(text) => {
                sizes.insert(key.clone(), text.len());
            }
            Err(e) => dropped.push((
                key.clone(),
                format!("var {key:?} cannot be rendered within the size cap: {e:?}"),
            )),
        }
    }
    let mut by_env: BTreeMap<String, Vec<String>> = BTreeMap::new();
    for key in sizes.keys() {
        by_env
            .entry(prm_core::var_env_name(key))
            .or_default()
            .push(key.clone());
    }
    for (env, group) in by_env {
        if group.len() < 2 {
            continue;
        }
        for key in &group {
            dropped.push((key.clone(), format!("var key {key:?} collides on env name {env} with {}; all colliding keys dropped", group.join(", "))));
            sizes.remove(key);
        }
    }
    let mut total: usize = sizes.values().sum();
    while total > TOTAL_CAP {
        // Largest first; the key ascending breaks ties.
        let victim = sizes
            .iter()
            .max_by(|a, b| a.1.cmp(b.1).then(b.0.cmp(a.0)))
            .map(|(k, s)| (k.clone(), *s));
        let Some((key, size)) = victim else { break };
        sizes.remove(&key);
        total -= size;
        dropped.push((
            key.clone(),
            format!("total rendered var values exceed the 256 KiB cap; {key:?} dropped"),
        ));
    }
    dropped.sort_by(|a, b| a.0.cmp(&b.0));
    let kept = vars
        .into_iter()
        .filter(|(k, _)| sizes.contains_key(k))
        .collect();
    (kept, dropped)
}

pub fn is_feature_event(event: &str) -> bool {
    features::FEATURE_EVENTS.contains(&event)
}

pub fn is_known_event(event: &str) -> bool {
    prm_core::PR_EVENTS.contains(&event) || is_feature_event(event)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::{Config, FeatureCfg, PrCfg};
    use prm_core::engine::Event;
    use serde_json::json;

    #[test]
    fn a_colliding_env_name_drops_every_colliding_key() {
        let vars: VarMap = [("a-b", "1"), ("a_b", "2"), ("ok", "3")]
            .into_iter()
            .map(|(k, v)| (k.to_string(), json!(v)))
            .collect();
        let (kept, dropped) = drop_invalid_vars(vars);
        assert_eq!(kept.keys().collect::<Vec<_>>(), vec!["ok"]);
        assert_eq!(
            dropped.iter().filter(|(k, _)| k.starts_with("a")).count(),
            2
        );
    }

    #[test]
    fn a_feature_mode_hook_runs_once_per_poll_across_prs() {
        let config = Config {
            raw: json!({"hooks": {}}),
            ..Config::default()
        };
        let feature = FeatureCfg {
            name: "alpha".into(),
            hooks: json!({"ci_failed": [{"command": "true", "mode": "feature"}]}),
            ..FeatureCfg::default()
        };
        let pr = PrCfg {
            url: "https://github.com/acme/widgets/pull/1".into(),
            ..PrCfg::default()
        };
        let mut builder = Builder::new(&config, BTreeMap::new());
        let event = || Event {
            event: "ci_failed".into(),
            dedup_key: "x".into(),
            context: Context::default(),
        };
        let first = builder.resolve_pr(event(), &feature, &pr);
        let second = builder.resolve_pr(event(), &feature, &pr);
        assert_eq!(
            first.runs.len(),
            1,
            "the feature-mode run is attached to the first PR event"
        );
        assert!(
            second.runs.is_empty(),
            "later PR events in the same poll skip it"
        );
    }
}
