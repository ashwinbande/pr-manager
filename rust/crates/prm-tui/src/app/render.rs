//! Pure rendering of the overlay bodies. The title and the keys are drawn by
//! `modal`; a body holds only what the owner needs to read. Kept separate from
//! the key handling so no file grows past the line budget.

use super::client::LogEntry;
use super::md::strip_escapes;
use super::overlay::*;
use super::style::*;
use chrono::{DateTime, Utc};
use ratatui::style::Style;
use ratatui::text::{Line, Span};
use unicode_width::UnicodeWidthStr;

pub(super) fn palette_lines(p: &Palette, width: usize, height: usize) -> Vec<Line<'static>> {
    let mut out = vec![Line::styled(
        truncate(&format!("/ {}", p.query), width),
        BOLD,
    )];
    out.push(Line::raw(""));
    if p.filtered.is_empty() {
        out.push(Line::styled("no matching commands", DIM));
        return out;
    }
    // Keep the selection on screen: the list scrolls once it is taller than the box.
    let rows = height.saturating_sub(out.len()).max(1);
    let skip = (p.cursor + 1).saturating_sub(rows);
    for (row, &idx) in p.filtered.iter().enumerate().skip(skip).take(rows) {
        let e = &p.entries[idx];
        let selected = row == p.cursor;
        let style = if selected {
            fg(ACCENT).patch(BOLD)
        } else {
            Style::new()
        };
        let cursor = if selected { "› " } else { "  " };
        // The shortcut sits at the right edge, dim; a long label gives way first.
        let key_w = e.key.width();
        let left = truncate(
            &format!("{cursor}{}", e.label),
            width.saturating_sub(key_w + 1),
        );
        let pad = width.saturating_sub(left.width() + key_w);
        out.push(Line::from(vec![
            Span::styled(left, style),
            Span::raw(" ".repeat(pad)),
            Span::styled(e.key, DIM),
        ]));
    }
    out
}

pub(super) fn composer_lines(c: &Composer, width: usize, height: usize) -> Vec<Line<'static>> {
    let hint = if c.kind == "approve" {
        "empty body approves with no comment"
    } else {
        "body required"
    };
    let mut out = vec![
        Line::styled(truncate(&c.url, width), DIM),
        Line::styled(hint, DIM),
    ];
    let err_rows = usize::from(c.err.is_some());
    // The newest text stays visible when the body is taller than the box.
    let text = text_lines(&c.buf, width);
    let room = height.saturating_sub(out.len() + err_rows).max(1);
    let skip = text.len().saturating_sub(room);
    out.extend(text.into_iter().skip(skip));
    if let Some(err) = &c.err {
        out.push(Line::styled(truncate(err, width), fg(RED)));
    }
    out
}

pub(super) fn merge_lines(m: &Merge, width: usize) -> Vec<Line<'static>> {
    let mut out = vec![Line::styled(truncate(&m.url, width), DIM)];
    let pf = match &m.pf {
        None => {
            out.push(Line::styled("checking...", DIM));
            return out;
        }
        Some(Ok(p)) => p,
        Some(Err(e)) => {
            out.push(Line::styled(
                truncate(&format!("preflight error: {e}"), width),
                fg(RED),
            ));
            out.push(Line::styled("merge disabled", DIM));
            return out;
        }
    };
    out.push(Line::styled(
        truncate(
            &format!(
                "review_decision: {} draft: {} mergeable: {}",
                dash_if_empty(&pf.review_decision),
                pf.is_draft,
                dash_if_empty(&pf.mergeable)
            ),
            width,
        ),
        Style::new(),
    ));
    out.push(Line::styled(
        truncate(
            &format!("ci: {} ({} checks)", pf.ci_category, pf.check_count),
            width,
        ),
        Style::new(),
    ));
    if !pf.failing_checks.is_empty() {
        out.push(Line::styled(
            truncate(
                &format!("failing checks: {}", pf.failing_checks.join(", ")),
                width,
            ),
            fg(YELLOW),
        ));
    }
    out.push(Line::styled(
        truncate(
            &format!(
                "conflicting: {} unresolved_threads: {}",
                pf.conflicting, pf.unresolved_count
            ),
            width,
        ),
        Style::new(),
    ));
    if pf.stack_blocked {
        out.push(Line::styled(
            truncate(
                &format!(
                    "stack_blocked: blocked by #{} in feature {:?} / {}",
                    pf.blocked_by, pf.feature, pf.pr.repo
                ),
                width,
            ),
            fg(YELLOW),
        ));
    } else {
        out.push(Line::styled("stack: clear", Style::new()));
    }
    out.push(Line::styled(
        truncate(
            &format!("method: {} delete_branch: {}", pf.method, pf.delete_branch),
            width,
        ),
        Style::new(),
    ));
    if m.blocked() {
        for b in &pf.hard_blocks {
            out.push(Line::styled(
                truncate(&format!("BLOCKED {}", b.message), width),
                fg(RED),
            ));
        }
        out.push(Line::styled("merge refused: confirm is disabled", DIM));
        return out;
    }
    if pf.stack_blocked && m.stage == 1 {
        out.push(Line::styled(
            truncate(
                &format!("stack-blocked by #{} — merge anyway?", pf.blocked_by),
                width,
            ),
            fg(YELLOW),
        ));
        return out;
    }
    if pf.stack_blocked {
        out.push(Line::styled(
            truncate(
                &format!("warning: stack-blocked by #{}", pf.blocked_by),
                width,
            ),
            fg(YELLOW),
        ));
    }
    out
}

