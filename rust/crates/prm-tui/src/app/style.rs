//! Shared look: palette, status wording and colors, text fitting, rounded boxes.

use chrono::{DateTime, Utc};
use prm_core::Pr;
use ratatui::{
    style::{Color, Modifier, Style},
    text::{Line, Span},
};
use std::cell::Cell;
use std::time::Duration;
use unicode_width::UnicodeWidthStr;

// Mid-tones from the 256-color palette: readable on light and dark backgrounds.
pub const ACCENT: Color = Color::Indexed(69);
pub const RED: Color = Color::Indexed(167);
pub const YELLOW: Color = Color::Indexed(172);
pub const GREEN: Color = Color::Indexed(71);
pub const MAGENTA: Color = Color::Indexed(134);
pub const CYAN: Color = Color::Indexed(37);
pub const GRAY: Color = Color::Indexed(244);
pub const DIM: Style = Style::new().add_modifier(Modifier::DIM);
pub const BOLD: Style = Style::new().add_modifier(Modifier::BOLD);

pub fn fg(color: Color) -> Style {
    Style::new().fg(color)
}

pub fn feature_color(name: &str) -> Color {
    match name {
        "red" => RED,
        "orange" => Color::Indexed(208),
        "yellow" => Color::Indexed(178),
        "green" => GREEN,
        "cyan" => CYAN,
        "blue" => ACCENT,
        "magenta" => MAGENTA,
        _ => GRAY,
    }
}

/// A derived status in words, with the color of what it means.
pub fn status(status: &str) -> (&str, Color) {
    match status {
        "draft" => ("draft", GRAY),
        "conflict" => ("conflict", RED),
        "ci_failed" => ("CI failing", RED),
        "changes_requested" => ("changes asked", RED),
        "ci_pending" => ("CI running", YELLOW),
        "ready_to_merge" => ("ready", GREEN),
        "approved" => ("approved", GREEN),
        "awaiting_review" => ("in review", YELLOW),
        "pending_team_ask" => ("ask the team", CYAN),
        "self_review" => ("self review", CYAN),
        "merged" => ("merged", MAGENTA),
        "closed" => ("closed", GRAY),
        other => (other, GRAY),
    }
}

pub fn pr_status(pr: &Pr) -> (&str, Color) {
    if pr.snoozed && !matches!(pr.status.as_str(), "merged" | "closed") {
        ("snoozed", GRAY)
    } else {
        let (word, color) = status(&pr.status);
        let word = match word {
            _ if pr.ci_category != "no_ci" => word,
            "ready" => "ready · no CI",
            "approved" => "approved · no CI",
            "in review" => "in review · no CI",
            "ask the team" => "ask the team · no CI",
            "self review" => "self review · no CI",
            other => other,
        };
        (word, color)
    }
}

pub fn status_dot(status_name: &str, color: Color) -> Span<'static> {
    let symbol = match status_name {
        "merged" => "✓",
        "closed" => "✕",
        _ => "●",
    };
    Span::styled(symbol, fg(color))
}

/// The worst CI result among `prs`, as a dot.
pub fn ci_dot(prs: &[Pr]) -> Span<'static> {
    let has = |c: &str| prs.iter().any(|p| p.ci_category == c);
    let (symbol, color) = if has("failed") {
        ("●", RED)
    } else if has("ci_pending") {
        ("●", YELLOW)
    } else if has("green") {
        ("●", GREEN)
    } else {
        ("○", GRAY)
    };
    Span::styled(symbol, fg(color))
}

pub fn named(pr: &Pr) -> String {
    if pr.title.is_empty() {
        format!("{}#{}", pr.repo, pr.number)
    } else {
        one_line(&pr.title)
    }
}

pub fn short_repo(repo: &str) -> &str {
    repo.rsplit('/').next().unwrap_or(repo)
}

/// One line of remote text: escape sequences removed first, so a payload
/// such as an OSC title never shows as visible text.
pub fn one_line(s: &str) -> String {
    super::md::strip_escapes(s)
        .split_whitespace()
        .collect::<Vec<_>>()
        .join(" ")
}

