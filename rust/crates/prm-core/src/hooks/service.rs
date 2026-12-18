//! Service entry points for custom actions and keybindings (Go:
//! `internal/core/actions_run.go`, `internal/core/tui_ops.go` `RunKeybinding`,
//! `internal/core/entry_hooks_hooktest.go` `HookContextForTest`).

use super::notify::SystemNotify;
use super::plain::{effective_notify_title, render_plain_pair};
use super::queue::{QueuedAction, enqueue, stored_vars};
use super::render::{RenderError, render};
use super::resolve::{
    Body, ResolvedRun, effective_actions, find_effective_action, resolve_pr_event, review_actions,
    vars_of,
};
use super::runner::{CommandResult, Meta, Runner};
use super::{
    OUTCOME_SKIPPED_EMPTY, OUTCOME_SKIPPED_UNSET_VAR, VIA_HOOKS_TEST, VIA_KEYBINDING, VarMap,
};
use crate::engine::Context;
use crate::service::{Result, Service, WriteError, features_of, find_pr, seq_of};
use crate::show::show;
use serde_norway::Value;
use std::collections::HashSet;

/// A custom action rendered at pick time. `y` on the confirm dialog enqueues
/// this exact value (Go `PreparedActionRun`).
#[derive(Debug, Clone, PartialEq)]
pub struct PreparedAction {
    pub name: String,
    pub level: String,
    pub confirm: bool,
    /// Text the confirm dialog shows (empty for a skip).
    pub rendered: String,
    pub entry: QueuedAction,
}

impl PreparedAction {
    /// True when the action cannot run (unset var or empty notify).
    pub fn skipped(&self) -> bool {
        self.entry.kind_of_entry == "skip"
    }
}

/// Result of queueing a prepared action (Go `ActionRunReceipt`).
#[derive(Debug, Clone, PartialEq)]
pub struct ActionReceipt {
    pub name: String,
    pub level: String,
    pub outcome: String,
    pub var: String,
}

/// Feature PR counts and the open, non-draft PR list (Go `FeatureCounts`).
#[derive(Default)]
struct Counts {
    pr_count: usize,
    open_count: usize,
    merged_count: usize,
    prs: Vec<String>,
}

fn now_rfc3339(s: &Service) -> String {
    crate::rfc3339_nano(&s.now().fixed_offset())
}