pub(super) fn confirm_lines(c: &Confirm, width: usize) -> Vec<Line<'static>> {
    match c.kind {
        "custom-action" => {
            let mut lines = Vec::new();
            // The rendered text can carry a title or body the owner did not write:
            // strip terminal escapes before it reaches the screen.
            let rendered = c.prepared.as_ref().map_or("", |p| p.rendered.as_str());
            for line in rendered.lines() {
                let clean = super::md::strip_escapes(line);
                lines.push(Line::styled(truncate(&clean, width), DIM));
            }
            lines.push(Line::styled("the daemon runs it in the background", DIM));
            lines
        }
        "untrack" => vec![
            Line::styled(truncate(&c.url, width), DIM),
            Line::styled("GitHub is untouched", DIM),
        ],
        "archive" => vec![Line::styled(
            "archived features are hidden from the tree (CLI can unarchive)",
            DIM,
        )],
        "rerequest" => vec![Line::styled(truncate(&c.url, width), DIM)],
        _ => Vec::new(),
    }
}

pub(super) fn snooze_items(snoozed: bool) -> Vec<&'static str> {
    let mut v = vec!["1h", "1d", "1w", "custom days…"];
    if snoozed {
        v.push("Unsnooze");
    }
    v
}

pub(super) fn snooze_lines(s: &Snooze, width: usize) -> Vec<Line<'static>> {
    if s.custom {
        let mut out = vec![Line::styled(
            truncate(&format!("days (positive number): {}", s.buf), width),
            BOLD,
        )];
        if let Some(err) = &s.err {
            out.push(Line::styled(truncate(err, width), fg(RED)));
        }
        return out;
    }
    let mut out = Vec::new();
    if s.snoozed {
        out.push(Line::styled("currently snoozed", DIM));
    }
    for (i, item) in snooze_items(s.snoozed).into_iter().enumerate() {
        let cursor = if i == s.cursor { "› " } else { "  " };
        out.push(Line::styled(
            truncate(&format!("{cursor}{item}"), width),
            Style::new(),
        ));
    }
    out
}

pub(super) fn picker_lines(p: &Picker, width: usize) -> Vec<Line<'static>> {
    if p.items.is_empty() {
        return vec![Line::styled("(no features)", DIM)];
    }
    p.items
        .iter()
        .enumerate()
        .map(|(i, name)| {
            let cursor = if i == p.cursor { "› " } else { "  " };
            let suffix = if *name == p.current { " (current)" } else { "" };
            Line::styled(
                truncate(&format!("{cursor}{name}{suffix}"), width),
                Style::new(),
            )
        })
        .collect()
}

pub(super) fn prompt_lines(p: &Prompt, width: usize) -> Vec<Line<'static>> {
    let mut out = vec![
        Line::styled(truncate(&format!("name: {}", p.buf), width), BOLD),
        Line::styled("then paste PR URLs", DIM),
    ];
    if let Some(err) = &p.err {
        out.push(Line::styled(truncate(err, width), fg(RED)));
    }
    out
}

pub(super) fn multi_lines(m: &Multi, width: usize, height: usize) -> Vec<Line<'static>> {
    let mut out = vec![Line::styled(
        "paste PR URLs; a blank line or ctrl+s finishes",
        DIM,
    )];
    let err_rows = usize::from(m.err.is_some());
    let text = text_lines(&m.buf, width);
    let room = height.saturating_sub(out.len() + err_rows).max(1);
    let skip = text.len().saturating_sub(room);
    out.extend(text.into_iter().skip(skip));
    if let Some(err) = &m.err {
        out.push(Line::styled(truncate(err, width), fg(RED)));
    }
    out
}

pub(super) fn custom_action_lines(c: &CustomActions, width: usize) -> Vec<Line<'static>> {
    if c.items.is_empty() {
        return vec![Line::styled(
            "none defined for this row; add one with `pr-manager config add-action` / `feature add-action` / `pr add-action`",
            DIM,
        )];
    }
    c.items
        .iter()
        .enumerate()
        .map(|(i, (name, confirm, label))| {
            let cursor = if i == c.cursor { "› " } else { "  " };
            let c = if *confirm { " [confirm]" } else { "" };
            let name = if label.is_empty() { name } else { label };
            Line::styled(truncate(&format!("{cursor}{name}{c}"), width), Style::new())
        })
        .collect()
}

