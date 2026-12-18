//! GitHub through the owner's `gh` CLI. Port of Go `internal/github`: same argv,
//! same GraphQL (plus the last-commenter field on review threads). Every call blocks.

use crate::{Check, PullRequest, Review, ReviewRequest, Time, WriteError};
use serde::Deserialize;
use serde_json::{Value, json};
use std::io::Write;
use std::path::PathBuf;
use std::process::{Command, Stdio};

type Result<T> = std::result::Result<T, WriteError>;

/// How to run `gh`.
#[derive(Debug, Clone)]
pub struct Gh {
    pub program: PathBuf,
    /// Extra environment for the child process.
    pub env: Vec<(String, String)>,
    /// Hard cap on pages per connection per PR per fetch.
    pub max_pages: usize,
    /// Wall-clock cap for one `gh` child; the child is killed past it.
    pub timeout: std::time::Duration,
}

impl Default for Gh {
    fn default() -> Gh {
        Gh {
            program: "gh".into(),
            env: Vec::new(),
            max_pages: 100,
            timeout: std::time::Duration::from_secs(120),
        }
    }
}

const MAX_PRS_PER_QUERY: usize = 100;

pub(crate) fn failure(message: impl AsRef<str>) -> WriteError {
    WriteError {
        code: "gh_failure".into(),
        message: sanitize(message.as_ref()),
        hint: String::new(),
        exit_code: 3,
    }
}

/// One line, no credential material, at most 500 bytes.
fn sanitize(s: &str) -> String {
    let parts: Vec<String> = s
        .lines()
        .map(str::trim)
        .filter(|line| {
            let lower = line.to_lowercase();
            !line.is_empty()
                && !lower.contains("token scopes")
                && !lower.contains("authorization:")
                && !lower.starts_with("scopes:")
        })
        .map(redact)
        .collect();
    let mut out = parts.join("; ");
    if out.len() > 500 {
        out.truncate(out.floor_char_boundary(500));
        out += "...";
    }
    out
}

fn redact(line: &str) -> String {
    let word = |c: char| c.is_ascii_alphanumeric() || c == '_';
    let mut out = String::new();
    let mut rest = line;
    while let Some(c) = rest.chars().next() {
        let at_boundary = !out.ends_with(word);
        let prefix = ["ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"]
            .into_iter()
            .find(|p| at_boundary && rest.starts_with(p));
        if let Some(p) = prefix {
            let tail = &rest[p.len()..];
            let n = tail.find(|c| !word(c)).unwrap_or(tail.len());
            if n > 0 {
                out += "[redacted-token]";
                rest = &tail[n..];
                continue;
            }
        }
        out.push(c);
        rest = &rest[c.len_utf8()..];
    }
    out
}

fn split_repo(repo: &str) -> Result<(&str, &str)> {
    match repo.split_once('/') {
        Some((owner, name))
            if !owner.is_empty()
                && !name.is_empty()
                && !name.contains('/')
                && !repo.contains([' ', '\t', '\n']) =>
        {
            Ok((owner, name))
        }
        _ => Err(failure(format!(
            "invalid repo {repo:?}: want \"owner/name\""
        ))),
    }
}

fn check_number(repo: &str, number: i64) -> Result<()> {
    split_repo(repo)?;
    if number <= 0 {
        return Err(failure(format!(
            "invalid PR number {number} for repo {repo}"
        )));
    }
    Ok(())
}

