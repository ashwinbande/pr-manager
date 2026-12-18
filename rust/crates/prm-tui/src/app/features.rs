//! The Features tab (one card per feature) and the screen of one feature.

use super::{Page, home, search::Search, style::*};
use chrono::{DateTime, Utc};
use prm_core::{Feature, Pr, Repo, Row, RowKind};
use ratatui::text::{Line, Span};
use unicode_width::UnicodeWidthStr;

const MAX_DOTS: usize = 10;

pub fn title(f: &Feature) -> Vec<Span<'static>> {
    title_with(f, one_line(&f.name))
}

/// The icon, then `name` (already cut or scrolled to fit).
fn title_with(f: &Feature, name: String) -> Vec<Span<'static>> {
    let mut spans = Vec::new();
    if !f.icon.is_empty() {
        spans.push(Span::raw(format!("{} ", f.icon)));
    }
    spans.push(Span::styled(name, BOLD));
    spans
}

fn progress(f: &Feature) -> Vec<Span<'static>> {
    let filled = f.merged_count * 10 / f.pr_count.max(1);
    let color = if f.pr_count > 0 && f.merged_count == f.pr_count {
        GREEN
    } else {
        feature_color(&f.color)
    };
    vec![
        Span::styled("█".repeat(filled), fg(color)),
        Span::styled("░".repeat(10 - filled), DIM),
        Span::raw(format!(
            "  {:>4}",
            format!("{}/{}", f.merged_count, f.pr_count)
        )),
    ]
}

/// `1 merged · 2 in review`, in the order the dots show them.
fn words(repo: &Repo) -> Vec<Span<'static>> {
    let mut counts: Vec<((&str, ratatui::style::Color), usize)> = Vec::new();
    for pr in &repo.prs {
        let s = pr_status(pr);
        match counts.iter_mut().find(|c| c.0.0 == s.0) {
            Some(c) => c.1 += 1,
            None => counts.push((s, 1)),
        }
    }
    let mut spans = Vec::new();
    for ((word, color), n) in counts {
        if !spans.is_empty() {
            spans.push(Span::styled(" · ", DIM));
        }
        spans.push(Span::styled(format!("{n} {word}"), fg(color)));
    }
    spans
}

fn dots(repo: &Repo) -> Vec<Span<'static>> {
    let mut spans = Vec::new();
    for pr in repo.prs.iter().take(MAX_DOTS) {
        if !spans.is_empty() {
            spans.push(Span::raw(" "));
        }
        spans.push(status_dot(&pr.status, pr_status(pr).1));
    }
    if let Some(more @ 1..) = repo.prs.len().checked_sub(MAX_DOTS) {
        spans.push(Span::styled(format!(" +{more}"), DIM));
    }
    spans
}

fn dots_width(repo: &Repo) -> usize {
    dots(repo).iter().map(|s| s.content.width()).sum()
}

pub fn cards(
    features: &[&Feature],
    selected: usize,
    width: usize,
    now: DateTime<Utc>,
    marquee: &Marquee,
    search: &Search,
) -> Page {
    let mut page = Page::default();
    if features.is_empty() {
        page.lines.push(Line::styled("  No features tracked.", DIM));
        return page;
    }
    let inner = inner(width);
    let repos = || features.iter().flat_map(|f| &f.repos);
    let name_w = repos()
        .map(|r| short_repo(&r.repo).width())
        .max()
        .unwrap_or(0)
        .clamp(3, 16);
    let dots_w = repos().map(dots_width).max().unwrap_or(0);
    for (i, f) in features.iter().enumerate() {
        let start = page.lines.len();
        let card = Card {
            width,
            border: fg(feature_color(&f.color)),
            selected: i == selected,
        };
        let right = progress(f);
        let head = if i == selected {
            // The name scrolls in the room left by the icon and the right-hand progress.
            let icon_w = if f.icon.is_empty() {
                0
            } else {
                f.icon.width() + 1
            };
            let room = card.title_avail(&right).saturating_sub(icon_w);
            title_with(f, marquee.cell(&one_line(&f.name), room))
        } else {
            title(f)
        };
        page.lines.push(card.top(head, right));
        for repo in &f.repos {
            let shown: Vec<Pr> = repo
                .prs
                .iter()
                .filter(|p| search.matches(p))
                .cloned()
                .collect();
            if search.active() && shown.is_empty() {
                continue;
            }
            let mut row = vec![Span::raw(cell(short_repo(&repo.repo), name_w) + "  ")];
            let dots_used = dots_width(repo);
            row.extend(dots(repo));
            row.push(Span::raw(" ".repeat(dots_w - dots_used + 3)));
            let open = repo
                .prs
                .iter()
                .filter(|p| !matches!(p.status.as_str(), "merged" | "closed"));
            let age = oldest(open, now);
            let used = name_w + 2 + dots_w + 3;
            let room = inner.saturating_sub(used);
            if room > 8 {
                let age_w = age.width() + 2;
                row.extend(fit(words(repo), room.saturating_sub(age_w)));
                row.push(Span::styled(format!("  {age}"), DIM));
            } else {
                row.extend(words(repo));
            }
            page.lines.push(card.row(row, false));
            // The repo's PRs, drawn as the Needs me tab draws an expanded row's PRs.
            let group = Row {
                title: String::new(),
                prs: shown,
                feature: String::new(),
                repo: None,
                color: None,
                icon: String::new(),
                kind: RowKind::Pr,
            };
            let cols = pr_cols(&repo.prs, inner, now);
            for p in 0..group.prs.len() {
                let e = home::Entry {
                    section: home::WAITING,
                    row: 0,
                    child: Some(p),
                };
                let last = p + 1 == group.prs.len();
                let line = home::line(&group, &e, last, false, &cols, now, marquee, search);
                page.lines.push(card.row(line, false));
            }
        }
        if f.repos.is_empty() {
            page.lines
                .push(card.row(vec![Span::styled("no PRs", DIM)], false));
        }
        page.lines.push(card.bottom());
        page.entries.resize(start, None);
        page.entries.resize(page.lines.len(), Some(i));
        if i == selected {
            page.focus = start..page.lines.len();
        }
    }
    page
}

