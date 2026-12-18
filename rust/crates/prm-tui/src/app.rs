//! The screen stack (Home -> Feature -> PR), key handling and the frame around each screen.
//! All I/O is in `reload` and `open_pr`; drawing reads memory only.

use chrono::{DateTime, Utc};
use prm_core::{Feature, Freshness, Inbox};
use ratatui::crossterm::event::KeyModifiers;
use ratatui::{
    Frame,
    crossterm::event::KeyCode,
    text::{Line, Span},
};
use std::{
    fs,
    ops::Range,
    path::PathBuf,
    sync::{Arc, mpsc},
    time::{Instant, SystemTime},
};
use unicode_width::UnicodeWidthStr;

mod client;
mod commands;
mod comments;
mod custom;
mod dialogs;
mod features;
mod fetch;
mod home;
mod keys;
mod md;
mod modal;
mod mouse;
mod notifications;
mod overlay;
mod overview;
pub(crate) mod pr;
mod render;
mod review;
mod screens;
mod search;
mod style;

use pr::PrScreen;
pub use pr::ServiceFetcher;
use review::REVIEW_REFUSED;

pub use style::MARQUEE_STEP;
use style::*;

#[cfg(test)]
mod tests;

const TABS: usize = 5;
const FEATURES: usize = 2;
const NOTIFS: usize = 3;
const REVIEW: usize = 4;
/// Tab labels, as the header shows them.
const TAB_NAMES: [&str; TABS] = ["Needs me", "Waiting", "Features", "Notifications", "Review"];
const MAX_WIDTH: usize = 200;

/// The scrollable body of a list screen.
#[derive(Default)]
struct Page {
    lines: Vec<Line<'static>>,
    /// The selectable entry on each line, for clicks. May be shorter than `lines`.
    entries: Vec<Option<usize>>,
    /// Lines that must be on screen: the selection.
    focus: Range<usize>,
}

/// Selection and scroll of one list.
#[derive(Default)]
struct Cursor {
    key: Option<String>,
    /// Fallback position for when `key` is gone.
    index: usize,
    offset: usize,
}

impl Cursor {
    fn position(&self, keys: &[String]) -> usize {
        let find = |k: &str| keys.iter().position(|x| x == k);
        // A child line that is gone (its row closed) resolves to its row: `row_id\nurl`.
        let found = self
            .key
            .as_deref()
            .and_then(|k| find(k).or_else(|| k.rsplit_once('\n').and_then(|(row, _)| find(row))));
        found.unwrap_or(self.index.min(keys.len().saturating_sub(1)))
    }

    fn select(&mut self, keys: &[String], position: usize) {
        self.index = position.min(keys.len().saturating_sub(1));
        self.key = keys.get(self.index).cloned();
    }

    fn step(&mut self, keys: &[String], code: KeyCode) {
        let pos = self.position(keys);
        match code {
            KeyCode::Char('j') | KeyCode::Down => self.select(keys, pos + 1),
            KeyCode::Char('k') | KeyCode::Up => self.select(keys, pos.saturating_sub(1)),
            _ => {}
        }
    }

    fn scroll_to(&mut self, page: &Page, visible: usize) -> usize {
        let Range { start, end } = page.focus;
        // A focus taller than the screen shows its top.
        self.offset = self
            .offset
            .max(end.saturating_sub(visible))
            .min(start)
            .min(page.lines.len().saturating_sub(visible));
        self.offset
    }
}

/// A screen above Home. Holds what to show by key; a reload resolves it again.
enum Screen {
    Feature { name: String, cursor: Cursor },
    Pr(Box<PrScreen>),
}

type Stamps = [Option<(SystemTime, u64)>; 5];

