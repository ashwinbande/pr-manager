//! The single modal overlay at a time: command palette, dialogs and the
//! utility screens (help, daemon, log). Every dialog
//! captures the PR URL / feature it opened with, so a reload while the
//! dialog is open never retargets the action.

use super::{App, NOTIFS, REVIEW, Screen, home};
use prm_core::MergePreflight;
use ratatui::crossterm::event::{KeyCode, KeyModifiers};

pub(super) const FEATURES: usize = 2;

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Cmd {
    Open,
    CopyUrl,
    RefreshDiff,
    Approve,
    Merge,
    ReRequest,
    SelfReviewed,
    UnSelfReviewed,
    TeamAsked,
    Snooze,
    Unsnooze,
    StackUp,
    StackDown,
    MoveTo,
    Untrack,
    NewFeature,
    AddPRs,
    Archive,
    Unarchive,
    FeatureUp,
    FeatureDown,
    DaemonStatus,
    PollNow,
    ActionLog,
    Notifications,
    Help,
    OpenConfig,
    OpenTracking,
    Quit,
    CustomAction(usize),
}

impl Cmd {
    /// The single key that does the same thing, shown dim in the palette. Empty when none.
    fn key(self) -> &'static str {
        match self {
            Cmd::RefreshDiff => "r",
            Cmd::CopyUrl => "C",
            Cmd::Approve => "a",
            Cmd::Merge => "m",
            Cmd::SelfReviewed => "S",
            Cmd::TeamAsked => "T",
            Cmd::Snooze | Cmd::Unsnooze => "z",
            Cmd::StackUp => "[",
            Cmd::StackDown => "]",
            Cmd::MoveTo => "f",
            Cmd::Untrack => "x",
            Cmd::NewFeature => "n",
            Cmd::AddPRs => "p",
            Cmd::Archive => "A",
            Cmd::FeatureUp => "K",
            Cmd::FeatureDown => "J",
            Cmd::DaemonStatus => "D",
            Cmd::PollNow => ".",
            Cmd::ActionLog => "L",
            Cmd::Notifications => "N",
            Cmd::Help => "?",
            Cmd::Quit => "q",
            Cmd::Open
            | Cmd::ReRequest
            | Cmd::UnSelfReviewed
            | Cmd::Unarchive
            | Cmd::OpenConfig
            | Cmd::OpenTracking
            | Cmd::CustomAction(_) => "",
        }
    }
}

pub(super) struct PaletteEntry {
    pub label: String,
    pub filter: String,
    pub cmd: Cmd,
    pub key: &'static str,
    pub pr: bool,
    pub feat: bool,
}

// --- Overlay states ---------------------------------------------------------

pub(super) struct Palette {
    pub query: String,
    pub cursor: usize,
    pub entries: Vec<PaletteEntry>,
    /// Indices into `entries` that match the query and the current selection.
    pub filtered: Vec<usize>,
}

pub(super) struct Composer {
    pub kind: &'static str,
    pub url: String,
    pub buf: String,
    pub err: Option<String>,
    /// Seq of the submit in flight. The text is kept until the submit succeeds.
    pub busy: Option<u64>,
}

pub(super) struct Merge {
    pub url: String,
    /// Tags this dialog's preflight; a late result must match it.
    pub seq: u64,
    /// `None` while the preflight runs ("checking...").
    pub pf: Option<Result<MergePreflight, String>>,
    pub stage: usize,
    /// Seq of the merge submit in flight.
    pub busy: Option<u64>,
}

impl Merge {
    pub fn blocked(&self) -> bool {
        self.pf
            .as_ref()
            .is_some_and(|p| p.as_ref().is_ok_and(|p| !p.hard_blocks.is_empty()))
    }
    pub fn stack_blocked(&self) -> bool {
        self.pf
            .as_ref()
            .is_some_and(|p| p.as_ref().is_ok_and(|p| p.stack_blocked))
    }
}

