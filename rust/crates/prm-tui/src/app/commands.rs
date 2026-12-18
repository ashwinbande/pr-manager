//! Command dispatch: the palette commands and the single-key shortcuts.
//! Kept separate from the dialog key handlers to hold file sizes down.

use super::client::Client;
use super::overlay::*;
use super::pr::FetchMsg;
use super::review::REVIEW_REFUSED;
use super::{App, Screen, style::*};
use ratatui::crossterm::event::KeyCode;
use std::sync::Arc;

impl App {
    pub(super) fn list_custom_actions(
        &self,
        url: Option<&str>,
        feature: Option<&str>,
    ) -> Option<Vec<(String, bool, String)>> {
        let client = self.fetcher.as_ref()?;
        if self.on_review() {
            return client.list_review_actions().ok();
        }
        client.list_custom_actions(url, feature).ok()
    }

    /// Opens a config-dir file in the default app. The daemon may rewrite
    /// `tracking.yaml`, so edits there should be saved quickly.
    fn open_config_file(&mut self, name: &str) {
        let Some(f) = self.fetcher.clone() else {
            self.notice = Some("no GitHub client is configured".into());
            return;
        };
        self.notice = Some(match f.open_config_file(name) {
            Ok(()) => format!("opened {name} (the daemon may overwrite edits: save quickly)"),
            Err(e) => e,
        });
    }

    /// Runs a client call on a background thread. The outcome is noticed and
    /// the list reloaded when it arrives (`apply_action`).
    pub(super) fn do_client_action(
        &mut self,
        f: impl FnOnce(Arc<dyn Client>) -> Result<String, String> + Send + 'static,
    ) {
        let seq = self.next_seq();
        self.run_action(seq, f);
    }

    /// Starts a client call tagged `seq`, so a dialog can match its result.
    pub(super) fn run_action(
        &mut self,
        seq: u64,
        f: impl FnOnce(Arc<dyn Client>) -> Result<String, String> + Send + 'static,
    ) {
        if self.fetcher.is_none() {
            // Settle the dialog too: a submit must not stay busy with no result coming.
            self.apply_action(
                seq,
                Err("action failed: no GitHub client is configured".into()),
            );
            return;
        }
        self.notice = Some("working...".into());
        self.spawn(f, move |result| FetchMsg::Action { seq, result });
    }

    pub(super) fn cmd_open_in_browser(&mut self, url: &str) {
        match &self.fetcher {
            Some(f) => {
                if let Err(e) = f.open(url) {
                    self.notice = Some(one_line(&super::md::strip_escapes(&e)));
                }
            }
            None => self.notice = Some("no GitHub client is configured".into()),
        }
    }

    /// Puts `text` on the system clipboard. macOS uses `pbcopy`.
    #[cfg(not(test))]
    fn copy_text(text: &str) -> Result<(), String> {
        #[cfg(target_os = "macos")]
        {
            use std::io::Write;
            use std::process::{Command, Stdio};
            let mut child = Command::new("pbcopy")
                .stdin(Stdio::piped())
                .spawn()
                .map_err(|e| format!("pbcopy: {e}"))?;
            {
                let stdin = child
                    .stdin
                    .as_mut()
                    .ok_or_else(|| "pbcopy: no stdin".to_string())?;
                stdin
                    .write_all(text.as_bytes())
                    .map_err(|e| format!("pbcopy: {e}"))?;
            }
            let status = child.wait().map_err(|e| format!("pbcopy: {e}"))?;
            if status.success() {
                Ok(())
            } else {
                Err("pbcopy exited with an error".into())
            }
        }
        #[cfg(not(target_os = "macos"))]
        {
            let _ = text;
            Err("clipboard copy is supported on macOS".into())
        }
    }

    #[cfg(test)]
    fn copy_text(_text: &str) -> Result<(), String> {
        Ok(())
    }

