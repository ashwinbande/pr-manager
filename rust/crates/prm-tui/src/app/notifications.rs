//! The notifications tab: the fired notifications from `actions.log`, newest first,
//! one bordered card each. Its keys are the cards, so the PR and feature keys do nothing here.

use super::{App, NOTIFS, Page, search::Search, style::*};
use chrono::{DateTime, FixedOffset, Local, TimeZone};
use prm_core::Notification;
use ratatui::{
    style::Style,
    text::{Line, Span},
};
use std::fmt::Display;

impl App {
    /// Reads the history. Called by `reload`, so an entry the daemon appends shows up.
    pub(super) fn load_notifications(&mut self) {
        self.notifs = match self.fetcher.as_ref() {
            Some(c) => c.notification_history(),
            None => Err("no GitHub client is configured".into()),
        };
    }

    /// The notifications that `search` keeps, newest first.
    pub(super) fn notifs_matching(&self, search: &Search) -> Vec<&Notification> {
        let Ok(view) = &self.notifs else {
            return Vec::new();
        };
        let shown = |n: &&Notification| {
            search.hits(&[n.title.as_str(), n.body.as_str(), n.pr_url.as_str()])
        };
        view.notifications.iter().filter(shown).collect()
    }

    pub(super) fn visible_notifs(&self) -> Vec<&Notification> {
        self.notifs_matching(&self.search[NOTIFS])
    }

    /// One key per card. The time and URL tell two notifications apart.
    pub(super) fn notif_keys(&self) -> Vec<String> {
        let keys = |n: &&Notification| format!("{} {} {}", n.ts.to_rfc3339(), n.pr_url, n.title);
        self.visible_notifs().iter().map(keys).collect()
    }

    pub(super) fn notif_total(&self) -> usize {
        self.notifs.as_ref().map_or(0, |v| v.notifications.len())
    }

    /// The search count on this tab: "matches 1 of 3 notifications".
    pub(super) fn notif_match_counts(&self) -> String {
        let (hits, total) = (self.visible_notifs().len(), self.notif_total());
        format!("matches {hits} of {total} notifications")
    }

    /// `N` and the palette: show the tab, with any screen above Home closed.
    pub(super) fn show_notifications(&mut self) {
        self.stack.clear();
        self.tab = NOTIFS;
    }

    /// `enter` opens the card's PR. The tab stays open.
    pub(super) fn open_notif(&mut self, pos: usize) {
        let url = self
            .visible_notifs()
            .get(pos)
            .map(|n| n.pr_url.clone())
            .unwrap_or_default();
        if url.is_empty() {
            self.notice = Some("no PR to open for this notification".into());
        } else {
            self.cmd_open_in_browser(&url);
        }
    }

    /// The tab body: one card per shown notification, `selected` among them.
    pub(super) fn notif_page(&self, selected: usize, width: usize, marquee: &Marquee) -> Page {
        let view = match &self.notifs {
            Ok(v) => v,
            Err(e) => {
                let line = Line::styled(format!("  error: {}", one_line(e)), fg(RED));
                return Page {
                    lines: vec![line],
                    ..Default::default()
                };
            }
        };
        let shown = self.visible_notifs();
        if shown.is_empty() {
            let text = format!("  No notifications in the last {} days.", view.history_days);
            return Page {
                lines: vec![Line::styled(text, DIM)],
                ..Default::default()
            };
        }
        let mut page = Page::default();
        for (i, n) in shown.iter().enumerate() {
            if i > 0 {
                push(&mut page, Line::default(), None);
            }
            let is_selected = i == selected;
            let card = Card {
                width,
                border: if is_selected { fg(ACCENT) } else { DIM },
                selected: is_selected,
            };
            let start = page.lines.len();
            let when = vec![Span::styled(stamp(n.ts, &Local), BOLD)];
            // The title sits on the top border, left of the date-time; `top` cuts it to fit.
            let title = one_line(&n.title);
            let title = if is_selected && !title.is_empty() {
                marquee.cell(&title, card.title_avail(&when))
            } else {
                title
            };
            let title_style = if is_selected {
                fg(ACCENT).patch(BOLD)
            } else {
                Style::new()
            };
            let top = card.top(vec![Span::styled(title, title_style)], when);
            push(&mut page, top, Some(i));
            let body = one_line(&n.body);
            if !body.is_empty() {
                let text = if is_selected {
                    marquee.cell(&body, inner(width))
                } else {
                    body
                };
                let content = vec![Span::styled(text, DIM)];
                push(&mut page, card.row(content, false), Some(i));
            }
            push(&mut page, card.bottom(), Some(i));
            if is_selected {
                page.focus = start..page.lines.len();
            }
        }
        page
    }
}

/// Adds a line and its entry, so a click on the line reaches the card.
fn push(page: &mut Page, line: Line<'static>, entry: Option<usize>) {
    page.entries.resize(page.lines.len(), None);
    page.entries.push(entry);
    page.lines.push(line);
}

/// The card title: the time in `zone`, as `Dec 17 07:43`.
pub(super) fn stamp<Tz: TimeZone>(ts: DateTime<FixedOffset>, zone: &Tz) -> String
where
    Tz::Offset: Display,
{
    ts.with_timezone(zone).format("%b %d %H:%M").to_string()
}
