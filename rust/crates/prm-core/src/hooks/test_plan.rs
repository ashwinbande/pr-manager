//! Run plan for `hooks test` (Go `core.HookTestRunsForPR` and `HookTestRunsForFeature`):
//! the scoped runs an event resolves to, the hooks skipped on the way, and the feature counts.

use super::VarMap;
use super::resolve::{
    Body, HookEntry, ResolvedRun, actions_of, effective_timeout, hooks_of, vars_of,
};
use super::vars::merge_vars;
use crate::engine::Context;
use crate::service::{
    FEATURE_EVENTS, Result, Service, WriteError, feature_not_found, features_of, find_pr, seq_of,
    validate_name,
};
use crate::show::show;
use serde_norway::Value;

/// One hook dropped while building the plan (Go `HookTestSkipped`).
#[derive(Debug, Clone, PartialEq)]
pub struct TestSkip {
    pub scope: &'static str,
    pub event: String,
    /// The hook's body; empty for an entry that could not be read as a command or notify.
    pub body: Body,
    pub reason: String,
}

/// The plan for one `hooks test` event form (Go `HookTestRuns`).
#[derive(Debug, Clone)]
pub struct TestPlan {
    pub runs: Vec<ResolvedRun>,
    pub skipped: Vec<TestSkip>,
    pub context: Context,
    /// PR form: the PR has no snapshot. Feature form: a feature PR has none.
    pub degraded: bool,
    pub empty_fields: Vec<String>,
    pub feature_pr_count: usize,
    pub feature_open_count: usize,
    pub feature_merged_count: usize,
    /// True when any feature PR has no snapshot, so the counts are incomplete.
    pub feature_counts_degraded: bool,
}

/// Feature-level counts for one feature (Go `featureCounts`): total, open, merged, degraded.
type Counts = (usize, usize, usize, bool);