pub(super) struct Confirm {
    pub kind: &'static str, // untrack | archive | unarchive | rerequest | quit | custom-action
    pub url: String,
    pub feature: String,
    pub action_name: String,
    /// Set for a confirm custom action: the exact action `y` queues.
    pub prepared: Option<super::client::PreparedAction>,
}

pub(super) struct Snooze {
    pub url: String,
    /// A Review PR: snooze writes `review.yaml`, not tracking.
    pub review: bool,
    pub snoozed: bool,
    pub cursor: usize,
    pub custom: bool,
    pub buf: String,
    pub err: Option<String>,
}

pub(super) struct Picker {
    pub url: String,
    pub current: String,
    pub items: Vec<String>,
    pub cursor: usize,
}

pub(super) struct Prompt {
    pub buf: String,
    pub err: Option<String>,
}

pub(super) struct Multi {
    pub kind: &'static str, // new-feature-urls | add-urls
    pub feature: String,
    pub pending_feature: String,
    pub buf: String,
    pub err: Option<String>,
}

pub(super) struct CustomActions {
    pub url: String,
    pub feature: String,
    pub items: Vec<(String, bool, String)>, // (name, confirm, label)
    pub cursor: usize,
}

pub(super) struct Help {
    pub offset: usize,
    /// (key, meaning). An empty key is a group title; both empty is a blank line.
    pub lines: Vec<(&'static str, &'static str)>,
}

pub(super) struct Daemon {
    pub status: Result<super::client::DaemonStatus, String>,
}

pub(super) struct Log {
    pub url: String,
    pub entries: Result<Vec<super::client::LogEntry>, String>,
    pub offset: usize,
}

#[allow(clippy::large_enum_variant)]
pub(super) enum Overlay {
    Palette(Palette),
    Composer(Composer),
    Merge(Merge),
    Confirm(Confirm),
    Snooze(Snooze),
    Picker(Picker),
    Prompt(Prompt),
    Multi(Multi),
    CustomActions(CustomActions),
    Help(Help),
    Daemon(Daemon),
    Log(Log),
}

// --- Selected context -------------------------------------------------------

impl App {
    /// The selected single PR as (feature, url); None on a multi-PR row.
    pub(super) fn selected_pr(&self) -> Option<(String, String)> {
        match self.stack.last() {
            Some(Screen::Pr(pr)) => Some((pr.feature.clone(), pr.url.clone())),
            Some(Screen::Feature { name, cursor }) => {
                let keys = self.feature_keys(name);
                let i = cursor.position(&keys);
                keys.get(i).cloned().map(|url| (name.clone(), url))
            }
            None => {
                if self.tab == REVIEW {
                    return self.review_selected().map(|url| (String::new(), url));
                }
                if self.tab == FEATURES || self.tab == NOTIFS {
                    return None;
                }
                let entries = self.home_entries();
                let keys = self.home_keys();
                if keys.is_empty() {
                    return None;
                }
                let pos = self.cursors[self.tab].position(&keys);
                let &e = entries.get(pos)?;
                let row = &home::rows(&self.inbox, e.section)[e.row];
                let feature = || -> Option<String> {
                    if row.feature.is_empty() {
                        row.prs.first().map(|p| p.feature.clone())
                    } else {
                        Some(row.feature.clone())
                    }
                };
                match e.child {
                    Some(p) => Some((feature()?, row.prs[p].url.clone())),
                    None if row.prs.len() == 1 => Some((feature()?, row.prs[0].url.clone())),
                    _ => None,
                }
            }
        }
    }

