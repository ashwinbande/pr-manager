//! Runs one hook command, custom action or notify, and appends its audit
//! record (Go: `internal/hooks/hooks.go` `runCmd`, `runNotify`,
//! `executeRenderedCmd`, `executeRenderedNotify`, `envForScope`).

use super::exec::{EXIT_NOT_RUN, run_shell};
use super::log::{LogEntry, LogWriter};
use super::notify::{NotifyExec, helper_bundle, notify_argv, notify_helper_path};
use super::plain::{effective_notify_title, render_plain_pair};
use super::render::{RenderError, render};
use super::vars::env_entries;
use super::{
    NO_HOOKS_RENDERED_COMMAND, OUTCOME_SKIPPED_EMPTY, OUTCOME_SKIPPED_UNSET_VAR, PLACEHOLDER_ENV,
    VarMap,
};
use crate::engine::Context;
use chrono::{DateTime, Utc};
use std::path::PathBuf;
use std::time::{Duration, Instant};

/// Timeout when neither the hook nor `hook_defaults` sets one (Go `DefaultTimeoutSeconds`).
pub const DEFAULT_TIMEOUT_SECONDS: i64 = 30;

/// Who ran a command, and for what. Written to every `actions.log` record.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Meta {
    pub via: String,
    pub scope: String,
    pub feature: String,
    pub schedule: String,
    pub action: String,
}

/// Outcome of one run. `outcome` and `var` are set for an unset-var skip or an
/// empty-notify skip. `error` is set for a render, spawn or log failure.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct CommandResult {
    pub outcome: String,
    pub var: String,
    pub command: String,
    pub rendered_command: String,
    pub kind: String,
    pub notify_title: String,
    pub notify_body: String,
    pub rendered_notify_title: String,
    pub exit_code: i64,
    pub timed_out: bool,
    pub duration_ms: i64,
    pub stdout_tail: String,
    pub stderr_tail: String,
    pub error: String,
}

/// Runs hook work for one config dir and appends to its `actions.log`.
pub struct Runner {
    pub dir: PathBuf,
    pub log: LogWriter,
    pub notify: Box<dyn NotifyExec>,
    /// Fixed clock for tests; `None` is the system clock.
    pub now: Option<DateTime<Utc>>,
    /// Target OS for notify argv, Go `GOOS` names (`darwin`, `linux`).
    pub os: &'static str,
    /// Bundled helper that shows notifications on darwin, when found (Go `notifyHelperBinary`).
    pub helper: Option<PathBuf>,
}

impl Runner {
    /// A runner whose log is `<dir>/actions.log`.
    pub fn new(dir: impl Into<PathBuf>, notify: Box<dyn NotifyExec>) -> Self {
        let dir = dir.into();
        Self {
            log: LogWriter::new(dir.join("actions.log")),
            dir,
            notify,
            now: None,
            os: current_goos(),
            helper: notify_helper_path(
                std::env::var("PR_MANAGER_NOTIFY_HELPER").ok().as_deref(),
                std::env::current_exe().ok().as_deref(),
            ),
        }
    }

    fn ts(&self) -> String {
        crate::rfc3339_nano(&self.now.unwrap_or_else(Utc::now))
    }

    /// `KEY=value` env for one run: the owner's env without any inherited
    /// `PR_MANAGER_*`, the fixed placeholders, `PR_MANAGER_SCOPE` when set,
    /// then the var entries (Go `envForScope`).
    pub fn env_for(ctx: &Context, vars: &VarMap, scope: &str) -> Vec<String> {
        let values = super::render::placeholder_values(ctx);
        let mut env: Vec<String> = std::env::vars()
            .map(|(k, v)| format!("{k}={v}"))
            .filter(|kv| !kv.starts_with("PR_MANAGER_"))
            .collect();
        for (placeholder, name) in PLACEHOLDER_ENV {
            env.push(format!(
                "{name}={}",
                values.get(placeholder).map_or("", String::as_str)
            ));
        }
        if !scope.is_empty() {
            env.push(format!("PR_MANAGER_SCOPE={scope}"));
        }
        env.extend(env_entries(vars));
        env
    }