impl Gh {
    /// Runs one `gh` invocation and returns its stdout. Past `self.timeout`
    /// the child is killed and the call fails.
    fn exec(&self, label: &str, args: &[&str], stdin: Option<Vec<u8>>) -> Result<String> {
        use std::io::Read;
        let mut cmd = Command::new(&self.program);
        cmd.args(args)
            .envs(self.env.iter().map(|(k, v)| (k, v)))
            .stdin(if stdin.is_some() {
                Stdio::piped()
            } else {
                Stdio::null()
            })
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        let mut child = cmd
            .spawn()
            .map_err(|e| failure(format!("{label}: {}: {e}", self.program.display())))?;
        // Pipes are drained on their own threads so a large reply cannot block the child.
        let reader = |pipe: Option<Box<dyn Read + Send>>| {
            std::thread::spawn(move || {
                let mut buf = Vec::new();
                if let Some(mut p) = pipe {
                    _ = p.read_to_end(&mut buf);
                }
                buf
            })
        };
        let stdout = reader(child.stdout.take().map(|p| Box::new(p) as _));
        let stderr = reader(child.stderr.take().map(|p| Box::new(p) as _));
        if let (Some(mut pipe), Some(data)) = (child.stdin.take(), stdin) {
            std::thread::spawn(move || _ = pipe.write_all(&data));
        }
        let deadline = std::time::Instant::now() + self.timeout;
        let status = loop {
            match child.try_wait() {
                Ok(Some(status)) => break status,
                Ok(None) if std::time::Instant::now() < deadline => {
                    std::thread::sleep(std::time::Duration::from_millis(5));
                }
                Ok(None) => {
                    _ = child.kill();
                    _ = child.wait();
                    return Err(failure(format!(
                        "{label}: timed out after {}s (gh killed)",
                        self.timeout.as_secs()
                    )));
                }
                Err(e) => return Err(failure(format!("{label}: {e}"))),
            }
        };
        let out_bytes = stdout.join().unwrap_or_default();
        let err_bytes = stderr.join().unwrap_or_default();
        if !status.success() {
            let code = match status.code() {
                Some(c) => format!("exit status {c}"),
                None => status.to_string(),
            };
            let detail = sanitize(&String::from_utf8_lossy(&err_bytes));
            return Err(failure(if detail.is_empty() {
                format!("{label}: {code}")
            } else {
                format!("{label}: {code}: {detail}")
            }));
        }
        Ok(String::from_utf8_lossy(&out_bytes).into_owned())
    }

    fn run(&self, args: &[&str]) -> Result<String> {
        self.exec(&format!("gh {}", args.join(" ")), args, None)
    }

    /// The response's `data`; GraphQL errors are errors.
    fn graphql(&self, label: &str, query: &str, variables: Value) -> Result<Value> {
        let payload = json!({"query": query, "variables": variables}).to_string();
        let out = self.exec(
            &format!("gh api graphql for {label}"),
            &["api", "graphql", "--input", "-"],
            Some(payload.into_bytes()),
        )?;
        let mut v: Value = serde_json::from_str(&out)
            .map_err(|e| failure(format!("{label}: decode GraphQL response: {e}")))?;
        if !v.is_object() {
            return Err(failure(format!(
                "{label}: decode GraphQL response: expected a JSON object"
            )));
        }
        if let Some(errors) = v["errors"].as_array().filter(|e| !e.is_empty()) {
            let messages: Vec<&str> = errors
                .iter()
                .map(|e| e["message"].as_str().unwrap_or(""))
                .collect();
            return Err(failure(format!(
                "{label}: GraphQL errors: {}",
                messages.join("; ")
            )));
        }
        match v.as_object_mut().and_then(|m| m.remove("data")) {
            Some(data) if data.is_object() => Ok(data),
            _ => Err(failure(format!(
                "{label}: decode GraphQL response: no data object"
            ))),
        }
    }

