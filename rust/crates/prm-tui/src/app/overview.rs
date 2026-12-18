//! The PR Overview: everything Go's detail pane shows, in boxes.

use super::style::*;
use chrono::{DateTime, Utc};
use prm_core::{ShowView, StackNeighbor, Time};
use ratatui::{
    style::{Color, Style},
    text::{Line, Span},
};

const LABEL: usize = 15;

/// Collects the boxes of the page.
struct Out {
    lines: Vec<Line<'static>>,
    card: Card,
}

impl Out {
    fn open(&mut self, title: &str, color: Color) {
        if !self.lines.is_empty() {
            self.lines.push("".into());
        }
        self.card.border = fg(color);
        let title = vec![Span::styled(title.to_string(), fg(color).patch(BOLD))];
        self.lines.push(self.card.top(title, vec![]));
    }

    fn close(&mut self) {
        self.lines.push(self.card.bottom());
    }

    fn row(&mut self, spans: Vec<Span<'static>>) {
        self.lines.push(self.card.row(spans, false));
    }

    /// `label  value`, the value wrapped under itself.
    fn kv(&mut self, label: &str, value: &str, style: Style) {
        let room = inner(self.card.width).saturating_sub(LABEL + 2);
        for (i, part) in wrap(value, room.max(8)).into_iter().enumerate() {
            let label = if i == 0 { label } else { "" };
            self.row(vec![
                Span::styled(cell(label, LABEL) + "  ", DIM),
                Span::styled(part, style),
            ]);
        }
    }

    fn plain(&mut self, label: &str, value: &str) {
        self.kv(label, value, Style::new());
    }

    /// Derivation keys are Go's own names; some are longer than the label column.
    fn input(&mut self, key: &str, value: &str) {
        self.row(vec![
            Span::styled(cell(key, 28) + "  ", DIM),
            Span::raw(value.to_string()),
        ]);
    }
}

fn stamp(t: Time) -> String {
    t.0.to_utc().format("%Y-%m-%d %H:%M").to_string()
}

fn stamp_ago(t: Time, now: DateTime<Utc>) -> String {
    format!("{}  ({} ago)", stamp(t), age(t.0.to_utc(), now))
}

fn or_dash(s: &str) -> &str {
    if s.is_empty() { "-" } else { s }
}

fn list(items: &[String]) -> String {
    or_dash(&items.join(", ")).to_string()
}

fn check_look(category: &str) -> (&'static str, Color) {
    match category {
        "green" => ("✓", GREEN),
        "failed" => ("✗", RED),
        _ => ("●", YELLOW),
    }
}

/// "CHANGES_REQUESTED" reads as "changes requested".
fn review_words(state: &str) -> String {
    if state.is_empty() {
        "-".into()
    } else {
        state.to_lowercase().replace('_', " ")
    }
}

fn review_look(state: &str) -> Color {
    match state {
        "APPROVED" => GREEN,
        "CHANGES_REQUESTED" => RED,
        _ => YELLOW,
    }
}

