//! The action dialogs: approve/comment composer, merge modal, generic
//! confirms, snooze menu, move picker, new-feature/add-PRs prompts and
//! the custom-actions menu. Each dialog captures the PR URL / feature it
//! opened with, so a reload while it is open never retargets the action.

use super::App;
use super::overlay::*;
use super::pr::FetchMsg;
use ratatui::crossterm::event::{KeyCode, KeyModifiers};

// --- Composer ---------------------------------------------------------------

impl App {
    pub(super) fn open_composer(&mut self, kind: &'static str, url: &str) {
        self.overlay = Some(Overlay::Composer(Composer {
            kind,
            url: url.into(),
            buf: String::new(),
            err: None,
            busy: None,
        }));
    }

    pub(super) fn overlay_composer_key(&mut self, code: KeyCode, mods: KeyModifiers) {
        let ctrl_s = code == KeyCode::Char('s') && mods.contains(KeyModifiers::CONTROL);
        let Some(Overlay::Composer(c)) = self.overlay.as_mut() else {
            return;
        };
        // While a submit runs the text is frozen; only Esc (close) works.
        if c.busy.is_some() && code != KeyCode::Esc {
            return;
        }
        match code {
            KeyCode::Esc => {
                let kind = c.kind;
                self.overlay = None;
                self.notice = Some(format!("{kind} cancelled"));
            }
            KeyCode::Enter => c.buf.push('\n'),
            KeyCode::Backspace => {
                c.buf.pop();
            }
            KeyCode::Char(ch) if !ch.is_control() && !ctrl_s => c.buf.push(ch),
            _ => {}
        }
        if ctrl_s {
            self.submit_composer();
        }
    }

    fn submit_composer(&mut self) {
        let (kind, url, body) = match &self.overlay {
            Some(Overlay::Composer(c)) if c.busy.is_none() => {
                (c.kind, c.url.clone(), c.buf.clone())
            }
            _ => return,
        };
        if kind == "comment" && body.trim().is_empty() {
            if let Some(Overlay::Composer(c)) = self.overlay.as_mut() {
                c.err =
                    Some("comment body required — type text, Ctrl+S submits, Esc cancels".into());
            }
            return;
        }
        let label = pr_label(&url);
        let seq = self.next_seq();
        if let Some(Overlay::Composer(c)) = self.overlay.as_mut() {
            c.busy = Some(seq);
            c.err = None;
        }
        let kind = kind.to_string();
        self.run_action(seq, move |c| {
            if kind == "approve" {
                c.approve(&url, &body)?;
                Ok(format!("approved {label}"))
            } else {
                c.post_comment(&url, &body)?;
                Ok(format!("commented on {label}"))
            }
        });
    }
}

// --- Merge ------------------------------------------------------------------

impl App {
    /// Opens the merge dialog in "checking..." state. The preflight runs in the
    /// background and lands only in this dialog (matched by `seq`).
    pub(super) fn open_merge(&mut self, url: &str) {
        let seq = self.next_seq();
        let u = url.to_string();
        let no_client = self.fetcher.is_none();
        self.overlay = Some(Overlay::Merge(Merge {
            url: u.clone(),
            seq,
            pf: no_client.then(|| Err("no GitHub client is configured".into())),
            stage: 0,
            busy: None,
        }));
        if !no_client {
            let tag = u.clone();
            self.spawn(
                move |c| c.merge_preflight(&u).map(Box::new),
                move |result| FetchMsg::Preflight {
                    seq,
                    url: tag,
                    result,
                },
            );
        }
    }

    pub(super) fn merge_key(&mut self, code: KeyCode) {
        let seq = self.next_seq();
        let Some(Overlay::Merge(m)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some("merge cancelled".into());
            }
            KeyCode::Char('y') | KeyCode::Char('Y') | KeyCode::Enter => {
                // Nothing to confirm until the preflight arrives, and no second
                // submit while one runs.
                if m.busy.is_some() || !matches!(m.pf, Some(Ok(_))) {
                    return;
                }
                if m.blocked() {
                    let codes: Vec<&str> =
                        m.pf.as_ref()
                            .and_then(|p| p.as_ref().ok())
                            .map(|p| p.hard_blocks.iter().map(|b| b.code).collect())
                            .unwrap_or_default();
                    let mut msg = format!("merge blocked: {}", codes.join(", "));
                    msg += " — fix the block(s), esc to close";
                    self.notice = Some(msg);
                    return;
                }
                if m.stack_blocked() && m.stage == 0 {
                    m.stage = 1;
                    return;
                }
                let override_stack = m.stack_blocked();
                let url = m.url.clone();
                let label = pr_label(&url);
                m.busy = Some(seq);
                self.run_action(seq, move |c| {
                    c.merge(&url, override_stack)?;
                    Ok(format!("merged {label}"))
                });
            }
            _ => {}
        }
    }
}

