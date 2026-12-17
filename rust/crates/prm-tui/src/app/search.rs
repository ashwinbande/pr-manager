//! Live search: one query with its editing state, and the line that shows it.
//! Knows nothing about tabs, so the notifications screen can own one too.

use super::style::*;
use prm_core::Pr;
use ratatui::{
    crossterm::event::KeyCode,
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
    let same = |a: char, b: char| {
        a == b || a.to_lowercase().eq(b.to_lowercase()) || a.to_uppercase().eq(b.to_uppercase())
    };
    s.char_indices().any(|(i, _)| {
        let mut rest = s[i..].chars();
        token
            .chars()
            .all(|t| rest.next().is_some_and(|c| same(t, c)))
    })
}
