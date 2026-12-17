//! The inbox tabs: `Needs me` and `Waiting`, one rounded box per section.

use super::{Page, search::Search, style::*};
use chrono::{DateTime, Utc};
use prm_core::{Inbox, Row, RowKind};
use ratatui::{style::Color, text::Span};
use std::collections::HashSet;
use unicode_width::UnicodeWidthStr;

const SECTIONS: [(&str, Color); 4] = [
    ("Reply", YELLOW),
    ("Ping", MAGENTA),
    ("Ship", GREEN),
    ("Waiting", ACCENT),
];
pub const WAITING: usize = 3;

pub fn rows(inbox: &Inbox, section: usize) -> &[Row] {
    [&inbox.reply, &inbox.ping, &inbox.ship, &inbox.waiting][section]
}

fn sections(tab: usize) -> std::ops::Range<usize> {
    if tab == 0 { 0..WAITING } else { WAITING..4 }
}

/// A selectable line: a row, or one PR inside an expanded row.
#[derive(Clone, Copy)]
pub struct Entry {
    pub section: usize,
    pub row: usize,
    pub child: Option<usize>,
}

impl Entry {
    /// Identifies the line across reloads. No section: a PR can change section.
    pub fn key(&self, inbox: &Inbox) -> String {
        let row = &rows(inbox, self.section)[self.row];
        match self.child {
            Some(p) => format!("{}\n{}", row_id(row), row.prs[p].url),
            None => row_id(row),
        }
    }
}

pub type Expanded = HashSet<(usize, String)>;

/// The feature is part of it: one URL can be tracked in several features.
pub fn row_id(row: &Row) -> String {
    let url = row.prs.first().map_or("", |p| p.url.as_str());
    format!("{}\n{url}", row.feature)
}

/// A search shows the rows with a matching PR, opened on their matching PRs.
pub fn entries(inbox: &Inbox, tab: usize, expanded: &Expanded, search: &Search) -> Vec<Entry> {
    let mut out = Vec::new();
    for section in sections(tab) {
        for (row, r) in rows(inbox, section).iter().enumerate() {
            let entry = |child| Entry {
                section,
                row,
                child,
            };
            if search.active() && !r.prs.iter().any(|p| search.matches(p)) {
                continue;
            }
            out.push(entry(None));
            if r.prs.len() > 1 && (search.active() || expanded.contains(&(section, row_id(r)))) {
                let shown = (0..r.prs.len()).filter(|p| search.matches(&r.prs[*p]));
                out.extend(shown.map(|p| entry(Some(p))));
            }
        }
    }
    out
}

#[allow(clippy::too_many_arguments)]
pub fn page(
    inbox: &Inbox,
    tab: usize,
    expanded: &Expanded,
    search: &Search,
    selected: usize,
    width: usize,
    now: DateTime<Utc>,
    marquee: &Marquee,
) -> Page {
    let mut page = Page::default();
    let entries = entries(inbox, tab, expanded, search);
    let cols = columns(inbox, tab, inner(width), now);
    let mut i = 0;
    for s in sections(tab) {
        let all = rows(inbox, s);
        let shown = entries
            .iter()
            .filter(|e| e.section == s && e.child.is_none());
        let shown = shown.count();
        if shown == 0 {
            continue;
        }
        if !page.lines.is_empty() {
            page.lines.push("".into());
        }
        let (name, color) = SECTIONS[s];
        let card = Card {
            width,
            border: fg(color),
            selected: false,
        };
        let top = page.lines.len();
        page.lines.push(card.top(
            vec![Span::styled(name, fg(color).patch(BOLD))],
            vec![Span::styled(shown.to_string(), fg(color))],
        ));
        let first = i;
        while let Some(e) = entries.get(i).filter(|e| e.section == s) {
            let is_selected = i == selected;
            if is_selected {
                // The section title comes along with its first row.
                let from = if i == first { top } else { page.lines.len() };
                page.focus = from..page.lines.len() + 1;
            }
            let last = entries.get(i + 1).is_none_or(|next| next.child.is_none());
            let content = line(
                &all[e.row],
                e,
                last,
                is_selected,
                &cols,
                now,
                marquee,
                search,
            );
            page.entries.resize(page.lines.len(), None);
            page.entries.push(Some(i));
            page.lines.push(card.row(content, is_selected));
            i += 1;
        }
        if page.focus.end == page.lines.len() {
            page.focus.end += 1; // and the bottom border with its last row
        }
        page.lines.push(card.bottom());
    }
    if page.lines.is_empty() {
        let text = if search.active() {
            "  No matches."
        } else {
            ["  Nothing needs you.", "  Nothing waiting."][tab]
        };
        page.lines.push(ratatui::text::Line::styled(text, DIM));
    }
    page
}