    /// Context with the config dir filled in when the caller left it empty.
    fn with_dir(&self, ctx: &Context) -> Context {
        let mut c = ctx.clone();
        if c.config_dir.is_empty() {
            c.config_dir = self.dir.to_string_lossy().into_owned();
        }
        c
    }

    fn append(&self, entry: LogEntry, result: &mut CommandResult) {
        if let Err(e) = self.log.append(&entry) {
            let msg = format!("log append: {e}");
            result.error = if result.error.is_empty() {
                msg
            } else {
                format!("{}; {msg}", result.error)
            };
        }
    }

    /// The record for a run that did not execute, logged with `rendered_command` empty.
    fn skip_entry(
        &self,
        ctx: &Context,
        meta: &Meta,
        command: &str,
        outcome: &str,
        var: &str,
    ) -> LogEntry {
        LogEntry {
            ts: self.ts(),
            event: ctx.event.clone(),
            pr_url: ctx.pr_url.clone(),
            rendered_command: String::new(),
            exit_code: EXIT_NOT_RUN,
            via: meta.via.clone(),
            scope: meta.scope.clone(),
            feature: meta.feature.clone(),
            schedule: meta.schedule.clone(),
            outcome: outcome.into(),
            var: var.into(),
            command: command.into(),
            ..LogEntry::default()
        }
    }

    /// Renders `template` against `ctx` and `vars`, then runs it. An unset var
    /// skips the run and logs it. Any other render failure stops the run with
    /// an error and nothing executes (Go `runCmd`).
    pub fn run_command(
        &self,
        template: &str,
        ctx: &Context,
        timeout_secs: i64,
        vars: &VarMap,
        meta: &Meta,
    ) -> CommandResult {
        let ctx = self.with_dir(ctx);
        let mut result = CommandResult {
            command: template.into(),
            exit_code: EXIT_NOT_RUN,
            ..CommandResult::default()
        };
        match render(template, &ctx, vars) {
            Ok(rendered) => {
                result.rendered_command = rendered.clone();
                self.run_rendered(
                    template,
                    &rendered,
                    &ctx,
                    timeout_secs,
                    vars,
                    meta,
                    &mut result,
                );
            }
            Err(RenderError::UnsetVar { var, .. }) => {
                result.outcome = OUTCOME_SKIPPED_UNSET_VAR.into();
                result.var = var.clone();
                let entry = self.skip_entry(&ctx, meta, template, OUTCOME_SKIPPED_UNSET_VAR, &var);
                self.append(entry, &mut result);
            }
            Err(RenderError::Failed(msg)) => result.error = msg,
        }
        result
    }

    /// Runs an already rendered command (Go `RunRenderedCommand`). Used by the
    /// queue drain, which renders at enqueue time.
    pub fn run_rendered_command(
        &self,
        template: &str,
        rendered: &str,
        ctx: &Context,
        timeout_secs: i64,
        vars: &VarMap,
        meta: &Meta,
    ) -> CommandResult {
        let ctx = self.with_dir(ctx);
        let mut result = CommandResult {
            command: template.into(),
            rendered_command: rendered.into(),
            exit_code: EXIT_NOT_RUN,
            ..CommandResult::default()
        };
        self.run_rendered(
            template,
            rendered,
            &ctx,
            timeout_secs,
            vars,
            meta,
            &mut result,
        );
        result
    }