    pub(super) fn selected_feature(&self) -> Option<String> {
        match self.stack.last() {
            Some(Screen::Feature { name, .. }) => Some(name.clone()),
            Some(Screen::Pr(pr)) => Some(pr.feature.clone()),
            None => {
                if self.tab == NOTIFS || self.tab == REVIEW {
                    None
                } else if self.tab == FEATURES {
                    let keys = self.home_keys();
                    let pos = self.cursors[FEATURES].position(&keys);
                    keys.get(pos).cloned()
                } else {
                    let entries = self.home_entries();
                    let keys = self.home_keys();
                    if keys.is_empty() {
                        return None;
                    }
                    let pos = self.cursors[self.tab].position(&keys);
                    let e = *entries.get(pos)?;
                    let row = &home::rows(&self.inbox, e.section)[e.row];
                    if row.feature.is_empty() {
                        row.prs.first().map(|p| p.feature.clone())
                    } else {
                        Some(row.feature.clone())
                    }
                }
            }
        }
    }

    pub(super) fn pr_stack(&self, url: &str) -> Option<i64> {
        self.all_prs()
            .into_iter()
            .find(|p| p.url == url)
            .map(|p| p.stack)
    }

    /// (self-reviewed, snoozed, feature archived) for the current selection.
    fn selection_state(&self) -> (bool, bool, bool) {
        let (reviewed, snoozed) = match self.stack.last() {
            Some(Screen::Pr(pr)) => (pr.view.self_reviewed_at.is_some(), pr.view.snoozed),
            _ => self
                .selected_pr()
                .and_then(|(_, url)| self.all_prs().into_iter().find(|p| p.url == url))
                .map_or((false, false), |p| {
                    (p.self_reviewed_at.is_some(), p.snoozed)
                }),
        };
        let archived = self
            .selected_feature()
            .and_then(|name| self.features.iter().find(|f| f.name == name))
            .is_some_and(|f| f.archived);
        (reviewed, snoozed, archived)
    }

    pub(super) fn all_prs(&self) -> Vec<&prm_core::Pr> {
        let mut out: Vec<&prm_core::Pr> = Vec::new();
        for section in 0..4 {
            for row in home::rows(&self.inbox, section) {
                out.extend(row.prs.iter());
            }
        }
        out
    }

    /// (ready, blocked) counts for the header.
    pub(super) fn header_counts(&self) -> (usize, usize) {
        let now = self.now;
        let mut ready = 0;
        let mut blocked = 0;
        for p in self.all_prs() {
            if p.snoozed && !matches!(p.status.as_str(), "merged" | "closed") {
                continue;
            }
            let snoozed_until = p.snoozed_until.map(|t| t.0.to_utc());
            let active = snoozed_until.is_none_or(|t| t <= now);
            if active
                && p.snapshot_present
                && matches!(p.status.as_str(), "ready_to_merge" | "approved")
            {
                ready += 1;
            }
            if p.stack_blocked {
                blocked += 1;
            }
        }
        (ready, blocked)
    }
}

/// Top-level overlay key dispatch.
impl App {
    pub(super) fn overlay_key(&mut self, code: KeyCode, mods: KeyModifiers) {
        match &self.overlay {
            Some(Overlay::Palette(_)) => self.palette_key(code, mods),
            Some(Overlay::Composer(_)) => self.overlay_composer_key(code, mods),
            Some(Overlay::Merge(_)) => self.merge_key(code),
            Some(Overlay::Confirm(_)) => self.confirm_key(code),
            Some(Overlay::Snooze(_)) => self.snooze_key(code),
            Some(Overlay::Picker(_)) => self.picker_key(code),
            Some(Overlay::Prompt(_)) => self.prompt_key(code),
            Some(Overlay::Multi(_)) => self.multi_key(code, mods),
            Some(Overlay::CustomActions(_)) => self.custom_actions_key(code),
            Some(Overlay::Help(_)) => self.help_key(code),
            Some(Overlay::Daemon(_)) => self.daemon_key(code),
            Some(Overlay::Log(_)) => self.log_key(code),
            None => {}
        }
    }
}

// --- Palette ----------------------------------------------------------------