/// Widths of title, count, detail, age. Measured over collapsed and expanded
/// lines alike, so columns do not jump on expand.
fn columns(inbox: &Inbox, tab: usize, inner: usize, now: DateTime<Utc>) -> [usize; 4] {
    let mut c = [0; 4];
    for s in sections(tab) {
        for row in rows(inbox, s) {
            let children = (row.prs.len() > 1).then_some(0..row.prs.len());
            for p in std::iter::once(None).chain(children.into_iter().flatten().map(Some)) {
                for (max, cell) in c.iter_mut().zip(&cells(s, row, p, now)) {
                    *max = (*max).max(cell.width());
                }
            }
        }
    }
    // icon 3 and dot 2 before the title; the gaps after it are 3, 2, 3.
    let room = inner.saturating_sub(5 + c[1] + c[2] + c[3] + 8);
    if room < 12 {
        // Too narrow for the side columns: the title gets everything.
        return [inner.saturating_sub(5), 0, 0, 0];
    }
    c[0] = room;
    c
}

#[allow(clippy::too_many_arguments)]
pub(super) fn line(
    row: &Row,
    e: &Entry,
    last: bool,
    selected: bool,
    cols: &[usize; 4],
    now: DateTime<Utc>,
    marquee: &Marquee,
    search: &Search,
) -> Vec<Span<'static>> {
    let [title, count, detail, age] = cells(e.section, row, e.child, now);
    let (lead, prs) = match e.child {
        Some(p) => {
            let branch = if last { "└─ " } else { "├─ " };
            (Span::styled(branch, DIM), &row.prs[p..=p])
        }
        None if row.icon.is_empty() => (
            Span::styled("◆  ", fg(feature_color(row.color.as_deref().unwrap_or("")))),
            &row.prs[..],
        ),
        None => (Span::raw(cell(&row.icon, 2) + " "), &row.prs[..]),
    };
    let title_style = match (selected, e.child) {
        (true, _) => fg(ACCENT).patch(BOLD),
        (false, Some(_)) => DIM,
        (false, None) => ratatui::style::Style::new(),
    };
    let title_cell = if selected {
        marquee.cell(&title, cols[0])
    } else {
        cell(&title, cols[0])
    };
    let mut spans = vec![lead, ci_dot(prs), Span::raw(" ")];
    spans.extend(search.highlight(&title_cell, title_style));
    if cols[1] > 0 {
        let detail_color = match e.section {
            0 if detail == "changes asked" => RED,
            0 | 1 => YELLOW,
            2 => GREEN,
            _ => prs.first().map_or(GRAY, |p| pr_status(p).1),
        };
        let count = format!("   {}  ", cell(&count, cols[1]));
        // Only a `#N` cell can match; `N PRs` is a label.
        match prs {
            [_] => spans.extend(search.highlight(&count, DIM)),
            _ => spans.push(Span::styled(count, DIM)),
        }
        spans.push(Span::styled(cell(&detail, cols[2]), fg(detail_color)));
        spans.push(Span::styled(format!("   {age:>w$}", w = cols[3]), DIM));
    }
    spans
}

/// Title, count, detail, age of a row, or of one PR inside it.
fn cells(section: usize, row: &Row, child: Option<usize>, now: DateTime<Utc>) -> [String; 4] {
    let prs = match child {
        Some(p) => &row.prs[p..=p],
        None => &row.prs[..],
    };
    let title = match (child, row.kind, prs) {
        (Some(_), _, [pr]) | (None, RowKind::Pr, [pr]) => named(pr),
        _ => one_line(&row.title),
    };
    let count = match prs {
        [pr] => format!("#{}", pr.number),
        _ => format!("{} PRs", prs.len()),
    };
    let detail = match section {
        0 => match prs.iter().map(|p| p.unresolved_count).sum::<i64>() {
            0 => "changes asked".into(),
            1 => "1 thread".into(),
            n => format!("{n} threads"),
        },
        1 => "no review".into(),
        2 if child.is_some() => "approved".into(),
        2 => "all approved".into(),
        _ => prs.first().map_or("", |p| pr_status(p).0).into(),
    };
    let since = prs
        .iter()
        .filter_map(|p| {
            let waiting = p.waiting_since.filter(|_| section == 1);
            waiting.or(p.created_at).map(|t| t.0.to_utc())
        })
        .min();
    [
        title,
        count,
        detail,
        since.map_or_else(String::new, |t| super::style::age(t, now)),
    ]
}