    /// Calls `each` with the first page of a connection, then with every
    /// follow-up page. `field(true)` is the selection with `after: $after`.
    pub(crate) fn pages(
        &self,
        (repo, number): (&str, i64),
        conn: &str,
        first: Value,
        field: impl Fn(bool) -> String,
        pick: impl Fn(Value) -> Result<Value>,
        mut each: impl FnMut(&Value) -> Result<()>,
    ) -> Result<()> {
        let (owner, name) = split_repo(repo)?;
        let mut page = first;
        for fetched in 1.. {
            // A missing connection (null) is an empty page, as Go decodes it.
            // Any other non-object is a malformed reply, never a panic.
            match &page {
                Value::Null => break,
                Value::Object(_) => {}
                _ => {
                    return Err(failure(format!(
                        "{repo}#{number}: decode GraphQL response: connection is not an object"
                    )));
                }
            }
            for node in page["nodes"].as_array().into_iter().flatten() {
                each(node)?;
            }
            if page["pageInfo"]["hasNextPage"] != true {
                break;
            }
            if fetched >= self.max_pages {
                return Err(failure(format!(
                    "{repo}#{number}: {conn} pagination exceeded {} pages per connection per poll (refusing to truncate silently)",
                    self.max_pages
                )));
            }
            let after = page["pageInfo"]["endCursor"].as_str().unwrap_or("");
            if after.is_empty() {
                return Err(failure(format!(
                    "{repo}#{number}: connection reported hasNextPage but no endCursor"
                )));
            }
            let query = format!(
                "query($owner: String!, $name: String!, $num: Int!, $after: String!) {{ repository(owner: $owner, name: $name) {{ pullRequest(number: $num) {{ {} }} }} }}",
                field(true)
            );
            let mut data = self.graphql(
                &format!("{repo}#{number}"),
                &query,
                json!({"owner": owner, "name": name, "num": number, "after": after}),
            )?;
            // Guard the whole nested chain first: `repository` may be null,
            // missing or a non-object, and indexing into it would panic.
            if !data["repository"].is_object() || !data["repository"]["pullRequest"].is_object() {
                return Err(failure(format!(
                    "{repo}#{number}: decode GraphQL response: no pullRequest object"
                )));
            }
            page = pick(data["repository"]["pullRequest"].take())?;
        }
        Ok(())
    }

    /// Snapshots for `numbers` in `repo` ("owner/name"), in input order, deduplicated.
    /// All or nothing: any failure, missing PR or exceeded page cap is an error.
    pub fn fetch_prs(&self, repo: &str, numbers: &[i64]) -> Result<Vec<PullRequest>> {
        let (owner, name) = split_repo(repo)?;
        let mut unique: Vec<i64> = Vec::new();
        for n in numbers {
            check_number(repo, *n)?;
            if !unique.contains(n) {
                unique.push(*n);
            }
        }
        let mut out = Vec::new();
        for chunk in unique.chunks(MAX_PRS_PER_QUERY) {
            let mut query = String::from(
                "query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {",
            );
            for n in chunk {
                query += &format!(
                    " p{n}: pullRequest(number: {n}) {{ {SCALARS} {} {} {} {} }}",
                    checks_field(false),
                    reviews_field(false),
                    requests_field(false),
                    threads_field(false)
                );
            }
            query += " } }";
            let mut data = self.graphql(repo, &query, json!({"owner": owner, "name": name}))?;
            if !data["repository"].is_object() {
                return Err(failure(format!(
                    "{repo}: GraphQL response has no repository"
                )));
            }
            for n in chunk {
                let raw = data["repository"][format!("p{n}")].take();
                if !raw.is_null() && !raw.is_object() {
                    return Err(failure(format!(
                        "{repo}#{n}: decode GraphQL response: pull request is not an object"
                    )));
                }
                if raw.is_null() {
                    return Err(failure(format!(
                        "{repo}#{n}: pull request not found in GraphQL response"
                    )));
                }
                out.push(self.normalise(repo, raw)?);
            }
        }
        Ok(out)
    }

