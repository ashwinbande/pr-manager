//! The PR screen: Overview, Diff and Comments tabs. Diff and comments are
//! fetched on worker threads through a `PrFetcher`; results carry a
//! sequence number plus the PR URL captured when the fetch (or the
//! composer) started, so stale replies are discarded and dropped on `esc`.

use super::comments::{CommentsState, composer_lines, timeline};
use super::{App, Screen, md::*, style::*};
use chrono::{DateTime, Utc};
use prm_core::{BodyInput, CommentsView, DiffResult, PrRef, Service, ShowView};
use ratatui::{
    crossterm::event::{KeyCode, KeyModifiers},
    style::Style,
    text::{Line, Span},
};

/// Stop storing a diff past this many bytes or lines; the rest is offered
/// in the browser instead of in memory.
pub const MAX_DIFF_BYTES: usize = 1_000_000;
pub const MAX_DIFF_LINES: usize = 10_000;

/// GitHub calls the PR screen needs. `Service` is the real one; tests inject
/// a fake. Every call blocks, so calls run off the UI thread.
pub trait PrFetcher: Send + Sync {
    fn diff(&self, url: &str) -> Result<DiffResult, String>;
    fn comments(&self, url: &str) -> Result<CommentsView, String>;
    fn post_comment(&self, url: &str, body: &str) -> Result<(), String>;
    fn reply(&self, url: &str, thread_id: &str, body: &str) -> Result<(), String>;
    fn open(&self, url: &str) -> Result<(), String>;
}

/// The real fetcher, over a `Service` whose `gh` was set at binary startup.
pub struct ServiceFetcher(pub Service);

fn body_input(text: &str) -> BodyInput {
    BodyInput {
        text: Some(text.to_string()),
        file: String::new(),
    }
}

impl PrFetcher for ServiceFetcher {
    fn diff(&self, url: &str) -> Result<DiffResult, String> {
        self.0
            .diff_pr(&PrRef::url(url))
            .map_err(super::client::gh_error)
    }
    fn comments(&self, url: &str) -> Result<CommentsView, String> {
        self.0
            .pr_comments(&PrRef::url(url))
            .map_err(super::client::gh_error)
    }
    fn post_comment(&self, url: &str, body: &str) -> Result<(), String> {
        self.0
            .post_comment(&PrRef::url(url), &body_input(body))
            .map_err(super::client::gh_error)
            .map(|_| ())
    }
    fn reply(&self, url: &str, thread_id: &str, body: &str) -> Result<(), String> {
        self.0
            .reply(&PrRef::url(url), thread_id, &body_input(body))
            .map_err(super::client::gh_error)
            .map(|_| ())
    }
    fn open(&self, url: &str) -> Result<(), String> {
        self.0
            .open_pr_url(url)
            .map_err(super::client::gh_error)
            .map(|_| ())
    }
}

#[derive(Clone, Copy, PartialEq)]
pub enum PrTab {
    Overview,
    Diff,
    Comments,
}

impl PrTab {
    fn step(self, forward: bool) -> PrTab {
        let all = [PrTab::Overview, PrTab::Diff, PrTab::Comments];
        let at = all.iter().position(|t| *t == self).unwrap_or(0);
        all[(at + if forward { 1 } else { 2 }) % 3]
    }
}

pub(super) enum Load<T> {
    Idle,
    Loading,
    Ready(T),
    Failed(String),
}

pub struct DiffData {
    lines: Vec<String>,
    pub(super) additions: i64,
    pub(super) deletions: i64,
    pub(super) files: i64,
    oversize: bool,
    total_bytes: usize,
    /// Real line count of the whole patch, including the part not kept.
    total_lines: usize,
}

pub(super) struct DiffState {
    pub(super) load: Load<DiffData>,
    pub(super) seq: u64,
    pub(super) scroll: usize,
}

pub struct PrScreen {
    pub feature: String,
    pub url: String,
    pub view: Box<ShowView>,
    pub scroll: usize,
    pub(super) tab: PrTab,
    pub(super) diff: DiffState,
    pub(super) comments: CommentsState,
}

impl PrScreen {
    pub fn new(feature: String, url: String, view: ShowView) -> PrScreen {
        PrScreen {
            feature,
            url,
            view: Box::new(view),
            scroll: 0,
            tab: PrTab::Overview,
            diff: DiffState {
                load: Load::Idle,
                seq: 0,
                scroll: 0,
            },
            comments: CommentsState {
                load: Load::Idle,
                seq: 0,
                send_seq: 0,
                selected: None,
                scroll: 0,
                cache: None,
                draft: String::new(),
                typing: false,
                target: None,
                err: None,
            },
        }
    }

