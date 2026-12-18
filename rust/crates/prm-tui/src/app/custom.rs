//! Custom actions and config keybindings from the TUI (Go:
//! `internal/tui/custom_actions.go`, `internal/tui/actions.go`
//! `runKeybindingCmd`, `internal/tui/model.go` `keybindingDoneMsg`).
//! An action is rendered here on the UI thread (local reads only). Queueing
//! it and running a keybinding command happen on a background thread, and the
//! outcome comes back as the notice.

use super::App;
use super::client::{CommandResult, PreparedAction};

/// `outcome` of a keybinding run skipped for an unset var.
const SKIPPED_UNSET_VAR: &str = prm_core::hooks::OUTCOME_SKIPPED_UNSET_VAR;

impl App {
    /// Starts a custom action on a row. A skip, or a plain action, queues at once.
    /// A confirm action opens the confirm dialog, which shows the rendered text.
    pub(super) fn start_custom_action(
        &mut self,
        url: Option<String>,
        feature: Option<String>,
        name: &str,
    ) {
        let Some(client) = self.fetcher.clone() else {
            self.notice = Some("no GitHub client is configured".into());
            return;
        };
        let prepared = match (self.on_review(), url.as_deref()) {
            (true, Some(u)) => client.prepare_review_action(u, name),
            (true, None) => Err("review actions need a PR row".into()),
            (false, _) => client.prepare_action(url.as_deref(), feature.as_deref(), name),
        };
        match prepared {
            Ok(prepared) if prepared.confirm && !prepared.skipped() => {
                self.open_custom_confirm(url, feature, prepared);
            }
            Ok(prepared) => self.run_prepared_now(prepared, false),
            Err(e) => self.notice = Some(e),
        }
    }

    /// Queues a prepared action on a background thread. Its notice shows when it returns.
    pub(super) fn run_prepared_now(&mut self, prepared: PreparedAction, confirmed: bool) {
        self.do_client_action(move |c| c.run_prepared(&prepared, confirmed));
    }

    /// Runs a config keybinding on a background thread. Its outcome becomes the notice.
    pub(super) fn run_keybinding_command(&mut self, name: &str, command: &str) {
        let pr = self.selected_pr().map(|(_, u)| u);
        let feat = self.selected_feature();
        let key = name.to_string();
        let cmd = command.to_string();
        self.do_client_action(move |c| {
            keybinding_notice(&key, c.run_keybinding(pr.as_deref(), feat.as_deref(), &cmd))
        });
    }
}

/// The notice for one keybinding run (Go `keybindingDoneMsg`). An unset var is
/// a plain notice. Other failures are errors: a service error, a command error,
/// a timeout or a non-zero exit.
pub(super) fn keybinding_notice(
    key: &str,
    run: Result<CommandResult, String>,
) -> Result<String, String> {
    let r = run.map_err(|e| format!("keybinding {key} failed: {e}"))?;
    if r.outcome == SKIPPED_UNSET_VAR {
        return Ok(format!("unset var: {}", r.var));
    }
    if !r.error.is_empty() {
        return Err(format!("keybinding {key} failed: {}", r.error));
    }
    if r.timed_out {
        return Err(format!("keybinding {key} failed: timed out"));
    }
    if r.exit_code != 0 {
        return Err(format!("keybinding {key} failed: exit {}", r.exit_code));
    }
    Ok(format!("keybinding {key} ok"))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ok(exit: i64) -> CommandResult {
        CommandResult {
            exit_code: exit,
            ..CommandResult::default()
        }
    }

    /// Go `keybindingDoneMsg` cases, in the same order Go checks them.
    #[test]
    fn keybinding_outcomes_map_to_notices() {
        let unset = CommandResult {
            outcome: SKIPPED_UNSET_VAR.into(),
            var: "repo_path".into(),
            ..CommandResult::default()
        };
        assert_eq!(
            keybinding_notice("w", Ok(unset)),
            Ok("unset var: repo_path".into())
        );
        assert_eq!(
            keybinding_notice("w", Ok(ok(0))),
            Ok("keybinding w ok".into())
        );
        assert_eq!(
            keybinding_notice("w", Ok(ok(3))),
            Err("keybinding w failed: exit 3".into())
        );
        let timed = CommandResult {
            timed_out: true,
            exit_code: -1,
            ..CommandResult::default()
        };
        assert_eq!(
            keybinding_notice("w", Ok(timed)),
            Err("keybinding w failed: timed out".into())
        );
        let errored = CommandResult {
            error: "start hook command: no sh".into(),
            ..CommandResult::default()
        };
        assert_eq!(
            keybinding_notice("w", Ok(errored)),
            Err("keybinding w failed: start hook command: no sh".into())
        );
        assert_eq!(
            keybinding_notice("w", Err("daemon down".into())),
            Err("keybinding w failed: daemon down".into())
        );
    }
}