    fn normalise(&self, repo: &str, mut raw: Value) -> Result<PullRequest> {
        let text = |v: &Value| v.as_str().unwrap_or_default().to_string();
        let int = |v: &Value| v.as_i64().unwrap_or(0);
        let number = int(&raw["number"]);
        let time = |v: &Value| -> Result<Option<Time>> {
            Option::<Time>::deserialize(v)
                .map_err(|e| failure(format!("{repo}: decode GraphQL response: {e}")))
        };
        let mut pr = PullRequest {
            number,
            title: text(&raw["title"]),
            url: text(&raw["url"]),
            author_login: text(&raw["author"]["login"]),
            state: text(&raw["state"]),
            is_draft: raw["isDraft"] == true,
            mergeable: text(&raw["mergeable"]),
            review_decision: text(&raw["reviewDecision"]),
            head_ref_oid: text(&raw["headRefOid"]),
            base_ref_oid: text(&raw["baseRefOid"]),
            base_ref_name: text(&raw["baseRefName"]),
            head_ref_name: text(&raw["headRefName"]),
            updated_at: time(&raw["updatedAt"])?,
            created_at: time(&raw["createdAt"])?,
            additions: int(&raw["additions"]),
            deletions: int(&raw["deletions"]),
            changed_files: int(&raw["changedFiles"]),
            ..Default::default()
        };
        let at = (repo, number);

        let checks = &mut pr.checks;
        self.pages(
            at,
            "statusCheckRollup.contexts",
            head_checks(take_key(&mut raw, "commits")?)?,
            checks_field,
            |mut pull| head_checks(take_key(&mut pull, "commits")?),
            |node| {
                let kind = text(&node["__typename"]);
                checks.push(match kind.as_str() {
                    "CheckRun" => Check {
                        name: text(&node["name"]),
                        status: text(&node["status"]),
                        conclusion: text(&node["conclusion"]),
                        completed_at: time(&node["completedAt"])?,
                        started_at: time(&node["startedAt"])?,
                        kind,
                        ..Default::default()
                    },
                    // A StatusContext has no completedAt; its createdAt stands in.
                    "StatusContext" => Check {
                        name: text(&node["context"]),
                        state: text(&node["state"]),
                        completed_at: time(&node["createdAt"])?,
                        kind,
                        ..Default::default()
                    },
                    _ => {
                        return Err(failure(format!(
                            "{repo}#{number}: unknown statusCheckRollup context type {kind:?}"
                        )));
                    }
                });
                Ok(())
            },
        )?;

        let reviews = &mut pr.latest_reviews;
        self.pages(
            at,
            "latestReviews",
            take_key(&mut raw, "latestReviews")?,
            reviews_field,
            |mut pull| take_key(&mut pull, "latestReviews"),
            |node| {
                let oid = &node["commitOid"];
                reviews.push(Review {
                    author_login: text(&node["author"]["login"]),
                    author_kind: text(&node["author"]["__typename"]),
                    state: text(&node["state"]),
                    submitted_at: time(&node["submittedAt"])?,
                    // GitHub returns {"oid": ...}; older canned responses a bare string.
                    commit_oid: text(oid.get("oid").unwrap_or(oid)),
                });
                Ok(())
            },
        )?;

        let requests = &mut pr.review_requests;
        self.pages(
            at,
            "reviewRequests",
            take_key(&mut raw, "reviewRequests")?,
            requests_field,
            |mut pull| take_key(&mut pull, "reviewRequests"),
            |node| {
                let who = &node["requestedReviewer"];
                let kind = text(&who["__typename"]);
                if !kind.is_empty() {
                    requests.push(ReviewRequest {
                        kind,
                        login: text(&who["login"]),
                        slug: text(&who["slug"]),
                    });
                }
                Ok(())
            },
        )?;

        let author = pr.author_login.clone();
        let (mut unresolved, mut awaiting, mut known) = (0, 0, true);
        self.pages(
            at,
            "reviewThreads",
            take_key(&mut raw, "reviewThreads")?,
            threads_field,
            |mut pull| take_key(&mut pull, "reviewThreads"),
            |node| {
                if node["isResolved"] == true {
                    return Ok(());
                }
                unresolved += 1;
                match node["comments"]["nodes"].as_array() {
                    // A deleted commenter (null author) is not the PR author.
                    Some(last) => {
                        awaiting += i64::from(last.last().is_some_and(|c| {
                            author.is_empty() || text(&c["author"]["login"]) != author
                        }))
                    }
                    None => known = false,
                }
                Ok(())
            },
        )?;
        pr.unresolved_thread_count = unresolved;
        pr.awaiting_reply_count = known.then_some(awaiting);
        Ok(pr)
    }