pub fn lines(v: &ShowView, icon: &str, width: usize, now: DateTime<Utc>) -> Vec<Line<'static>> {
    let mut o = Out {
        lines: Vec::new(),
        card: Card {
            width,
            border: Style::new(),
            selected: false,
        },
    };
    let (word, color) = if v.snoozed {
        ("snoozed", GRAY)
    } else {
        status(&v.status)
    };
    let room = inner(width);

    o.open(&format!("#{}", v.number), color);
    let title = one_line(match (v.snapshot_present, v.title.as_str()) {
        (false, _) => "(no snapshot)",
        (true, "") => "(no title)",
        (true, t) => t,
    });
    for part in wrap(&title, room.max(8)) {
        o.row(vec![Span::styled(part, BOLD)]);
    }
    let icon = if icon.is_empty() {
        String::new()
    } else {
        format!("{icon} ")
    };
    o.row(vec![
        Span::raw(v.repo.clone()),
        Span::styled("  ·  ", DIM),
        Span::raw(format!("{icon}{}", one_line(&v.feature))),
    ]);
    let mut badge = vec![
        status_dot(&v.status, color),
        Span::styled(format!(" {word}"), fg(color).patch(BOLD)),
    ];
    if v.stack > 0 {
        badge.push(Span::styled(
            format!("  ·  stack {}/{}", v.stack, v.stack_total),
            DIM,
        ));
    }
    o.row(badge);
    if !v.snapshot_present {
        o.row(vec![Span::styled(
            "no snapshot yet: this PR was never polled",
            fg(YELLOW),
        )]);
    }
    o.close();

    let d = &v.derivation;
    if let Some(s) = &v.snapshot {
        let (_, ci_color) = match s.ci_category.as_str() {
            "none" => ("", GRAY),
            c => check_look(c),
        };
        o.open("Checks", ci_color);
        if s.checks.is_empty() {
            o.row(vec![Span::styled("no checks", DIM)]);
        }
        let count = |cat: &str| s.checks.iter().filter(|c| c.category == cat).count();
        let pending = s.checks.len() - count("green") - count("failed");
        if !s.checks.is_empty() {
            o.row(vec![
                Span::styled(format!("{} passed", count("green")), fg(GREEN)),
                Span::styled("  ·  ", DIM),
                Span::styled(format!("{} failed", count("failed")), fg(RED)),
                Span::styled("  ·  ", DIM),
                Span::styled(format!("{pending} pending"), fg(YELLOW)),
            ]);
        }
        // Names come only when the snapshot has them.
        for c in s.checks.iter().filter(|c| !c.name.is_empty()) {
            let (symbol, color) = check_look(c.category);
            o.row(vec![
                Span::styled(format!("{symbol} "), fg(color)),
                Span::raw(one_line(&c.name)),
            ]);
        }
        o.close();

        o.open("Reviews", MAGENTA);
        o.plain("decision", &review_words(&s.review_decision));
        if s.latest_reviews.is_empty() {
            o.kv("reviews", "none", DIM);
        }
        for r in &s.latest_reviews {
            let who = if r.author_login.is_empty() {
                "(deleted user)"
            } else {
                &r.author_login
            };
            let what = r.state.to_lowercase().replace('_', " ");
            let at = r.submitted_at.map(stamp).unwrap_or_default();
            o.row(vec![
                Span::raw(cell(who, LABEL) + "  "),
                Span::styled(cell(&what, 17) + "  ", fg(review_look(&r.state))),
                Span::styled(at, DIM),
            ]);
        }
        if s.review_requests.is_empty() {
            o.kv("requested", "none", DIM);
        }
        for (i, r) in s.review_requests.iter().enumerate() {
            let name = match (r.slug.as_str(), r.kind.as_str()) {
                ("", _) => r.login.clone(),
                (slug, kind) => format!("{} {slug}", kind.to_lowercase()),
            };
            let name = if name.is_empty() {
                r.kind.clone()
            } else {
                name
            };
            o.kv(if i == 0 { "requested" } else { "" }, &name, fg(YELLOW));
        }
        let threads = if s.unresolved_count > 0 {
            YELLOW
        } else {
            GREEN
        };
        o.kv("unresolved", &s.unresolved_count.to_string(), fg(threads));
        o.close();
    }

    o.open("Stack", CYAN);
    let position = if v.stack > 0 {
        format!("{}/{}", v.stack, v.stack_total)
    } else {
        "-".into()
    };
    o.plain("position", &position);
    let blockers: Vec<String> = d.blocking_prs.iter().map(|n| format!("#{n}")).collect();
    o.kv(
        "blocked by",
        &list(&blockers),
        if blockers.is_empty() {
            Style::new()
        } else {
            fg(RED)
        },
    );
    let neighbor = |n: &Option<StackNeighbor>| match n {
        None => "-".to_string(),
        Some(n) => {
            let title = if n.title.is_empty() {
                "(no snapshot)".to_string()
            } else {
                one_line(&n.title)
            };
            format!("#{} {title}  ({})", n.number, status(&n.status).0)
        }
    };
    o.plain("lower", &neighbor(&v.stack_neighbors.lower));
    o.plain("higher", &neighbor(&v.stack_neighbors.higher));
    o.close();

    if let Some(s) = &v.snapshot {
        o.open("Branch", ACCENT);
        o.plain("head", or_dash(&s.head_ref_name));
        o.plain("base", or_dash(&s.base_ref_name));
        o.row(vec![
            Span::styled(cell("changes", LABEL) + "  ", DIM),
            Span::styled(format!("+{}", s.additions), fg(GREEN)),
            Span::raw(" "),
            Span::styled(format!("-{}", s.deletions), fg(RED)),
            Span::styled(format!("  {} files", s.changed_files), DIM),
        ]);
        o.plain("state", or_dash(&s.state));
        o.plain("draft", if s.is_draft { "yes" } else { "no" });
        let mergeable = if s.mergeable == "CONFLICTING" {
            fg(RED)
        } else {
            Style::new()
        };
        o.kv("mergeable", or_dash(&s.mergeable), mergeable);
        let updated = s.updated_at.map_or("-".into(), |t| stamp_ago(t, now));
        o.plain("updated", &updated);
        o.close();
    }

    o.open("Flags", YELLOW);
    let mut any = false;
    let mut flag = |o: &mut Out, label: &str, value: Option<String>| {
        if let Some(value) = value {
            o.plain(label, &value);
            any = true;
        }
    };
    flag(&mut o, "self reviewed", v.self_reviewed_at.map(stamp));
    flag(
        &mut o,
        "team asked",
        v.team_asked_at.map(|t| stamp_ago(t, now)),
    );
    flag(&mut o, "snoozed until", v.snoozed_until.map(stamp));
    flag(&mut o, "snoozed", v.snoozed.then(|| "yes".into()));
    flag(
        &mut o,
        "waiting since",
        v.waiting_since.map(|t| stamp_ago(t, now)),
    );
    if !any {
        o.row(vec![Span::styled("none set", DIM)]);
    }
    o.close();

    o.open("Derivation", GRAY);
    let b = |x: bool| if x { "yes" } else { "no" };
    o.input("status", &d.status);
    o.input("ci_category", &d.ci_category);
    o.input("require_ci", b(d.require_ci));
    o.input("review_decision", or_dash(&d.review_decision));
    o.input("approved", b(d.approved));
    o.input("ready", b(d.ready));
    o.input("conflicting", b(d.conflicting));
    o.input(
        "effective_changes_requested",
        b(d.effective_changes_requested),
    );
    o.input(
        "changes_requested_bypassed",
        b(d.changes_requested_bypassed),
    );
    o.input("cr_reviewers", &list(&d.cr_reviewers));
    o.input("persisted_cr_reviewers", &list(&d.persisted_cr_reviewers));
    o.input("stack_blocked", b(d.stack_blocked));
    o.input("failing_checks", &list(&d.failing_checks));
    o.close();

    let f = &v.freshness;
    o.open("Freshness", GRAY);
    let generated = f.generated_at.map_or("never".into(), |t| stamp_ago(t, now));
    o.plain("generated", &generated);
    o.kv(
        "stale",
        b(f.stale),
        if f.stale { fg(YELLOW) } else { Style::new() },
    );
    if !f.poll_error.is_empty() {
        o.kv("poll error", &f.poll_error, fg(RED));
    }
    o.close();
    o.lines
}
