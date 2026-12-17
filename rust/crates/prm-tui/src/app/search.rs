//! Live search: one query with its editing state, and the line that shows it.
//! Knows nothing about tabs, so the notifications screen can own one too.

use super::style::*;
use prm_core::Pr;
use ratatui::{
    crossterm::event::KeyCode,
    style::{Modifier, Style},
    text::{Line, Span},
};
use std::ops::Range;
use unicode_width::UnicodeWidthStr;

#[derive(Default)]
pub struct Search {
    pub query: String,
    pub editing: bool,
}

impl Search {
    pub fn active(&self) -> bool {
        !self.query.trim().is_empty()
    }

    pub fn clear(&mut self) {
        *self = Search::default();
    }

    /// One key press while editing.
    pub fn key(&mut self, code: KeyCode) {
        match code {
            KeyCode::Enter | KeyCode::Esc => self.editing = false,
            KeyCode::Backspace => {
                self.query.pop();
            }
            KeyCode::Char(c) if !c.is_control() => self.query.push(c),
            _ => {}
        }
    }

    /// As Go: line breaks become spaces, other control characters are dropped.
    pub fn paste(&mut self, text: &str) {
        let chars = text
            .chars()
            .map(|c| if matches!(c, '\r' | '\n') { ' ' } else { c });
        self.query.extend(chars.filter(|c| !c.is_control()));
    }

    /// Every token of the query occurs in at least one of `fields`, ignoring case.
    pub fn hits(&self, fields: &[&str]) -> bool {
        let mut tokens = self.query.split_whitespace();
        tokens.all(|t| fields.iter().any(|f| fold_hit(t, f)))
    }

    pub fn matches(&self, pr: &Pr) -> bool {
        let number = pr.number.to_string();
        let mut fields = vec![number.as_str(), pr.url.as_str()];
        if pr.snapshot_present {
            fields.push(&pr.title);
            fields.extend(pr.reviewers.iter().map(String::as_str));
        }
        self.hits(&fields)
    }

    /// `text` in spans. Where a query token occurs (ignoring case), the span is
    /// `base` with yellow underline.
    pub fn highlight(&self, text: &str, base: Style) -> Vec<Span<'static>> {
        if !self.active() {
            return vec![Span::styled(text.to_string(), base)];
        }
        let at: Vec<(usize, char)> = text.char_indices().collect();
        let mut hit = vec![false; at.len()];
        for token in self.query.split_whitespace() {
            let n = token.chars().count();
            for i in 0..at.len() {
                if fold_starts(token, &text[at[i].0..]) {
                    hit[i..i + n].fill(true);
                }
            }
        }
        let marked = base.patch(fg(YELLOW).add_modifier(Modifier::UNDERLINED));
        let mut spans = Vec::new();
        let mut start = 0;
        for i in 1..=at.len() {
            if i == at.len() || hit[i] != hit[start] {
                let end = at.get(i).map_or(text.len(), |c| c.0);
                let style = if hit[start] { marked } else { base };
                spans.push(Span::styled(text[at[start].0..end].to_string(), style));
                start = i;
            }
        }
        spans
    }

    /// The search line, and the columns of its `(x)` when there is something to clear.
    pub fn line(&self, width: usize, counts: &str) -> (Line<'static>, Option<Range<usize>>) {
        let prefix = "  / ";
        let cursor = if self.editing { "▌" } else { "" };
        if !self.active() {
            let text = if self.editing || !self.query.is_empty() {
                format!("{}{cursor}", self.query)
            } else {
                "search".into()
            };
            return (Line::styled(format!("{prefix}{text}"), DIM), None);
        }
        let clear = "(x)";
        let fixed = prefix.len() + cursor.width() + 1 + clear.len();
        // Counts give way first, then the head of the query.
        let mut counts = format!("  {counts} ");
        if fixed + self.query.width() + counts.width() > width {
            counts.clear();
        }
        let mut query = self.query.as_str();
        while fixed + query.width() > width && !query.is_empty() {
            let mut rest = query.chars();
            rest.next();
            query = rest.as_str();
        }
        let start = prefix.len() + query.width() + cursor.width() + counts.width() + 1;
        let line = Line::from(vec![
            Span::styled(prefix, fg(ACCENT)),
            Span::styled(query.to_string(), BOLD),
            Span::styled(cursor, fg(ACCENT)),
            Span::styled(counts, DIM),
            Span::raw(" "),
            Span::styled(clear, fg(YELLOW)),
        ]);
        (line, Some(start..start + clear.len()))
    }
}

fn fold_hit(token: &str, s: &str) -> bool {
    s.char_indices().any(|(i, _)| fold_starts(token, &s[i..]))
}

/// Whether `s` begins with `token`, ignoring case.
fn fold_starts(token: &str, s: &str) -> bool {
    let same = |a: char, b: char| {
        a == b || a.to_lowercase().eq(b.to_lowercase()) || a.to_uppercase().eq(b.to_uppercase())
    };
    let mut rest = s.chars();
    token
        .chars()
        .all(|t| rest.next().is_some_and(|c| same(t, c)))
}