fn text(v: &Value, key: &str) -> String {
    v.get(key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

impl Service {
    /// The hook context for a PR, as `hook test` and custom actions build it
    /// (Go `HookContextForTest`). Fields that need a snapshot stay empty when
    /// the PR has none.
    pub fn hook_context(&self, url: &str, event: &str) -> Result<Context> {
        let now = self.now();
        let view = show(self.dir(), url, now).map_err(|e| WriteError::store(e.to_string()))?;
        let mut ctx = Context {
            event: event.into(),
            pr_url: view.url.clone(),
            pr_number: view.number,
            title: view.title.clone(),
            repo: view.repo.clone(),
            feature: view.feature.clone(),
            status: view.status.clone(),
            stack_position: view.stack,
            config_dir: self.dir().to_string_lossy().into_owned(),
            ..Context::default()
        };
        ctx = self.stamp_feature_counts(&view.feature, ctx)?;
        if let Some(since) = view.waiting_since.as_ref()
            && now > since.0.with_timezone(&chrono::Utc)
        {
            ctx.waiting_hours = (now - since.0.with_timezone(&chrono::Utc)).num_hours();
        }
        if event == "status_changed" {
            ctx.to_status = ctx.status.clone();
        }
        if let Some(snap) = view.snapshot.as_ref() {
            ctx.unresolved_count = snap.unresolved_count;
            ctx.failing_checks = view.derivation.failing_checks.clone();
            ctx.blocked_by = view.derivation.blocked_by;
            ctx.head_ref_oid = snap.head_ref_oid.clone();
            ctx.base_ref_oid = snap.base_ref_oid.clone();
        }
        Ok(ctx)
    }

    /// Fills the feature-level counts and PR list from the feature's PR snapshots
    /// (Go `FeatureCountsFor` through `Stamp`).
    pub(crate) fn stamp_feature_counts(&self, feature: &str, mut ctx: Context) -> Result<Context> {
        let tr = self.tracking()?;
        let Some(f) = features_of(&tr).iter().find(|f| text(f, "name") == feature) else {
            return Ok(ctx);
        };
        let mut counts = Counts::default();
        for pr in seq_of(f, "prs") {
            counts.pr_count += 1;
            let url = text(pr, "url");
            let Ok(view) = show(self.dir(), &url, self.now()) else {
                continue;
            };
            let Some(snap) = view.snapshot else { continue };
            match snap.state.as_str() {
                "MERGED" => counts.merged_count += 1,
                "OPEN" => {
                    counts.open_count += 1;
                    if !snap.is_draft {
                        counts.prs.push(url);
                    }
                }
                _ => {}
            }
        }
        ctx.feature_pr_count = counts.pr_count as i64;
        ctx.feature_open_count = counts.open_count as i64;
        ctx.feature_merged_count = counts.merged_count as i64;
        ctx.prs = counts.prs;
        Ok(ctx)
    }

    /// Vars for a row: global, then feature, then PR (later wins). With no PR,
    /// only global and feature.
    fn row_vars(&self, feature: &str, url: Option<&str>) -> Result<VarMap> {
        let config = self.config()?;
        let tr = self.tracking()?;
        let feature_block = features_of(&tr).iter().find(|f| text(f, "name") == feature);
        let mut scopes: Vec<VarMap> = vec![vars_of(&config)];
        if let Some(f) = feature_block {
            scopes.push(vars_of(f));
            if let Some(u) = url
                && let Some((_, pi)) = find_pr(&tr, u)
            {
                scopes.push(vars_of(&seq_of(f, "prs")[pi]));
            }
        }
        let refs: Vec<&VarMap> = scopes.iter().collect();
        Ok(super::vars::merge_vars(&refs))
    }

    /// Renders a named action for a PR row, ready to run (Go `PrepareActionRunForPR`).
    pub fn prepare_action_for_pr(&self, url: &str, name: &str) -> Result<PreparedAction> {
        let ctx0 = self.hook_context(url, "action")?;
        let config = self.config()?;
        let tr = self.tracking()?;
        let Some((fi, pi)) = find_pr(&tr, &ctx0.pr_url) else {
            return Err(WriteError::usage(
                "pr_not_found",
                format!("no tracked PR matches {url:?}"),
                "",
            ));
        };
        let feature = &features_of(&tr)[fi];
        if feature
            .get("archived")
            .and_then(Value::as_bool)
            .unwrap_or(false)
        {
            return Err(WriteError::usage(
                "action_row_ineligible",
                format!(
                    "feature {:?} is archived; its actions cannot run",
                    text(feature, "name")
                ),
                "Unarchive the feature first",
            ));
        }
        let pr = &seq_of(feature, "prs")[pi];
        let effective = effective_actions(&config, feature, Some(pr), "pr");
        let ea = find_effective_action(&effective, name)
            .ok_or_else(|| action_not_found(name, &effective))?;
        if ctx0.status == "MERGED" || ctx0.status == "CLOSED" {
            return Err(WriteError::usage(
                "action_row_ineligible",
                format!(
                    "PR {} is {}; its actions cannot run",
                    ctx0.pr_url, ctx0.status
                ),
                "Pick an action on an open PR row",
            ));
        }
        let mut ctx = ctx0;
        ctx.event = "action".into();
        ctx.reviewer.clear();
        let vars = self.row_vars(&text(feature, "name"), Some(&ctx.pr_url))?;
        self.prepare(ea, ctx, vars, &config)
    }

    /// Renders a named `review_actions:` entry for a Review-tab PR. Only global
    /// vars apply: a Review PR has no feature or tracked PR scope.
    pub fn prepare_action_for_review(&self, url: &str, name: &str) -> Result<PreparedAction> {
        let config = self.config()?;
        let view = crate::show::review_show(self.dir(), url, self.now()).map_err(|e| {
            WriteError::usage(
                "pr_not_found",
                e.to_string(),
                "Run `pr-manager review list` to see Review PRs",
            )
        })?;
        let list = review_actions(&config);
        let ea = find_effective_action(&list, name).ok_or_else(|| action_not_found(name, &list))?;
        let state = crate::review::ReviewState::load(self.dir()).map_err(WriteError::store)?;
        let author = state
            .prs
            .iter()
            .find(|(u, _)| crate::canonical_url(u) == crate::canonical_url(url))
            .map(|(_, e)| e.author.clone())
            .unwrap_or_default();
        let state_text = view
            .snapshot
            .as_ref()
            .map(|s| s.state.clone())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| "OPEN".into());
        let ctx = Context {
            event: "action".into(),
            pr_url: view.url.clone(),
            pr_number: view.number,
            title: view.title.clone(),
            repo: view.repo.clone(),
            status: state_text,
            author,
            config_dir: self.dir().to_string_lossy().into_owned(),
            unresolved_count: view.snapshot.as_ref().map_or(0, |s| s.unresolved_count),
            failing_checks: view.derivation.failing_checks.clone(),
            head_ref_oid: view
                .snapshot
                .as_ref()
                .map_or(String::new(), |s| s.head_ref_oid.clone()),
            base_ref_oid: view
                .snapshot
                .as_ref()
                .map_or(String::new(), |s| s.base_ref_oid.clone()),
            ..Context::default()
        };
        let vars = super::vars::merge_vars(&[&vars_of(&config)]);
        self.prepare(ea, ctx, vars, &config)
    }

    /// Renders a named action for a feature row (Go `PrepareActionRunForFeature`).
    pub fn prepare_action_for_feature(
        &self,
        feature_name: &str,
        name: &str,
    ) -> Result<PreparedAction> {
        let config = self.config()?;
        let tr = self.tracking()?;
        let Some(feature) = features_of(&tr)
            .iter()
            .find(|f| text(f, "name") == feature_name)
        else {
            return Err(WriteError::usage(
                "feature_not_found",
                format!("no feature named {feature_name:?}"),
                "",
            ));
        };
        if feature
            .get("archived")
            .and_then(Value::as_bool)
            .unwrap_or(false)
        {
            return Err(WriteError::usage(
                "action_row_ineligible",
                format!("feature {feature_name:?} is archived; its actions cannot run"),
                "Unarchive the feature first",
            ));
        }
        let effective = effective_actions(&config, feature, None, "feature");
        let ea = find_effective_action(&effective, name)
            .ok_or_else(|| action_not_found(name, &effective))?;
        let ctx = self.stamp_feature_counts(
            feature_name,
            Context {
                event: "action".into(),
                feature: feature_name.into(),
                config_dir: self.dir().to_string_lossy().into_owned(),
                ..Context::default()
            },
        )?;
        let vars = self.row_vars(feature_name, None)?;
        self.prepare(ea, ctx, vars, &config)
    }

    /// Builds the queue entry for a named action (Go `prepareAction`).
    fn prepare(
        &self,
        ea: super::resolve::EffectiveAction,
        ctx: Context,
        vars: VarMap,
        config: &Value,
    ) -> Result<PreparedAction> {
        let now = now_rfc3339(self);
        let base = |kind: &str| QueuedAction {
            schema_version: 1,
            kind_of_entry: kind.into(),
            action: ea.name.clone(),
            level: ea.level.into(),
            on: ea.on.clone(),
            enqueued_at: now.clone(),
            pr_url: ctx.pr_url.clone(),
            feature: ctx.feature.clone(),
            context: ctx.clone(),
            vars: stored_vars(&vars),
            ..QueuedAction::default()
        };
        let mut prepared = PreparedAction {
            name: ea.name.clone(),
            level: ea.level.into(),
            confirm: ea.confirm,
            rendered: String::new(),
            entry: base("run"),
        };
        match &ea.body {
            Body::Notify { title, body } => {
                prepared.entry.kind = "notify".into();
                prepared.entry.notify_title = title.clone();
                prepared.entry.notify_body = body.clone();
                match render_plain_pair(title, body, &ctx, &vars) {
                    Err(RenderError::UnsetVar { var, .. }) => {
                        skip(&mut prepared, OUTCOME_SKIPPED_UNSET_VAR, &var)
                    }
                    Err(RenderError::Failed(msg)) => return Err(render_failed(&ea.name, &msg)),
                    Ok((rt, rb)) => {
                        let title = effective_notify_title(&rt);
                        prepared.entry.rendered_title = title.clone();
                        prepared.entry.rendered_body = rb.clone();
                        if rb.trim().is_empty() {
                            skip(&mut prepared, OUTCOME_SKIPPED_EMPTY, "");
                        } else {
                            prepared.rendered = format!("{title}\n{rb}");
                        }
                    }
                }
            }
            Body::Command(cmd) => {
                prepared.entry.kind = "command".into();
                prepared.entry.command = cmd.clone();
                prepared.entry.timeout_seconds =
                    super::resolve::effective_timeout(ea.timeout_seconds, config);
                match render(cmd, &ctx, &vars) {
                    Ok(rendered) => {
                        prepared.entry.rendered_command = rendered.clone();
                        prepared.rendered = rendered;
                    }
                    Err(RenderError::UnsetVar { var, .. }) => {
                        skip(&mut prepared, OUTCOME_SKIPPED_UNSET_VAR, &var)
                    }
                    Err(RenderError::Failed(msg)) => return Err(render_failed(&ea.name, &msg)),
                }
            }
        }
        Ok(prepared)
    }

    /// Queues a prepared action for the daemon (Go `RunPreparedAction`). The
    /// daemon must be running. A confirm action needs `confirmed`. A skip is
    /// recorded without a run.
    pub fn run_prepared_action(
        &self,
        p: &PreparedAction,
        confirmed: bool,
    ) -> Result<ActionReceipt> {
        self.check_daemon_running()?;
        if p.confirm && !p.skipped() && !confirmed {
            return Err(WriteError::confirm(
                format!("action {:?} requires confirmation", p.name),
                &format!("re-run with --yes to execute: {}", p.rendered),
            ));
        }
        let mut entry = p.entry.clone();
        entry.enqueued_at = now_rfc3339(self);
        enqueue(self.dir(), &entry).map_err(WriteError::store)?;
        let _ = self.poll_daemon();
        Ok(ActionReceipt {
            name: p.name.clone(),
            level: p.level.clone(),
            outcome: entry.outcome.clone(),
            var: entry.var.clone(),
        })
    }

    /// Runs a config keybinding command in the foreground of the caller's
    /// thread (Go `RunKeybinding`). `url` selects a PR row; without it the row
    /// is the feature `feature`.
    pub fn run_keybinding(
        &self,
        command: &str,
        url: Option<&str>,
        feature: &str,
        repo: &str,
    ) -> Result<CommandResult> {
        let config = self.config()?;
        let ctx = match url {
            Some(u) => self.hook_context(u, "keybinding")?,
            None => Context {
                event: "keybinding".into(),
                feature: feature.into(),
                repo: repo.into(),
                config_dir: self.dir().to_string_lossy().into_owned(),
                ..Context::default()
            },
        };
        let vars = self.row_vars(feature, url)?;
        let runner = Runner::new(
            self.dir().to_path_buf(),
            Box::new(SystemNotify {
                dir: self.dir().to_path_buf(),
            }),
        );
        let meta = Meta {
            via: VIA_KEYBINDING.into(),
            scope: "keybinding".into(),
            feature: feature.into(),
            ..Meta::default()
        };
        let timeout = super::resolve::effective_timeout(None, &config);
        Ok(runner.run_command(command, &ctx, timeout, &vars, &meta))
    }

    /// Resolves the runs one PR's event would execute, in order, plus the
    /// entries skipped while resolving (Go `hook test` without `--execute`).
    pub fn hook_runs(&self, url: &str, event: &str) -> Result<(Vec<ResolvedRun>, Vec<String>)> {
        let config = self.config()?;
        let tr = self.tracking()?;
        let pr_ctx = self.hook_context(url, event)?;
        let Some((fi, pi)) = find_pr(&tr, &pr_ctx.pr_url) else {
            return Err(WriteError::usage(
                "pr_not_found",
                format!("no tracked PR matches {url:?}"),
                "",
            ));
        };
        let feature = &features_of(&tr)[fi];
        let pr = &seq_of(feature, "prs")[pi];
        let feature_name = text(feature, "name");
        let feature_ctx = self.stamp_feature_counts(
            &feature_name,
            Context {
                event: event.into(),
                feature: feature_name.clone(),
                config_dir: self.dir().to_string_lossy().into_owned(),
                ..Context::default()
            },
        )?;
        let mut fired = HashSet::new();
        Ok(resolve_pr_event(
            &config,
            &feature_name,
            feature,
            pr,
            event,
            (&pr_ctx, &feature_ctx),
            &mut fired,
        ))
    }

    /// Runs the resolved runs of one event, each with its own vars and context.
    /// Each run appends to `actions.log` under `hooks-test` (Go `RunResolved`).
    pub fn hook_test(&self, url: &str, event: &str) -> Result<Vec<CommandResult>> {
        let (runs, _skips) = self.hook_runs(url, event)?;
        let runner = Runner::new(
            self.dir().to_path_buf(),
            Box::new(SystemNotify {
                dir: self.dir().to_path_buf(),
            }),
        );
        Ok(runs
            .iter()
            .map(|run| {
                let meta = Meta {
                    via: VIA_HOOKS_TEST.into(),
                    scope: run.scope.into(),
                    feature: run.feature.clone(),
                    ..Meta::default()
                };
                match &run.body {
                    Body::Command(cmd) => {
                        runner.run_command(cmd, &run.context, run.timeout_seconds, &run.vars, &meta)
                    }
                    Body::Notify { title, body } => {
                        runner.run_notify(title, body, &run.context, &run.vars, &meta)
                    }
                }
            })
            .collect())
    }
}

/// What `hooks test --execute` produced: one result per run, or the log error
/// when an event with no runs could not write its record (Go `EventResult`).
#[derive(Debug, Default)]
pub struct TestExecution {
    pub commands: Vec<CommandResult>,
    pub error: String,
}

impl Service {
    /// Runs resolved test runs in order, each with its own context and vars, as the
    /// daemon would (Go `runSnapshotEvent`, via `hooks-test`). `ctx` is the event
    /// context, used only for the no-hooks record. `schedule` names a schedule run.
    pub fn execute_test_runs(
        &self,
        ctx: &Context,
        runs: &[ResolvedRun],
        schedule: &str,
    ) -> TestExecution {
        let runner = Runner::new(
            self.dir().to_path_buf(),
            Box::new(SystemNotify {
                dir: self.dir().to_path_buf(),
            }),
        );
        if runs.is_empty() {
            let error = match runner.log_no_hooks(ctx, VIA_HOOKS_TEST) {
                Ok(()) => String::new(),
                Err(e) => format!("log append: {e}"),
            };
            return TestExecution {
                commands: Vec::new(),
                error,
            };
        }
        let commands = runs
            .iter()
            .map(|run| {
                let meta = Meta {
                    via: VIA_HOOKS_TEST.into(),
                    scope: run.scope.into(),
                    feature: run.feature.clone(),
                    schedule: schedule.into(),
                    ..Meta::default()
                };
                match &run.body {
                    Body::Command(cmd) => {
                        let timeout = if run.timeout_seconds <= 0 {
                            super::runner::DEFAULT_TIMEOUT_SECONDS
                        } else {
                            run.timeout_seconds
                        };
                        runner.run_command(cmd, &run.context, timeout, &run.vars, &meta)
                    }
                    Body::Notify { title, body } => {
                        runner.run_notify(title, body, &run.context, &run.vars, &meta)
                    }
                }
            })
            .collect();
        TestExecution {
            commands,
            error: String::new(),
        }
    }
}

/// Marks a prepared action as a skip.
fn skip(p: &mut PreparedAction, outcome: &str, var: &str) {
    p.entry.kind_of_entry = "skip".into();
    p.entry.outcome = outcome.into();
    p.entry.var = var.into();
    p.rendered.clear();
}

fn render_failed(name: &str, msg: &str) -> WriteError {
    WriteError::usage(
        "action_render_failed",
        format!("action {name:?} cannot be rendered: {msg}"),
        "Fix the action template in config.yaml/tracking.yaml",
    )
}

fn action_not_found(name: &str, effective: &[super::resolve::EffectiveAction]) -> WriteError {
    let mut msg = format!("action {name:?} not found for this row");
    if !effective.is_empty() {
        let names: Vec<&str> = effective.iter().map(|a| a.name.as_str()).collect();
        msg.push_str(&format!("; available actions: {}", names.join(", ")));
    }
    WriteError::usage(
        "action_not_found",
        msg,
        "Run list-actions to see the effective actions for this row",
    )
}