impl App {
    fn palette_entries(&self) -> Vec<PaletteEntry> {
        let pr = self.selected_pr().is_some();
        let feat = self.selected_feature().is_some();
        let mut v: Vec<PaletteEntry> = Vec::new();
        let mut add = |label: &str, filter: &str, cmd: Cmd, req_pr: bool, req_feat: bool| {
            v.push(PaletteEntry {
                label: label.into(),
                filter: filter.into(),
                cmd,
                key: cmd.key(),
                pr: req_pr,
                feat: req_feat,
            });
        };
        add("Open in browser", "open browser", Cmd::Open, true, false);
        add(
            "Copy PR URL",
            "copy url clipboard",
            Cmd::CopyUrl,
            true,
            false,
        );
        add(
            "Refresh diff",
            "refresh diff",
            Cmd::RefreshDiff,
            true,
            false,
        );
        add("Approve…", "approve", Cmd::Approve, true, false);
        add("Merge…", "merge", Cmd::Merge, true, false);
        add(
            "Re-request review",
            "re-request review rerequest",
            Cmd::ReRequest,
            true,
            false,
        );
        add(
            "Mark self-reviewed",
            "mark self reviewed",
            Cmd::SelfReviewed,
            true,
            false,
        );
        add(
            "Unmark self-reviewed",
            "unmark self reviewed",
            Cmd::UnSelfReviewed,
            true,
            false,
        );
        add(
            "Mark team asked",
            "mark team asked",
            Cmd::TeamAsked,
            true,
            false,
        );
        add("Snooze…", "snooze", Cmd::Snooze, true, false);
        add("Unsnooze", "unsnooze", Cmd::Unsnooze, true, false);
        add(
            "Move up in stack",
            "move up stack",
            Cmd::StackUp,
            true,
            false,
        );
        add(
            "Move down in stack",
            "move down stack",
            Cmd::StackDown,
            true,
            false,
        );
        add("Move to feature…", "move feature", Cmd::MoveTo, true, false);
        add("Untrack", "untrack remove", Cmd::Untrack, true, false);
        add("Action log", "action log", Cmd::ActionLog, true, false);
        add(
            "New feature…",
            "new feature create",
            Cmd::NewFeature,
            false,
            false,
        );
        add("Add PRs…", "add prs", Cmd::AddPRs, false, true);
        add(
            "Archive feature",
            "archive feature",
            Cmd::Archive,
            false,
            true,
        );
        add(
            "Unarchive feature",
            "unarchive feature",
            Cmd::Unarchive,
            false,
            true,
        );
        add(
            "Move feature up",
            "move feature up",
            Cmd::FeatureUp,
            false,
            true,
        );
        add(
            "Move feature down",
            "move feature down",
            Cmd::FeatureDown,
            false,
            true,
        );
        add(
            "Daemon status",
            "daemon status",
            Cmd::DaemonStatus,
            false,
            false,
        );
        add("Poll now", "poll now", Cmd::PollNow, false, false);
        add(
            "Notifications",
            "notifications",
            Cmd::Notifications,
            false,
            false,
        );
        add(
            "Open config.yaml",
            "open config yaml",
            Cmd::OpenConfig,
            false,
            false,
        );
        add(
            "Open tracking.yaml",
            "open tracking yaml",
            Cmd::OpenTracking,
            false,
            false,
        );
        add("Help", "help ?", Cmd::Help, false, false);
        add("Quit", "quit", Cmd::Quit, false, false);
        // Named custom actions for the selected row.
        if pr || feat {
            let url = self.selected_pr().map(|(_, u)| u);
            let feature = self.selected_feature();
            if let Some(actions) = self.list_custom_actions(url.as_deref(), feature.as_deref()) {
                for (i, (name, _confirm, label)) in actions.into_iter().enumerate() {
                    add(
                        if label.is_empty() { &name } else { &label },
                        &format!("action {name}"),
                        Cmd::CustomAction(i),
                        pr,
                        feat,
                    );
                }
            }
        }
        // Only the commands that apply to the selection: not both marks, no
        // unsnooze when not snoozed, no unarchive on an active feature.
        let (reviewed, snoozed, archived) = self.selection_state();
        v.retain(|e| match e.cmd {
            Cmd::SelfReviewed => !reviewed,
            Cmd::UnSelfReviewed => reviewed,
            Cmd::Unsnooze => snoozed,
            Cmd::Archive => !archived,
            Cmd::Unarchive => archived,
            _ => true,
        });
        v
    }

