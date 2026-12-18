//! The modal overlay: a box centred over the screen, cleared behind it, sized
//! to its body, with its title in the top border. Its keys go to the footer.

use super::overlay::*;
use super::render::*;
use super::style::*;
use super::{App, FEATURES, NOTIFS, REVIEW, Screen};
use chrono::{DateTime, Utc};
use ratatui::{
    buffer::Buffer,
    layout::Rect,
    text::{Line, Span},
    widgets::{Clear, Widget},
};
use unicode_width::UnicodeWidthStr;

/// Widest a modal box may be, border included.
const MAX_OUTER: usize = 120;
/// Blank columns between a box border and its text.
const PAD: usize = 2;

impl App {
    /// Draws the open overlay centred in `area`, the body region. Header and footer stay visible.
    pub(super) fn draw_overlay(&self, buf: &mut Buffer, area: Rect, now: DateTime<Utc>) {
        let Some(ov) = &self.overlay else {
            return;
        };
        let (w, h) = (area.width as usize, area.height as usize);
        let rows = h.saturating_sub(2);
        let max_inner = w
            .saturating_sub(4)
            .min(MAX_OUTER)
            .saturating_sub(2 + 2 * PAD);
        if rows == 0 || max_inner < 8 {
            return;
        }
        let title = truncate(&ov.title(), max_inner);
        let body = ov.lines(max_inner, rows, now);
        let inner = body
            .iter()
            .map(|l| l.width())
            .max()
            .unwrap_or(0)
            .max(title.width())
            .min(max_inner);
        let outer_w = inner + 2 + 2 * PAD;
        let outer_h = body.len().min(rows) + 2;
        let x0 = area.x as usize + (w - outer_w) / 2;
        let y0 = area.y as usize + (h - outer_h) / 2;

        Clear.render(
            Rect::new(x0 as u16, y0 as u16, outer_w as u16, outer_h as u16),
            buf,
        );
        let edge = fg(ACCENT);
        // Top border: "╭─ title ───╮", the title in bold.
        let fill = outer_w - title.width() - 5;
        let top = Line::from(vec![
            Span::styled("╭─ ", edge),
            Span::styled(title, BOLD),
            Span::styled(format!(" {}╮", "─".repeat(fill)), edge),
        ]);
        buf.set_line(x0 as u16, y0 as u16, &top, outer_w as u16);
        for (i, line) in body.iter().take(outer_h - 2).enumerate() {
            let mut spans = vec![Span::styled("│", edge), Span::raw(" ".repeat(PAD))];
            let text = line
                .spans
                .iter()
                .map(|s| Span::styled(s.content.clone(), line.style.patch(s.style)))
                .collect();
            spans.extend(fit(text, inner));
            spans.push(Span::raw(" ".repeat(PAD)));
            spans.push(Span::styled("│", edge));
            let y = (y0 + 1 + i) as u16;
            buf.set_line(x0 as u16, y, &Line::from(spans), outer_w as u16);
        }
        let bottom = format!("╰{}╯", "─".repeat(outer_w - 2));
        let y = (y0 + outer_h - 1) as u16;
        buf.set_line(x0 as u16, y, &Line::styled(bottom, edge), outer_w as u16);
    }
}

impl Overlay {
    /// The border title. Plain words only; the keys are in `keys`.
    pub(super) fn title(&self) -> String {
        match self {
            Overlay::Palette(_) => "commands".into(),
            Overlay::Composer(c) => {
                let verb = if c.kind == "approve" {
                    "approve"
                } else {
                    "comment"
                };
                format!("{verb} {}", pr_label(&c.url))
            }
            Overlay::Merge(m) => format!("merge {}", pr_label(&m.url)),
            Overlay::Confirm(c) => match c.kind {
                "custom-action" => format!("run custom action {:?}?", c.action_name),
                "untrack" => format!("untrack {}?", pr_label(&c.url)),
                "archive" => format!("archive feature {:?}?", c.feature),
                "unarchive" => format!("unarchive feature {:?}?", c.feature),
                "rerequest" => format!("re-request review on {}?", pr_label(&c.url)),
                "quit" => "quit pr-manager?".into(),
                _ => "confirm".into(),
            },
            Overlay::Snooze(s) if s.custom => format!("snooze {}, custom days", pr_label(&s.url)),
            Overlay::Snooze(s) => format!("snooze {}", pr_label(&s.url)),
            Overlay::Picker(p) => format!("move {} to feature", pr_label(&p.url)),
            Overlay::Prompt(_) => "new feature".into(),
            Overlay::Multi(m) if m.kind == "new-feature-urls" => {
                format!("new feature {:?}", m.pending_feature)
            }
            Overlay::Multi(m) => format!("add PRs to feature {:?}", m.feature),
            Overlay::CustomActions(c) if c.url.is_empty() => {
                format!("custom actions for {}", c.feature)
            }
            Overlay::CustomActions(c) => format!("custom actions for {}", pr_label(&c.url)),
            Overlay::Help(_) => "keymap".into(),
            Overlay::Daemon(_) => "daemon".into(),
            Overlay::Log(l) => format!("actions.log (read-only): {}", pr_label(&l.url)),
        }
    }