/// The keymap: a group title, then aligned key and meaning columns. A blank
/// entry is a blank line.
pub(super) fn help_lines(h: &Help, width: usize, height: usize) -> Vec<Line<'static>> {
    let max_off = h.lines.len().saturating_sub(height);
    let off = h.offset.min(max_off);
    h.lines
        .iter()
        .skip(off)
        .take(height)
        .map(|&(key, desc)| match (key, desc) {
            ("", "") => Line::raw(""),
            ("", group) => Line::styled(truncate(group, width), fg(ACCENT).patch(BOLD)),
            (key, desc) => Line::from(vec![
                Span::styled(format!("{key:<16}"), BOLD),
                Span::raw(truncate(desc, width.saturating_sub(16))),
            ]),
        })
        .collect()
}

/// The D menu, as Go's `daemonLines`: a read error replaces the facts. Rows are
/// label then value; the last poll is relative to now.
pub(super) fn daemon_lines(d: &Daemon, width: usize, now: DateTime<Utc>) -> Vec<Line<'static>> {
    let value_w = width.saturating_sub(12);
    let row = |label: &str, value: String, style: Style| {
        Line::from(vec![
            Span::styled(format!("{label:<12}"), DIM),
            Span::styled(truncate(&value, value_w), style),
        ])
    };
    let mut out = Vec::new();
    match &d.status {
        Ok(st) => {
            if !st.pid_error.is_empty() {
                out.push(row("pidfile", st.pid_error.clone(), fg(RED)));
            }
            let running = match st.pid {
                Some(pid) if st.running => format!("yes (pid {pid})"),
                Some(pid) => format!("no (pidfile pid {pid} not alive)"),
                None => "no (no pidfile)".into(),
            };
            out.push(row("running", running, Style::new()));
            let last = st
                .last_poll
                .map_or("never".into(), |t| format!("{} ago", age(t, now)));
            out.push(row("last poll", last, Style::new()));
            if st.poll_error.is_empty() {
                out.push(row("poll error", "-".into(), Style::new()));
            } else {
                out.push(row("poll error", st.poll_error.clone(), fg(RED)));
            }
            out.push(row(
                "interval",
                format!("{}s", st.poll_interval_seconds),
                Style::new(),
            ));
            out.push(row(
                "failures",
                st.consecutive_failures.to_string(),
                Style::new(),
            ));
        }
        Err(e) => out.push(row("error", e.clone(), fg(RED))),
    }
    out.push(Line::styled(
        "install or restart launchd from the CLI: pr-manager daemon install",
        DIM,
    ));
    out
}

pub(super) fn log_lines(l: &Log, width: usize, height: usize) -> Vec<Line<'static>> {
    let entries = match &l.entries {
        Ok(e) => e,
        Err(e) => {
            return vec![Line::styled(
                truncate(&format!("error: {e}"), width),
                fg(RED),
            )];
        }
    };
    if entries.is_empty() {
        return vec![Line::styled("no log entries for this PR", DIM)];
    }
    let text: Vec<String> = entries.iter().flat_map(log_text).collect();
    let max_off = text.len().saturating_sub(height);
    let off = l.offset.min(max_off);
    text.iter()
        .skip(off)
        .take(height)
        .map(|line| Line::styled(truncate(line, width), Style::new()))
        .collect()
}

/// One record as Go's log pane shows it: a header, then stdout and stderr tails.
fn log_text(e: &LogEntry) -> Vec<String> {
    let display = if e.kind == "notify" {
        format!(
            "notify: {} — {}",
            e.rendered_notify_title, e.rendered_command
        )
    } else {
        e.rendered_command.clone()
    };
    let ts =
        e.ts.parse::<chrono::DateTime<chrono::FixedOffset>>()
            .map_or_else(
                |_| e.ts.clone(),
                |t| {
                    t.with_timezone(&chrono::Utc)
                        .format("%Y-%m-%dT%H:%M:%SZ")
                        .to_string()
                },
            );
    let mut out = vec![format!(
        "{ts} {} via={} exit={} {}",
        e.event,
        e.via,
        e.exit_code,
        strip_escapes(&display)
    )];
    for (label, tail) in [("stdout", &e.stdout_tail), ("stderr", &e.stderr_tail)] {
        let tail = strip_escapes(tail);
        if !tail.trim().is_empty() {
            out.push(format!("  {label}: {}", tail.trim()));
        }
    }
    out
}

fn text_lines(buf: &str, width: usize) -> Vec<Line<'static>> {
    let lines: Vec<&str> = if buf.is_empty() {
        vec!["▌"]
    } else {
        buf.lines().collect()
    };
    lines
        .into_iter()
        .map(|l| Line::styled(truncate(l, width), Style::new()))
        .collect()
}

/// `repo#number` from a PR URL, or the URL itself.
pub(super) fn pr_label(url: &str) -> String {
    if let Some((repo, num)) = url
        .strip_prefix("https://github.com/")
        .and_then(|r| r.split_once("/pull/"))
        && let Ok(n) = num.parse::<i64>()
    {
        return format!("{repo}#{n}");
    }
    url.to_string()
}

fn dash_if_empty(s: &str) -> &str {
    if s.is_empty() { "-" } else { s }
}