pub struct App {
    dir: PathBuf,
    stamps: Stamps,
    inbox: Inbox,
    features: Vec<Feature>,
    fresh: Option<Freshness>,
    error: Option<String>,
    /// Why the last action did nothing; cleared by the next key.
    notice: Option<String>,
    loaded: bool,
    tab: usize,
    expanded: home::Expanded,
    cursors: [Cursor; TABS],
    search: [search::Search; TABS],
    hits: mouse::Hits,
    stack: Vec<Screen>,
    fetcher: Option<Arc<dyn client::Client>>,
    tx: mpsc::Sender<pr::FetchMsg>,
    rx: mpsc::Receiver<pr::FetchMsg>,
    seq_counter: u64,
    in_flight: usize,
    /// Clock of the last reload, so a screen opened by a key agrees with the list behind it.
    now: DateTime<Utc>,
    /// Body height of the last frame, for paging.
    visible: usize,
    /// The modal overlay (palette, dialog or screen), if any.
    overlay: Option<overlay::Overlay>,
    /// Set by the quit-confirm dialog; main returns from the run loop.
    pub quit: bool,
    /// The focus the marquee clock runs for, when it started, and whether the last frame moved.
    marquee_focus: String,
    marquee_start: Instant,
    marquee_live: bool,
    /// Lazily-loaded config keybindings (name -> command); the seam runs them.
    keybindings: Option<Vec<(String, String)>>,
    /// The notification history, read from `actions.log` on each reload.
    notifs: Result<client::NotifView, String>,
    /// The Review tab's PRs, read from `review.yaml` on each reload.
    review: Result<prm_core::review::ReviewView, String>,
}

impl App {
    pub fn new(dir: PathBuf) -> Self {
        let (tx, rx) = mpsc::channel();
        App {
            dir,
            stamps: Default::default(),
            inbox: Inbox::default(),
            features: Vec::new(),
            fresh: None,
            error: None,
            notice: None,
            loaded: false,
            tab: 0,
            expanded: Default::default(),
            cursors: Default::default(),
            search: Default::default(),
            hits: Default::default(),
            stack: Vec::new(),
            fetcher: None,
            tx,
            rx,
            seq_counter: 0,
            in_flight: 0,
            now: Utc::now(),
            visible: 0,
            overlay: None,
            quit: false,
            marquee_focus: String::new(),
            marquee_start: Instant::now(),
            marquee_live: false,
            keybindings: None,
            notifs: Err("notifications not loaded yet".into()),
            review: Err("review not loaded yet".into()),
        }
    }

    fn stat(&self) -> Stamps {
        [
            "config.yaml",
            "tracking.yaml",
            "state.yaml",
            "actions.log",
            "review.yaml",
        ]
        .map(|f| {
            let m = fs::metadata(self.dir.join(f)).ok()?;
            Some((m.modified().ok()?, m.len()))
        })
    }

    pub fn files_changed(&self) -> bool {
        self.stat() != self.stamps
    }

    pub fn reload(&mut self, now: DateTime<Utc>) {
        // Stamp before reading, so a write that lands during the read triggers another reload.
        self.stamps = self.stat();
        self.now = now;
        self.load_notifications();
        self.load_review(now);
        match prm_core::load_for_tui(&self.dir, now) {
            Ok(view) => {
                self.set(prm_core::classify(&view, now), Some(view.freshness));
                self.features = view.features;
                self.refresh_stack(now);
            }
            Err(e) => self.error = Some(self.describe(&e)),
        }
    }

    fn describe(&self, e: &prm_core::Error) -> String {
        let dir = format!("{}/", self.dir.display());
        one_line(&e.to_string().replace(&dir, ""))
    }

    fn set(&mut self, inbox: Inbox, fresh: Option<Freshness>) {
        self.inbox = inbox;
        self.fresh = fresh;
        self.error = None;
        self.loaded = true;
    }