    #[allow(clippy::too_many_arguments)]
    fn run_rendered(
        &self,
        _template: &str,
        rendered: &str,
        ctx: &Context,
        timeout_secs: i64,
        vars: &VarMap,
        meta: &Meta,
        result: &mut CommandResult,
    ) {
        let secs = if timeout_secs > 0 {
            timeout_secs
        } else {
            DEFAULT_TIMEOUT_SECONDS
        };
        let env = Self::env_for(ctx, vars, &meta.scope);
        let out = run_shell(rendered, &self.dir, &env, Duration::from_secs(secs as u64));
        result.exit_code = out.exit_code;
        result.timed_out = out.timed_out;
        result.duration_ms = out.duration_ms;
        result.stdout_tail = out.stdout_tail.clone();
        result.stderr_tail = out.stderr_tail.clone();
        if let Some(e) = out.error {
            result.error = e;
        }
        let entry = LogEntry {
            ts: self.ts(),
            event: ctx.event.clone(),
            pr_url: ctx.pr_url.clone(),
            rendered_command: rendered.into(),
            exit_code: out.exit_code,
            timed_out: out.timed_out,
            duration_ms: out.duration_ms,
            stdout_tail: out.stdout_tail,
            stderr_tail: out.stderr_tail,
            via: meta.via.clone(),
            scope: meta.scope.clone(),
            feature: meta.feature.clone(),
            schedule: meta.schedule.clone(),
            action: meta.action.clone(),
            ..LogEntry::default()
        };
        self.append(entry, result);
    }

    /// Runs an already rendered notify (Go `RunRenderedNotify`, used by the queue
    /// drain). `title` and `body` are the raw templates, `rendered_*` the frozen values.
    #[allow(clippy::too_many_arguments)]
    pub fn run_rendered_notify(
        &self,
        title: &str,
        body: &str,
        rendered_title: &str,
        rendered_body: &str,
        ctx: &Context,
        vars: &VarMap,
        meta: &Meta,
    ) -> CommandResult {
        let ctx = self.with_dir(ctx);
        let mut result = CommandResult {
            kind: "notify".into(),
            notify_title: title.into(),
            notify_body: body.into(),
            exit_code: EXIT_NOT_RUN,
            ..CommandResult::default()
        };
        self.execute_notify(rendered_title, rendered_body, &ctx, vars, meta, &mut result);
        result
    }

    /// Shows a notification with no log record (Go `Runner.Notify`). Returns the
    /// notifier's exit code and error text. The caller writes any record.
    pub fn notify_plain(
        &self,
        title: &str,
        body: &str,
        ctx: &Context,
        vars: &VarMap,
        meta: &Meta,
    ) -> (i64, String) {
        let env = Self::notify_env(&self.with_dir(ctx), vars, meta, title, body);
        self.send_notify(title, body, &env)
    }

    /// Env for one notify: the run env plus the text and the PR URL. The URL is
    /// always set (empty without a PR), so an inherited value never leaks.
    fn notify_env(
        ctx: &Context,
        vars: &VarMap,
        meta: &Meta,
        title: &str,
        body: &str,
    ) -> Vec<String> {
        let mut env = Self::env_for(ctx, vars, &meta.scope);
        env.push(format!("PR_MANAGER_NOTIFY_TITLE={title}"));
        env.push(format!("PR_MANAGER_NOTIFY_BODY={body}"));
        env.push(format!("PR_MANAGER_NOTIFY_URL={}", ctx.pr_url));
        env
    }

    /// Shows one notification: the bundled helper on darwin when found, else
    /// osascript. A helper that exits non-zero or cannot start is followed by one
    /// osascript run, and that result is reported. A blank body skips the helper:
    /// it reads an empty body as a click launch and waits.
    fn send_notify(&self, title: &str, body: &str, env: &[String]) -> (i64, String) {
        if let (Some(helper), "darwin", false) = (&self.helper, self.os, body.trim().is_empty()) {
            if let Some(bundle) = helper_bundle(helper) {
                self.notify.prepare_helper(bundle);
            }
            let argv = [helper.to_string_lossy().into_owned()];
            let (code, err) = self.notify.exec(&argv, env);
            if code == 0 {
                return (code, err);
            }
        }
        match notify_argv(self.os, title, body) {
            Err(e) => (EXIT_NOT_RUN, e),
            Ok(argv) => self.notify.exec(&argv, env),
        }
    }

