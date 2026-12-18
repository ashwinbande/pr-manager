//! The Review tab: PRs that need my review (`review.yaml`), one card per author.
//! Its rows are not tracked, so tracking-only actions are refused (see `run_cmd`).

use super::{App, Page, REVIEW, Screen, overlay::pr_label, pr::PrScreen, search::Search, style::*};
use chrono::{DateTime, Duration, Utc};
use prm_core::Pr;
use ratatui::{
    style::Style,
    text::{Line, Span},
};
use unicode_width::UnicodeWidthStr;

/// One author and the PRs the search keeps for them.
type Group<'a> = (&'a str, Vec<&'a Pr>);

/// Shown when a tracking-only action runs on a Review row.
pub(super) const REVIEW_REFUSED: &str = "not available for review PRs";

impl App {
    /// True on the Review tab, or on a PR screen opened from it. Those PRs have no feature.
    pub(super) fn on_review(&self) -> bool {
        match self.stack.last() {
            None => self.tab == REVIEW,
            Some(Screen::Pr(pr)) => pr.feature.is_empty(),
            Some(Screen::Feature { .. }) => false,
        }
    }

    /// Reads `review.yaml`. A bad file shows as an error line on this tab only.
    pub(super) fn load_review(&mut self, now: DateTime<Utc>) {
        self.review = match prm_core::review::load_view(&self.dir, now) {
            Ok(v) => Ok(v),
            Err(e) => Err(self.describe(&e)),
        };
    }

    /// Visible PRs (snoozed ones excluded), before any search.
    pub(super) fn review_total(&self) -> usize {
        self.review
            .as_ref()
            .map_or(0, |v| v.groups.iter().map(|g| g.prs.len()).sum())
    }

    /// The groups that `search` keeps, with the PRs it keeps, in display order.
    pub(super) fn review_filtered(&self, search: &Search) -> Vec<Group<'_>> {
        let Ok(view) = &self.review else {
            return Vec::new();
        };
        view.groups
            .iter()
            .filter_map(|g| {
                let prs: Vec<&Pr> = g
                    .prs
                    .iter()
                    .filter(|p| {
                        let number = p.number.to_string();
                        search.hits(&[
                            g.author.as_str(),
                            p.title.as_str(),
                            p.repo.as_str(),
                            p.url.as_str(),
                            number.as_str(),
                        ])
                    })
                    .collect();
                (!prs.is_empty()).then_some((g.author.as_str(), prs))
            })
            .collect()
    }

    /// One key per shown PR: its URL, in page order.
    pub(super) fn review_keys(&self) -> Vec<String> {
        self.review_filtered(&self.search[REVIEW])
            .iter()
            .flat_map(|(_, prs)| prs.iter().map(|p| p.url.clone()))
            .collect()
    }

    /// The URL under the cursor on the Review tab.
    pub(super) fn review_selected(&self) -> Option<String> {
        let keys = self.review_keys();
        keys.get(self.cursors[REVIEW].position(&keys)).cloned()
    }

    /// Every visible PR, before any search.
    pub(super) fn review_prs(&self) -> Vec<&Pr> {
        match &self.review {
            Ok(v) => v.groups.iter().flat_map(|g| &g.prs).collect(),
            Err(_) => Vec::new(),
        }
    }

    pub(super) fn review_match_counts(&self) -> String {
        let hits: usize = self
            .review_filtered(&self.search[REVIEW])
            .iter()
            .map(|(_, prs)| prs.len())
            .sum();
        format!("matches {hits} of {} PRs", self.review_total())
    }

    /// `enter` on a Review row: the PR screen, from the review snapshot (no tracking).
    pub(super) fn open_review(&mut self, url: &str) {
        match prm_core::review_show(&self.dir, url, self.now) {
            Ok(view) => {
                let screen = PrScreen::new(String::new(), url.into(), view);
                self.stack.push(Screen::Pr(Box::new(screen)));
            }
            Err(e) => self.notice = Some(self.describe(&e)),
        }
    }

    /// Snoozes a Review PR until `span` from now, or wakes it when `span` is None.
    /// Writes `review.yaml` directly (no GitHub call), then re-reads the tab.
    pub(super) fn review_snooze(&mut self, url: &str, span: Option<Duration>, verb: &str) {
        let now = self.now;
        let res = match span {
            Some(d) => match now.checked_add_signed(d) {
                Some(until) => prm_core::review::snooze(&self.dir, url, until),
                None => Err("snooze time out of range".into()),
            },
            None => prm_core::review::unsnooze(&self.dir, url),
        };
        self.notice = Some(match res {
            Ok(()) => format!("{verb} {}", pr_label(url)),
            Err(e) => one_line(&e),
        });
        self.reload(now);
    }

    /// The tab body: one card per author, one row per PR. `selected` indexes `review_keys`.
    pub(super) fn review_page(
        &self,
        selected: usize,
        width: usize,
        now: DateTime<Utc>,
        marquee: &Marquee,
    ) -> Page {
        let mut page = Page::default();
        if let Err(e) = &self.review {
            page.lines
                .push(Line::styled(format!("  error: {}", one_line(e)), fg(RED)));
            return page;
        }
        let search = &self.search[REVIEW];
        let groups = self.review_filtered(search);
        let shown: Vec<&Pr> = groups
            .iter()
            .flat_map(|(_, prs)| prs.iter().copied())
            .collect();
        let cols = columns(&shown, inner(width), now);
        let mut i = 0;
        for (author, prs) in &groups {
            if !page.lines.is_empty() {
                page.lines.push(Line::default());
            }
            let card = Card {
                width,
                border: fg(ACCENT),
                selected: false,
            };
            let name = if author.is_empty() {
                "(no author)"
            } else {
                *author
            };
            page.lines.push(card.top(
                vec![Span::styled(one_line(name), fg(ACCENT).patch(BOLD))],
                vec![Span::styled(prs.len().to_string(), fg(ACCENT))],
            ));
            for pr in prs {
                let is_selected = i == selected;
                let content = row_content(pr, is_selected, &cols, now, marquee, search);
                let start = page.lines.len();
                page.entries.resize(page.lines.len(), None);
                page.entries.push(Some(i));
                page.lines.push(card.row(content, is_selected));
                if is_selected {
                    page.focus = start..page.lines.len();
                }
                i += 1;
            }
            page.lines.push(card.bottom());
        }
        if groups.is_empty() {
            page.lines
                .push(Line::styled("  No PRs need your review.", DIM));
        }
        if let Some(n) = self.review.as_ref().ok().map(|v| v.hidden_snoozed)
            && n > 0
        {
            if !page.lines.is_empty() {
                page.lines.push(Line::default());
            }
            page.lines.push(Line::styled(format!("  {n} snoozed"), DIM));
        }
        page
    }
}

