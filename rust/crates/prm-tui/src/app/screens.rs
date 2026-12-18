//! The utility screens: help, daemon status and action log. Each loads its
//! data once when it opens.

use super::App;
use super::overlay::*;
use ratatui::crossterm::event::KeyCode;

impl App {
    pub(super) fn open_help(&mut self) {
        let lines = help_static_lines();
        self.overlay = Some(Overlay::Help(Help { offset: 0, lines }));
    }

    pub(super) fn help_key(&mut self, code: KeyCode) {
        let Some(Overlay::Help(h)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc | KeyCode::Char('q') | KeyCode::Char('?') => {
                self.overlay = None;
            }
            KeyCode::Char('j') | KeyCode::Down => h.offset += 1,
            KeyCode::Char('k') | KeyCode::Up => h.offset = h.offset.saturating_sub(1),
            _ => {}
        }
    }

    pub(super) fn open_daemon(&mut self) {
        let status = match self.fetcher.as_ref() {
            Some(c) => c.daemon_status(),
            None => Err("no GitHub client is configured".into()),
        };
        self.overlay = Some(Overlay::Daemon(Daemon { status }));
    }

    pub(super) fn daemon_key(&mut self, code: KeyCode) {
        if !matches!(self.overlay, Some(Overlay::Daemon(_))) {
            return;
        }
        match code {
            KeyCode::Esc | KeyCode::Char('q') => {
                self.overlay = None;
            }
            KeyCode::Char('p') => {
                // As Go: the status is read when the menu opens, not after a poll.
                let r = match self.fetcher.as_ref() {
                    Some(c) => c.poll_daemon(),
                    None => Err("no GitHub client is configured".into()),
                };
                self.notice = Some(match r {
                    Ok(pid) => format!("daemon poll queued (pid {pid})"),
                    Err(e) => e,
                });
            }
            _ => {}
        }
    }

    pub(super) fn open_log(&mut self, url: &str) {
        let u = url.to_string();
        let entries = match self.fetcher.as_ref() {
            Some(c) => c.action_log(&u),
            None => Err("no GitHub client is configured".into()),
        };
        self.overlay = Some(Overlay::Log(Log {
            url: u,
            entries,
            offset: 0,
        }));
    }

    pub(super) fn log_key(&mut self, code: KeyCode) {
        let Some(Overlay::Log(l)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc | KeyCode::Char('q') => {
                self.overlay = None;
            }
            KeyCode::Char('j') | KeyCode::Down => l.offset += 1,
            KeyCode::Char('k') | KeyCode::Up => l.offset = l.offset.saturating_sub(1),
            _ => {}
        }
    }
}

/// The keymap, grouped. Each line was checked against its key handler.
pub(super) fn help_static_lines() -> Vec<(&'static str, &'static str)> {
    [
        ("", "Move"),
        ("j/k, ↑/↓", "move the selection"),
        ("tab, shift+tab", "switch tabs"),
        ("enter", "open the PR or feature, or expand a row"),
        ("space", "expand a row of several PRs"),
        ("esc", "back one screen, or close an overlay"),
        ("/", "search this tab"),
        ("g/G", "top, bottom (PR overview and diff)"),
        ("", ""),
        ("", "PR"),
        ("a", "approve (composer: ctrl+s submits, esc cancels)"),
        ("m", "merge, after a live preflight"),
        ("S", "mark self-reviewed"),
        ("T", "mark team-asked"),
        (
            "z",
            "snooze menu: 1h, 1d, 1w, custom days; Unsnooze when snoozed",
        ),
        ("x", "untrack the PR (confirm; GitHub is untouched)"),
        ("[ / ]", "move up or down in the stack"),
        ("L", "action log for the selected PR"),
        ("u", "custom actions for the selected row"),
        ("r", "refresh the diff (PR diff tab)"),
        ("o", "open the selected PR in the browser"),
        ("C", "copy the selected PR URL to the clipboard"),
        ("c", "new comment (PR comments tab)"),
        ("", ""),
        ("", "Feature"),
        ("n", "new feature: name it, then paste PR URLs"),
        ("p", "add PR URLs to the selected feature"),
        ("f", "move the selected PR to another feature"),
        ("A", "archive the selected feature (confirm)"),
        ("J / K", "move the selected feature down / up"),
        ("", ""),
        ("", "App"),
        ("ctrl+k", "command palette"),
        ("?", "this keymap"),
        ("N", "notifications tab (enter opens the PR)"),
        (
            "Review",
            "tab: PRs that need your review (enter opens, z snoozes, u actions)",
        ),
        ("ctrl+k", "palette: Open config.yaml / Open tracking.yaml"),
        ("D", "daemon status"),
        (".", "queue an immediate daemon poll"),
        ("q", "quit from Home"),
        ("ctrl+c", "quit anywhere"),
        ("", ""),
        ("", "Custom keys"),
        ("config.yaml", "keybindings run like hook commands"),
        ("built-in keys", "cannot be rebound"),
    ]
    .to_vec()
}