    pub(crate) fn open(&self, repo: &str, number: i64) -> Result<()> {
        check_number(repo, number)?;
        self.run(&["pr", "view", &number.to_string(), "--repo", repo, "--web"])?;
        Ok(())
    }

    pub(crate) fn diff(&self, repo: &str, number: i64) -> Result<String> {
        check_number(repo, number)?;
        self.run(&["pr", "diff", &number.to_string(), "--repo", repo])
    }

    /// One POST per reviewer kind, users first.
    pub(crate) fn request_reviewers(
        &self,
        repo: &str,
        number: i64,
        users: &[String],
        teams: &[String],
    ) -> Result<()> {
        check_number(repo, number)?;
        let endpoint = format!("repos/{repo}/pulls/{number}/requested_reviewers");
        for (field, names) in [("reviewers[]", users), ("team_reviewers[]", teams)] {
            if names.is_empty() {
                continue;
            }
            let fields: Vec<String> = names.iter().map(|n| format!("{field}={n}")).collect();
            let mut args = vec!["api", &endpoint, "-X", "POST"];
            for f in &fields {
                args.extend(["-f", f]);
            }
            self.run(&args)?;
        }
        Ok(())
    }

    pub(crate) fn review(
        &self,
        repo: &str,
        number: i64,
        kind: &str,
        body_file: Option<&str>,
    ) -> Result<()> {
        check_number(repo, number)?;
        let n = number.to_string();
        let mut args = vec!["pr", "review", &n, "--repo", repo, kind];
        if let Some(path) = body_file {
            args.extend(["--body-file", path]);
        }
        self.run(&args)?;
        Ok(())
    }

    pub(crate) fn comment(&self, repo: &str, number: i64, body_file: &str) -> Result<()> {
        check_number(repo, number)?;
        let n = number.to_string();
        self.run(&[
            "pr",
            "comment",
            &n,
            "--repo",
            repo,
            "--body-file",
            body_file,
        ])?;
        Ok(())
    }

    pub(crate) fn reply(&self, thread_id: &str, body: &str) -> Result<()> {
        let query = "mutation($threadId: ID!, $body: String!) { addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: $threadId, body: $body}) { comment { id } } }";
        self.graphql("reply", query, json!({"threadId": thread_id, "body": body}))?;
        Ok(())
    }

    pub(crate) fn merge(
        &self,
        repo: &str,
        number: i64,
        method: &str,
        delete_branch: bool,
    ) -> Result<()> {
        check_number(repo, number)?;
        let (n, flag) = (number.to_string(), format!("--{method}"));
        let mut args = vec!["pr", "merge", &n, "--repo", repo, &flag];
        if delete_branch {
            args.push("--delete-branch");
        }
        self.run(&args)?;
        Ok(())
    }

    /// Raw `comments`, `reviews` and `reviewThreads` nodes of one PR, all pages.
    pub(crate) fn conversation(&self, repo: &str, number: i64) -> Result<[Vec<Value>; 3]> {
        check_number(repo, number)?;
        let (owner, name) = split_repo(repo)?;
        let query = format!(
            "query($owner: String!, $name: String!, $num: Int!) {{ repository(owner: $owner, name: $name) {{ pullRequest(number: $num) {{ {} {} {} }} }} }}",
            CONVERSATION[0].1, CONVERSATION[1].1, CONVERSATION[2].1
        );
        let mut data = self.graphql(
            &format!("{repo}#{number}"),
            &query,
            json!({"owner": owner, "name": name, "num": number}),
        )?;
        if !data["repository"]["pullRequest"].is_object() {
            return Err(failure(format!(
                "{repo}#{number}: decode GraphQL response: no pullRequest object"
            )));
        }
        let mut out: [Vec<Value>; 3] = Default::default();
        for (nodes, (conn, field)) in out.iter_mut().zip(CONVERSATION) {
            self.pages(
                (repo, number),
                conn,
                take_key(&mut data["repository"]["pullRequest"], conn)?,
                |_| field.replacen("(first: 100)", "(first: 100, after: $after)", 1),
                |mut pull| take_key(&mut pull, conn),
                |node| {
                    nodes.push(node.clone());
                    Ok(())
                },
            )?;
        }
        Ok(out)
    }
}