fn text(v: &Value, key: &str) -> String {
    v.get(key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

/// Timeout a test run carries: notify items always stamp 0 (Go `hookTestTimeout`).
fn test_timeout(body: &Body, h: &HookEntry, config: &Value) -> i64 {
    match body {
        Body::Notify { .. } => 0,
        Body::Command(_) => effective_timeout(h.timeout, config),
    }
}

/// Splits one hook entry into its body, or the skip reason when it cannot run.
fn body_of(h: &HookEntry) -> std::result::Result<Body, String> {
    h.body.clone()
}

/// Empty placeholder fields when no snapshot exists (Go `HookContextForTest`, degraded branch).
fn empty_test_fields(ctx: &Context) -> Vec<String> {
    [
        ("title", ctx.title.is_empty()),
        ("reviewer", ctx.reviewer.is_empty()),
        ("reviewers", ctx.reviewers.is_empty()),
        ("author", ctx.author.is_empty()),
        ("failing_checks", ctx.failing_checks.is_empty()),
        ("unresolved_count", ctx.unresolved_count == 0),
        ("waiting", ctx.waiting_hours == 0),
        ("blocked_by", ctx.blocked_by == 0),
        ("from_status", ctx.from_status.is_empty()),
        ("to_status", ctx.to_status.is_empty()),
    ]
    .into_iter()
    .filter(|(_, empty)| *empty)
    .map(|(name, _)| name.to_string())
    .collect()
}

impl TestPlan {
    fn new(context: Context, degraded: bool, counts: Counts) -> TestPlan {
        TestPlan {
            runs: Vec::new(),
            skipped: Vec::new(),
            context,
            degraded,
            empty_fields: Vec::new(),
            feature_pr_count: counts.0,
            feature_open_count: counts.1,
            feature_merged_count: counts.2,
            feature_counts_degraded: counts.3,
        }
    }

    /// Adds a run, or records a skip when the hook body is unreadable.
    fn push(
        &mut self,
        (scope, event, feature): (&'static str, &str, &str),
        h: &HookEntry,
        config: &Value,
        vars: &VarMap,
        ctx: &Context,
    ) {
        match body_of(h) {
            Ok(body) => self.runs.push(ResolvedRun {
                scope,
                feature: feature.into(),
                timeout_seconds: test_timeout(&body, h, config),
                body,
                vars: vars.clone(),
                context: ctx.clone(),
            }),
            Err(reason) => self.skipped.push(TestSkip {
                scope,
                event: event.into(),
                body: Body::Command(String::new()),
                reason: format!("{reason}; hook skipped"),
            }),
        }
    }

    fn skip(&mut self, scope: &'static str, event: &str, h: &HookEntry, reason: String) {
        let body = body_of(h).unwrap_or(Body::Command(String::new()));
        self.skipped.push(TestSkip {
            scope,
            event: event.into(),
            body,
            reason,
        });
    }
}

impl Service {
    /// Feature counts from the stored snapshots (Go `featureCounts`). A PR with no
    /// snapshot counts toward the total only and marks the result degraded.
    fn test_feature_counts(&self, feature: &Value) -> Counts {
        let (mut open, mut merged, mut degraded) = (0, 0, false);
        let prs = seq_of(feature, "prs");
        for pr in prs {
            match show(self.dir(), &text(pr, "url"), self.now()) {
                Ok(view) => match view.snapshot {
                    Some(snap) => match snap.state.as_str() {
                        "MERGED" => merged += 1,
                        "OPEN" => open += 1,
                        _ => {}
                    },
                    None => degraded = true,
                },
                Err(_) => degraded = true,
            }
        }
        (prs.len(), open, merged, degraded)
    }

    /// The plan for `hooks test <event> --pr <url>` (Go `HookTestRunsForPR`).
    /// `url` is a tracked PR's URL or reference; `scope` is already validated.
    pub fn hook_test_plan_pr(&self, url: &str, event: &str, scope: &str) -> Result<TestPlan> {
        let context = self.hook_context(url, event)?;
        let config = self.config()?;
        let tr = self.tracking()?;
        let Some((fi, pi)) = find_pr(&tr, &context.pr_url) else {
            return Err(WriteError::usage(
                "pr_not_found",
                format!("no tracked PR matches {url:?}"),
                "",
            ));
        };
        let feature_value = &features_of(&tr)[fi];
        let pr_value = &seq_of(feature_value, "prs")[pi];
        let feature = context.feature.clone();

        let vars_pr = merge_vars(&[
            &vars_of(&config),
            &vars_of(feature_value),
            &vars_of(pr_value),
        ]);
        let vars_feature = merge_vars(&[&vars_of(&config), &vars_of(feature_value)]);
        let feature_ctx = self.stamp_feature_counts(
            &feature,
            Context {
                event: event.into(),
                feature: feature.clone(),
                config_dir: self.dir().to_string_lossy().into_owned(),
                ..Context::default()
            },
        )?;
        let counts = self.test_feature_counts(feature_value);
        let snapshot_missing = show(self.dir(), &context.pr_url, self.now())
            .map(|v| v.snapshot.is_none())
            .unwrap_or(true);

        let mut plan = TestPlan::new(context.clone(), snapshot_missing, counts);
        if snapshot_missing {
            plan.empty_fields = empty_test_fields(&context);
        }
        let is_feature_event = FEATURE_EVENTS.contains(&event);
        let want = |sc: &str| scope == "all" || scope == sc;
        if want("global") {
            for h in hooks_of(&config, event) {
                if !h.mode.is_empty() {
                    plan.skip("global", event, &h, format!("global hook with mode {:?}: mode is only valid on feature hooks; hook skipped", h.mode));
                    continue;
                }
                plan.push(("global", event, &feature), &h, &config, &vars_pr, &context);
            }
        }
        if want("feature") {
            for (ordinal, h) in hooks_of(feature_value, event).iter().enumerate() {
                let feature_mode = match h.mode.as_str() {
                    "" => is_feature_event,
                    "feature" => true,
                    "per_pr" => false,
                    other => {
                        plan.skip(
                            "feature",
                            event,
                            h,
                            format!(
                                "invalid hook mode {other:?} at ordinal {ordinal}: hook skipped"
                            ),
                        );
                        continue;
                    }
                };
                if feature_mode {
                    plan.push(
                        ("feature", event, &feature),
                        h,
                        &config,
                        &vars_feature,
                        &feature_ctx,
                    );
                } else {
                    plan.push(("feature", event, &feature), h, &config, &vars_pr, &context);
                }
            }
        }
        if want("pr") {
            for h in hooks_of(pr_value, event) {
                if !h.mode.is_empty() {
                    plan.skip("pr", event, &h, format!("PR hook with mode {:?}: mode is only valid on feature hooks; hook skipped", h.mode));
                    continue;
                }
                plan.push(("pr", event, &feature), &h, &config, &vars_pr, &context);
            }
        }
        Ok(plan)
    }

    /// The plan for `hooks test <event> --feature <name>` (Go `HookTestRunsForFeature`).
    /// `scope` is already validated and is not `pr`.
    pub fn hook_test_plan_feature(&self, name: &str, event: &str, scope: &str) -> Result<TestPlan> {
        let name = name.trim();
        let config = self.config()?;
        let tr = self.tracking()?;
        let Some(fi) = features_of(&tr)
            .iter()
            .position(|f| text(f, "name") == name)
        else {
            return Err(feature_not_found(name, &tr));
        };
        let feature_value = &features_of(&tr)[fi];
        let ctx = self.stamp_feature_counts(
            name,
            Context {
                event: event.into(),
                feature: name.into(),
                config_dir: self.dir().to_string_lossy().into_owned(),
                ..Context::default()
            },
        )?;
        let vars = merge_vars(&[&vars_of(&config), &vars_of(feature_value)]);
        let counts = self.test_feature_counts(feature_value);
        let mut plan = TestPlan::new(ctx.clone(), counts.3, counts);
        let is_feature_event = FEATURE_EVENTS.contains(&event);
        let want = |sc: &str| scope == "all" || scope == sc;
        if want("global") {
            for h in hooks_of(&config, event) {
                if !h.mode.is_empty() {
                    plan.skip("global", event, &h, format!("global hook with mode {:?}: mode is only valid on feature hooks; hook skipped", h.mode));
                    continue;
                }
                plan.push(("global", event, name), &h, &config, &vars, &ctx);
            }
        }
        if want("feature") {
            for (ordinal, h) in hooks_of(feature_value, event).iter().enumerate() {
                if !matches!(h.mode.as_str(), "" | "per_pr" | "feature") {
                    plan.skip(
                        "feature",
                        event,
                        h,
                        format!(
                            "invalid hook mode {:?} at ordinal {ordinal}: hook skipped",
                            h.mode
                        ),
                    );
                    continue;
                }
                if h.mode == "per_pr" && is_feature_event {
                    plan.skip("feature", event, h, format!("feature hook with mode {:?} at ordinal {ordinal} on a feature event: per_pr is not valid on feature-event hooks; hook skipped", h.mode));
                    continue;
                }
                plan.push(("feature", event, name), h, &config, &vars, &ctx);
            }
        }
        Ok(plan)
    }

    /// The plan for `hooks test schedule <name> --pr <url>` (Go `HookTestScheduleForPR`).
    /// `url` is the PR's canonical URL.
    pub fn hook_test_plan_schedule_pr(&self, url: &str, name: &str) -> Result<TestPlan> {
        let name = validate_name(name)?;
        let config = self.config()?;
        let tr = self.tracking()?;
        let Some((fi, pi)) = find_pr(&tr, url) else {
            return Err(WriteError::usage(
                "pr_not_found",
                format!("no tracked PR matches {url:?}"),
                "",
            ));
        };
        let feature_value = &features_of(&tr)[fi];
        let pr_value = &seq_of(feature_value, "prs")[pi];
        let Some(schedule) = schedule_of(pr_value, &name) else {
            return Err(schedule_not_found(
                url,
                "",
                &name,
                pr_value.get("schedules"),
            ));
        };
        let mode = text(schedule, "mode");
        if !mode.is_empty() {
            return Err(WriteError::usage(
                "invalid_schedule_mode",
                format!(
                    "PR schedule {name:?} carries mode {mode:?}: mode is only valid on feature schedules; schedule skipped"
                ),
                "Remove the mode field from the PR schedule in tracking.yaml",
            ));
        }
        let context = self.hook_context(url, SCHEDULE_DUE)?;
        let feature = text(feature_value, "name");
        let vars = merge_vars(&[
            &vars_of(&config),
            &vars_of(feature_value),
            &vars_of(pr_value),
        ]);
        let counts = self.test_feature_counts(feature_value);
        let snapshot_missing = show(self.dir(), url, self.now())
            .map(|v| v.snapshot.is_none())
            .unwrap_or(true);
        let ctx = Context {
            schedule: name.clone(),
            ..context
        };
        let mut plan = TestPlan::new(ctx.clone(), snapshot_missing, counts);
        if snapshot_missing {
            plan.empty_fields = empty_test_fields(&ctx);
        }
        for h in actions_of(schedule) {
            plan.push(("pr", SCHEDULE_DUE, &feature), &h, &config, &vars, &ctx);
        }
        Ok(plan)
    }

    /// The plan for `hooks test schedule <name> --feature <name>` (Go
    /// `HookTestScheduleForFeature`). Mode `feature` (the default) gives one run in
    /// feature context. Mode `per_pr` gives one run per OPEN, non-draft PR with a snapshot.
    pub fn hook_test_plan_schedule_feature(&self, feature: &str, name: &str) -> Result<TestPlan> {
        let name = validate_name(name)?;
        let feature = feature.trim();
        if feature.is_empty() || feature.contains(['\r', '\n', '\t']) {
            return Err(WriteError::usage(
                "usage_error",
                format!("invalid feature name {feature:?}: must not contain line breaks or tabs"),
                "",
            ));
        }
        let config = self.config()?;
        let tr = self.tracking()?;
        let Some(fi) = features_of(&tr)
            .iter()
            .position(|f| text(f, "name") == feature)
        else {
            return Err(feature_not_found(feature, &tr));
        };
        let feature_value = &features_of(&tr)[fi];
        let Some(schedule) = schedule_of(feature_value, &name) else {
            return Err(schedule_not_found(
                "",
                feature,
                &name,
                feature_value.get("schedules"),
            ));
        };
        let raw_mode = text(schedule, "mode");
        if !raw_mode.is_empty() && raw_mode != "feature" && raw_mode != "per_pr" {
            return Err(WriteError::usage(
                "invalid_schedule_mode",
                format!(
                    "feature schedule {name:?} carries invalid mode {raw_mode:?} (want feature or per_pr); schedule skipped"
                ),
                "Fix the mode field in tracking.yaml",
            ));
        }
        let counts = self.test_feature_counts(feature_value);
        let ctx = self.stamp_feature_counts(
            feature,
            Context {
                event: SCHEDULE_DUE.into(),
                feature: feature.into(),
                schedule: name.clone(),
                config_dir: self.dir().to_string_lossy().into_owned(),
                ..Context::default()
            },
        )?;
        let mut plan = TestPlan::new(ctx.clone(), counts.3, counts);
        if raw_mode != "per_pr" {
            let vars = merge_vars(&[&vars_of(&config), &vars_of(feature_value)]);
            for h in actions_of(schedule) {
                plan.push(("feature", SCHEDULE_DUE, feature), &h, &config, &vars, &ctx);
            }
            return Ok(plan);
        }
        for pr in seq_of(feature_value, "prs") {
            let url = text(pr, "url");
            let live = show(self.dir(), &url, self.now())
                .ok()
                .and_then(|v| v.snapshot)
                .is_some_and(|s| s.state == "OPEN" && !s.is_draft);
            if !live {
                continue;
            }
            let Ok(pr_ctx) = self.hook_context(&url, SCHEDULE_DUE) else {
                continue;
            };
            let ctx = Context {
                schedule: name.clone(),
                ..pr_ctx
            };
            let vars = merge_vars(&[&vars_of(&config), &vars_of(feature_value), &vars_of(pr)]);
            for h in actions_of(schedule) {
                plan.push(("feature", SCHEDULE_DUE, feature), &h, &config, &vars, &ctx);
            }
        }
        Ok(plan)
    }
}

const SCHEDULE_DUE: &str = "schedule_due";

/// The schedule of one entry, by name (Go `ScheduleConfig`).
fn schedule_of<'a>(entry: &'a Value, name: &str) -> Option<&'a Value> {
    entry.get("schedules")?.get(name)
}

/// Go `scheduleNotFoundFor`: names the entry, then lists the schedules it has.
fn schedule_not_found(
    pr_url: &str,
    feature: &str,
    name: &str,
    schedules: Option<&Value>,
) -> WriteError {
    let mut names: Vec<String> = schedules
        .and_then(Value::as_mapping)
        .map(|m| {
            m.keys()
                .filter_map(|k| k.as_str().map(str::to_string))
                .collect()
        })
        .unwrap_or_default();
    names.sort();
    let mut msg = format!("schedule {name:?} not found");
    if !pr_url.is_empty() {
        msg += &format!(" on {pr_url}");
    } else if !feature.is_empty() {
        msg += &format!(" on feature {feature:?}");
    }
    if names.is_empty() {
        msg += "; no schedules configured";
    } else {
        msg += &format!("; known schedules: {}", names.join(", "));
    }
    WriteError::usage(
        "schedule_not_found",
        msg,
        "Run list-schedules on this entry to see its schedule names",
    )
}
