//! Operations that talk to GitHub through `Service::gh` (Go: `internal/core/write.go`,
//! `comments.go`). Every method blocks. Writes signal the daemon on success.

use super::*;
use crate::github::{Gh, failure};
use crate::{PullRequest, Time};
use serde_json::Value as Json;
use std::io::Write;

#[derive(Debug, Serialize)]
pub struct OpenResult {
    pub pr: PrEntry,
    pub url: String,
}

#[derive(Debug, Serialize)]
pub struct DiffResult {
    pub patch: String,
    pub additions: i64,
    pub deletions: i64,
    pub files: i64,
}

#[derive(Debug, Serialize)]
pub struct ReRequestResult {
    pub pr: PrEntry,
    pub users: Vec<String>,
    pub teams: Vec<String>,
    /// There were no open review requests; `users` are past reviewers.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub fallback: bool,
}

#[derive(Debug, Serialize)]
pub struct ReviewResult {
    pub pr: PrEntry,
    /// "approve" or "comment".
    pub operation: &'static str,
}

#[derive(Debug, Serialize)]
pub struct ReplyResult {
    pub pr: PrEntry,
    pub thread_id: String,
}

/// A comment body: `text` (passed to gh through a 0600 temp file) or the path
/// of an existing `file`. Never both.
#[derive(Debug, Default, Clone)]
pub struct BodyInput {
    pub text: Option<String>,
    /// Empty means no file.
    pub file: String,
}

#[derive(Debug, Serialize)]
pub struct CommentsView {
    pub pr: PrEntry,
    pub items: Vec<TimelineItem>,
    pub unresolved_threads: i64,
}

/// One entry of the conversation. `kind` is "comment", "review" or "thread".
#[derive(Debug, Default, Clone, Serialize)]
pub struct TimelineItem {
    pub kind: &'static str,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub id: String,
    pub author: String,
    pub body: String,
    pub created_at: Time,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub state: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub thread_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub path: String,
    #[serde(skip_serializing_if = "crate::is_zero")]
    pub line: i64,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub resolved: bool,
    /// Threads only: every message, the opening one included.
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub replies: Vec<TimelineReply>,
}

#[derive(Debug, Clone, Serialize)]
pub struct TimelineReply {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub id: String,
    pub author: String,
    pub body: String,
    pub created_at: Time,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
}

#[derive(Debug, Default, Clone)]
pub struct MergeOptions {
    /// Empty: config `merge.method`, else `merge`.
    pub method: String,
    /// Or-ed with config `merge.delete_branch`.
    pub delete_branch: bool,
    pub confirmed: bool,
    pub override_stack: bool,
}