    pub(super) fn run_cmd(&mut self, cmd: Cmd) {
        let pr = self.selected_pr();
        let feat = self.selected_feature();
        if self.on_review() {
            // A Review row has no tracking: tracking-only actions are refused here.
            let tracked_only = matches!(
                cmd,
                Cmd::Untrack
                    | Cmd::SelfReviewed
                    | Cmd::UnSelfReviewed
                    | Cmd::TeamAsked
                    | Cmd::StackUp
                    | Cmd::StackDown
                    | Cmd::MoveTo
                    | Cmd::Merge
            );
            if tracked_only {
                self.notice = Some(REVIEW_REFUSED.into());
                return;
            }
            if let (Cmd::Unsnooze, Some((_, url))) = (cmd, &pr) {
                self.review_snooze(url, None, "unsnoozed");
                return;
            }
        }
        match cmd {
            Cmd::Open => {
                if let Some((_, url)) = pr {
                    self.cmd_open_in_browser(&url);
                }
            }
            Cmd::CopyUrl => {
                if let Some((_, url)) = pr {
                    match Self::copy_text(&url) {
                        Ok(()) => self.notice = Some("copied PR URL".into()),
                        Err(e) => self.notice = Some(format!("copy failed: {e}")),
                    }
                } else {
                    self.notice = Some("select a PR first".into());
                }
            }
            Cmd::RefreshDiff => {
                if matches!(self.stack.last(), Some(Screen::Pr(_)))
                    && let Some((_, url)) = pr
                {
                    self.switch_tab_to(1);
                    self.start_diff(&url);
                } else {
                    self.notice = Some("refresh diff needs the PR screen open".into());
                }
            }
            Cmd::Approve => {
                if let Some((_, url)) = pr {
                    self.open_composer("approve", &url);
                } else {
                    self.notice = Some("select a PR first".into());
                }
            }
            Cmd::Merge => {
                if let Some((_, url)) = pr {
                    self.open_merge(&url);
                } else {
                    self.notice = Some("select a PR first".into());
                }
            }
            Cmd::ReRequest => {
                if let Some((_, url)) = pr {
                    self.open_confirm("rerequest", &url, "");
                }
            }
            Cmd::SelfReviewed => {
                if let Some((_, url)) = pr {
                    let u = url.clone();
                    let label = pr_label(&url);
                    self.do_client_action(move |c| {
                        c.mark_self_reviewed(&u)?;
                        Ok(format!("marked {label} self-reviewed"))
                    });
                }
            }
            Cmd::UnSelfReviewed => {
                if let Some((_, url)) = pr {
                    let u = url.clone();
                    let label = pr_label(&url);
                    self.do_client_action(move |c| {
                        c.unmark_self_reviewed(&u)?;
                        Ok(format!("unmarked {label} self-reviewed"))
                    });
                }
            }
            Cmd::TeamAsked => {
                if let Some((_, url)) = pr {
                    let u = url.clone();
                    let label = pr_label(&url);
                    self.do_client_action(move |c| {
                        c.mark_team_asked(&u)?;
                        Ok(format!("marked {label} team-asked"))
                    });
                }
            }
            Cmd::Snooze => {
                if let Some((_, url)) = pr {
                    self.open_snooze(&url);
                }
            }
            Cmd::Unsnooze => {
                if let Some((_, url)) = pr {
                    let u = url.clone();
                    let label = pr_label(&url);
                    self.do_client_action(move |c| {
                        c.unsnooze(&u)?;
                        Ok(format!("unsnoozed {label}"))
                    });
                }
            }
            Cmd::StackUp => {
                if let Some((_, url)) = pr {
                    let u = url.clone();
                    let pos = self.pr_stack(&u).map(|s| s + 1).unwrap_or(1);
                    self.do_client_action(move |c| {
                        c.set_stack(&u, pos)?;
                        Ok(format!(
                            "moved {} up in stack (position {pos})",
                            pr_label(&u)
                        ))
                    });
                }
            }
            Cmd::StackDown => {
                if let Some((_, url)) = pr {
                    let u = url.clone();
                    let pos = self.pr_stack(&u).map(|s| s.saturating_sub(1)).unwrap_or(0);
                    self.do_client_action(move |c| {
                        c.set_stack(&u, pos)?;
                        Ok(format!(
                            "moved {} down in stack (position {pos})",
                            pr_label(&u)
                        ))
                    });
                }
            }
            Cmd::MoveTo => {
                if let Some((_, url)) = pr {
                    self.open_picker(&url);
                }
            }
            Cmd::Untrack => {
                if let Some((_, url)) = pr {
                    self.open_confirm("untrack", &url, "");
                }
            }
            Cmd::NewFeature => self.open_prompt(),
            Cmd::AddPRs => {
                if let Some(f) = feat {
                    self.open_multi("add-urls", &f, "");
                } else {
                    self.notice = Some("select a feature first".into());
                }
            }
            Cmd::Archive => {
                if let Some(f) = feat {
                    self.open_confirm("archive", "", &f);
                }
            }
            Cmd::Unarchive => {
                if let Some(f) = feat {
                    self.open_confirm("unarchive", "", &f);
                }
            }
            Cmd::FeatureUp => {
                if let Some(f) = feat {
                    let name = f.clone();
                    self.do_client_action(move |c| {
                        c.move_feature(&name, -1)?;
                        Ok(format!("moved feature {:?} up", name))
                    });
                }
            }
            Cmd::FeatureDown => {
                if let Some(f) = feat {
                    let name = f.clone();
                    self.do_client_action(move |c| {
                        c.move_feature(&name, 1)?;
                        Ok(format!("moved feature {:?} down", name))
                    });
                }
            }
            Cmd::DaemonStatus => self.open_daemon(),
            Cmd::PollNow => self.do_client_action(|c| {
                let pid = c.poll_daemon()?;
                Ok(format!("daemon poll queued (pid {pid})"))
            }),
            Cmd::ActionLog => {
                if let Some((_, url)) = pr {
                    self.open_log(&url);
                }
            }
            Cmd::Notifications => self.show_notifications(),
            Cmd::OpenConfig => self.open_config_file("config.yaml"),
            Cmd::OpenTracking => self.open_config_file("tracking.yaml"),
            Cmd::Help => self.open_help(),
            Cmd::Quit => self.open_confirm("quit", "", ""),
            Cmd::CustomAction(i) => {
                let (url, feature) = (pr.as_ref().map(|(_, u)| u.clone()), feat.clone());
                let actions = self.list_custom_actions(url.as_deref(), feature.as_deref());
                if let Some(actions) = actions
                    && let Some((name, _confirm, _label)) = actions.get(i).cloned()
                {
                    self.start_custom_action(url, feature, &name);
                }
            }
        }
    }
}

