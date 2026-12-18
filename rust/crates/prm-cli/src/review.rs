//! `review list`: PRs that need my review, from `review.yaml`, grouped by author.

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use chrono::Utc;
use prm_core::review::{self, ReviewView};

const USAGE: &str = "Usage: pr-manager review list [--json]\n\nPrint the PRs that need your review (review.yaml), grouped by author, oldest request first. Snoozed PRs are left out and counted.\n";

/// `review [list ...]`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager review: missing subcommand (list)".into(),
            "Run 'pr-manager review --help' for usage",
        );
    };
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{USAGE}");
            0
        }
        "list" => list(ctx, &args[1..]),
        other => ctx.usage(
            format!("pr-manager review: unknown subcommand {other:?}"),
            "Run 'pr-manager review --help' for usage",
        ),
    }
}

fn list(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    match flags::parse(args, &spec) {
        Err(e) => {
            return ctx.usage(
                format!("pr-manager review list: {e}"),
                "Run 'pr-manager review --help' for usage",
            );
        }
        Ok(p) if !p.positional.is_empty() => {
            return ctx.usage(
                format!(
                    "pr-manager review list: unexpected argument {:?}",
                    p.positional[0]
                ),
                "Run 'pr-manager review --help' for usage",
            );
        }
        Ok(_) => {}
    }
    let view = match review::load_view(&ctx.dir, Utc::now()) {
        Ok(v) => v,
        Err(e) => return ctx.fail_message(&e.to_string()),
    };
    if ctx.json() {
        return ctx.success(&view, &[], &[]);
    }
    let lines = human_lines(&view);
    for line in &lines {
        println!("{line}");
    }
    0
}

/// One line per PR: `author  repo#number  title  url`. A snoozed count ends the list.
fn human_lines(view: &ReviewView) -> Vec<String> {
    let mut out: Vec<String> = view
        .groups
        .iter()
        .flat_map(|g| {
            g.prs.iter().map(move |p| {
                format!(
                    "{}  {}#{}  {}  {}",
                    g.author, p.repo, p.number, p.title, p.url
                )
            })
        })
        .collect();
    if out.is_empty() {
        out.push("(no PRs need your review)".into());
    }
    if view.hidden_snoozed > 0 {
        out.push(format!("({} snoozed)", view.hidden_snoozed));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use prm_core::Pr;
    use prm_core::review::ReviewGroup;

    fn pr(number: i64, title: &str) -> Pr {
        Pr {
            number,
            title: title.into(),
            repo: "acme/api".into(),
            url: format!("https://github.com/acme/api/pull/{number}"),
            ..Default::default()
        }
    }

    fn view() -> ReviewView {
        ReviewView {
            groups: vec![
                ReviewGroup {
                    author: "bob".into(),
                    prs: vec![pr(1, "Add rate limit"), pr(2, "Fix export")],
                },
                ReviewGroup {
                    author: "carol".into(),
                    prs: vec![pr(3, "Dark mode")],
                },
            ],
            hidden_snoozed: 1,
        }
    }

    #[test]
    fn human_line_per_pr_then_snoozed_count() {
        let lines = human_lines(&view());
        assert_eq!(
            lines,
            vec![
                "bob  acme/api#1  Add rate limit  https://github.com/acme/api/pull/1",
                "bob  acme/api#2  Fix export  https://github.com/acme/api/pull/2",
                "carol  acme/api#3  Dark mode  https://github.com/acme/api/pull/3",
                "(1 snoozed)",
            ]
        );
    }

    #[test]
    fn empty_review_says_so() {
        let empty = ReviewView {
            groups: Vec::new(),
            hidden_snoozed: 0,
        };
        assert_eq!(human_lines(&empty), vec!["(no PRs need your review)"]);
    }

    #[test]
    fn json_keeps_groups_and_hidden_count() {
        let v = serde_json::to_value(view()).unwrap();
        assert_eq!(v["hidden_snoozed"], 1);
        assert_eq!(v["groups"][0]["author"], "bob");
        assert_eq!(v["groups"][0]["prs"][1]["number"], 2);
        assert_eq!(v["groups"][1]["prs"].as_array().unwrap().len(), 1);
    }
}