// --- Generic confirm --------------------------------------------------------

impl App {
    pub(super) fn open_confirm(&mut self, kind: &'static str, url: &str, feature: &str) {
        self.overlay = Some(Overlay::Confirm(Confirm {
            kind,
            url: url.into(),
            feature: feature.into(),
            action_name: String::new(),
            prepared: None,
        }));
    }

    /// Opens the confirm dialog for a confirm action. It holds the prepared
    /// action, so `y` queues exactly what the dialog showed.
    pub(super) fn open_custom_confirm(
        &mut self,
        url: Option<String>,
        feature: Option<String>,
        prepared: super::client::PreparedAction,
    ) {
        self.overlay = Some(Overlay::Confirm(Confirm {
            kind: "custom-action",
            url: url.unwrap_or_default(),
            feature: feature.unwrap_or_default(),
            action_name: prepared.name.clone(),
            prepared: Some(prepared),
        }));
    }

    pub(super) fn confirm_key(&mut self, code: KeyCode) {
        let Some(Overlay::Confirm(c)) = self.overlay.as_mut() else {
            return;
        };
        let (kind, url, feature, prepared) =
            (c.kind, c.url.clone(), c.feature.clone(), c.prepared.clone());
        match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some(format!("{kind} cancelled"));
            }
            KeyCode::Char('y') | KeyCode::Char('Y') | KeyCode::Enter => {
                if code == KeyCode::Enter && kind == "quit" {
                    return; // Enter never quits by reflex
                }
                if kind == "quit" {
                    self.overlay = None;
                    self.quit = true;
                    return;
                }
                let label = pr_label(&url);
                let u = url.clone();
                let f = feature.clone();
                self.overlay = None;
                match kind {
                    "untrack" => self.do_client_action(move |c| {
                        c.untrack(&u)?;
                        Ok(format!("untracked {label}"))
                    }),
                    "archive" => {
                        let f2 = f.clone();
                        self.do_client_action(move |c| {
                            c.archive_feature(&f2)?;
                            Ok(format!("archived feature {:?}", f2))
                        })
                    }
                    "unarchive" => {
                        let f2 = f.clone();
                        self.do_client_action(move |c| {
                            c.unarchive_feature(&f2)?;
                            Ok(format!("unarchived feature {:?}", f2))
                        })
                    }
                    "rerequest" => self.do_client_action(move |c| {
                        c.re_request(&u)?;
                        Ok(format!("re-requested review on {label}"))
                    }),
                    "custom-action" => {
                        if let Some(p) = prepared {
                            self.run_prepared_now(p, true);
                        }
                    }
                    _ => {}
                }
            }
            _ => {}
        }
    }
}

// --- Snooze ----------------------------------------------------------------

impl App {
    pub(super) fn open_snooze(&mut self, url: &str) {
        let snoozed = self
            .selected_pr()
            .and_then(|(_, u)| self.all_prs().into_iter().find(|p| p.url == u).cloned())
            .is_some_and(|p| p.snoozed);
        self.overlay = Some(Overlay::Snooze(Snooze {
            url: url.into(),
            review: self.on_review(),
            snoozed,
            cursor: 0,
            custom: false,
            buf: String::new(),
            err: None,
        }));
    }