#[derive(Debug, Serialize)]
pub struct MergeResult {
    pub pr: PrEntry,
    pub method: String,
    pub delete_branch: bool,
    pub stack_blocked: bool,
    #[serde(skip_serializing_if = "crate::is_zero")]
    pub blocked_by: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub review_decision: String,
    pub ci_category: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct MergeHardBlock {
    pub code: &'static str,
    pub message: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct MergePreflight {
    pub pr: PrEntry,
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub review_decision: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub state: String,
    pub is_draft: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mergeable: String,
    pub ci_category: String,
    pub check_count: usize,
    pub failing_checks: Vec<String>,
    pub unresolved_count: i64,
    pub conflicting: bool,
    pub hard_blocks: Vec<MergeHardBlock>,
    pub stack_blocked: bool,
    #[serde(skip_serializing_if = "crate::is_zero")]
    pub blocked_by: i64,
    #[serde(skip_serializing_if = "crate::is_zero")]
    pub lowest_position_blocker: i64,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub blocking_prs: Vec<i64>,
    pub method: String,
    pub delete_branch: bool,
}

/// A body resolved to a `--body-file` path; a temp file is removed on drop.
struct BodyFile {
    path: String,
    temp: bool,
}

impl Drop for BodyFile {
    fn drop(&mut self) {
        if self.temp {
            let _ = std::fs::remove_file(&self.path);
        }
    }
}

fn body_file(body: &BodyInput, required: bool) -> Result<Option<BodyFile>> {
    let invalid = |m: String| {
        Error::usage(
            "invalid_body",
            m,
            "Pass an existing readable file with --body-file",
        )
    };
    match (&body.text, body.file.as_str()) {
        (Some(_), f) if !f.is_empty() => Err(Error::usage(
            "invalid_body",
            "pass only one of --body or --body-file",
            "",
        )),
        (Some(text), _) => {
            use std::os::unix::fs::OpenOptionsExt;
            let path = std::env::temp_dir().join(format!("pr-manager-body-{}.txt", random_u64()));
            let fail = |e: std::io::Error| Error::store(format!("temp body file: {e}"));
            let mut f = std::fs::OpenOptions::new()
                .write(true)
                .create_new(true)
                .mode(0o600)
                .open(&path)
                .map_err(fail)?;
            let out = BodyFile {
                path: path.display().to_string(),
                temp: true,
            };
            f.write_all(text.as_bytes()).map_err(fail)?;
            Ok(Some(out))
        }
        (None, "") if required => Err(missing_body(
            "pr comment requires a body: pass --body <text> or --body-file <path>",
        )),
        (None, "") => Ok(None),
        (None, f) => match std::fs::metadata(f) {
            Ok(m) if m.is_file() => Ok(Some(BodyFile {
                path: f.into(),
                temp: false,
            })),
            Ok(_) => Err(invalid(format!("body file {f:?} is not a regular file"))),
            Err(e) => Err(invalid(format!("body file {f:?}: {e}"))),
        },
    }
}

fn missing_body(message: &str) -> Error {
    Error::usage(
        "missing_body",
        message,
        "Pass --body <text> or --body-file <path>",
    )
}

fn reply_text(body: &BodyInput) -> Result<String> {
    let text = match (&body.text, body.file.as_str()) {
        (Some(_), f) if !f.is_empty() => {
            return Err(Error::usage(
                "invalid_body",
                "pass only one of --body or --body-file",
                "",
            ));
        }
        (Some(text), _) => text.clone(),
        (None, "") => String::new(),
        (None, f) => {
            let text = std::fs::read_to_string(f).map_err(|e| {
                Error::usage(
                    "invalid_body",
                    format!("body file {f:?}: {e}"),
                    "Pass an existing readable file with --body-file",
                )
            })?;
            if text.trim().is_empty() {
                return Err(Error::usage(
                    "missing_body",
                    "reply body is empty",
                    "Pass a non-empty --body-file",
                ));
            }
            text
        }
    };
    if text.trim().is_empty() {
        return Err(missing_body(
            "reply requires a body: pass --body <text> or --body-file <path>",
        ));
    }
    Ok(text)
}

/// Go yaml.v3 decodes `yes`/`on`/`y` as bool true; serde_norway (YAML 1.2)
/// leaves them as strings. Accept both forms, as Go does.
pub(crate) fn yaml_bool(v: &Value) -> bool {
    match v {
        Value::Bool(b) => *b,
        Value::String(s) => matches!(
            s.trim(),
            "y" | "Y" | "yes" | "Yes" | "YES" | "true" | "True" | "TRUE" | "on" | "On" | "ON"
        ),
        _ => false,
    }
}

fn merge_method(flag: &str, config: &Value) -> Result<String> {
    let valid = |m: &str| matches!(m, "merge" | "squash" | "rebase");
    let invalid =
        |m: String, hint: &str| Err(Error::usage("invalid_merge_method", m, hint.to_string()));
    let m = flag.trim().to_lowercase();
    if !m.is_empty() {
        return if valid(&m) {
            Ok(m)
        } else {
            invalid(
                format!("invalid merge method {flag:?}: want merge, squash, or rebase"),
                "Pass --method merge|squash|rebase",
            )
        };
    }
    let configured = str_of(&config["merge"], "method");
    let m = configured.trim().to_lowercase();
    match m.as_str() {
        "" => Ok("merge".into()),
        _ if valid(&m) => Ok(m),
        _ => invalid(
            format!("config merge.method {configured:?} is invalid: want merge, squash, or rebase"),
            "Fix merge.method in config.yaml",
        ),
    }
}

fn read_error(e: crate::Error) -> Error {
    Error::store(e.to_string())
}

impl Service {
    /// The PR to act on: a tracked PR, or a review request in review.yaml (a Review
    /// row has no tracking). Any other URL keeps the tracking error.
    fn resolve_or_review(&self, r: &PrRef) -> Result<PrEntry> {
        let tracked = self.resolve(r);
        if tracked.is_ok() {
            return tracked;
        }
        let Some((repo, number, canonical)) = crate::parse_pr_url(&r.raw) else {
            return tracked;
        };
        let in_review = crate::review::ReviewState::load(&self.dir)
            .is_ok_and(|st| st.prs.keys().any(|u| crate::canonical_url(u) == canonical));
        if !in_review {
            return tracked;
        }
        Ok(PrEntry {
            url: canonical,
            repo,
            number,
            ..Default::default()
        })
    }

    fn client(&self) -> Result<&Gh> {
        self.gh
            .as_ref()
            .ok_or_else(|| failure("no GitHub client is configured"))
    }

    /// Fills `opts.branches` for `canonicals`. Best effort: a PR that cannot
    /// be fetched is added as independent.
    pub(super) fn fetch_branches(&self, opts: &mut AddOptions, canonicals: &[String]) {
        let Some(gh) = self.gh.as_ref().filter(|_| opts.stack.is_none()) else {
            return;
        };
        for url in canonicals {
            if opts.branches.contains_key(url) {
                continue;
            }
            let (repo, number) = crate::repo_and_number(url);
            if let Ok([pr]) = gh.fetch_prs(&repo, &[number]).as_deref() {
                let branches = Branches {
                    base: pr.base_ref_name.clone(),
                    head: pr.head_ref_name.clone(),
                };
                opts.branches.insert(url.clone(), branches);
            }
        }
    }

    /// Live snapshots of `numbers` in `owner/name`; what the daemon stores in state.yaml.
    pub fn fetch_prs(&self, repo: &str, numbers: &[i64]) -> Result<Vec<PullRequest>> {
        self.client()?.fetch_prs(repo, numbers)
    }

    fn fetch_one(&self, pr: &PrEntry) -> Result<PullRequest> {
        let mut found = self
            .fetch_prs(&pr.repo, &[pr.number])?
            .into_iter()
            .find(|p| p.number == pr.number);
        found.take().ok_or_else(|| {
            failure(format!(
                "{}#{}: pull request not found in GraphQL response",
                pr.repo, pr.number
            ))
        })
    }

    /// The polled snapshot, or a live fetch for a PR that was never polled.
    fn snapshot_or_fetch(&self, pr: &PrEntry) -> Result<PullRequest> {
        let inputs = crate::Inputs::read(&self.dir).map_err(read_error)?;
        match inputs.snapshot(&pr.url) {
            Some(s) => Ok(s),
            None => self.fetch_one(pr),
        }
    }

    pub fn open_pr(&self, r: &PrRef) -> Result<OpenResult> {
        let pr = self.resolve(r)?;
        self.client()?.open(&pr.repo, pr.number)?;
        Ok(OpenResult {
            url: pr.url.clone(),
            pr,
        })
    }

    /// Opens a PR that may no longer be tracked (notification history).
    pub fn open_pr_url(&self, raw: &str) -> Result<OpenResult> {
        let Some((repo, number, url)) = crate::parse_pr_url(raw) else {
            return Err(Error::usage(
                "invalid_pr_url",
                url_error(raw),
                "want https://github.com/<owner>/<repo>/pull/<number>",
            ));
        };
        self.client()?.open(&repo, number)?;
        Ok(OpenResult {
            pr: PrEntry {
                url: url.clone(),
                repo,
                number,
                ..Default::default()
            },
            url,
        })
    }

    pub fn diff_pr(&self, r: &PrRef) -> Result<DiffResult> {
        let pr = self.resolve_or_review(r)?;
        let patch = self.client()?.diff(&pr.repo, pr.number)?;
        let snap = self.snapshot_or_fetch(&pr)?;
        Ok(DiffResult {
            patch,
            additions: snap.additions,
            deletions: snap.deletions,
            files: snap.changed_files,
        })
    }

    pub fn re_request(&self, r: &PrRef) -> Result<ReRequestResult> {
        let pr = self.resolve(r)?;
        let snap = self.snapshot_or_fetch(&pr)?;
        let (mut users, mut teams) = (Vec::new(), Vec::new());
        let add = |list: &mut Vec<String>, name: &str| {
            let name = name.trim();
            if !name.is_empty() && !list.iter().any(|n| n.to_lowercase() == name.to_lowercase()) {
                list.push(name.to_string());
            }
        };
        for req in &snap.review_requests {
            if matches!(req.kind.as_str(), "Team" | "EnterpriseTeam") {
                add(&mut teams, &req.slug);
            } else {
                add(&mut users, &req.login);
            }
        }
        let fallback = users.is_empty() && teams.is_empty();
        if fallback {
            let author = snap.author_login.trim().to_lowercase();
            for review in &snap.latest_reviews {
                if author.is_empty() || review.author_login.trim().to_lowercase() != author {
                    add(&mut users, &review.author_login);
                }
            }
        }
        if users.is_empty() && teams.is_empty() {
            return Err(Error::usage(
                "no_reviewers",
                format!(
                    "no reviewers to re-request on {}#{} (no current review requests and no past reviewers in the latest snapshot)",
                    pr.repo, pr.number
                ),
                "Request reviewers on GitHub first, or wait for the daemon to poll this PR",
            ));
        }
        self.client()?
            .request_reviewers(&pr.repo, pr.number, &users, &teams)?;
        self.signal_daemon();
        Ok(ReRequestResult {
            pr,
            users,
            teams,
            fallback,
        })
    }

    pub fn approve_pr(&self, r: &PrRef, body: &BodyInput) -> Result<ReviewResult> {
        let pr = self.resolve_or_review(r)?;
        let file = body_file(body, false)?;
        let path = file.as_ref().map(|f| f.path.as_str());
        self.client()?
            .review(&pr.repo, pr.number, "--approve", path)?;
        self.signal_daemon();
        Ok(ReviewResult {
            pr,
            operation: "approve",
        })
    }

    /// A COMMENTED review (`gh pr review --comment`). The body is required.
    pub fn review_comment(&self, r: &PrRef, body: &BodyInput) -> Result<ReviewResult> {
        let pr = self.resolve_or_review(r)?;
        let file = body_file(body, true)?;
        let path = file.as_ref().map(|f| f.path.as_str());
        self.client()?
            .review(&pr.repo, pr.number, "--comment", path)?;
        self.signal_daemon();
        Ok(ReviewResult {
            pr,
            operation: "comment",
        })
    }

    /// A top-level conversation comment (`gh pr comment`). The body is required.
    pub fn post_comment(&self, r: &PrRef, body: &BodyInput) -> Result<ReviewResult> {
        let pr = self.resolve_or_review(r)?;
        if let Some(file) = body_file(body, true)? {
            self.client()?.comment(&pr.repo, pr.number, &file.path)?;
        }
        self.signal_daemon();
        Ok(ReviewResult {
            pr,
            operation: "comment",
        })
    }

    pub fn reply(&self, r: &PrRef, thread_id: &str, body: &BodyInput) -> Result<ReplyResult> {
        if thread_id.trim().is_empty() {
            return Err(Error::usage(
                "missing_body",
                "reply requires a thread id",
                "Pass a thread id from 'pr comments --json'",
            ));
        }
        let text = reply_text(body)?;
        let pr = self.resolve_or_review(r)?;
        self.client()?.reply(thread_id, &text)?;
        self.signal_daemon();
        Ok(ReplyResult {
            pr,
            thread_id: thread_id.into(),
        })
    }

    /// The live conversation, oldest first.
    pub fn pr_comments(&self, r: &PrRef) -> Result<CommentsView> {
        let pr = self.resolve_or_review(r)?;
        let [comments, reviews, threads] = self.client()?.conversation(&pr.repo, pr.number)?;
        let text = |v: &Json| v.as_str().unwrap_or_default().to_string();
        let time = |v: &Json| -> Result<Time> {
            Option::<Time>::deserialize(v)
                .map(Option::unwrap_or_default)
                .map_err(|e| failure(format!("{}: decode GraphQL response: {e}", pr.repo)))
        };
        let message = |kind: &'static str, n: &Json, at: &str| -> Result<TimelineItem> {
            Ok(TimelineItem {
                kind,
                id: text(&n["id"]),
                author: text(&n["author"]["login"]),
                body: text(&n["body"]),
                created_at: time(&n[at])?,
                url: text(&n["url"]),
                state: text(&n["state"]),
                ..Default::default()
            })
        };
        let mut items = Vec::new();
        for n in &comments {
            items.push(message("comment", n, "createdAt")?);
        }
        for n in &reviews {
            items.push(message("review", n, "submittedAt")?);
        }
        let mut unresolved_threads = 0;
        for n in &threads {
            let mut replies = Vec::new();
            for c in n["comments"]["nodes"].as_array().into_iter().flatten() {
                let m = message("", c, "createdAt")?;
                replies.push(TimelineReply {
                    id: m.id,
                    author: m.author,
                    body: m.body,
                    created_at: m.created_at,
                    url: m.url,
                });
            }
            let resolved = n["isResolved"] == true;
            unresolved_threads += i64::from(!resolved);
            let mut item = TimelineItem {
                kind: "thread",
                thread_id: text(&n["id"]),
                path: text(&n["path"]),
                line: n["line"].as_i64().unwrap_or(0),
                resolved,
                ..Default::default()
            };
            if let Some(first) = replies.first().cloned() {
                item.id = first.id;
                item.author = first.author;
                item.body = first.body;
                item.created_at = first.created_at;
                item.url = first.url;
            }
            item.replies = replies;
            items.push(item);
        }
        items.sort_by_key(|i| i.created_at.0);
        Ok(CommentsView {
            pr,
            items,
            unresolved_threads,
        })
    }

    /// Fetches the PR live and reports what stands in the way of a merge. Never merges.
    pub fn merge_preflight(&self, r: &PrRef) -> Result<MergePreflight> {
        self.preflight(r, &MergeOptions::default())
    }

    fn preflight(&self, r: &PrRef, opts: &MergeOptions) -> Result<MergePreflight> {
        let inputs = crate::Inputs::read(&self.dir).map_err(read_error)?;
        let pr = self.resolve(r)?;
        let config = self.config()?;
        let method = merge_method(&opts.method, &config)?;
        let delete_branch = opts.delete_branch || yaml_bool(&config["merge"]["delete_branch"]);
        let live = self.fetch_one(&pr)?;

        let ci = crate::derive::ci_rollup(&live, inputs.require_ci(&pr.repo), self.now());
        let mut failing: Vec<String> = live
            .checks
            .iter()
            .filter(|c| crate::derive::check_category(c) == "failed" && !c.name.trim().is_empty())
            .map(|c| c.name.clone())
            .collect();
        failing.sort();

        let mut blocks = Vec::new();
        let mut block = |code: &'static str, detail: String| {
            blocks.push(MergeHardBlock {
                code,
                message: format!("{code}: {detail}"),
            })
        };
        let mut conflicting = false;
        match live.state.as_str() {
            // A finished PR is the only block: the other checks mean nothing on it.
            "MERGED" => block("already_merged", "PR is already merged".into()),
            "CLOSED" => block("already_closed", "PR is already closed (unmerged)".into()),
            _ => {
                if matches!(ci, "failed" | "ci_pending") {
                    let mut detail = format!("CI is {ci}");
                    if !failing.is_empty() {
                        detail += &format!(" (failing checks: {})", failing.join(", "));
                    } else if live.checks.is_empty() {
                        detail += " (zero checks on a require_ci repo)";
                    }
                    block("ci_not_green", detail);
                }
                conflicting = live.mergeable == "CONFLICTING";
                if conflicting {
                    block("conflicting", "PR has merge conflicts".into());
                }
                // Unresolved threads do not block a merge: the owner's team does not resolve them.
            }
        }

        // Open siblings below this PR in the same feature and repo.
        let mut blockers: Vec<(i64, i64)> = inputs
            .tracking
            .features
            .iter()
            .filter(|f| f.name == pr.feature)
            .flat_map(|f| &f.prs)
            .filter_map(|sib| {
                let (repo, number, _) = crate::parse_pr_url(&sib.url)?;
                let below = sib.stack != 0 && sib.stack < pr.stack;
                let open = inputs.snapshot(&sib.url).is_some_and(|s| s.state == "OPEN");
                (pr.stack > 0 && repo == pr.repo && below && open).then_some((sib.stack, number))
            })
            .collect();
        blockers.sort();
        let lowest_position_blocker = blockers.first().map_or(0, |b| b.1);
        let mut blocking_prs: Vec<i64> = blockers.iter().map(|b| b.1).collect();
        blocking_prs.sort();

        Ok(MergePreflight {
            feature: pr.feature.clone(),
            pr,
            review_decision: live.review_decision,
            state: live.state,
            is_draft: live.is_draft,
            mergeable: live.mergeable,
            ci_category: ci.into(),
            check_count: live.checks.len(),
            failing_checks: failing,
            unresolved_count: live.unresolved_thread_count,
            conflicting,
            hard_blocks: blocks,
            stack_blocked: !blocking_prs.is_empty(),
            blocked_by: blocking_prs.first().copied().unwrap_or(0),
            lowest_position_blocker,
            blocking_prs,
            method,
            delete_branch,
        })
    }