    fn tab_line(&self) -> Line<'static> {
        let label = |name: &str, tab: PrTab| {
            if self.tab == tab {
                Span::styled(format!(" {name} "), fg(ACCENT).patch(BOLD))
            } else {
                Span::styled(format!("  {name}  "), DIM)
            }
        };
        let mut spans = vec![Span::raw("  ")];
        spans.push(label("Overview", PrTab::Overview));
        spans.push(Span::raw("  "));
        spans.push(label("Diff", PrTab::Diff));
        spans.push(Span::raw("  "));
        let comments = match self.comments.view() {
            Some(v) => format!("Comments {}", v.items.len()),
            None => "Comments".to_string(),
        };
        spans.push(label(&comments, PrTab::Comments));
        Line::from(spans)
    }

    /// The visible body lines for the current tab (already windowed).
    pub fn render(
        &mut self,
        width: usize,
        visible: usize,
        icon: &str,
        now: DateTime<Utc>,
    ) -> Vec<Line<'static>> {
        let mut out = vec![self.tab_line()];
        let room = visible.saturating_sub(1);
        match self.tab {
            PrTab::Overview => {
                let lines = super::overview::lines(&self.view, icon, width, now);
                self.scroll = self.scroll.min(lines.len().saturating_sub(room));
                out.extend(lines.into_iter().skip(self.scroll).take(room));
            }
            PrTab::Diff => out.extend(self.diff_lines(width, room)),
            PrTab::Comments => out.extend(self.comments_lines(width, room)),
        }
        out.truncate(visible.max(1));
        out
    }

    fn diff_lines(&mut self, width: usize, room: usize) -> Vec<Line<'static>> {
        let head = |text: String, style: ratatui::style::Style| {
            vec![Line::styled(truncate(&text, width), style)]
        };
        match &self.diff.load {
            Load::Idle => head("  loading diff…".into(), DIM),
            Load::Loading => head("  loading diff…".into(), DIM),
            Load::Failed(e) => head(format!("  diff error: {e} — r refresh"), fg(RED)),
            Load::Ready(d) => {
                let mut lines = Vec::new();
                let mut title = format!(
                    "  diff #{} · +{} -{} · {} files · r refresh",
                    self.view.number, d.additions, d.deletions, d.files
                );
                if d.oversize {
                    title += " · o open in browser";
                }
                lines.push(Line::styled(
                    truncate(&title, width),
                    fg(ACCENT).patch(BOLD),
                ));
                if d.oversize {
                    lines.push(Line::styled(
                        truncate(
                            &format!(
                                "  diff too large ({} bytes) — showing the first {} of {} lines; o opens it in the browser",
                                d.total_bytes,
                                d.lines.len(),
                                d.total_lines
                            ),
                            width,
                        ),
                        fg(YELLOW),
                    ));
                }
                let body_room = room.saturating_sub(lines.len());
                self.diff.scroll = self
                    .diff
                    .scroll
                    .min(d.lines.len().saturating_sub(body_room));
                for raw in d.lines.iter().skip(self.diff.scroll).take(body_room) {
                    lines.push(diff_line(&truncate(raw, width.saturating_sub(2))));
                }
                lines
            }
        }
    }

    fn comments_lines(&mut self, width: usize, room: usize) -> Vec<Line<'static>> {
        let composer = composer_lines(&self.comments, width);
        let timeline_h = room.saturating_sub(composer.len()).max(1);
        let mut out = Vec::new();
        enum State {
            Loading,
            Failed(String),
            Ready,
        }
        let state = match &self.comments.load {
            Load::Idle | Load::Loading => State::Loading,
            Load::Failed(e) => State::Failed(e.clone()),
            Load::Ready(_) => State::Ready,
        };
        match state {
            State::Loading => out.push(Line::styled("  loading comments…", DIM)),
            State::Failed(e) => out.push(Line::styled(
                format!("  comments error: {e} — r refresh"),
                fg(RED),
            )),
            State::Ready => {
                let (lines, starts) = timeline(&mut self.comments, width);
                let selected = self.comments.selected_index();
                if let Some(sel) = selected
                    && let Some(start) = starts.get(sel)
                {
                    let end = starts.get(sel + 1).copied().unwrap_or(lines.len());
                    if *start < self.comments.scroll {
                        self.comments.scroll = *start;
                    } else if end > self.comments.scroll + timeline_h {
                        self.comments.scroll = if end - start <= timeline_h {
                            end - timeline_h
                        } else {
                            *start
                        };
                    }
                }
                self.comments.scroll = self
                    .comments
                    .scroll
                    .min(lines.len().saturating_sub(timeline_h));
                out.extend(
                    lines
                        .iter()
                        .skip(self.comments.scroll)
                        .take(timeline_h)
                        .cloned(),
                );
            }
        }
        while out.len() < timeline_h {
            out.push(Line::raw(""));
        }
        out.extend(composer);
        out
    }

    #[cfg(test)]
    pub(crate) fn retained_diff_lines(&self) -> usize {
        match &self.diff.load {
            Load::Ready(d) => d.lines.len(),
            _ => 0,
        }
    }

    pub fn is_typing(&self) -> bool {
        self.tab == PrTab::Comments && self.comments.typing
    }

    /// Esc while typing returns to scroll mode; the draft stays.
    pub fn esc_typing(&mut self) -> bool {
        if self.is_typing() {
            self.comments.typing = false;
            true
        } else {
            false
        }
    }

    /// The footer hints for this tab.
    fn help(&self) -> Vec<&'static str> {
        match self.tab {
            PrTab::Overview => vec![
                "j/k scroll",
                "g/G top, bottom",
                "tab diff/comments",
                "esc back",
            ],
            PrTab::Diff => vec![
                "j/k scroll",
                "r refresh",
                "o open in browser",
                "tab switch",
                "esc back",
            ],
            PrTab::Comments => {
                if self.comments.typing {
                    vec!["ctrl+s send", "enter newline", "esc scroll", "tab switch"]
                } else {
                    vec![
                        "j/k select",
                        "enter reply",
                        "c new",
                        "r refresh",
                        "tab switch",
                        "esc back",
                    ]
                }
            }
        }
    }
}