    /// The keys this overlay takes, for the footer. Each entry is one hint.
    pub(super) fn keys(&self) -> &'static [&'static str] {
        match self {
            Overlay::Palette(_) => &["type to filter", "↑/↓ move", "enter run", "esc close"],
            Overlay::Composer(_) => &["ctrl+s submit", "esc cancel"],
            Overlay::Merge(m) => match &m.pf {
                None => &["esc cancel"],
                Some(Err(_)) => &["esc close"],
                Some(Ok(_)) if m.blocked() => &["esc close"],
                Some(Ok(_)) if m.stack_blocked() && m.stage == 1 => {
                    &["y merge anyway", "esc cancel"]
                }
                Some(Ok(_)) if m.stack_blocked() => &["y continue", "esc cancel"],
                Some(Ok(_)) => &["y merge", "esc cancel"],
            },
            Overlay::Confirm(_) => &["y confirm", "esc cancel"],
            Overlay::Snooze(s) if s.custom => &["enter snooze", "esc back"],
            Overlay::Snooze(_) => &["j/k choose", "enter select", "esc cancel"],
            Overlay::Picker(_) => &["j/k choose", "enter select", "esc cancel"],
            Overlay::Prompt(_) => &["enter continue", "esc cancel"],
            Overlay::Multi(_) => &["ctrl+s finish", "esc cancel"],
            Overlay::CustomActions(_) => &["j/k choose", "enter run", "esc cancel"],
            Overlay::Help(_) => &["j/k scroll", "esc close"],
            Overlay::Daemon(_) => &["p poll now", "esc close"],
            Overlay::Log(_) => &["j/k scroll", "esc close"],
        }
    }

    /// The body, at most `height` lines, each at most `width` columns.
    pub(super) fn lines(
        &self,
        width: usize,
        height: usize,
        now: DateTime<Utc>,
    ) -> Vec<Line<'static>> {
        match self {
            Overlay::Palette(p) => palette_lines(p, width, height),
            Overlay::Composer(c) => composer_lines(c, width, height),
            Overlay::Merge(m) => merge_lines(m, width),
            Overlay::Confirm(c) => confirm_lines(c, width),
            Overlay::Snooze(s) => snooze_lines(s, width),
            Overlay::Picker(p) => picker_lines(p, width),
            Overlay::Prompt(p) => prompt_lines(p, width),
            Overlay::Multi(m) => multi_lines(m, width, height),
            Overlay::CustomActions(c) => custom_action_lines(c, width),
            Overlay::Help(h) => help_lines(h, width, height),
            Overlay::Daemon(d) => daemon_lines(d, width, now),
            Overlay::Log(l) => log_lines(l, width, height),
        }
    }
}

impl App {
    /// The footer: the keys the open overlay or screen takes, as whole hints that fit.
    pub(super) fn help(&self, width: usize) -> String {
        if let Some(ov) = &self.overlay {
            return hints_line(ov.keys(), width);
        }
        let search = &self.search[self.tab];
        let keys: Vec<&str> = match self.stack.last() {
            None if search.editing => vec!["type to filter", "enter done", "esc done"],
            None if self.tab == NOTIFS => vec![
                "j/k move",
                "enter open PR",
                "/ search",
                "tab switch",
                "q quit",
                "ctrl+k commands",
                "? help",
            ],
            None if self.tab == REVIEW => vec![
                "j/k move",
                "enter open PR",
                "z snooze",
                "u actions",
                "/ search",
                "tab switch",
                "q quit",
                "ctrl+k commands",
                "? help",
            ],
            None if self.tab == FEATURES => vec![
                "j/k move",
                "enter open",
                "/ search",
                "tab switch",
                "q quit",
                "ctrl+k commands",
                "? help",
            ],
            None => vec![
                "j/k move",
                "enter open",
                "space expand",
                "/ search",
                "tab switch",
                "q quit",
                "ctrl+k commands",
                "? help",
            ],
            Some(Screen::Feature { .. }) => vec!["j/k move", "enter open", "esc back"],
            Some(Screen::Pr(_)) => self.pr_help(),
        };
        hints_line(&keys, width)
    }
}

/// A footer line: whole hints, joined by four spaces, as many as fit in `width`.
/// `mouse` reads the same spacing back to find the key under a click.
pub(super) fn hints_line(keys: &[&str], width: usize) -> String {
    let mut out = String::from("  ");
    for (i, key) in keys.iter().enumerate() {
        let sep = if i == 0 { "" } else { "    " };
        if out.width() + sep.len() + key.width() > width {
            break;
        }
        out.push_str(sep);
        out.push_str(key);
    }
    out
}