    /// Runs a notify: renders plain title and body, skips on an unset var or an
    /// empty body, then shows it through the notifier (Go `runNotify`).
    pub fn run_notify(
        &self,
        title: &str,
        body: &str,
        ctx: &Context,
        vars: &VarMap,
        meta: &Meta,
    ) -> CommandResult {
        let ctx = self.with_dir(ctx);
        let mut result = CommandResult {
            kind: "notify".into(),
            notify_title: title.into(),
            notify_body: body.into(),
            exit_code: EXIT_NOT_RUN,
            ..CommandResult::default()
        };
        let notify_entry = |rendered_title: &str, outcome: &str, var: &str| LogEntry {
            ts: self.ts(),
            event: ctx.event.clone(),
            pr_url: ctx.pr_url.clone(),
            rendered_notify_title: rendered_title.into(),
            exit_code: EXIT_NOT_RUN,
            via: meta.via.clone(),
            scope: meta.scope.clone(),
            feature: meta.feature.clone(),
            schedule: meta.schedule.clone(),
            outcome: outcome.into(),
            var: var.into(),
            kind: "notify".into(),
            notify_title: title.into(),
            notify_body: body.into(),
            ..LogEntry::default()
        };
        match render_plain_pair(title, body, &ctx, vars) {
            Err(RenderError::UnsetVar { var, .. }) => {
                result.outcome = OUTCOME_SKIPPED_UNSET_VAR.into();
                result.var = var.clone();
                let entry = notify_entry("", OUTCOME_SKIPPED_UNSET_VAR, &var);
                self.append(entry, &mut result);
            }
            Err(RenderError::Failed(msg)) => result.error = msg,
            Ok((rt, rb)) if rb.trim().is_empty() => {
                result.outcome = OUTCOME_SKIPPED_EMPTY.into();
                if !rt.trim().is_empty() {
                    result.rendered_notify_title = rt.clone();
                }
                let entry = notify_entry(
                    &result.rendered_notify_title.clone(),
                    OUTCOME_SKIPPED_EMPTY,
                    "",
                );
                self.append(entry, &mut result);
            }
            Ok((rt, rb)) => {
                let effective = effective_notify_title(&rt);
                self.execute_notify(&effective, &rb, &ctx, vars, meta, &mut result);
            }
        }
        result
    }

    fn execute_notify(
        &self,
        title: &str,
        body: &str,
        ctx: &Context,
        vars: &VarMap,
        meta: &Meta,
        result: &mut CommandResult,
    ) {
        result.rendered_notify_title = title.into();
        result.rendered_command = body.into();
        let started = Instant::now();
        let env = Self::notify_env(ctx, vars, meta, title, body);
        let (code, err) = self.send_notify(title, body, &env);
        result.exit_code = code;
        result.duration_ms = started.elapsed().as_millis() as i64;
        if !err.is_empty() {
            result.error = err;
        }
        let entry = LogEntry {
            ts: self.ts(),
            event: ctx.event.clone(),
            pr_url: ctx.pr_url.clone(),
            rendered_command: body.into(),
            rendered_notify_title: title.into(),
            kind: "notify".into(),
            notify_title: result.notify_title.clone(),
            notify_body: result.notify_body.clone(),
            exit_code: code,
            duration_ms: result.duration_ms,
            via: meta.via.clone(),
            scope: meta.scope.clone(),
            feature: meta.feature.clone(),
            schedule: meta.schedule.clone(),
            action: meta.action.clone(),
            ..LogEntry::default()
        };
        self.append(entry, result);
    }

    /// Logs the synthesised record for an event with no hooks (Go `RunEvent`
    /// no-hooks branch). The record makes the event visible in the log.
    pub fn log_no_hooks(&self, ctx: &Context, via: &str) -> Result<(), String> {
        let ctx = self.with_dir(ctx);
        self.log.append(&LogEntry {
            ts: self.ts(),
            event: ctx.event.clone(),
            pr_url: ctx.pr_url.clone(),
            rendered_command: NO_HOOKS_RENDERED_COMMAND.into(),
            exit_code: EXIT_NOT_RUN,
            via: via.into(),
            scope: "none".into(),
            feature: ctx.feature.clone(),
            schedule: ctx.schedule.clone(),
            ..LogEntry::default()
        })
    }
}

/// Go's `GOOS` name for this build.
pub fn current_goos() -> &'static str {
    if cfg!(target_os = "macos") {
        "darwin"
    } else {
        std::env::consts::OS
    }
}