fn diff_line(raw: &str) -> Line<'static> {
    let style = if raw.starts_with("diff --git") {
        BOLD
    } else if raw.starts_with("@@") {
        fg(CYAN)
    } else if raw.starts_with("+++") || raw.starts_with("---") {
        DIM
    } else if raw.starts_with('+') {
        fg(GREEN)
    } else if raw.starts_with('-') {
        fg(RED)
    } else {
        Style::new()
    };
    Line::styled(format!("  {raw}"), style)
}

pub(crate) enum FetchMsg {
    Diff {
        seq: u64,
        url: String,
        result: Result<DiffResult, String>,
    },
    Comments {
        seq: u64,
        url: String,
        result: Result<CommentsView, String>,
    },
    Sent {
        seq: u64,
        url: String,
        result: Result<(), String>,
    },
    /// A merge dialog's preflight; applied only to the dialog that asked.
    Preflight {
        seq: u64,
        url: String,
        result: Result<Box<prm_core::MergePreflight>, String>,
    },
    /// A dialog-less client action (or a dialog submit) finished.
    Action {
        seq: u64,
        result: Result<String, String>,
    },
}

impl App {
    fn pr_key(&mut self, code: KeyCode, mods: KeyModifiers) -> bool {
        if code == KeyCode::Tab {
            self.switch_tab(true);
            return false;
        }
        if code == KeyCode::BackTab {
            self.switch_tab(false);
            return false;
        }
        let ctrl_s = code == KeyCode::Char('s') && mods.contains(KeyModifiers::CONTROL);
        let (tab_now, typing_now) = match self.stack.last() {
            Some(Screen::Pr(pr)) => (pr.tab, pr.comments.typing),
            _ => return false,
        };
        if tab_now == PrTab::Comments {
            if typing_now {
                self.composer_key(code, ctrl_s);
            } else {
                self.comments_scroll_key(code);
            }
            return false;
        }
        let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
            return false;
        };
        match pr.tab {
            PrTab::Overview => {
                let page = self.visible.saturating_sub(2).max(1);
                pr.scroll = match code {
                    KeyCode::Char('j') | KeyCode::Down => pr.scroll.saturating_add(1),
                    KeyCode::Char('k') | KeyCode::Up => pr.scroll.saturating_sub(1),
                    KeyCode::PageDown | KeyCode::Char(' ') => pr.scroll.saturating_add(page),
                    KeyCode::PageUp => pr.scroll.saturating_sub(page),
                    KeyCode::Char('g') | KeyCode::Home => 0,
                    KeyCode::Char('G') | KeyCode::End => usize::MAX / 2,
                    _ => pr.scroll,
                };
            }
            PrTab::Diff => {
                let page = self.visible.saturating_sub(2).max(1);
                match code {
                    KeyCode::Char('j') | KeyCode::Down => {
                        pr.diff.scroll = pr.diff.scroll.saturating_add(1)
                    }
                    KeyCode::Char('k') | KeyCode::Up => {
                        pr.diff.scroll = pr.diff.scroll.saturating_sub(1)
                    }
                    KeyCode::PageDown | KeyCode::Char(' ') => {
                        pr.diff.scroll = pr.diff.scroll.saturating_add(page)
                    }
                    KeyCode::PageUp => pr.diff.scroll = pr.diff.scroll.saturating_sub(page),
                    KeyCode::Char('g') | KeyCode::Home => pr.diff.scroll = 0,
                    KeyCode::Char('G') | KeyCode::End => pr.diff.scroll = usize::MAX / 2,
                    KeyCode::Char('r') if !pr.comments.typing => {
                        let url = pr.url.clone();
                        self.start_diff(&url);
                        return false;
                    }
                    KeyCode::Char('o') => {
                        let url = pr.url.clone();
                        self.open_in_browser(&url);
                        return false;
                    }
                    _ => {}
                }
            }
            // Handled above, before this borrow.
            PrTab::Comments => {}
        }
        false
    }

    fn switch_tab(&mut self, forward: bool) {
        if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
            pr.tab = pr.tab.step(forward);
        }
        self.ensure_tab_fetch();
    }

    fn comments_scroll_key(&mut self, code: KeyCode) {
        let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
            return;
        };
        let c = &mut pr.comments;
        let len = c.view().map_or(0, |v| v.items.len());
        let page = self.visible.max(1);
        match code {
            KeyCode::Char('c') => {
                c.target = None;
                c.typing = true;
            }
            KeyCode::Char('j') | KeyCode::Down | KeyCode::PageDown => {
                let cur = c.selected_index().unwrap_or(0);
                let step = if code == KeyCode::PageDown { page } else { 1 };
                if len > 0 {
                    c.selected = Some((cur + step).min(len - 1));
                }
            }
            KeyCode::Char('k') | KeyCode::Up | KeyCode::PageUp => {
                let cur = c.selected_index().unwrap_or(0);
                let step = if code == KeyCode::PageUp { page } else { 1 };
                c.selected = Some(cur.saturating_sub(step));
            }
            KeyCode::Char('g') | KeyCode::Home => c.selected = Some(0),
            KeyCode::Char('G') | KeyCode::End => {
                if len > 0 {
                    c.selected = Some(len - 1);
                }
            }
            KeyCode::Enter => {
                let Some(sel) = c.selected_index() else {
                    return;
                };
                let Some(view) = c.view() else { return };
                let it = &view.items[sel];
                if it.kind != "thread" {
                    self.notice = Some("select a review thread to reply".into());
                    return;
                }
                if it.resolved {
                    self.notice = Some("thread is resolved".into());
                    return;
                }
                let loc = if it.path.is_empty() {
                    String::new()
                } else if it.line > 0 {
                    format!(" · {}:{}", it.path, it.line)
                } else {
                    format!(" · {}", it.path)
                };
                let label = format!("@{}{loc}", author_or(it));
                // Capture the URL and thread id now, when the composer opens.
                let captured = (pr.url.clone(), it.thread_id.clone(), label);
                pr.comments.target = Some(captured);
                pr.comments.typing = true;
            }
            KeyCode::Char('r') => {
                let url = pr.url.clone();
                self.start_comments(&url);
            }
            _ => {}
        }
    }

    fn composer_key(&mut self, code: KeyCode, ctrl_s: bool) {
        if ctrl_s {
            self.send_composer();
            return;
        }
        let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
            return;
        };
        let c = &mut pr.comments;
        match code {
            KeyCode::Char(ch) => c.draft.push(ch),
            KeyCode::Backspace => {
                c.draft.pop();
            }
            KeyCode::Enter => c.draft.push('\n'),
            _ => {}
        }
    }

    fn send_composer(&mut self) {
        let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
            return;
        };
        let c = &mut pr.comments;
        if c.draft.trim().is_empty() {
            c.err = Some("comment body required — type text, ctrl+s sends, esc scrolls".into());
            return;
        }
        // The URL and thread id captured when the composer opened.
        let (url, thread) = match &c.target {
            Some((u, t, _)) => (u.clone(), Some(t.clone())),
            None => (pr.url.clone(), None),
        };
        let body = c.draft.clone();
        c.err = None;
        if self.fetcher.is_none() {
            if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
                pr.comments.err = Some("no GitHub client is configured".into());
            }
            return;
        }
        let seq = self.next_seq();
        if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
            pr.comments.send_seq = seq;
        }
        let tag = url.clone();
        if let Some(thread_id) = thread {
            self.spawn(
                move |f| f.reply(&url, &thread_id, &body),
                move |result| FetchMsg::Sent {
                    seq,
                    url: tag,
                    result,
                },
            );
        } else {
            self.spawn(
                move |f| f.post_comment(&url, &body),
                move |result| FetchMsg::Sent {
                    seq,
                    url: tag,
                    result,
                },
            );
        }
    }

    fn open_in_browser(&mut self, url: &str) {
        match self.fetcher.as_ref() {
            Some(f) => {
                if let Err(e) = f.open(url) {
                    self.notice = Some(one_line(&strip_escapes(&e)));
                }
            }
            None => self.notice = Some("no GitHub client is configured".into()),
        }
    }

    pub(crate) fn pr_wheel(&mut self, down: bool) {
        let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
            return;
        };
        let step = 3;
        match pr.tab {
            PrTab::Overview => {
                pr.scroll = if down {
                    pr.scroll.saturating_add(step)
                } else {
                    pr.scroll.saturating_sub(step)
                }
            }
            PrTab::Diff => {
                pr.diff.scroll = if down {
                    pr.diff.scroll.saturating_add(step)
                } else {
                    pr.diff.scroll.saturating_sub(step)
                }
            }
            PrTab::Comments => {
                let c = &mut pr.comments;
                let len = c.view().map_or(0, |v| v.items.len());
                if len == 0 {
                    return;
                }
                let cur = c.selected_index().unwrap_or(0);
                c.selected = Some(if down {
                    (cur + step).min(len - 1)
                } else {
                    cur.saturating_sub(step)
                });
            }
        }
    }

    pub(crate) fn pr_help(&self) -> Vec<&'static str> {
        match self.stack.last() {
            Some(Screen::Pr(pr)) => pr.help(),
            _ => Vec::new(),
        }
    }

    pub(crate) fn pr_is_typing(&self) -> bool {
        matches!(self.stack.last(), Some(Screen::Pr(pr)) if pr.is_typing())
    }

    pub(crate) fn pr_paste(&mut self, text: &str) {
        if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
            pr.comments.draft.push_str(&strip_escapes(text));
        }
    }
}