pub fn age(t: DateTime<Utc>, now: DateTime<Utc>) -> String {
    let m = now.signed_duration_since(t).num_minutes().max(0);
    match m {
        0..60 => format!("{m}m"),
        60..1440 => format!("{}h", m / 60),
        1440..43200 => format!("{}d", m / 1440),
        _ => format!("{}mo", m / 43200),
    }
}

/// Age of the oldest of `prs`, or empty.
pub fn oldest<'a>(prs: impl Iterator<Item = &'a Pr>, now: DateTime<Utc>) -> String {
    prs.filter_map(|p| p.created_at)
        .map(|t| t.0.to_utc())
        .min()
        .map_or_else(String::new, |t| age(t, now))
}

/// Cuts `s` to `max` terminal columns, on a grapheme boundary, ending in `…`.
pub fn truncate(s: &str, max: usize) -> String {
    if s.width() <= max {
        return s.to_string();
    }
    if max == 0 {
        return String::new();
    }
    let span = Span::raw(s);
    let mut out = String::new();
    let mut used = 0;
    for g in span.styled_graphemes(Style::new()) {
        used += g.symbol.width();
        if used > max - 1 {
            break;
        }
        out.push_str(g.symbol);
    }
    out.push('…');
    out
}

/// `s` cut or padded to exactly `width` columns.
pub fn cell(s: &str, width: usize) -> String {
    let t = truncate(s, width);
    let pad = width.saturating_sub(t.width());
    t + &" ".repeat(pad)
}

/// Marquee timing: one column per `MARQUEE_STEP`, held `MARQUEE_HOLD` steps
/// (1.2 s) at each end.
pub const MARQUEE_STEP: Duration = Duration::from_millis(200);
const MARQUEE_HOLD: u128 = 6;

/// The window offset after `elapsed`, for text `over` columns too wide.
/// Holds at the head, scrolls to the tail, holds, then jumps back to the head.
pub fn marquee_offset(elapsed: Duration, over: usize) -> usize {
    let steps = elapsed.as_millis() / MARQUEE_STEP.as_millis();
    // Head hold, one step per column, tail hold; the first step of the head hold is also its last.
    let cycle = 2 * MARQUEE_HOLD + over.max(1) as u128 - 1;
    let k = steps % cycle;
    ((k + 1).saturating_sub(MARQUEE_HOLD) as usize).min(over)
}

/// A scrolling marquee window of `s` in `width` columns at `elapsed`. Short
/// text is padded as `cell`. A wide character cut by the window start shows as
/// one space, so the window is always exactly `width` columns.
pub fn marquee_cell(s: &str, width: usize, elapsed: Duration) -> String {
    if s.width() <= width || width == 0 {
        return cell(s, width);
    }
    let o = marquee_offset(elapsed, s.width() - width);
    if o == 0 {
        return cell(s, width);
    }
    let span = Span::raw(s);
    let mut out = String::new();
    let mut col = 0;
    for g in span.styled_graphemes(Style::new()) {
        let w = g.symbol.width();
        if col < o {
            if col + w > o {
                out.push(' ');
            }
            col += w;
            continue;
        }
        if out.width() + w > width {
            break;
        }
        out.push_str(g.symbol);
        col += w;
    }
    while out.width() < width {
        out.push(' ');
    }
    out
}

/// The marquee state of one frame: its clock, and whether any cell in the
/// frame overflowed (so the frame needs redrawing on the step interval).
pub struct Marquee {
    pub elapsed: Duration,
    overflowed: Cell<bool>,
}

impl Marquee {
    pub fn new(elapsed: Duration) -> Self {
        Marquee {
            elapsed,
            overflowed: Cell::new(false),
        }
    }

    /// Scrolls `s` in `width` columns. Use only on the focused item.
    pub fn cell(&self, s: &str, width: usize) -> String {
        if s.width() > width {
            self.overflowed.set(true);
        }
        marquee_cell(s, width, self.elapsed)
    }