impl App {
    /// Handles one of the single-key action shortcuts; returns true if handled.
    pub(super) fn shortcut_key(&mut self, code: KeyCode) -> bool {
        match code {
            KeyCode::Char('?') => {
                self.open_help();
                true
            }
            KeyCode::Char('D') => {
                self.open_daemon();
                true
            }
            KeyCode::Char('N') => {
                self.show_notifications();
                true
            }
            KeyCode::Char('L') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_log(&url);
                }
                true
            }
            KeyCode::Char('A') => {
                if let Some(f) = self.selected_feature() {
                    self.open_confirm("archive", "", &f);
                }
                true
            }
            KeyCode::Char('o') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_in_browser(&url);
                }
                true
            }
            KeyCode::Char('C') => {
                self.run_cmd(Cmd::CopyUrl);
                true
            }
            KeyCode::Char('u') => {
                self.open_custom_actions();
                true
            }
            KeyCode::Char('a') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_composer("approve", &url);
                }
                true
            }
            KeyCode::Char('m') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_merge(&url);
                }
                true
            }
            KeyCode::Char('z') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_snooze(&url);
                }
                true
            }
            KeyCode::Char('x') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_confirm("untrack", &url, "");
                }
                true
            }
            KeyCode::Char('f') => {
                if let Some((_, url)) = self.selected_pr() {
                    self.open_picker(&url);
                }
                true
            }
            KeyCode::Char('n') => {
                self.open_prompt();
                true
            }
            KeyCode::Char('p') => {
                if let Some(f) = self.selected_feature() {
                    self.open_multi("add-urls", &f, "");
                }
                true
            }
            KeyCode::Char('S') => {
                if let Some((_, url)) = self.selected_pr() {
                    let u = url.clone();
                    let label = pr_label(&url);
                    self.do_client_action(move |c| {
                        c.mark_self_reviewed(&u)?;
                        Ok(format!("marked {label} self-reviewed"))
                    });
                }
                true
            }
            KeyCode::Char('T') => {
                if let Some((_, url)) = self.selected_pr() {
                    let u = url.clone();
                    let label = pr_label(&url);
                    self.do_client_action(move |c| {
                        c.mark_team_asked(&u)?;
                        Ok(format!("marked {label} team-asked"))
                    });
                }
                true
            }
            KeyCode::Char('[') => {
                if let Some((_, url)) = self.selected_pr() {
                    let u = url.clone();
                    let pos = self.pr_stack(&u).map(|s| s + 1).unwrap_or(1);
                    self.do_client_action(move |c| {
                        c.set_stack(&u, pos)?;
                        Ok(format!("moved {} up (position {pos})", pr_label(&u)))
                    });
                }
                true
            }
            KeyCode::Char(']') => {
                if let Some((_, url)) = self.selected_pr() {
                    let u = url.clone();
                    let pos = self.pr_stack(&u).map(|s| s.saturating_sub(1)).unwrap_or(0);
                    self.do_client_action(move |c| {
                        c.set_stack(&u, pos)?;
                        Ok(format!("moved {} down (position {pos})", pr_label(&u)))
                    });
                }
                true
            }
            KeyCode::Char('.') => {
                self.do_client_action(|c| {
                    c.poll_daemon()?;
                    Ok("poll queued".into())
                });
                true
            }
            KeyCode::Char('J') => {
                if let Some(f) = self.selected_feature() {
                    let name = f.clone();
                    self.do_client_action(move |c| {
                        c.move_feature(&name, 1)?;
                        Ok(format!("moved feature {:?} down", name))
                    });
                }
                true
            }
            KeyCode::Char('K') => {
                if let Some(f) = self.selected_feature() {
                    let name = f.clone();
                    self.do_client_action(move |c| {
                        c.move_feature(&name, -1)?;
                        Ok(format!("moved feature {:?} up", name))
                    });
                }
                true
            }
            _ => false,
        }
    }
}