/// PRs of `f` in the order the feature screen lists them.
pub fn prs(f: &Feature) -> impl Iterator<Item = &Pr> {
    f.repos.iter().flat_map(|r| &r.prs)
}

pub fn tree(
    f: &Feature,
    selected: usize,
    width: usize,
    now: DateTime<Utc>,
    marquee: &Marquee,
) -> Page {
    let mut page = Page::default();
    let mut head = vec![Span::raw("    ")];
    head.extend(progress(f));
    head.push(Span::styled(" merged", DIM));
    page.lines.push(Line::from(head));
    if f.repos.is_empty() {
        page.lines.push("".into());
        page.lines
            .push(Line::styled("  No PRs in this feature.", DIM));
        return page;
    }

    let max = |of: &dyn Fn(&Pr) -> usize| prs(f).map(of).max().unwrap_or(0);
    let num_w = max(&|p| p.number.to_string().len() + 1);
    let stack_w = max(&|p| stack(p).len());
    let status_w = max(&|p| pr_status(p).0.width());
    let age_w = max(&|p| age_of(p, now).len());
    // branch 3, number + 2, dot 2; stack, status and age each follow a gap of 2.
    let fixed = 3 + num_w + 2;
    let side = stack_w + 2 + 2 + status_w + 2 + age_w + 2;
    let inner = inner(width);
    let with_side = inner >= fixed + side + 12;
    let title_w = inner.saturating_sub(fixed + if with_side { side } else { 0 });

    let mut i = 0;
    for repo in &f.repos {
        page.lines.push("".into());
        let card = Card {
            width,
            border: fg(feature_color(&f.color)),
            selected: false,
        };
        let top = page.lines.len();
        page.lines.push(card.top(
            vec![Span::styled(repo.repo.clone(), BOLD)],
            vec![Span::styled(
                format!("{}/{} merged", repo.merged_count, repo.pr_count),
                DIM,
            )],
        ));
        for (n, pr) in repo.prs.iter().enumerate() {
            let last = n + 1 == repo.prs.len();
            let (word, color) = pr_status(pr);
            let is_selected = i == selected;
            let style = if is_selected {
                fg(ACCENT).patch(BOLD)
            } else if matches!(pr.status.as_str(), "merged" | "closed") {
                DIM
            } else {
                Default::default()
            };
            let mut row = vec![
                Span::styled(if last { "└─ " } else { "├─ " }, DIM),
                Span::styled(cell(&format!("#{}", pr.number), num_w) + "  ", DIM),
                Span::styled(
                    if is_selected {
                        marquee.cell(&named(pr), title_w)
                    } else {
                        cell(&named(pr), title_w)
                    },
                    style,
                ),
            ];
            if with_side {
                row.push(Span::styled(format!("  {:>stack_w$}  ", stack(pr)), DIM));
                row.push(status_dot(&pr.status, color));
                row.push(Span::styled(
                    format!(" {}", cell(word, status_w)),
                    fg(color),
                ));
                row.push(Span::styled(format!("  {:>age_w$}", age_of(pr, now)), DIM));
            }
            if is_selected {
                let from = match n {
                    0 if i == 0 => 0,
                    0 => top,
                    _ => page.lines.len(),
                };
                page.focus = from..page.lines.len() + 1 + usize::from(last);
            }
            page.entries.resize(page.lines.len(), None);
            page.entries.push(Some(i));
            page.lines.push(card.row(row, is_selected));
            i += 1;
        }
        page.lines.push(card.bottom());
    }
    page
}

fn stack(pr: &Pr) -> String {
    if pr.stack > 0 {
        format!("{}/{}", pr.stack, pr.stack_total)
    } else {
        String::new()
    }
}

fn age_of(pr: &Pr, now: DateTime<Utc>) -> String {
    oldest(std::iter::once(pr), now)
}

/// Widths of title, `#number`, status, age for `home::line`, as `home::columns` gives them.
fn pr_cols(prs: &[Pr], inner: usize, now: DateTime<Utc>) -> [usize; 4] {
    let widest = |of: &dyn Fn(&Pr) -> String| prs.iter().map(|p| of(p).width()).max().unwrap_or(0);
    let count = widest(&|p| format!("#{}", p.number));
    let detail = widest(&|p| pr_status(p).0.to_string());
    let age = widest(&|p| age_of(p, now));
    // icon 3 and dot 2 before the title; the gaps after it are 3, 2, 3.
    let room = inner.saturating_sub(5 + count + detail + age + 8);
    if room < 12 {
        return [inner.saturating_sub(5), 0, 0, 0];
    }
    [room, count, detail, age]
}
