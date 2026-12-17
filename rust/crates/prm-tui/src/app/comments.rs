//! Comments tab state and rendering: the chat timeline and the composer box.

use super::md::{md_lines, strip_escapes};
use super::pr::Load;
use super::style::*;
use prm_core::{CommentsView, Time};
use ratatui::{
    style::Style,
    text::{Line, Span},
};

pub(super) struct CommentsState {
    pub(super) load: Load<CommentsView>,
    pub(super) seq: u64,
    pub(super) send_seq: u64,
    /// None means the latest item (Go's sentinel).
    pub(super) selected: Option<usize>,
    pub(super) scroll: usize,
    pub(super) cache: Option<(usize, Vec<Line<'static>>, Vec<usize>)>,
    pub(super) draft: String,
    pub(super) typing: bool,
    /// (PR URL, thread id, label) captured when the composer opened.
    pub(super) target: Option<(String, String, String)>,
    pub(super) err: Option<String>,
}

impl CommentsState {
    pub(super) fn view(&self) -> Option<&CommentsView> {
        match &self.load {
            Load::Ready(v) => Some(v),
            _ => None,
        }
    }

    pub(super) fn selected_index(&self) -> Option<usize> {
        let len = self.view()?.items.len();
        if len == 0 {
            return None;
        }
        Some(self.selected.unwrap_or(len - 1).min(len - 1))
    }
}

pub(super) fn timeline(c: &mut CommentsState, width: usize) -> (Vec<Line<'static>>, Vec<usize>) {
    if let Some((w, lines, starts)) = &c.cache
        && *w == width
    {
        return (lines.clone(), starts.clone());
    }
    let view = c.view().expect("ready");
    let selected = c.selected_index();
    let (lines, starts) = build_timeline(view, selected, width);
    c.cache = Some((width, lines.clone(), starts.clone()));
    (lines, starts)
}

fn when(t: Time) -> String {
    if t == Time::default() {
        String::new()
    } else {
        t.0.to_utc().format("%Y-%m-%d %H:%M").to_string()
    }
}

pub(super) fn build_timeline(
    view: &CommentsView,
    selected: Option<usize>,
    width: usize,
) -> (Vec<Line<'static>>, Vec<usize>) {
    let mut lines: Vec<Line<'static>> = Vec::new();
    let mut starts = Vec::new();
    let eff = width.saturating_sub(2).max(8);
    for (idx, it) in view.items.iter().enumerate() {
        if idx > 0 {
            lines.push(Line::raw(""));
        }
        let start = lines.len();
        starts.push(start);
        let author = if it.author.is_empty() {
            "(deleted user)".to_string()
        } else {
            strip_escapes(&it.author)
        };
        let at = when(it.created_at);
        let mut header = vec![Span::styled(format!("@{author}"), fg(ACCENT).patch(BOLD))];
        if !at.is_empty() {
            header.push(Span::styled(format!(" {at}"), DIM));
        }
        let loc = |path: &str, line: i64| {
            if path.is_empty() {
                String::new()
            } else if line > 0 {
                format!("{path}:{line}")
            } else {
                path.to_string()
            }
        };
        match it.kind {
            "thread" if it.resolved => {
                let first = it
                    .body
                    .lines()
                    .map(str::trim)
                    .find(|l| !l.is_empty())
                    .unwrap_or("");
                let text = truncate(
                    &format!("@{author} {} [resolved] {}", loc(&it.path, it.line), first),
                    eff,
                );
                lines.push(Line::styled(text, DIM));
            }
            "thread" => {
                let at_loc = loc(&it.path, it.line);
                if !at_loc.is_empty() {
                    header.push(Span::styled(format!(" {at_loc}"), DIM));
                }
                header.push(Span::styled(" [unresolved]", fg(YELLOW)));
                lines.push(Line::from(fit(header, eff)));
                lines.extend(md_lines(&it.body, eff, "  "));
                for r in it.replies.iter().skip(1) {
                    let ra = if r.author.is_empty() {
                        "(deleted user)".to_string()
                    } else {
                        strip_escapes(&r.author)
                    };
                    let rat = when(r.created_at);
                    lines.push(Line::styled(
                        truncate(
                            &format!(
                                "    @{ra}{}",
                                if rat.is_empty() {
                                    String::new()
                                } else {
                                    format!(" {rat}")
                                }
                            ),
                            eff,
                        ),
                        DIM,
                    ));
                    lines.extend(md_lines(&r.body, eff, "    "));
                }
            }
            "review" => {
                if !it.state.is_empty() {
                    let color = match it.state.as_str() {
                        "APPROVED" => GREEN,
                        "CHANGES_REQUESTED" => RED,
                        _ => YELLOW,
                    };
                    header.push(Span::styled(format!(" [{}]", it.state), fg(color)));
                }
                lines.push(Line::from(fit(header, eff)));
                if it.body.trim().is_empty() {
                    lines.push(Line::styled("  (no body)", DIM));
                } else {
                    lines.extend(md_lines(&it.body, eff, "  "));
                }
            }
            _ => {
                lines.push(Line::from(fit(header, eff)));
                lines.extend(md_lines(&it.body, eff, "  "));
            }
        }
        let prefix = if Some(idx) == selected {
            Span::styled("┃ ", fg(ACCENT).patch(BOLD))
        } else {
            Span::raw("  ")
        };
        for l in lines.iter_mut().skip(start) {
            let mut spans = vec![prefix.clone()];
            spans.append(&mut l.spans);
            *l = Line::from(spans);
        }
    }
    (lines, starts)
}

pub(super) fn composer_lines(c: &CommentsState, width: usize) -> Vec<Line<'static>> {
    let mut out = Vec::new();
    if let Some((_, _, label)) = &c.target {
        out.push(Line::styled(
            truncate(&format!("  ↩ reply to {label}"), width),
            fg(CYAN),
        ));
    }
    // "  │ " + text + " │" fills the width exactly, so both borders land on the last column.
    let inner = width.saturating_sub(6).max(1);
    let dashes = "─".repeat(width.saturating_sub(4).max(1));
    out.push(Line::styled(format!("  ╭{dashes}╮"), DIM));
    let draft_lines: Vec<&str> = c.draft.lines().collect();
    let shown: Vec<String> = if c.draft.is_empty() {
        vec![if c.typing {
            "▌".to_string()
        } else {
            "Type a comment…  (c to write)".to_string()
        }]
    } else {
        let skip = draft_lines.len().saturating_sub(3);
        draft_lines[skip..]
            .iter()
            .map(|l| strip_escapes(l))
            .collect()
    };
    let dimmed = c.draft.is_empty() && !c.typing;
    for i in 0..3 {
        let text = shown.get(i).cloned().unwrap_or_default();
        let text = if i == shown.len().saturating_sub(1) && c.typing {
            format!("{text}▌")
        } else {
            text
        };
        let mut spans = vec![
            Span::styled("  │ ", DIM),
            Span::styled(cell(&text, inner), if dimmed { DIM } else { Style::new() }),
            Span::styled(" │", DIM),
        ];
        if dimmed {
            spans[1] = Span::styled(cell(&text, inner), DIM);
        }
        out.push(Line::from(spans));
    }
    out.push(Line::styled(format!("  ╰{dashes}╯"), DIM));
    if let Some(err) = &c.err {
        out.push(Line::styled(
            truncate(&format!("  {}", one_line(err)), width),
            fg(RED),
        ));
    }
    out
}