/// Added lines, removed lines and files in a unified diff.
fn patch_counts(patch: &str) -> (i64, i64, i64) {
    let (mut adds, mut dels, mut files) = (0, 0, 0);
    for line in patch.lines() {
        if line.starts_with("diff --git") {
            files += 1;
        } else if line.starts_with('+') && !line.starts_with("+++") {
            adds += 1;
        } else if line.starts_with('-') && !line.starts_with("---") {
            dels += 1;
        }
    }
    (adds, dels, files)
}

fn author_or(it: &prm_core::TimelineItem) -> String {
    if it.author.is_empty() {
        "(deleted user)".into()
    } else {
        it.author.clone()
    }
}

pub(super) fn cap_diff(d: DiffResult) -> DiffData {
    let total_bytes = d.patch.len();
    let mut lines: Vec<String> = Vec::new();
    let mut bytes = 0usize;
    for raw in d.patch.lines() {
        let line = strip_escapes(raw);
        if bytes + line.len() > MAX_DIFF_BYTES || lines.len() >= MAX_DIFF_LINES {
            break;
        }
        bytes += line.len() + 1;
        lines.push(line);
    }
    let kept = lines.len();
    let total_lines = d.patch.lines().count();
    // A snapshot without numbers gives zeros: count the loaded patch instead.
    let (additions, deletions, files) = if d.additions == 0 && d.deletions == 0 && d.files == 0 {
        patch_counts(&d.patch)
    } else {
        (d.additions, d.deletions, d.files)
    };
    DiffData {
        oversize: total_bytes > MAX_DIFF_BYTES || kept < total_lines,
        lines,
        additions,
        deletions,
        files,
        total_bytes,
        total_lines,
    }
}

/// Entry point used by `App::key_mods` for the `ctrl+s` chord.
impl App {
    pub(crate) fn pr_key_event(&mut self, code: KeyCode, mods: KeyModifiers) -> bool {
        self.pr_key(code, mods)
    }

    pub(super) fn switch_tab_to(&mut self, tab: usize) {
        if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
            pr.tab = match tab {
                0 => PrTab::Overview,
                1 => PrTab::Diff,
                _ => PrTab::Comments,
            };
        }
        self.ensure_tab_fetch();
    }
}
