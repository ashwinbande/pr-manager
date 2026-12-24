//! Sorts tracked PRs into the inbox sections. Pure: everything comes from `ListView`.

use crate::{Feature, ListView, Pr};
use chrono::{DateTime, Utc};

#[derive(Debug, Default)]
pub struct Inbox {
    pub reply: Vec<Row>,
    pub ping: Vec<Row>,
    pub ship: Vec<Row>,
    pub waiting: Vec<Row>,
}

#[derive(Debug)]
pub struct Row {
    pub title: String,
    pub prs: Vec<Pr>,
    pub feature: String,
    pub repo: Option<String>,
    pub color: Option<String>,
    pub icon: String,
    pub kind: RowKind,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RowKind {
    Pr,
    Stack,
    RepoGroup,
    Feature,
}

pub fn classify(view: &ListView, now: DateTime<Utc>) -> Inbox {
    let mut inbox = Inbox::default();
    for f in &view.features {
        let mut placed: Vec<&str> = Vec::new();
        let all: Vec<&Pr> = f.repos.iter().flat_map(|r| live(&r.prs)).collect();
        if shippable(&all) {
            placed.extend(all.iter().map(|p| p.url.as_str()));
            let title = f.name.clone();
            inbox
                .ship
                .push(row(f, title, None, RowKind::Feature, all.clone()));
        } else {
            for repo in &f.repos {
                let prs: Vec<&Pr> = live(&repo.prs).collect();
                if shippable(&prs) {
                    placed.extend(prs.iter().map(|p| p.url.as_str()));
                    let title = group_title(f, &repo.repo);
                    let kind = RowKind::RepoGroup;
                    inbox.ship.push(row(f, title, Some(&repo.repo), kind, prs));
                }
            }
        }

        // After Ship: a PR that is ready to merge needs no ping. A shippable PR is never a Reply.
        for repo in &f.repos {
            let (reply, rest): (Vec<&Pr>, Vec<&Pr>) = repo
                .prs
                .iter()
                .filter(|p| p.is_open && !p.is_draft && !p.snoozed)
                .partition(|p| {
                    p.awaiting_reply.unwrap_or(p.unresolved_count) > 0 || p.changes_requested
                });
            let ping: Vec<&Pr> = rest
                .into_iter()
                .filter(|p| overdue(p, now) && !placed.contains(&p.url.as_str()))
                .filter(|p| !matches!(p.status.as_str(), "ci_failed" | "conflict"))
                .collect();
            placed.extend(reply.iter().chain(&ping).map(|p| p.url.as_str()));
            inbox.reply.extend(stacked(f, &repo.repo, reply));
            inbox.ping.extend(stacked(f, &repo.repo, ping));
        }

        for p in all {
            if !placed.contains(&p.url.as_str()) {
                let r = row(f, p.title.clone(), Some(&p.repo), RowKind::Pr, vec![p]);
                inbox.waiting.push(r);
            }
        }
    }
    inbox
}

/// Open or unknown.
fn live(prs: &[Pr]) -> impl Iterator<Item = &Pr> {
    prs.iter()
        .filter(|p| !matches!(p.status.as_str(), "merged" | "closed"))
}

fn overdue(p: &Pr, now: DateTime<Utc>) -> bool {
    p.waiting_since
        .is_some_and(|t| now.signed_duration_since(t.0).num_hours() >= p.reminder_timeout_hours)
}

fn shippable(prs: &[&Pr]) -> bool {
    !prs.is_empty()
        && prs.iter().all(|p| {
            matches!(p.status.as_str(), "ready_to_merge" | "approved")
                && matches!(p.ci_category.as_str(), "green" | "none" | "no_ci")
                && p.awaiting_reply.unwrap_or(p.unresolved_count) == 0
                && !p.is_draft
                && !p.snoozed
        })
}

fn group_title(f: &Feature, repo: &str) -> String {
    let short = repo.rsplit('/').next().unwrap_or(repo);
    format!("{} · {short}", f.name)
}

fn row(f: &Feature, title: String, repo: Option<&String>, kind: RowKind, prs: Vec<&Pr>) -> Row {
    Row {
        title,
        prs: prs.into_iter().cloned().collect(),
        feature: f.name.clone(),
        repo: repo.cloned(),
        color: Some(f.color.clone()).filter(|c| !c.is_empty()),
        icon: f.icon.clone(),
        kind,
    }
}

/// One section's rows for one feature+repo. `prs` arrive sorted by stack position.
fn stacked(f: &Feature, repo: &String, prs: Vec<&Pr>) -> Vec<Row> {
    let (stack, singles): (Vec<&Pr>, Vec<&Pr>) = prs.into_iter().partition(|p| p.stack > 0);
    let single = |p: &Pr| row(f, p.title.clone(), Some(repo), RowKind::Pr, vec![p]);
    let mut rows: Vec<Row> = singles.into_iter().map(single).collect();
    match stack[..] {
        [] => {}
        [p] => rows.push(single(p)),
        _ => rows.push(row(
            f,
            group_title(f, repo),
            Some(repo),
            RowKind::Stack,
            stack,
        )),
    }
    rows
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{Freshness, Repo, Time};
    use RowKind::{Feature as F, Pr as P, RepoGroup as G, Stack as S};
    use chrono::TimeDelta;

    fn now() -> DateTime<Utc> {
        DateTime::from_timestamp(1_800_000_000, 0).unwrap()
    }

    /// An open PR, awaiting review, nothing to do.
    fn pr(number: i64) -> Pr {
        Pr {
            number,
            url: format!("u{number}"),
            title: format!("pr {number}"),
            status: "awaiting_review".into(),
            ci_category: "green".into(),
            is_open: true,
            reminder_timeout_hours: 48,
            ..Default::default()
        }
    }

    fn with(number: i64, f: impl FnOnce(&mut Pr)) -> Pr {
        let mut p = pr(number);
        f(&mut p);
        p
    }

    fn approved(number: i64) -> Pr {
        with(number, |p| p.status = "approved".into())
    }

    fn threads(number: i64) -> Pr {
        with(number, |p| p.unresolved_count = 1)
    }

    fn waited(number: i64, hours: i64) -> Pr {
        with(number, |p| {
            p.waiting_since = Some(Time((now() - TimeDelta::hours(hours)).fixed_offset()))
        })
    }

    fn view(repos: Vec<(&str, Vec<Pr>)>) -> ListView {
        let repos = repos
            .into_iter()
            .map(|(name, mut prs)| {
                for p in &mut prs {
                    p.repo = name.into();
                    p.feature = "alpha".into();
                }
                Repo {
                    repo: name.into(),
                    prs,
                    pr_count: 0,
                    open_count: 0,
                    merged_count: 0,
                    closed_count: 0,
                    unknown_count: 0,
                    worst_status: String::new(),
                    status_counts: Default::default(),
                }
            })
            .collect();
        ListView {
            features: vec![Feature {
                name: "alpha".into(),
                archived: false,
                icon: String::new(),
                color: "blue".into(),
                done: false,
                pr_count: 0,
                open_count: 0,
                merged_count: 0,
                closed_count: 0,
                unknown_count: 0,
                worst_status: String::new(),
                status_counts: Default::default(),
                repos,
            }],
            freshness: Freshness {
                generated_at: None,
                poll_error: String::new(),
                stale: false,
                poll_interval_seconds: 90,
            },
        }
    }

    type Shape = Vec<(RowKind, Vec<i64>)>;

    /// [reply, ping, ship, waiting], each as (kind, PR numbers) per row.
    fn run(repos: Vec<(&str, Vec<Pr>)>) -> [Shape; 4] {
        let i = classify(&view(repos), now());
        [i.reply, i.ping, i.ship, i.waiting].map(|rows| {
            rows.iter()
                .map(|r| (r.kind, r.prs.iter().map(|p| p.number).collect()))
                .collect()
        })
    }

    fn api(prs: Vec<Pr>) -> [Shape; 4] {
        run(vec![("acme/api", prs)])
    }

    fn one(kind: RowKind, n: &[i64]) -> Shape {
        vec![(kind, n.to_vec())]
    }

    fn reply(s: Shape) -> [Shape; 4] {
        [s, vec![], vec![], vec![]]
    }
    fn ping(s: Shape) -> [Shape; 4] {
        [vec![], s, vec![], vec![]]
    }
    fn ship(s: Shape) -> [Shape; 4] {
        [vec![], vec![], s, vec![]]
    }
    fn waiting(numbers: &[i64]) -> [Shape; 4] {
        let rows = numbers.iter().map(|n| (P, vec![*n])).collect();
        [vec![], vec![], vec![], rows]
    }

    macro_rules! cases {
        ($($name:ident: $got:expr => $want:expr;)*) => {$(
            #[test]
            fn $name() {
                assert_eq!($got, $want);
            }
        )*};
    }

    cases! {
        reply_threads: api(vec![threads(1)]) => reply(one(P, &[1]));
        reply_changes_requested: api(vec![with(1, |p| p.changes_requested = true)]) => reply(one(P, &[1]));
        reply_changes_requested_and_ci_failed: api(vec![with(1, |p| {
            p.changes_requested = true;
            p.status = "ci_failed".into();
            p.ci_category = "failed".into();
        })]) => reply(one(P, &[1]));
        reply_awaiting: api(vec![with(1, |p| {
            p.unresolved_count = 2;
            p.awaiting_reply = Some(1);
        })]) => reply(one(P, &[1]));
        no_reply_when_the_author_answered_last: api(vec![with(1, |p| {
            p.unresolved_count = 2;
            p.awaiting_reply = Some(0);
        })]) => waiting(&[1]);
        reply_changes_requested_with_none_awaiting: api(vec![with(1, |p| {
            p.changes_requested = true;
            p.awaiting_reply = Some(0);
        })]) => reply(one(P, &[1]));
        reply_without_awaiting_count_uses_unresolved: api(vec![with(1, |p| {
            p.unresolved_count = 2;
            p.awaiting_reply = None;
        })]) => reply(one(P, &[1]));
        reply_beats_ping: api(vec![with(1, |p| {
            *p = waited(1, 100);
            p.unresolved_count = 1;
        })]) => reply(one(P, &[1]));

        draft_with_threads_waits: api(vec![with(1, |p| {
            p.unresolved_count = 1;
            p.is_draft = true;
        })]) => waiting(&[1]);
        snoozed_with_threads_waits: api(vec![with(1, |p| {
            p.unresolved_count = 1;
            p.snoozed = true;
        })]) => waiting(&[1]);
        snoozed_overdue_waits: api(vec![with(1, |p| {
            *p = waited(1, 100);
            p.snoozed = true;
        })]) => waiting(&[1]);
        merged_with_threads_hidden: api(vec![with(1, |p| {
            p.unresolved_count = 1;
            p.is_open = false;
            p.status = "merged".into();
        })]) => waiting(&[]);

        ping_47h_is_not: api(vec![waited(1, 47)]) => waiting(&[1]);
        ping_48h_is: api(vec![waited(1, 48)]) => ping(one(P, &[1]));
        ping_uses_pr_timeout: api(vec![with(1, |p| {
            *p = waited(1, 48);
            p.reminder_timeout_hours = 72;
        })]) => waiting(&[1]);
        ping_needs_clock: api(vec![pr(1)]) => waiting(&[1]);

        no_ping_ci_failed: api(vec![with(1, |p| {
            *p = waited(1, 100);
            p.status = "ci_failed".into();
            p.ci_category = "failed".into();
        })]) => waiting(&[1]);
        no_ping_conflict: api(vec![with(1, |p| {
            *p = waited(1, 100);
            p.status = "conflict".into();
        })]) => waiting(&[1]);
        no_ping_when_in_feature_ship_row: api(vec![with(1, |p| {
            *p = waited(1, 100);
            p.status = "approved".into();
        })]) => ship(one(F, &[1]));
        no_ping_when_in_repo_ship_row: run(vec![
            ("acme/api", vec![with(1, |p| { *p = waited(1, 100); p.status = "approved".into(); })]),
            ("acme/web", vec![waited(2, 100)]),
        ]) => [vec![], one(P, &[2]), one(G, &[1]), vec![]];

        reply_stack_in_order: api(vec![
            with(1, |p| { p.stack = 1; p.unresolved_count = 1; }),
            with(2, |p| { p.stack = 2; p.unresolved_count = 1; }),
        ]) => reply(one(S, &[1, 2]));
        ping_stack: api(vec![
            with(1, |p| { *p = waited(1, 50); p.stack = 1; }),
            with(2, |p| { *p = waited(2, 50); p.stack = 2; }),
        ]) => ping(one(S, &[1, 2]));
        stack_of_one_in_section: api(vec![
            with(1, |p| { p.stack = 1; p.unresolved_count = 1; }),
            with(2, |p| p.stack = 2),
        ]) => [one(P, &[1]), vec![], vec![], one(P, &[2])];
        stack_zero_single_rows: api(vec![threads(1), threads(2)])
            => reply(vec![(P, vec![1]), (P, vec![2])]);
        stacks_split_by_repo: run(vec![
            ("acme/api", vec![with(1, |p| { p.stack = 1; p.unresolved_count = 1; })]),
            ("acme/web", vec![with(2, |p| { p.stack = 2; p.unresolved_count = 1; })]),
        ]) => reply(vec![(P, vec![1]), (P, vec![2])]);

        ship_ready_to_merge: api(vec![with(1, |p| p.status = "ready_to_merge".into())]) => ship(one(F, &[1]));
        ship_no_checks: api(vec![with(1, |p| {
            *p = approved(1);
            p.ci_category = "none".into();
        })]) => ship(one(F, &[1]));
        ship_approved_stack_with_blocked: api(
            (1..=4).map(|n| with(n, |p| {
                *p = approved(n);
                p.stack = n;
                p.stack_blocked = n > 1;
            })).collect()
        ) => ship(one(F, &[1, 2, 3, 4]));
        no_ship_approved_stack_with_one_draft: api(
            (1..=4).map(|n| with(n, |p| {
                *p = approved(n);
                p.stack = n;
                p.stack_blocked = n > 1;
                p.is_draft = n == 3;
            })).collect()
        ) => waiting(&[1, 2, 3, 4]);
        no_ship_with_one_snoozed: api(vec![approved(1), with(2, |p| {
            *p = approved(2);
            p.snoozed = true;
        })]) => waiting(&[1, 2]);
        no_ship_with_red_ci: api(vec![with(1, |p| {
            *p = approved(1);
            p.ci_category = "failed".into();
        })]) => waiting(&[1]);
        no_ship_with_conflict: api(vec![with(1, |p| p.status = "conflict".into())]) => waiting(&[1]);
        no_ship_with_threads: api(vec![approved(1), with(2, |p| {
            *p = approved(2);
            p.unresolved_count = 1;
        })]) => [one(P, &[2]), vec![], vec![], one(P, &[1])];
        ship_with_threads_the_author_answered: api(vec![with(1, |p| {
            *p = approved(1);
            p.unresolved_count = 4;
            p.awaiting_reply = Some(0);
        })]) => ship(one(F, &[1]));
        no_ship_with_unknown: api(vec![approved(1), with(2, |p| {
            p.status = "unknown".into();
            p.is_open = false;
        })]) => waiting(&[1, 2]);
        ship_ignores_merged_and_closed: api(vec![
            approved(1),
            with(2, |p| { p.status = "merged".into(); p.is_open = false; }),
            with(3, |p| { p.status = "closed".into(); p.is_open = false; }),
        ]) => ship(one(F, &[1]));
        no_ship_without_open_prs: api(vec![
            with(1, |p| { p.status = "merged".into(); p.is_open = false; }),
        ]) => waiting(&[]);
        ship_two_repos_is_one_feature_row: run(vec![
            ("acme/api", vec![approved(1)]),
            ("acme/web", vec![approved(2)]),
        ]) => ship(one(F, &[1, 2]));
        ship_repo_group: run(vec![
            ("acme/api", vec![approved(1), approved(2)]),
            ("acme/web", vec![pr(3)]),
        ]) => [vec![], vec![], one(G, &[1, 2]), one(P, &[3])];

        waiting_keeps_view_order: run(vec![
            ("acme/web", vec![pr(5), pr(2)]),
            ("acme/api", vec![pr(9)]),
        ]) => waiting(&[5, 2, 9]);
    }

    #[test]
    fn row_labels() {
        let labels = |rows: &[Row]| {
            let r = &rows[0];
            (
                r.title.clone(),
                r.feature.clone(),
                r.repo.clone(),
                r.color.clone(),
            )
        };
        let want = |title: &str, repo: Option<&str>| {
            let repo = repo.map(String::from);
            (
                title.to_string(),
                "alpha".to_string(),
                repo,
                Some("blue".to_string()),
            )
        };
        let of = |repos| classify(&view(repos), now());

        let i = of(vec![("acme/api", vec![threads(1)])]);
        assert_eq!(labels(&i.reply), want("pr 1", Some("acme/api")));
        let stack = (1..=2).map(|n| {
            with(n, |p| {
                p.stack = n;
                p.unresolved_count = 1;
            })
        });
        let i = of(vec![("acme/api", stack.collect())]);
        assert_eq!(labels(&i.reply), want("alpha · api", Some("acme/api")));
        let i = of(vec![
            ("acme/api", vec![approved(1)]),
            ("acme/web", vec![pr(2)]),
        ]);
        assert_eq!(labels(&i.ship), want("alpha · api", Some("acme/api")));
        let i = of(vec![("acme/api", vec![approved(1)])]);
        assert_eq!(labels(&i.ship), want("alpha", None));

        let mut v = view(vec![("acme/api", vec![pr(1)])]);
        v.features[0].color.clear();
        assert_eq!(classify(&v, now()).waiting[0].color, None);
    }
}