    pub(super) fn snooze_key(&mut self, code: KeyCode) {
        let Some(Overlay::Snooze(s)) = self.overlay.as_mut() else {
            return;
        };
        let review = s.review;
        if s.custom {
            match code {
                KeyCode::Esc => {
                    s.custom = false;
                    s.buf.clear();
                    s.err = None;
                }
                KeyCode::Enter => {
                    let text = s.buf.trim().to_string();
                    let days: i64 = match text.parse() {
                        Ok(d) if d > 0 && chrono::TimeDelta::try_days(d).is_some() => d,
                        _ => {
                            s.err = Some("enter a positive number of days".into());
                            return;
                        }
                    };
                    let url = s.url.clone();
                    if review {
                        self.overlay = None;
                        let span = chrono::TimeDelta::days(days);
                        self.review_snooze(&url, Some(span), "snoozed");
                        return;
                    }
                    let label = pr_label(&url);
                    self.overlay = None;
                    self.do_client_action(move |c| {
                        c.snooze_for(&url, days)?;
                        Ok(format!("snoozed {label} for {days} days"))
                    });
                }
                KeyCode::Backspace => {
                    s.buf.pop();
                }
                KeyCode::Char(ch) if !ch.is_control() => s.buf.push(ch),
                _ => {}
            }
            return;
        }
        let items = snooze_items(s.snoozed);
        match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some("snooze cancelled".into());
            }
            KeyCode::Char('j') | KeyCode::Down => {
                if s.cursor + 1 < items.len() {
                    s.cursor += 1;
                }
            }
            KeyCode::Char('k') | KeyCode::Up => {
                s.cursor = s.cursor.saturating_sub(1);
            }
            KeyCode::Enter => {
                let item = items.get(s.cursor).copied().unwrap_or("1d");
                let url = s.url.clone();
                let label = pr_label(&url);
                if review && item != "custom days…" {
                    self.overlay = None;
                    let (span, verb) = match item {
                        "Unsnooze" => (None, "unsnoozed"),
                        "1h" => (Some(chrono::TimeDelta::hours(1)), "snoozed"),
                        "1w" => (Some(chrono::TimeDelta::days(7)), "snoozed"),
                        _ => (Some(chrono::TimeDelta::days(1)), "snoozed"),
                    };
                    self.review_snooze(&url, span, verb);
                    return;
                }
                match item {
                    "custom days…" => {
                        s.custom = true;
                        s.buf.clear();
                        s.err = None;
                    }
                    "Unsnooze" => {
                        self.overlay = None;
                        self.do_client_action(move |c| {
                            c.unsnooze(&url)?;
                            Ok(format!("unsnoozed {label}"))
                        });
                    }
                    _ => {
                        let days = match item {
                            "1h" => 0, // handled below
                            "1d" => 1,
                            "1w" => 7,
                            _ => 1,
                        };
                        if item == "1h" {
                            let hours = 1i64;
                            self.overlay = None;
                            self.do_client_action(move |c| {
                                c.snooze_for(&url, 0)?;
                                let _ = hours;
                                Ok(format!("snoozed {label} for 1h"))
                            });
                        } else {
                            self.overlay = None;
                            self.do_client_action(move |c| {
                                c.snooze_for(&url, days)?;
                                Ok(format!("snoozed {label} for {days} days"))
                            });
                        }
                    }
                }
            }
            _ => {}
        }
    }
}

// --- Picker ----------------------------------------------------------------

impl App {
    pub(super) fn open_picker(&mut self, url: &str) {
        let current = self.selected_feature().unwrap_or_default();
        let items = match self.fetcher.as_ref() {
            Some(c) => c.list_features().unwrap_or_default(),
            None => Vec::new(),
        };
        self.overlay = Some(Overlay::Picker(Picker {
            url: url.into(),
            current,
            items,
            cursor: 0,
        }));
    }

    pub(super) fn picker_key(&mut self, code: KeyCode) {
        let Some(Overlay::Picker(p)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some("move cancelled".into());
            }
            KeyCode::Char('j') | KeyCode::Down => {
                if p.cursor + 1 < p.items.len() {
                    p.cursor += 1;
                }
            }
            KeyCode::Char('k') | KeyCode::Up => {
                p.cursor = p.cursor.saturating_sub(1);
            }
            KeyCode::Enter => {
                if p.items.is_empty() {
                    self.notice = Some("no features to move to".into());
                    return;
                }
                let dest = p.items[p.cursor].clone();
                let url = p.url.clone();
                let label = pr_label(&url);
                self.overlay = None;
                self.do_client_action(move |c| {
                    c.move_pr(&url, &dest)?;
                    Ok(format!("moved {label} to feature {:?}", dest))
                });
            }
            _ => {}
        }
    }
}

// --- Prompts (new feature / add PRs) ---------------------------------------

impl App {
    pub(super) fn open_prompt(&mut self) {
        self.overlay = Some(Overlay::Prompt(Prompt {
            buf: String::new(),
            err: None,
        }));
    }