    /// Re-reads what the open screens show; a screen whose feature or PR is gone closes,
    /// with everything above it.
    fn refresh_stack(&mut self, now: DateTime<Utc>) {
        let mut keep = 0;
        for screen in &mut self.stack {
            let alive = match screen {
                Screen::Feature { name, .. } => self.features.iter().any(|f| f.name == *name),
                // Only "not in review.yaml" closes a Review screen; other errors keep it.
                Screen::Pr(pr) if pr.feature.is_empty() => {
                    match prm_core::review_show(&self.dir, &pr.url, now) {
                        Ok(fresh) => {
                            *pr.view = fresh;
                            true
                        }
                        Err(e) if e.to_string().contains(prm_core::NOT_IN_REVIEW) => false,
                        Err(e) => {
                            self.notice = Some(one_line(&e.to_string()));
                            true
                        }
                    }
                }
                Screen::Pr(pr) => match prm_core::show_in(&self.dir, &pr.feature, &pr.url, now) {
                    Ok(fresh) => {
                        *pr.view = fresh;
                        true
                    }
                    Err(_) => false,
                },
            };
            if !alive {
                break;
            }
            keep += 1;
        }
        self.stack.truncate(keep);
    }

    fn open_pr(&mut self, feature: String, url: String) {
        match prm_core::show_in(&self.dir, &feature, &url, self.now) {
            Ok(view) => self
                .stack
                .push(Screen::Pr(Box::new(PrScreen::new(feature, url, view)))),
            Err(e) => self.notice = Some(self.describe(&e)),
        }
    }

    fn home_entries(&self) -> Vec<home::Entry> {
        if self.tab == NOTIFS || self.tab == REVIEW {
            return Vec::new();
        }
        home::entries(
            &self.inbox,
            self.tab,
            &self.expanded,
            &self.search[self.tab],
        )
    }

    fn visible_features(&self) -> Vec<&Feature> {
        let search = &self.search[FEATURES];
        let shown = |f: &&Feature| !search.active() || features::prs(f).any(|p| search.matches(p));
        self.features.iter().filter(shown).collect()
    }

    fn feature_keys(&self, name: &str) -> Vec<String> {
        let f = self.features.iter().find(|f| f.name == name);
        f.into_iter()
            .flat_map(features::prs)
            .map(|p| p.url.clone())
            .collect()
    }

    fn home_keys(&self) -> Vec<String> {
        if self.tab == NOTIFS {
            return self.notif_keys();
        }
        if self.tab == REVIEW {
            return self.review_keys();
        }
        if self.tab == FEATURES {
            let shown = self.visible_features();
            return shown.iter().map(|f| f.name.clone()).collect();
        }
        let entries = self.home_entries();
        entries.iter().map(|e| e.key(&self.inbox)).collect()
    }

    /// Pasted text lands in the open overlay, the comments composer, or search.
    pub fn paste(&mut self, text: &str) {
        use overlay::Overlay;
        let clean = md::strip_escapes(text);
        if let Some(ov) = &mut self.overlay {
            match ov {
                Overlay::Composer(c) => c.buf.push_str(&clean),
                Overlay::Prompt(p) => p.buf.push_str(&clean),
                Overlay::Multi(m) => m.buf.push_str(&clean),
                Overlay::Snooze(s) if s.custom => s.buf.push_str(&clean),
                Overlay::Palette(p) => p.query.push_str(&clean),
                _ => {}
            }
            return;
        }
        if self.pr_is_typing() {
            self.pr_paste(text);
            return;
        }
        let search = &mut self.search[self.tab];
        if self.stack.is_empty() && search.editing {
            search.paste(text);
        }
    }

    /// Handles one key press. Returns true when the app should quit.
    pub fn key(&mut self, code: KeyCode) -> bool {
        self.key_mods(code, KeyModifiers::NONE)
    }

