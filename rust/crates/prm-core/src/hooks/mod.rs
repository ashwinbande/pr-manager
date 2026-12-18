//! Owner hooks and custom actions: placeholder rendering with shell escaping,
//! execution with a timeout and process-group kill, the `actions.log` audit
//! trail, and the action queue the daemon drains (Go: `internal/hooks`,
//! `internal/daemon/action_queue.go`, `internal/core/actions_run.go`).

mod exec;
pub mod log;
mod notify;
pub mod plain;
pub mod queue;
pub mod render;
pub mod resolve;
mod runner;
mod service;
pub mod test_plan;
pub(crate) mod vars;

use std::collections::BTreeMap;

pub use exec::{EXIT_NOT_RUN, Exec, TAIL_CAP, run_shell};
pub use log::{DEFAULT_MAX_LOG_BYTES, LogEntry, LogWriter, go_json_line};
pub use notify::{
    DARWIN_SCRIPT, NOTIFY_TIMEOUT, NotifyExec, SystemNotify, helper_bundle, notify_argv,
    notify_helper_path,
};
pub use plain::{DEFAULT_NOTIFY_TITLE, effective_notify_title, render_plain_pair};
pub use queue::{QUEUE_MAX_AGE, QueuedAction, QueuedEntry, enqueue, list_queued, queue_dir};
pub use render::{
    PLACEHOLDER_ENV, RenderError, go_quote, placeholder_values, render, shell_escape,
};
pub use resolve::{
    Body, EffectiveAction, ResolvedRun, SkipReason, effective_actions, effective_timeout,
    find_effective_action, resolve_pr_event, review_actions,
};
pub use runner::{CommandResult, DEFAULT_TIMEOUT_SECONDS, Meta, Runner, current_goos};
pub use service::{ActionReceipt, PreparedAction};
pub use vars::{
    MAX_VAR_RENDER_BYTES, VarRef, VarRenderError, env_entries, first_missing_var, go_json_string,
    merge_vars, referenced_vars, render_var_value,
};

/// Resolved var values: name to YAML-shaped JSON value (Go `store.VarMap`).
pub type VarMap = BTreeMap<String, serde_json::Value>;

/// Via values recorded in `actions.log` (Go `hooks.Via*`).
pub const VIA_DAEMON: &str = "daemon";
pub const VIA_HOOKS_TEST: &str = "hooks-test";
pub const VIA_KEYBINDING: &str = "keybinding";
pub const VIA_ACTION: &str = "action";

/// Rendered command of the record logged for an event with no hooks.
pub const NO_HOOKS_RENDERED_COMMAND: &str = "event-detected (no hooks configured)";

/// `outcome` of a run skipped for an unset var (Go `OutcomeSkippedUnsetVar`).
pub const OUTCOME_SKIPPED_UNSET_VAR: &str = "skipped_unset_var";
/// `outcome` of a notify skipped for an empty body (Go `OutcomeSkippedEmpty`).
pub const OUTCOME_SKIPPED_EMPTY: &str = "skipped_empty";