/// Takes `key` out of an object without `IndexMut`, which panics on a
/// non-object. Null reads as an empty object; anything else is malformed.
fn take_key(v: &mut Value, key: &str) -> Result<Value> {
    match v {
        Value::Null => Ok(Value::Null),
        Value::Object(map) => Ok(map.remove(key).unwrap_or(Value::Null)),
        _ => Err(failure(
            "decode GraphQL response: connection is not an object",
        )),
    }
}

fn head_checks(mut commits: Value) -> Result<Value> {
    let mut nodes = take_key(&mut commits, "nodes")?;
    if nodes.is_null() {
        return Ok(Value::Null);
    }
    let arr = nodes
        .as_array_mut()
        .ok_or_else(|| failure("decode GraphQL response: connection is not an object"))?;
    let Some(last) = arr.last_mut() else {
        return Ok(Value::Null);
    };
    let mut commit = take_key(last, "commit")?;
    let mut rollup = take_key(&mut commit, "statusCheckRollup")?;
    take_key(&mut rollup, "contexts")
}

const SCALARS: &str = "number title url author { login } state isDraft mergeable reviewDecision \
headRefOid baseRefOid baseRefName headRefName createdAt updatedAt additions deletions changedFiles";

const PAGE_INFO: &str = "pageInfo { hasNextPage endCursor }";

fn first(after: bool) -> &'static str {
    if after {
        "first: 100, after: $after"
    } else {
        "first: 100"
    }
}

fn checks_field(after: bool) -> String {
    format!(
        "commits(last: 1) {{ nodes {{ commit {{ statusCheckRollup {{ contexts({}) {{ nodes {{ __typename ... on CheckRun {{ name status conclusion completedAt startedAt }} ... on StatusContext {{ context state createdAt }} }} {PAGE_INFO} }} }} }} }} }}",
        first(after)
    )
}

fn reviews_field(after: bool) -> String {
    format!(
        "latestReviews({}) {{ nodes {{ author {{ __typename login }} state submittedAt commitOid: commit {{ oid }} }} {PAGE_INFO} }}",
        first(after)
    )
}

fn requests_field(after: bool) -> String {
    format!(
        "reviewRequests({}) {{ nodes {{ requestedReviewer {{ __typename ... on User {{ login }} ... on Team {{ slug }} ... on Bot {{ login }} ... on Mannequin {{ login }} ... on EnterpriseTeam {{ slug }} }} }} {PAGE_INFO} }}",
        first(after)
    )
}

fn threads_field(after: bool) -> String {
    format!(
        "reviewThreads({}) {{ nodes {{ isResolved comments(last: 1) {{ nodes {{ author {{ login }} }} }} }} {PAGE_INFO} }}",
        first(after)
    )
}

const CONVERSATION: [(&str, &str); 3] = [
    (
        "comments",
        "comments(first: 100) { nodes { id author { login } body createdAt updatedAt url } pageInfo { hasNextPage endCursor } }",
    ),
    (
        "reviews",
        "reviews(first: 100) { nodes { id author { login } body state submittedAt url } pageInfo { hasNextPage endCursor } }",
    ),
    (
        "reviewThreads",
        "reviewThreads(first: 100) { nodes { id isResolved path line comments(first: 100) { nodes { id author { login } body createdAt url } } } pageInfo { hasNextPage endCursor } }",
    ),
];