    /// Runs the preflight again and merges only if nothing blocks. Refusals are
    /// exit 4, in this order: hard blocks, stack (unless overridden), confirmation.
    pub fn merge_pr(&self, r: &PrRef, opts: &MergeOptions) -> Result<MergeResult> {
        let pf = self.preflight(r, opts)?;
        let (repo, number) = (&pf.pr.repo, pf.pr.number);
        let refuse = |code: &str, message: String, hint: &str| Error {
            code: code.into(),
            message,
            hint: hint.into(),
            exit_code: 4,
        };
        if let Some(first) = pf.hard_blocks.first() {
            let messages: Vec<&str> = pf.hard_blocks.iter().map(|b| b.message.as_str()).collect();
            return Err(refuse(
                first.code,
                messages.join("; "),
                "Fix the block(s) above and retry; gh pr merge was not called",
            ));
        }
        if pf.stack_blocked && !opts.override_stack {
            return Err(refuse(
                "stack_blocked",
                format!(
                    "stack_blocked: #{number} is blocked by #{} (lowest-position blocker #{}) in feature {:?} / {repo}",
                    pf.blocked_by, pf.lowest_position_blocker, pf.feature
                ),
                "Merge the lower PR first, or pass --override-stack to merge anyway; gh pr merge was not called",
            ));
        }
        if !opts.confirmed {
            return Err(Error::confirm(
                format!("merging {repo}#{number} requires confirmation"),
                "Pass --yes to merge it (non-interactive runs never prompt); gh pr merge was not called",
            ));
        }
        self.client()?
            .merge(repo, number, &pf.method, pf.delete_branch)?;
        self.signal_daemon();
        Ok(MergeResult {
            method: pf.method,
            delete_branch: pf.delete_branch,
            stack_blocked: pf.stack_blocked,
            blocked_by: pf.blocked_by,
            review_decision: pf.review_decision,
            ci_category: pf.ci_category,
            pr: pf.pr,
        })
    }
}