    fn palette_refresh(&mut self) {
        let pr = self.selected_pr().is_some();
        let feat = self.selected_feature().is_some();
        let Some(Overlay::Palette(p)) = self.overlay.as_mut() else {
            return;
        };
        let mut scored: Vec<(usize, usize)> = p
            .entries
            .iter()
            .enumerate()
            .filter(|(_, e)| {
                let have_pr = e.pr && pr;
                let have_feat = e.feat && feat;
                let have_any = !e.pr && !e.feat;
                have_pr || have_feat || have_any
            })
            .filter_map(|(i, e)| fuzzy_score(&p.query, &e.filter).map(|s| (s, i)))
            .collect();
        scored.sort_by_key(|(s, _)| *s);
        p.filtered = scored.into_iter().map(|(_, i)| i).collect();
        p.cursor = p.cursor.min(p.filtered.len().saturating_sub(1));
    }

    pub(super) fn open_palette(&mut self) {
        let entries = self.palette_entries();
        self.overlay = Some(Overlay::Palette(Palette {
            query: String::new(),
            cursor: 0,
            entries,
            filtered: Vec::new(),
        }));
        self.palette_refresh();
    }

    fn palette_key(&mut self, code: KeyCode, mods: KeyModifiers) {
        let ctrl_s = code == KeyCode::Char('s') && mods.contains(KeyModifiers::CONTROL);
        let selected = match code {
            KeyCode::Esc => {
                self.overlay = None;
                self.notice = Some("commands closed".into());
                return;
            }
            KeyCode::Backspace => {
                let Some(Overlay::Palette(p)) = self.overlay.as_mut() else {
                    return;
                };
                p.query.pop();
                p.cursor = 0;
                None
            }
            KeyCode::Char(c) if !c.is_control() && !ctrl_s => {
                let Some(Overlay::Palette(p)) = self.overlay.as_mut() else {
                    return;
                };
                p.query.push(c);
                p.cursor = 0;
                None
            }
            KeyCode::Char('j') | KeyCode::Down => {
                let Some(Overlay::Palette(p)) = self.overlay.as_mut() else {
                    return;
                };
                if !p.filtered.is_empty() && p.cursor + 1 < p.filtered.len() {
                    p.cursor += 1;
                }
                None
            }
            KeyCode::Char('k') | KeyCode::Up => {
                let Some(Overlay::Palette(p)) = self.overlay.as_mut() else {
                    return;
                };
                p.cursor = p.cursor.saturating_sub(1);
                None
            }
            KeyCode::Enter => {
                let Some(Overlay::Palette(p)) = self.overlay.as_mut() else {
                    return;
                };
                p.filtered
                    .get(p.cursor)
                    .copied()
                    .map(|idx| (idx, p.entries[idx].cmd))
            }
            _ => None,
        };
        self.palette_refresh();
        if let Some((_, cmd)) = selected {
            self.overlay = None;
            self.run_cmd(cmd);
        }
    }
}

/// Subsequence match score: the number of skipped target characters between
/// matches, lower is better. `None` when the query is not a subsequence.
fn fuzzy_score(query: &str, target: &str) -> Option<usize> {
    let q: Vec<char> = query.chars().collect();
    if q.is_empty() {
        return Some(0);
    }
    let mut qi = 0;
    let mut gaps = 0usize;
    let mut skipped = 0usize;
    for c in target.chars() {
        if qi < q.len() && c.eq_ignore_ascii_case(&q[qi]) {
            gaps += skipped;
            skipped = 0;
            qi += 1;
            if qi == q.len() {
                return Some(gaps);
            }
        } else {
            skipped += 1;
        }
    }
    None
}

pub(super) use super::render::{pr_label, snooze_items};
