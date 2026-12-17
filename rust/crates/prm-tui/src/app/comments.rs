//! Comments tab state and rendering: the chat timeline and the composer box.

use super::md::{md_lines, strip_escapes};
use super::pr::Load;
use super::style::*;
use prm_core::{CommentsView, Time};
use ratatui::{
    style::Style,
    text::{Line, Span},
};

/// (width, selected, lines, comment starts).
type TimelineCache = (usize, Option<usize>, Vec<Line<'static>>, Vec<usize>);

pub(super) struct CommentsState {
    pub(super) load: Load<CommentsView>,
    pub(super) seq: u64,
    pub(super) send_seq: u64,
    /// None means the latest item (Go's sentinel).
    pub(super) selected: Option<usize>,
    /// Top line of the timeline shown. Moves only through the scroll keys, on a reveal, or by clamping.
    pub(super) scroll: usize,
    /// Timeline rows shown, set on each draw.
    pub(super) height: usize,
    /// Bring the selection into view on the next draw (tab opened, or a comment sent).
    pub(super) reveal: bool,
    /// (width, selected, lines, comment starts). The bar depends on `selected`.
    pub(super) cache: Option<TimelineCache>,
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
    let selected = c.selected_index();
    if let Some((w, s, lines, starts)) = &c.cache
        && *w == width
        && *s == selected
    {
        return (lines.clone(), starts.clone());
    }
    let view = c.view().expect("ready");
    let (lines, starts) = build_timeline(view, selected, width);
    c.cache = Some((width, selected, lines.clone(), starts.clone()));
    (lines, starts)
}

/// Timeline geometry for the scroll keys. All offsets are lines.
struct Geo {
    starts: Vec<usize>,
    total: usize,
    h: usize,
}

impl Geo {
    /// Lines of comment `i`, end exclusive. The blank separator after it is not part of it.
    fn span(&self, i: usize) -> (usize, usize) {
        let end = self.starts.get(i + 1).map_or(self.total, |n| n - 1);
        (self.starts[i], end)
    }

    fn max_scroll(&self) -> usize {
        self.total.saturating_sub(self.h)
    }
}

/// Geometry from the last draw. Keys run after a draw, so the cache is set.
fn geo(c: &CommentsState) -> Option<Geo> {
    let (_, _, lines, starts) = c.cache.as_ref()?;
    Some(Geo {
        starts: starts.clone(),
        total: lines.len(),
        h: c.height.max(1),
    })
}

/// Scroll that shows span `(s, e)` with the least movement. A span taller than
/// the viewport shows its top, or its bottom when `top` is false.
fn reveal(g: &Geo, scroll: usize, (s, e): (usize, usize), top: bool) -> usize {
    if e - s > g.h {
        if top { s } else { e - g.h }
    } else if s < scroll {
        s
    } else if e > scroll + g.h {
        e - g.h
    } else {
        scroll
    }
}

/// If no line of the selected comment is visible, select the nearest visible comment.
fn follow(c: &mut CommentsState, g: &Geo) {
    let Some(cur) = c.selected_index() else {
        return;
    };
    let (top, bottom) = (c.scroll, c.scroll + g.h);
    let seen = |i: usize| {
        let (s, e) = g.span(i);
        e > top && s < bottom
    };
    if seen(cur) {
        return;
    }
    if let Some(best) = (0..g.starts.len())
        .filter(|&i| seen(i))
        .min_by_key(|&i| i.abs_diff(cur))
    {
        c.selected = Some(best);
    }
}

/// j / Down: scroll within a comment that continues below, else select the next one.
pub(super) fn down(c: &mut CommentsState) {
    let (Some(g), Some(cur)) = (geo(c), c.selected_index()) else {
        return;
    };
    let max = g.max_scroll();
    c.scroll = c.scroll.min(max);
    let (_, e) = g.span(cur);
    if e > c.scroll + g.h {
        // Not past its end: the view's bottom stays within the comment.
        c.scroll = (c.scroll + 3).min(e - g.h).min(max);
    } else if cur + 1 < g.starts.len() {
        c.selected = Some(cur + 1);
        c.scroll = reveal(&g, c.scroll, g.span(cur + 1), true).min(max);
    }
}

/// k / Up: mirror of `down`. Going up, a tall comment shows its bottom.
pub(super) fn up(c: &mut CommentsState) {
    let (Some(g), Some(cur)) = (geo(c), c.selected_index()) else {
        return;
    };
    let max = g.max_scroll();
    c.scroll = c.scroll.min(max);
    let (s, _) = g.span(cur);
    if s < c.scroll {
        c.scroll = c.scroll.saturating_sub(3).max(s);
    } else if cur > 0 {
        c.selected = Some(cur - 1);
        c.scroll = reveal(&g, c.scroll, g.span(cur - 1), false).min(max);
    }
}

/// Moves the view by `lines`, clamped, then follows the selection.
fn scroll_by(c: &mut CommentsState, down: bool, lines: usize) {
    let Some(g) = geo(c) else {
        return;
    };
    let base = c.scroll.min(g.max_scroll());
    c.scroll = if down {
        (base + lines).min(g.max_scroll())
    } else {
        base.saturating_sub(lines)
    };
    follow(c, &g);
}

/// Mouse wheel: 3 lines per notch.
pub(super) fn wheel(c: &mut CommentsState, down: bool) {
    scroll_by(c, down, 3);
}

/// PageDown / PageUp: one viewport.
pub(super) fn page(c: &mut CommentsState, down: bool) {
    let h = c.height.max(1);
    scroll_by(c, down, h);
}

/// g / Home: first comment, top of the timeline.
pub(super) fn top(c: &mut CommentsState) {
    if geo(c).is_some() {
        c.selected = Some(0);
        c.scroll = 0;
    }
}

/// G / End: last comment, bottom of the timeline.
pub(super) fn bottom(c: &mut CommentsState) {
    if let Some(g) = geo(c)
        && !g.starts.is_empty()
    {
        c.selected = Some(g.starts.len() - 1);
        c.scroll = g.max_scroll();
    }
}

/// The timeline rows to draw. Scroll changes here only on a reveal, or by clamping.
pub(super) fn window(c: &mut CommentsState, width: usize, h: usize) -> Vec<Line<'static>> {
    let (lines, starts) = timeline(c, width);
    c.height = h;
    let g = Geo {
        starts,
        total: lines.len(),
        h,
    };
    if std::mem::take(&mut c.reveal)
        && let Some(cur) = c.selected_index()
    {
        c.scroll = reveal(&g, c.scroll, g.span(cur), true);
    }
    c.scroll = c.scroll.min(g.max_scroll());
    lines.into_iter().skip(c.scroll).take(h).collect()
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