    /// As `key`, with modifiers: `ctrl+s` submits the comments composer.
    pub fn key_mods(&mut self, code: KeyCode, mods: KeyModifiers) -> bool {
        self.notice = None;
        let ctrl_s = code == KeyCode::Char('s') && mods.contains(KeyModifiers::CONTROL);
        let ctrl_k = code == KeyCode::Char('k') && mods.contains(KeyModifiers::CONTROL);
        // ctrl+k opens the palette when no overlay is open.
        if self.overlay.is_none() && ctrl_k {
            self.open_palette();
            return false;
        }
        if self.overlay.is_some() {
            self.overlay_key(code, mods);
            return self.quit;
        }
        let typing = self.pr_is_typing();
        let search_editing = self.stack.is_empty() && self.search[self.tab].editing;
        // Custom keybindings from config run first, unless we are typing. A
        // config key may be a ctrl chord, so this runs before the chord check.
        if !typing
            && !search_editing
            && let Some(name) = Self::key_name(code, mods)
            && !keys::RESERVED.contains(&name.as_str())
            && let Some(cmd) = self.matched_binding(&name)
        {
            self.run_keybinding_command(&name, &cmd);
            return false;
        }
        // A chord is neither a command nor search text, except the send chord.
        if mods.intersects(KeyModifiers::CONTROL | KeyModifiers::ALT) && !(ctrl_s && typing) {
            return false;
        }
        // Tracking-only keys are refused on a Review row (see `run_cmd`).
        if !typing
            && !search_editing
            && self.on_review()
            && matches!(code, KeyCode::Char('m' | 'x' | 'f' | 'S' | 'T' | '[' | ']'))
        {
            self.notice = Some(REVIEW_REFUSED.into());
            return false;
        }
        // Single-key shortcuts, unless we are typing into a text field.
        if !typing && !search_editing && self.shortcut_key(code) {
            return false;
        }
        if code == KeyCode::Esc && !self.stack.is_empty() {
            if typing {
                // Esc leaves typing for scroll mode; the draft stays.
                if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
                    pr.esc_typing();
                }
                return false;
            }
            // Dropping the screen drops its diff and comments too.
            self.stack.pop();
            return false;
        }
        if self.stack.is_empty() {
            return self.home_key(code);
        }
        let is_pr = matches!(self.stack.last(), Some(Screen::Pr(_)));
        if is_pr {
            self.pr_key_event(code, mods);
            return false;
        }
        let opening = {
            let Some(Screen::Feature { name, cursor }) = self.stack.last_mut() else {
                return false;
            };
            let Some(f) = self.features.iter().find(|f| f.name == *name) else {
                return false;
            };
            let keys: Vec<String> = features::prs(f).map(|p| p.url.clone()).collect();
            cursor.step(&keys, code);
            (code == KeyCode::Enter)
                .then(|| keys.get(cursor.position(&keys)).cloned())
                .flatten()
                .map(|url| (name.clone(), url))
        };
        if let Some((feature, url)) = opening {
            self.open_pr(feature, url);
        }
        false
    }

    fn home_key(&mut self, code: KeyCode) -> bool {
        let search = &mut self.search[self.tab];
        if search.editing {
            search.key(code);
            return false;
        }
        match code {
            KeyCode::Char('q') => return true,
            KeyCode::Char('/') => search.editing = true,
            KeyCode::Tab => self.tab = (self.tab + 1) % TABS,
            KeyCode::BackTab => self.tab = (self.tab + TABS - 1) % TABS,
            _ => {
                let keys = self.home_keys();
                if keys.is_empty() {
                    return false;
                }
                let pos = self.cursors[self.tab].position(&keys);
                if !matches!(code, KeyCode::Enter | KeyCode::Char(' ')) {
                    self.cursors[self.tab].step(&keys, code);
                } else if self.tab == NOTIFS {
                    if code == KeyCode::Enter {
                        self.open_notif(pos);
                    }
                } else if self.tab == FEATURES {
                    if code == KeyCode::Enter {
                        self.cursors[FEATURES].select(&keys, pos);
                        self.stack.push(Screen::Feature {
                            name: keys[pos].clone(),
                            cursor: Cursor::default(),
                        });
                    }
                } else if self.tab == REVIEW {
                    if code == KeyCode::Enter {
                        self.cursors[REVIEW].select(&keys, pos);
                        self.open_review(&keys[pos]);
                    }
                } else {
                    self.inbox_select(code, pos);
                }
            }
        }
        false
    }

    /// `enter` opens a single PR and expands a row of several; `space` only expands.
    fn inbox_select(&mut self, code: KeyCode, pos: usize) {
        let e = self.home_entries()[pos];
        let row = &home::rows(&self.inbox, e.section)[e.row];
        let single = (row.prs.len() == 1).then_some(0);
        match e.child.or(single) {
            Some(p) if code == KeyCode::Enter => {
                let pr = &row.prs[p];
                let (feature, url) = (pr.feature.clone(), pr.url.clone());
                // Test rows carry the feature on the row only.
                let feature = if feature.is_empty() {
                    row.feature.clone()
                } else {
                    feature
                };
                self.open_pr(feature, url);
            }
            // A search holds its rows open.
            _ if row.prs.len() > 1 && !self.search[self.tab].active() => {
                let id = (e.section, home::row_id(row));
                // Collapsing from a child line lands on its row.
                let pos = if self.expanded.remove(&id) {
                    pos - e.child.map_or(0, |p| p + 1)
                } else {
                    self.expanded.insert(id);
                    pos
                };
                let keys = self.home_keys();
                self.cursors[self.tab].select(&keys, pos);
            }
            _ => {}
        }
    }

    #[cfg(test)]
    fn selected_title(&self) -> String {
        let entries = self.home_entries();
        let e = entries[self.cursors[self.tab].position(&self.home_keys())];
        home::rows(&self.inbox, e.section)[e.row].title.clone()
    }

    pub fn draw(&mut self, frame: &mut Frame, now: DateTime<Utc>) {
        self.draw_at(frame, now, Instant::now());
    }

    /// `draw` with the marquee clock injected, for tests.
    pub fn draw_at(&mut self, frame: &mut Frame, now: DateTime<Utc>, at: Instant) {
        let mq = self.marquee_for(at);
        self.marquee_live = false;
        let area = frame.area();
        let (w, h) = (area.width as usize, area.height as usize);
        let buf = frame.buffer_mut();
        let roomy = h >= 10;
        let width = w.min(MAX_WIDTH);
        let mut put = |y: usize, line: &Line| {
            if y < h {
                buf.set_line(area.x, area.y + y as u16, line, width as u16);
            }
        };

        let top = usize::from(roomy);
        let (header, tabs) = self.header(width, now, &mq);
        put(top, &header);
        let message = self.message(now);
        if let Some(m) = &message {
            let m = format!("  {}", truncate(m, width.saturating_sub(4)));
            put(top + 1, &Line::styled(m, RED));
        }
        let search = &self.search[self.tab];
        // The search line shows only while searching or filtering, and never over a modal.
        let searching =
            self.stack.is_empty() && self.overlay.is_none() && (search.editing || search.active());
        let start = if roomy {
            3 + usize::from(message.is_some())
        } else {
            1 + usize::from(message.is_some())
        };
        let end = h.saturating_sub(usize::from(roomy) + usize::from(searching));
        let mut hits = mouse::Hits {
            header: top,
            tabs,
            body: start,
            width,
            ..Default::default()
        };
        if roomy {
            let help = self.help(width);
            put(h - 1, &Line::styled(help.clone(), DIM));
            hits.footer = Some((h - 1, help));
        }
        if searching && h > 0 {
            let y = if roomy { h - 2 } else { h - 1 };
            let (line, clear) = search.line(width, &self.match_counts());
            put(y, &line);
            hits.search = Some((y, clear));
        }
        let visible = end.saturating_sub(start);
        self.visible = visible;

        let home_keys = if self.stack.is_empty() {
            self.home_keys()
        } else {
            Vec::new()
        };
        let (page, offset) = match self.stack.last() {
            None => {
                if !self.loaded {
                    self.hits = hits;
                    return;
                }
                let selected = self.cursors[self.tab].position(&home_keys);
                let search = &self.search[self.tab];
                let page = if search.active() && home_keys.is_empty() {
                    self.no_match_page()
                } else if self.tab == NOTIFS {
                    self.notif_page(selected, width, &mq)
                } else if self.tab == REVIEW {
                    self.review_page(selected, width, now, &mq)
                } else if self.tab != FEATURES {
                    let (inbox, open) = (&self.inbox, &self.expanded);
                    home::page(inbox, self.tab, open, search, selected, width, now, &mq)
                } else {
                    features::cards(&self.visible_features(), selected, width, now, &mq, search)
                };
                let offset = self.cursors[self.tab].scroll_to(&page, visible);
                (page, offset)
            }
            Some(Screen::Feature { name, cursor }) => {
                let Some(f) = self.features.iter().find(|f| f.name == *name) else {
                    return;
                };
                let selected = cursor.position(&self.feature_keys(name));
                let page = features::tree(f, selected, width, now, &mq);
                let Some(Screen::Feature { cursor, .. }) = self.stack.last_mut() else {
                    return;
                };
                let offset = cursor.scroll_to(&page, visible);
                (page, offset)
            }
            Some(Screen::Pr(_)) => {
                let feature = match self.stack.last() {
                    Some(Screen::Pr(pr)) => pr.view.feature.clone(),
                    _ => String::new(),
                };
                let icon = self
                    .features
                    .iter()
                    .find(|f| f.name == feature)
                    .map_or("", |f| f.icon.as_str())
                    .to_string();
                let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
                    return;
                };
                let lines = pr.render(width, visible, &icon, now);
                let page = Page {
                    lines,
                    ..Default::default()
                };
                (page, 0)
            }
        };
        hits.rows = page
            .entries
            .iter()
            .skip(offset)
            .take(visible)
            .copied()
            .collect();
        self.hits = hits;
        self.marquee_live = mq.overflowed();
        let lines = page.lines;
        for (i, line) in lines.iter().skip(offset).take(visible).enumerate() {
            put(start + i, line);
        }
        drop(put);
        if self.overlay.is_some() {
            let (y, height) = (start as u16, end.saturating_sub(start) as u16);
            let body = ratatui::layout::Rect::new(area.x, area.y + y, area.width, height);
            self.draw_overlay(buf, body, now);
        }
    }

    /// The PRs a tab lists before any filter.
    fn tab_prs(&self, tab: usize) -> Vec<&prm_core::Pr> {
        match tab {
            FEATURES => self.features.iter().flat_map(features::prs).collect(),
            NOTIFS => Vec::new(),
            REVIEW => self.review_prs(),
            tab => {
                let all = search::Search::default();
                let rows = home::entries(&self.inbox, tab, &Default::default(), &all);
                let rows = rows
                    .iter()
                    .map(|e| &home::rows(&self.inbox, e.section)[e.row]);
                rows.flat_map(|r| &r.prs).collect()
            }
        }
    }

    fn match_counts(&self) -> String {
        let search = &self.search[self.tab];
        if !search.active() {
            return String::new();
        }
        if self.tab == NOTIFS {
            return self.notif_match_counts();
        }
        if self.tab == REVIEW {
            return self.review_match_counts();
        }
        let prs = self.tab_prs(self.tab);
        let hits = prs.iter().filter(|p| search.matches(p)).count();
        format!("matches {hits} of {} PRs", prs.len())
    }

    fn tab_matches(&self, tab: usize, probe: &search::Search) -> bool {
        match tab {
            NOTIFS => !self.notifs_matching(probe).is_empty(),
            REVIEW => !self.review_filtered(probe).is_empty(),
            tab => self.tab_prs(tab).iter().any(|p| probe.matches(p)),
        }
    }

    /// The body when the search matches nothing here. It names the other tabs
    /// that match the same query.
    fn no_match_page(&self) -> Page {
        let probe = search::Search {
            query: self.search[self.tab].query.clone(),
            editing: false,
        };
        let others: Vec<&str> = (0..TABS)
            .filter(|&t| t != self.tab && self.tab_matches(t, &probe))
            .map(|t| TAB_NAMES[t])
            .collect();
        let mut text = "  No matches.".to_string();
        if !others.is_empty() {
            text.push_str(&format!(" Matches on {}.", others.join(", ")));
        }
        Page {
            lines: vec![Line::styled(text, DIM)],
            ..Default::default()
        }
    }

    /// The header line, and the columns of each tab label on it.
    fn header(
        &self,
        width: usize,
        now: DateTime<Utc>,
        mq: &Marquee,
    ) -> (Line<'static>, Vec<Range<usize>>) {
        let (ready, blocked) = self.header_counts();
        let mut right = String::new();
        if ready > 0 || blocked > 0 {
            right.push_str(&format!("ready {ready} · blocked {blocked}  "));
        }
        if let Some(t) = self.fresh.as_ref().and_then(|f| f.generated_at) {
            right.push_str(&format!("polled {} ago", age(t.0.to_utc(), now)));
        }
        let mut spans = vec![Span::raw(" ")];
        let mut tabs = Vec::new();
        match self.stack.last() {
            None => {
                let count = |s| home::rows(&self.inbox, s).len();
                let labels = [
                    format!("Needs me {}", count(0) + count(1) + count(2)),
                    format!("Waiting {}", count(home::WAITING)),
                    format!("Features {}", self.features.len()),
                    format!("Notifications {}", self.notif_total()),
                    format!("Review {}", self.review_total()),
                ];
                let mut x = 1;
                for (t, label) in labels.into_iter().enumerate() {
                    // Both looks of a label are 4 columns wider than its text.
                    tabs.push(x..x + label.width() + 4);
                    x = tabs[t].end;
                    if t == self.tab {
                        let pill = fg(ratatui::style::Color::Indexed(231)).bg(ACCENT);
                        spans.push(Span::styled("▐", fg(ACCENT)));
                        spans.push(Span::styled(format!(" {label} "), pill.patch(BOLD)));
                        spans.push(Span::styled("▌", fg(ACCENT)));
                    } else {
                        spans.push(Span::styled(format!("  {label}  "), DIM));
                    }
                }
            }
            Some(screen) => {
                spans.push(Span::styled(" ‹ ", fg(ACCENT).patch(BOLD)));
                let (name, pr) = match screen {
                    Screen::Feature { name, .. } => (name.as_str(), None),
                    Screen::Pr(pr) => (pr.feature.as_str(), Some(pr.view.number)),
                };
                match self.features.iter().find(|f| f.name == name) {
                    Some(f) => spans.extend(features::title(f)),
                    None => spans.push(Span::styled(one_line(name), BOLD)),
                }
                if let Some(number) = pr {
                    spans.push(Span::styled("  /  ", DIM));
                    spans.push(Span::styled(format!("#{number}"), fg(ACCENT).patch(BOLD)));
                }
                // The PR title takes the room left after `#N`; the right-hand text yields to it.
                if let Screen::Pr(pr) = screen
                    && pr.view.snapshot_present
                    && !pr.view.title.is_empty()
                {
                    let used: usize = spans.iter().map(|s| s.content.width()).sum();
                    let room = width.saturating_sub(used + 2);
                    if room > 4 {
                        let title = mq.cell(&one_line(&pr.view.title), room - 2);
                        spans.push(Span::styled(format!("  {title}"), BOLD));
                    }
                }
            }
        }
        let used: usize = spans.iter().map(|s| s.content.width()).sum();
        if !right.is_empty()
            && let Some(pad) = width
                .checked_sub(used + right.len() + 2)
                .filter(|p| *p >= 3)
        {
            spans.push(Span::raw(" ".repeat(pad)));
            spans.push(Span::styled(right, DIM));
        }
        (Line::from(spans), tabs)
    }

    fn message(&self, now: DateTime<Utc>) -> Option<String> {
        if let Some(e) = self.notice.as_ref().or(self.error.as_ref()) {
            return Some(e.clone());
        }
        let f = self.fresh.as_ref().filter(|f| f.stale)?;
        let mut m = match f.generated_at {
            Some(t) => format!("Data is stale, polled {} ago", age(t.0.to_utc(), now)),
            None => "Data is stale, never polled".into(),
        };
        if !f.poll_error.is_empty() {
            m = format!("{m}: {}", one_line(&f.poll_error));
        }
        Some(m)
    }
}
