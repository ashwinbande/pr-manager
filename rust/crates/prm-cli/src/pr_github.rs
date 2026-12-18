//! `prm pr` GitHub commands: open, diff, re-request, approve, comment, comments, reply,
//! merge (Go: `pr_write_cmd.go`). Every GitHub call goes through prm-core's `gh`.

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::hooks_flags as hf;
use crate::pr_track::pr_ref;
use prm_core::{BodyInput, MergeOptions};

/// `--body` / `--body-file` (Go `bodyInputFromValues`).
fn body_input(p: &flags::Parsed) -> BodyInput {
    BodyInput {
        text: p.has("body").then(|| p.single("body").to_string()),
        file: p.single("body-file").to_string(),
    }
}

/// Parses flags and one PRREF for a command. Usage errors are reported here.
fn one_pr(
    ctx: &Ctx,
    cmd: &str,
    args: &[String],
    values: &[(&str, bool)],
    bools: &[&str],
) -> Result<flags::Parsed, i32> {
    let spec = Spec { values, bools };
    let p = flags::parse(args, &spec)
        .map_err(|e| ctx.usage(format!("pr-manager {cmd}: {e}"), &hf::help_hint(cmd)))?;
    if p.positional.len() != 1 {
        return Err(ctx.usage(
            format!("pr-manager {cmd}: exactly one PRREF is required"),
            &hf::help_hint(cmd),
        ));
    }
    Ok(p)
}

const REPO: &[(&str, bool)] = &[("repo", false)];
const BODY: &[(&str, bool)] = &[("repo", false), ("body", false), ("body-file", false)];

pub fn run(ctx: &Ctx, sub: &str, args: &[String]) -> Option<i32> {
    let code = match sub {
        "open" => open(ctx, args),
        "diff" => diff(ctx, args),
        "re-request" => re_request(ctx, args),
        "approve" => approve(ctx, args),
        "comment" => comment(ctx, args),
        "comments" => comments(ctx, args),
        "reply" => reply(ctx, args),
        "merge" => merge(ctx, args),
        _ => return None,
    };
    Some(code)
}

fn open(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match one_pr(ctx, "pr open", args, REPO, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    match svc.open_pr(&pr_ref(&p, &p.positional[0])) {
        Ok(r) => ctx.success(&r, &[], &[format!("Opened {}", r.url)]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn diff(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match one_pr(ctx, "pr diff", args, REPO, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    match svc.diff_pr(&pr_ref(&p, &p.positional[0])) {
        Ok(r) => {
            if ctx.json() {
                ctx.success(&r, &[], &[]);
            } else {
                print!("{}", r.patch);
            }
            0
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn re_request(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match one_pr(ctx, "pr re-request", args, REPO, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    match svc.re_request(&pr_ref(&p, &p.positional[0])) {
        Ok(r) => {
            let who: Vec<String> = r.users.iter().chain(r.teams.iter()).cloned().collect();
            let mut line = format!(
                "Re-requested review on {} from {}",
                r.pr.url,
                who.join(", ")
            );
            if r.fallback {
                line += " (past reviewers)";
            }
            ctx.success(&r, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn approve(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match one_pr(ctx, "pr approve", args, BODY, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    match svc.approve_pr(&pr_ref(&p, &p.positional[0]), &body_input(&p)) {
        Ok(r) => ctx.success(&r, &[], &[format!("Approved {}", r.pr.url)]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn comment(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match one_pr(ctx, "pr comment", args, BODY, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    match svc.review_comment(&pr_ref(&p, &p.positional[0]), &body_input(&p)) {
        Ok(r) => ctx.success(&r, &[], &[format!("Commented on {}", r.pr.url)]),
        Err(e) => ctx.fail_core(&e),
    }
}

fn comments(ctx: &Ctx, args: &[String]) -> i32 {
    let p = match one_pr(ctx, "pr comments", args, REPO, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    match svc.pr_comments(&pr_ref(&p, &p.positional[0])) {
        Ok(view) => {
            let lines = comment_lines(&view);
            ctx.success(&view, &[], &lines)
        }
        Err(e) => ctx.fail_core(&e),
    }
}

/// Text rendering of the live conversation (Go `cmdPRComments`).
fn comment_lines(view: &prm_core::CommentsView) -> Vec<String> {
    let at = |t: &prm_core::Time| {
        t.0.with_timezone(&chrono::Utc)
            .format("%Y-%m-%dT%H:%M:%SZ")
            .to_string()
    };
    let mut lines = Vec::new();
    for it in &view.items {
        match it.kind {
            "thread" => {
                let state = if it.resolved {
                    "resolved"
                } else {
                    "unresolved"
                };
                lines.push(format!("[thread {} {state}]", it.thread_id));
                if !it.path.is_empty() {
                    let loc = if it.line > 0 {
                        format!("{}:{}", it.path, it.line)
                    } else {
                        it.path.clone()
                    };
                    lines.push(format!("  {loc}"));
                }
                for r in &it.replies {
                    lines.push(format!("  @{} {}: {}", r.author, at(&r.created_at), r.body));
                }
            }
            "review" => lines.push(format!(
                "[review {}] @{} {}: {}",
                it.state,
                it.author,
                at(&it.created_at),
                it.body
            )),
            _ => lines.push(format!(
                "@{} {}: {}",
                it.author,
                at(&it.created_at),
                it.body
            )),
        }
    }
    if lines.is_empty() {
        lines.push("no comments".into());
    }
    lines
}

fn reply(ctx: &Ctx, args: &[String]) -> i32 {
    let values = [
        ("repo", false),
        ("thread", false),
        ("body", false),
        ("body-file", false),
    ];
    let p = match one_pr(ctx, "pr reply", args, &values, &[]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let thread = p.single("thread");
    if thread.trim().is_empty() {
        return ctx.fail(
            "usage_error",
            "pr-manager pr reply: --thread <id> is required".into(),
            "Run 'pr-manager pr comments --json' for thread ids",
            2,
        );
    }
    let svc = ctx.service();
    match svc.reply(&pr_ref(&p, &p.positional[0]), thread, &body_input(&p)) {
        Ok(r) => {
            let line = format!("Replied in thread {} on {}", r.thread_id, r.pr.url);
            ctx.success(&r, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}

fn merge(ctx: &Ctx, args: &[String]) -> i32 {
    let values = [("repo", false), ("method", false)];
    let p = match one_pr(ctx, "pr merge", args, &values, &["delete-branch"]) {
        Ok(p) => p,
        Err(c) => return c,
    };
    let svc = ctx.service();
    let r = pr_ref(&p, &p.positional[0]);
    let confirmed = if ctx.globals.yes {
        true
    } else {
        match svc.resolve(&r) {
            Ok(peek) => ctx.confirm(&format!("Merge {}#{}?", peek.repo, peek.number)),
            Err(_) => false,
        }
    };
    let opts = MergeOptions {
        method: p.single("method").to_string(),
        delete_branch: p.flag("delete-branch"),
        confirmed,
        override_stack: ctx.globals.override_stack,
    };
    match svc.merge_pr(&r, &opts) {
        Ok(res) => {
            let mut line = format!("Merged {} ({})", res.pr.url, res.method);
            if res.delete_branch {
                line += " delete-branch";
            }
            ctx.success(&res, &[], &[line])
        }
        Err(e) => ctx.fail_core(&e),
    }
}