    pub fn overflowed(&self) -> bool {
        self.overflowed.get()
    }
}

fn spans_width(spans: &[Span]) -> usize {
    spans.iter().map(|s| s.content.width()).sum()
}

/// `spans` cut or padded to exactly `width` columns.
pub fn fit(spans: Vec<Span<'static>>, width: usize) -> Vec<Span<'static>> {
    let mut out = Vec::new();
    let mut left = width;
    for s in spans {
        if left == 0 {
            break;
        }
        let w = s.content.width();
        if w <= left {
            left -= w;
            out.push(s);
        } else {
            let t = truncate(&s.content, left);
            left -= t.width();
            out.push(Span::styled(t, s.style));
            break;
        }
    }
    if left > 0 {
        out.push(Span::raw(" ".repeat(left)));
    }
    out
}

/// Word-wraps `s` to `width` columns; a word longer than a line is cut.
pub fn wrap(s: &str, width: usize) -> Vec<String> {
    let mut lines = vec![String::new()];
    for word in s.split_whitespace() {
        let line = lines.last_mut().expect("never empty");
        if !line.is_empty() && line.width() + 1 + word.width() > width {
            lines.push(truncate(word, width));
        } else {
            if !line.is_empty() {
                line.push(' ');
            }
            line.push_str(word);
            *line = truncate(line, width);
        }
    }
    lines
}

/// Columns a box's body row has for content in a screen `width` wide.
pub fn inner(width: usize) -> usize {
    width.saturating_sub(9)
}

fn marker(on: bool) -> Span<'static> {
    Span::styled(if on { "▌ " } else { "  " }, fg(ACCENT))
}

/// A rounded box as flat lines, so a list can scroll through the middle of it.
pub struct Card {
    pub width: usize,
    pub border: Style,
    /// Marks the whole box as selected.
    pub selected: bool,
}

impl Card {
    /// Columns the title may use, and whether `right` is shown at all.
    fn title_room(&self, right: &[Span<'static>]) -> (usize, usize) {
        // margin 2, "╭─ " 3, " " after the title, "─╮" 2, right margin 2
        let room = self.width.saturating_sub(10);
        let mut right_w = match spans_width(right) {
            0 => 0,
            w => w + 2,
        };
        if right_w + 8 > room {
            right_w = 0;
        }
        (room - right_w, right_w)
    }

    /// Columns a card title may use beside `right`.
    pub fn title_avail(&self, right: &[Span<'static>]) -> usize {
        self.title_room(right).0
    }

    pub fn top(&self, title: Vec<Span<'static>>, right: Vec<Span<'static>>) -> Line<'static> {
        let (avail, right_w) = self.title_room(&right);
        let room = avail + right_w;
        let title_w = spans_width(&title).min(avail);
        let fill = room - right_w - title_w;
        let mut spans = vec![marker(self.selected), Span::styled("╭─ ", self.border)];
        spans.extend(fit(title, title_w));
        spans.push(Span::styled(format!(" {}", "─".repeat(fill)), self.border));
        if right_w > 0 {
            spans.push(Span::raw(" "));
            spans.extend(right);
            spans.push(Span::raw(" "));
        }
        spans.push(Span::styled("─╮", self.border));
        Line::from(spans)
    }

    pub fn row(&self, content: Vec<Span<'static>>, selected: bool) -> Line<'static> {
        let mut spans = vec![marker(self.selected), Span::styled("│", self.border)];
        spans.push(marker(selected && !self.selected));
        spans.extend(fit(content, inner(self.width)));
        spans.push(Span::styled(" │", self.border));
        Line::from(spans)
    }

    pub fn bottom(&self) -> Line<'static> {
        let fill = "─".repeat(self.width.saturating_sub(6));
        Line::from(vec![
            marker(self.selected),
            Span::styled(format!("╰{fill}╯"), self.border),
        ])
    }
}
