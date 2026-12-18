//! `review list`: PRs that need my review, from `review.yaml`, grouped by author.
//! `review list-actions` and `review run-action`: the `review_actions:` entries
//! for those PRs (Go: none; new in the Rust CLI).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use chrono::Utc;
use prm_core::review::{self, ReviewView};

const USAGE: &str = "Usage: pr-manager review <list|list-actions|run-action> [options]\n\n  list [--json]                       Print the PRs that need your review (review.yaml), grouped by author, oldest request first. Snoozed PRs are left out and counted.\n  list-actions [--json]               List the review_actions: entries from config.yaml\n  run-action <PRREF> <action> [--yes] [--json]  Queue a review_actions: entry for a Review PR (daemon runs it; confirm:true needs --yes)\n";
const RUN_USAGE: &str = "Usage: pr-manager review run-action <PRREF> <action> [--yes] [--json]\n\nQueue a named review_actions: entry for a PR in review.yaml. The daemon runs it in the background. An action with confirm: true needs --yes.\n";

/// `review [list ...]`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager review: missing subcommand (list, list-actions, run-action)".into(),
            "Run 'pr-manager review --help' for usage",
        );
    };
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{USAGE}");
            0
        }
        "list" => list(ctx, &args[1..]),
        "list-actions" => list_actions(ctx, &args[1..]),
        "run-action" => run_action(ctx, &args[1..]),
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

/// `review list-actions`: the global `review_actions:` list.
fn list_actions(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    if let Err(e) = flags::parse(args, &spec) {
        return ctx.usage(
            format!("pr-manager review list-actions: {e}"),
            "Run 'pr-manager review --help' for usage",
        );
    }
    match ctx.service().list_review_actions() {
        Ok(view) => {
            let line = format!("{} actions", view.actions.len());
            ctx.success(&view, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

/// `review run-action <PRREF> <action> [--yes]`: queues one `review_actions:` entry.
fn run_action(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{RUN_USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    let p = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager review run-action: {e}"),
                "Run 'pr-manager review run-action --help' for usage",
            );
        }
    };
    if p.positional.len() != 2 {
        return ctx.usage(
            "pr-manager review run-action: a PRREF and an <action> are required".into(),
            "Run 'pr-manager review run-action --help' for usage",
        );
    }
    let svc = ctx.service();
    // Liveness first, then prepare once: the confirm preview is the enqueued snapshot.
    if let Err(e) = svc.check_daemon_running() {
        return ctx.fail_core(&e);
    }
    match svc.prepare_action_for_review(&p.positional[0], &p.positional[1]) {
        Ok(prepared) => crate::scoped::queue_prepared(ctx, &svc, prepared),
        Err(e) => ctx.fail_core(&e),
    }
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

    /// A config dir with one Review PR and a global `review_actions:` entry.
    fn review_dir(tag: &str) -> std::path::PathBuf {
        let dir =
            std::env::temp_dir().join(format!("prm-review-actions-{}-{tag}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(
            dir.join("config.yaml"),
            "config_version: 1\nreview_actions:\n  - name: greet\n    command: echo hi\n",
        )
        .unwrap();
        std::fs::write(
            dir.join("review.yaml"),
            "version: 1\nprs:\n  \"https://github.com/acme/api/pull/1\":\n    author: bob\n    repo: acme/api\n    requested_at: 2026-06-01T10:00:00Z\n    snapshot: {number: 1, title: Add, state: OPEN}\n",
        )
        .unwrap();
        dir
    }

    fn ctx(dir: &std::path::Path) -> Ctx {
        Ctx::new(crate::cli::Globals {
            config_dir: Some(dir.to_path_buf()),
            ..Default::default()
        })
    }

    #[test]
    fn list_actions_and_run_action_are_routed() {
        let dir = review_dir("routes");
        let c = ctx(&dir);
        assert_eq!(run(&c, &["list-actions".into()]), 0);
        // No daemon in the test dir: run-action stops before queueing (exit 2).
        let url = "https://github.com/acme/api/pull/1".to_string();
        assert_eq!(run(&c, &["run-action".into(), url, "greet".into()]), 2);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn run_action_needs_a_prref_and_an_action() {
        let dir = review_dir("args");
        let c = ctx(&dir);
        assert_eq!(run(&c, &["run-action".into()]), 2);
        assert_eq!(
            run(
                &c,
                &[
                    "run-action".into(),
                    "https://github.com/acme/api/pull/1".into()
                ]
            ),
            2
        );
        let _ = std::fs::remove_dir_all(&dir);
    }
}