    pub(super) fn prompt_key(&mut self, code: KeyCode) {
        let Some(Overlay::Prompt(p)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some("cancelled".into());
            }
            KeyCode::Enter => {
                let name = p.buf.trim().to_string();
                if name.is_empty() {
                    p.err = Some("feature name must not be empty".into());
                    return;
                }
                let pending = name.clone();
                self.overlay = Some(Overlay::Multi(Multi {
                    kind: "new-feature-urls",
                    feature: String::new(),
                    pending_feature: pending,
                    buf: String::new(),
                    err: None,
                }));
            }
            KeyCode::Backspace => {
                p.buf.pop();
            }
            KeyCode::Char(ch) if !ch.is_control() => p.buf.push(ch),
            _ => {}
        }
    }

    pub(super) fn open_multi(&mut self, kind: &'static str, feature: &str, pending: &str) {
        self.overlay = Some(Overlay::Multi(Multi {
            kind,
            feature: feature.into(),
            pending_feature: pending.into(),
            buf: String::new(),
            err: None,
        }));
    }

    pub(super) fn multi_key(&mut self, code: KeyCode, mods: KeyModifiers) {
        let ctrl_s = code == KeyCode::Char('s') && mods.contains(KeyModifiers::CONTROL);
        let Some(Overlay::Multi(m)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some("cancelled".into());
            }
            KeyCode::Enter => {
                if m.buf.lines().last().is_some_and(|l| l.trim().is_empty()) {
                    self.submit_multi();
                } else {
                    m.buf.push('\n');
                }
            }
            KeyCode::Backspace => {
                m.buf.pop();
            }
            KeyCode::Char(ch) if !ch.is_control() && !ctrl_s => m.buf.push(ch),
            _ => {}
        }
        if ctrl_s {
            self.submit_multi();
        }
    }

    fn submit_multi(&mut self) {
        let (kind, feature, pending, text) = match &self.overlay {
            Some(Overlay::Multi(m)) => (
                m.kind,
                m.feature.clone(),
                m.pending_feature.clone(),
                m.buf.clone(),
            ),
            _ => return,
        };
        let urls: Vec<String> = text
            .lines()
            .map(str::trim)
            .filter(|l| !l.is_empty())
            .map(str::to_string)
            .collect();
        if kind == "add-urls" && urls.is_empty() {
            if let Some(Overlay::Multi(m)) = self.overlay.as_mut() {
                m.err =
                    Some("no PR URLs given — paste URL(s), then a blank line (or Ctrl+S)".into());
            }
            return;
        }
        self.overlay = None;
        if kind == "new-feature-urls" {
            let name = pending.clone();
            self.do_client_action(move |c| {
                c.create_feature(&name, &urls)?;
                Ok(format!(
                    "created feature {:?} with {} PR(s)",
                    name,
                    urls.len()
                ))
            });
        } else {
            let f = feature.clone();
            self.do_client_action(move |c| {
                c.add_prs(&f, &urls)?;
                Ok(format!("added {} PR(s) to feature {:?}", urls.len(), f))
            });
        }
    }
}

// --- Custom actions menu ----------------------------------------------------

impl App {
    pub(super) fn open_custom_actions(&mut self) {
        // The notifications tab has no rows: a custom action would run with no target.
        if self.tab == super::NOTIFS {
            return;
        }
        let (url, feature) = (self.selected_pr().map(|(_, u)| u), self.selected_feature());
        let items = self
            .list_custom_actions(url.as_deref(), feature.as_deref())
            .unwrap_or_default();
        // A Review row has no tracked-row menu to fall back to: say how to add actions.
        if self.on_review() && items.is_empty() {
            self.notice = Some("no review actions: add review_actions: to config.yaml".into());
            return;
        }
        self.overlay = Some(Overlay::CustomActions(CustomActions {
            url: url.unwrap_or_default(),
            feature: feature.unwrap_or_default(),
            items,
            cursor: 0,
        }));
    }

    pub(super) fn custom_actions_key(&mut self, code: KeyCode) {
        let Some(Overlay::CustomActions(c)) = self.overlay.as_mut() else {
            return;
        };
        match code {
            KeyCode::Esc | KeyCode::Char('q') => {
                self.overlay = None;
                self.notice = Some("custom actions cancelled".into());
            }
            KeyCode::Char('j') | KeyCode::Down => {
                if c.cursor + 1 < c.items.len() {
                    c.cursor += 1;
                }
            }
            KeyCode::Char('k') | KeyCode::Up => {
                c.cursor = c.cursor.saturating_sub(1);
            }
            KeyCode::Enter => {
                if c.items.is_empty() {
                    self.notice = Some("no custom actions for this row".into());
                    return;
                }
                let (name, _confirm, _label) = c.items[c.cursor].clone();
                let url = c.url.clone();
                let feature = c.feature.clone();
                self.overlay = None;
                self.start_custom_action(
                    (!url.is_empty()).then_some(url),
                    (!feature.is_empty()).then_some(feature),
                    &name,
                );
            }
            _ => {}
        }
    }
}