/// `repo#N`, the short repo name and the PR number.
fn repo_label(pr: &Pr) -> String {
    format!("{}#{}", short_repo(&pr.repo), pr.number)
}

/// Time since the PR was created, as the tracked rows show it.
fn since(pr: &Pr, now: DateTime<Utc>) -> String {
    pr.created_at
        .map_or_else(String::new, |t| age(t.0.to_utc(), now))
}

/// Widths of title, repo, status, age. The title takes the rest; the side columns
/// are dropped (width 0) when the title would get too little room.
fn columns(prs: &[&Pr], inner: usize, now: DateTime<Utc>) -> [usize; 4] {
    let mut c = [0usize; 4];
    for pr in prs {
        c[1] = c[1].max(repo_label(pr).width());
        c[2] = c[2].max(pr_status(pr).0.width());
        c[3] = c[3].max(since(pr, now).width());
    }
    // dot and space 3; repo column 3 before and 2 after; age 3 before.
    let room = inner.saturating_sub(11 + c[1] + c[2] + c[3]);
    if room < 12 {
        return [inner.saturating_sub(3), 0, 0, 0];
    }
    c[0] = room;
    c
}

fn row_content(
    pr: &Pr,
    selected: bool,
    cols: &[usize; 4],
    now: DateTime<Utc>,
    marquee: &Marquee,
    search: &Search,
) -> Vec<Span<'static>> {
    let title = named(pr);
    let title = if selected {
        marquee.cell(&title, cols[0])
    } else {
        cell(&title, cols[0])
    };
    let title_style = if selected {
        fg(ACCENT).patch(BOLD)
    } else {
        Style::new()
    };
    let mut spans = vec![ci_dot(std::slice::from_ref(pr)), Span::raw(" ")];
    spans.extend(search.highlight(&title, title_style));
    if cols[1] > 0 {
        let repo = format!("   {}  ", cell(&repo_label(pr), cols[1]));
        spans.extend(search.highlight(&repo, Default::default()));
        let (status, color) = pr_status(pr);
        spans.push(Span::styled(cell(status, cols[2]), fg(color)));
        spans.push(Span::raw(format!("   {:>w$}", since(pr, now), w = cols[3])));
    }
    spans
}
