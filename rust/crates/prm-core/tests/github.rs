//! GitHub operations against `legacy-go/testdata/fakegh`. Nothing here can reach the real
//! `gh`: the program is an absolute path into a temp dir, and the child PATH is
//! that dir plus the system bins.

use prm_core::*;
use serde_json::{Value, json};
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;
use std::sync::atomic::{AtomicUsize, Ordering};

fn go_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../legacy-go")
}

const URL: &str = "https://github.com/acme/app/pull/7";

/// A temp dir holding `bin/gh` (the fake), `cfg/` and canned responses.
struct Env {
    root: PathBuf,
}

impl Drop for Env {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.root);
    }
}

impl Env {
    fn new(responses: &[Value]) -> Env {
        static N: AtomicUsize = AtomicUsize::new(0);
        let n = N.fetch_add(1, Ordering::Relaxed);
        let root = std::env::temp_dir().join(format!("prm-github-{}-{n}", std::process::id()));
        for d in ["bin", "cfg", "home", "responses"] {
            fs::create_dir_all(root.join(d)).unwrap();
        }
        for f in ["gh", "fakegh.py"] {
            let from = go_root().join("testdata/fakegh").join(f);
            fs::copy(from, root.join("bin").join(f)).unwrap();
        }
        let env = Env { root };
        env.serve(responses);
        env
    }

    /// Replaces the canned responses and forgets earlier invocations.
    fn serve(&self, responses: &[Value]) {
        let dir = self.root.join("responses");
        fs::remove_dir_all(&dir).unwrap();
        fs::create_dir(&dir).unwrap();
        for (i, r) in responses.iter().enumerate() {
            let text = match r {
                Value::String(s) => s.clone(),
                v => v.to_string(),
            };
            fs::write(dir.join(format!("{:03}.json", i + 1)), text).unwrap();
        }
        for f in ["log", "log.seq"] {
            let _ = fs::remove_file(self.root.join(f));
        }
    }

    fn vars(&self) -> Vec<(String, String)> {
        let p = |s: &str| self.root.join(s).display().to_string();
        vec![
            ("PATH".into(), format!("{}:/usr/bin:/bin", p("bin"))),
            ("HOME".into(), p("home")),
            ("FAKEGH_LOG".into(), p("log")),
            ("FAKEGH_RESPONSES".into(), p("responses")),
        ]
    }

    fn gh(&self) -> Gh {
        Gh {
            program: self.root.join("bin/gh"),
            env: self.vars(),
            ..Gh::default()
        }
    }

    fn dir(&self) -> PathBuf {
        self.root.join("cfg")
    }

    fn svc(&self) -> Service {
        let mut s = Service::new(self.dir());
        s.gh = Some(self.gh());
        s
    }

    fn write(&self, file: &str, text: &str) {
        fs::write(self.dir().join(file), text).unwrap();
    }

    /// (argv, stdin) per recorded invocation.
    fn calls(&self) -> Vec<(String, String)> {
        let log = fs::read_to_string(self.root.join("log")).unwrap_or_default();
        log.split("=== invocation ===\nargv:")
            .skip(1)
            .map(|block| {
                let (argv, rest) = block.split_once("\nstdin:\n").unwrap();
                let (stdin, _) = rest.rsplit_once("\n=== end invocation ===").unwrap();
                (argv.trim().to_string(), stdin.to_string())
            })
            .collect()
    }

    fn argv(&self) -> Vec<String> {
        self.calls().into_iter().map(|c| c.0).collect()
    }

    fn tracked(&self) -> &Env {
        self.write(
            "tracking.yaml",
            &format!(
                "tracking_version: 1\nfeatures:\n  - name: Alpha\n    prs:\n      - url: {URL}\n        stack: 0\n"
            ),
        );
        self
    }
}

fn page(nodes: Value, cursor: Option<&str>) -> Value {
    json!({"nodes": nodes, "pageInfo": {"hasNextPage": cursor.is_some(), "endCursor": cursor}})
}

fn thread(resolved: bool, last: Value) -> Value {
    json!({"isResolved": resolved, "comments": {"nodes": [{"author": last}]}})
}

fn by(login: &str) -> Value {
    json!({ "login": login })
}

fn check(conclusion: &str) -> Value {
    json!({"__typename": "CheckRun", "name": "build", "status": "COMPLETED", "conclusion": conclusion})
}

/// One GraphQL PR node: open, green, mergeable, approved, no threads.
fn node(n: i64) -> Value {
    json!({
        "number": n, "title": "t", "url": format!("https://github.com/acme/app/pull/{n}"),
        "author": by("author"), "state": "OPEN", "isDraft": false, "mergeable": "MERGEABLE",
        "reviewDecision": "APPROVED", "headRefOid": "h", "baseRefOid": "b",
        "baseRefName": "main", "headRefName": format!("branch-{n}"),
        "createdAt": "2026-01-01T00:00:00Z", "updatedAt": "2026-01-02T00:00:00Z",
        "additions": 5, "deletions": 2, "changedFiles": 1,
        "commits": {"nodes": [{"commit": {"statusCheckRollup": {"contexts": page(json!([check("SUCCESS")]), None)}}}]},
        "latestReviews": page(json!([]), None),
        "reviewRequests": page(json!([]), None),
        "reviewThreads": page(json!([]), None),
    })
}

fn batch(nodes: &[Value]) -> Value {
    let repo: serde_json::Map<String, Value> = nodes
        .iter()
        .map(|n| (format!("p{}", n["number"]), n.clone()))
        .collect();
    json!({"data": {"repository": repo}})
}

fn follow(key: &str, value: Value) -> Value {
    json!({"data": {"repository": {"pullRequest": {key: value}}}})
}

fn fetch(env: &Env, n: &[i64]) -> Result<Vec<PullRequest>> {
    env.svc().fetch_prs("acme/app", n)
}

// --- snapshot fetch ----------------------------------------------------------

#[test]
fn fetch_normalises_a_pr() {
    let mut n = node(7);
    n["latestReviews"] = page(
        json!([
            {"author": {"__typename": "User", "login": "rev"}, "state": "APPROVED",
             "submittedAt": "2026-01-02T00:00:00Z", "commitOid": {"oid": "abc"}},
            {"author": null, "state": "COMMENTED", "submittedAt": null, "commitOid": "def"},
        ]),
        None,
    );
    n["reviewRequests"] = page(
        json!([
            {"requestedReviewer": {"__typename": "User", "login": "u"}},
            {"requestedReviewer": null},
            {"requestedReviewer": {"__typename": "Team", "slug": "core"}},
        ]),
        None,
    );
    let env = Env::new(&[batch(&[n])]);
    let prs = fetch(&env, &[7]).unwrap();
    let got = serde_json::to_value(&prs[0]).unwrap();
    assert_eq!(
        got,
        json!({
            "number": 7, "title": "t", "url": URL, "authorLogin": "author", "state": "OPEN",
            "isDraft": false, "mergeable": "MERGEABLE", "reviewDecision": "APPROVED",
            "headRefOid": "h", "baseRefOid": "b", "baseRefName": "main", "headRefName": "branch-7",
            "updatedAt": "2026-01-02T00:00:00Z", "createdAt": "2026-01-01T00:00:00Z",
            "additions": 5, "deletions": 2, "changedFiles": 1,
            "checks": [{"name": "build", "kind": "CheckRun", "status": "COMPLETED",
                        "conclusion": "SUCCESS", "state": "", "completedAt": "0001-01-01T00:00:00Z"}],
            "latestReviews": [
                {"authorLogin": "rev", "authorKind": "User", "state": "APPROVED",
                 "submittedAt": "2026-01-02T00:00:00Z", "commitOid": "abc"},
                {"authorLogin": "", "state": "COMMENTED",
                 "submittedAt": "0001-01-01T00:00:00Z", "commitOid": "def"},
            ],
            "reviewRequests": [
                {"kind": "User", "login": "u", "slug": ""},
                {"kind": "Team", "login": "", "slug": "core"},
            ],
            "unresolvedThreadCount": 0, "awaitingReplyCount": 0,
        })
    );
    let calls = env.calls();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0].0, "api graphql --input -");
    let q: Value = serde_json::from_str(&calls[0].1).unwrap();
    assert_eq!(q["variables"], json!({"owner": "acme", "name": "app"}));
    let query = q["query"].as_str().unwrap();
    assert!(query.contains("p7: pullRequest(number: 7)"));
    assert!(query.contains(
        "reviewThreads(first: 100) { nodes { isResolved comments(last: 1) { nodes { author { login } } } }"
    ));
}

#[test]
fn awaiting_counts_unresolved_threads_not_last_answered_by_the_author() {
    let mut n = node(7);
    n["reviewThreads"] = page(
        json!([
            thread(false, by("rev")),
            thread(false, by("author")),
            thread(false, Value::Null),
            thread(true, by("rev")),
        ]),
        None,
    );
    let pr = fetch(&Env::new(&[batch(&[n])]), &[7]).unwrap().remove(0);
    assert_eq!(pr.unresolved_thread_count, 3);
    assert_eq!(pr.awaiting_reply_count, Some(2));
}

#[test]
fn awaiting_is_absent_when_the_response_has_no_thread_comments() {
    let mut n = node(7);
    n["reviewThreads"] = page(json!([{"isResolved": false}]), None);
    let pr = fetch(&Env::new(&[batch(&[n])]), &[7]).unwrap().remove(0);
    assert_eq!(pr.unresolved_thread_count, 1);
    assert_eq!(pr.awaiting_reply_count, None);
}

#[test]
fn every_connection_paginates_in_order() {
    let mut n = node(7);
    n["commits"]["nodes"][0]["commit"]["statusCheckRollup"]["contexts"] =
        page(json!([check("SUCCESS")]), Some("c1"));
    n["latestReviews"] = page(
        json!([{"author": by("a"), "state": "APPROVED"}]),
        Some("r1"),
    );
    n["reviewRequests"] = page(json!([]), Some("q1"));
    n["reviewThreads"] = page(json!([thread(false, by("rev"))]), Some("t1"));
    let status = json!({"__typename": "StatusContext", "context": "lint", "state": "SUCCESS", "createdAt": "2026-01-01T00:00:00Z"});
    let env = Env::new(&[
        batch(&[n]),
        follow(
            "commits",
            json!({"nodes": [{"commit": {"statusCheckRollup": {"contexts": page(json!([status]), None)}}}]}),
        ),
        follow(
            "latestReviews",
            page(
                json!([{"author": by("b"), "state": "COMMENTED"}]),
                Some("r2"),
            ),
        ),
        follow(
            "latestReviews",
            page(json!([{"author": by("c"), "state": "COMMENTED"}]), None),
        ),
        follow(
            "reviewRequests",
            page(
                json!([{"requestedReviewer": {"__typename": "User", "login": "u"}}]),
                None,
            ),
        ),
        follow(
            "reviewThreads",
            page(
                json!([thread(false, by("author")), thread(false, by("rev"))]),
                None,
            ),
        ),
    ]);
    let pr = fetch(&env, &[7]).unwrap().remove(0);
    let checks: Vec<&str> = pr.checks.iter().map(|c| c.name.as_str()).collect();
    assert_eq!(checks, ["build", "lint"]);
    let reviewers: Vec<&str> = pr
        .latest_reviews
        .iter()
        .map(|r| r.author_login.as_str())
        .collect();
    assert_eq!(reviewers, ["a", "b", "c"]);
    assert_eq!(pr.review_requests.len(), 1);
    assert_eq!(pr.unresolved_thread_count, 3);
    assert_eq!(pr.awaiting_reply_count, Some(2));
    let after: Vec<Value> = env.calls()[1..]
        .iter()
        .map(|c| serde_json::from_str::<Value>(&c.1).unwrap()["variables"]["after"].clone())
        .collect();
    assert_eq!(after, ["c1", "r1", "r2", "q1", "t1"]);
}

#[test]
fn the_committed_pagination_scenario_loads() {
    let scenario = go_root().join("testdata/fakegh/scenarios/pagination");
    let read = |f: &str| Value::String(fs::read_to_string(scenario.join(f)).unwrap());
    let env = Env::new(&[read("001.json"), read("002.json")]);
    let first: Value = serde_json::from_str(read("001.json").as_str().unwrap()).unwrap();
    let numbers: Vec<i64> = first["data"]["repository"]
        .as_object()
        .unwrap()
        .values()
        .map(|p| p["number"].as_i64().unwrap())
        .collect();
    let prs = fetch(&env, &numbers).unwrap();
    assert_eq!(env.calls().len(), 2);
    assert!(prs.iter().any(|p| p.latest_reviews.len() > 1));
}

#[test]
fn page_cap_is_an_error_not_a_truncation() {
    let mut n = node(7);
    n["latestReviews"] = page(json!([]), Some("r1"));
    let env = Env::new(&[
        batch(&[n]),
        follow("latestReviews", page(json!([]), Some("r2"))),
    ]);
    let mut svc = env.svc();
    svc.gh.as_mut().unwrap().max_pages = 2;
    let e = svc.fetch_prs("acme/app", &[7]).unwrap_err();
    assert!(
        e.message
            .contains("latestReviews pagination exceeded 2 pages"),
        "{e}"
    );
    assert_eq!(env.calls().len(), 2);
}

#[test]
fn next_page_without_a_cursor_is_an_error() {
    let mut n = node(7);
    n["reviewThreads"] = json!({"nodes": [], "pageInfo": {"hasNextPage": true, "endCursor": null}});
    let e = fetch(&Env::new(&[batch(&[n])]), &[7]).unwrap_err();
    assert!(e.message.contains("no endCursor"), "{e}");
}

#[test]
fn numbers_are_deduplicated_and_chunked_by_100() {
    let all: Vec<Value> = (1..=101).map(node).collect();
    let env = Env::new(&[batch(&all[..100]), batch(&all[100..])]);
    let mut numbers: Vec<i64> = (1..=101).collect();
    numbers.push(5);
    let prs = fetch(&env, &numbers).unwrap();
    assert_eq!(
        prs.iter().map(|p| p.number).collect::<Vec<_>>(),
        (1..=101).collect::<Vec<_>>()
    );
    assert_eq!(env.calls().len(), 2);
}

#[test]
fn partial_results_are_errors() {
    let cases: &[(Value, &str)] = &[
        (
            json!({"errors": [{"message": "rate limited"}]}),
            "GraphQL errors: rate limited",
        ),
        (batch(&[node(8)]), "acme/app#7: pull request not found"),
        (json!({"data": {}}), "no repository"),
        (json!("not json"), "decode GraphQL response"),
    ];
    for (response, want) in cases {
        let response = match response {
            Value::String(s) => Value::String(s.clone()),
            v => v.clone(),
        };
        let e = fetch(&Env::new(&[response]), &[7]).unwrap_err();
        assert!(e.message.contains(want), "{want}: {e}");
        assert_eq!((e.code.as_str(), e.exit_code), ("gh_failure", 3));
    }
    let mut n = node(7);
    n["commits"]["nodes"][0]["commit"]["statusCheckRollup"]["contexts"] =
        page(json!([{"__typename": "Mystery"}]), None);
    let e = fetch(&Env::new(&[batch(&[n])]), &[7]).unwrap_err();
    assert!(
        e.message
            .contains("unknown statusCheckRollup context type \"Mystery\""),
        "{e}"
    );
}

#[test]
fn invalid_input_never_runs_gh() {
    let env = Env::new(&[]);
    for (repo, n) in [("acme", 7), ("acme/app", 0), ("a b/c", 7)] {
        assert!(env.svc().fetch_prs(repo, &[n]).is_err());
    }
    assert!(env.calls().is_empty());
}

#[test]
fn gh_stderr_is_sanitised() {
    let env = Env::new(&[]);
    let gh = env.root.join("bin/gh");
    fs::write(
        &gh,
        "#!/bin/sh\necho 'bad credentials ghp_abc123' >&2\necho 'Token scopes: repo' >&2\necho '' >&2\nprintf 'é%.0s' $(seq 600) >&2\nexit 1\n",
    )
    .unwrap();
    let e = env.tracked().svc().open_pr(&PrRef::url(URL)).unwrap_err();
    assert_eq!(e.code, "gh_failure");
    assert!(
        e.message.starts_with(
            "gh pr view 7 --repo acme/app --web: exit status 1: bad credentials [redacted-token]; é"
        ),
        "{e}"
    );
    assert!(
        !e.message.contains("scopes") && e.message.len() < 620,
        "{e}"
    );
}

#[test]
fn a_service_without_a_client_runs_nothing() {
    let env = Env::new(&[]);
    let svc = Service::new(env.tracked().dir());
    let r = PrRef::url(URL);
    assert_eq!(svc.diff_pr(&r).unwrap_err().code, "gh_failure");
    assert_eq!(svc.merge_preflight(&r).unwrap_err().code, "gh_failure");
    assert_eq!(svc.open_pr(&r).unwrap_err().code, "gh_failure");
}

// --- single-PR operations ----------------------------------------------------

#[test]
fn open_by_tracking_and_by_url() {
    let env = Env::new(&[json!(""), json!("")]);
    env.tracked();
    env.svc().open_pr(&PrRef::url("acme/app#7")).unwrap();
    let got = env
        .svc()
        .open_pr_url("https://github.com/acme/gone/pull/9")
        .unwrap();
    assert_eq!(got.pr.repo, "acme/gone");
    assert_eq!(
        env.argv(),
        [
            "pr view 7 --repo acme/app --web",
            "pr view 9 --repo acme/gone --web"
        ]
    );
    assert_eq!(
        env.svc().open_pr_url("nope").unwrap_err().code,
        "invalid_pr_url"
    );
}

#[test]
fn diff_takes_counts_from_the_snapshot() {
    let env = Env::new(&[json!("the patch")]);
    env.tracked().write(
        "state.yaml",
        &format!("prs:\n  {URL}:\n    snapshot:\n      state: OPEN\n      additions: 11\n      deletions: 4\n      changedFiles: 3\n"),
    );
    let d = env.svc().diff_pr(&PrRef::url(URL)).unwrap();
    assert_eq!(
        (d.patch.as_str(), d.additions, d.deletions, d.files),
        ("the patch", 11, 4, 3)
    );
    assert_eq!(env.argv(), ["pr diff 7 --repo acme/app"]);
}

#[test]
fn diff_of_a_never_polled_pr_fetches_counts() {
    let env = Env::new(&[json!("p"), batch(&[node(7)])]);
    let d = env.tracked().svc().diff_pr(&PrRef::url(URL)).unwrap();
    assert_eq!((d.additions, d.deletions, d.files), (5, 2, 1));
    assert_eq!(
        env.argv(),
        ["pr diff 7 --repo acme/app", "api graphql --input -"]
    );
}

fn text(s: &str) -> BodyInput {
    BodyInput {
        text: Some(s.into()),
        ..Default::default()
    }
}

#[test]
fn bodies_travel_by_file() {
    let env = Env::new(&[]);
    env.tracked();
    // Records the body file's content and mode: the file is gone once the call returns.
    fs::write(
        env.root.join("bin/gh"),
        format!(
            "#!/bin/sh\nfor last; do :; done\necho \"$*\" >> '{0}/argv'\nif [ -f \"$last\" ]; then cat \"$last\" >> '{0}/body'; ls -l \"$last\" | cut -c1-10 >> '{0}/body'; fi\n",
            env.root.display()
        ),
    )
    .unwrap();
    let (s, r) = (env.svc(), PrRef::url(URL));
    assert_eq!(
        s.approve_pr(&r, &BodyInput::default()).unwrap().operation,
        "approve"
    );
    s.approve_pr(&r, &text("lgtm $(boom)\n")).unwrap();
    s.review_comment(&r, &text("review\n")).unwrap();
    s.post_comment(&r, &text("top\n")).unwrap();
    let argv = fs::read_to_string(env.root.join("argv")).unwrap();
    let lines: Vec<&str> = argv.lines().collect();
    assert_eq!(lines[0], "pr review 7 --repo acme/app --approve");
    let prefixes = [
        "pr review 7 --repo acme/app --approve --body-file ",
        "pr review 7 --repo acme/app --comment --body-file ",
        "pr comment 7 --repo acme/app --body-file ",
    ];
    for (line, prefix) in lines[1..].iter().zip(prefixes) {
        let path = line
            .strip_prefix(prefix)
            .unwrap_or_else(|| panic!("{line}"));
        assert!(!Path::new(path).exists(), "temp body file was not removed");
    }
    assert_eq!(
        fs::read_to_string(env.root.join("body")).unwrap(),
        "lgtm $(boom)\n-rw-------\nreview\n-rw-------\ntop\n-rw-------\n"
    );
}

#[test]
fn body_validation_happens_before_gh() {
    let env = Env::new(&[]);
    let (s, r) = (env.tracked().svc(), PrRef::url(URL));
    let both = BodyInput {
        text: Some("a".into()),
        file: "b".into(),
    };
    let dir = BodyInput {
        file: env.dir().display().to_string(),
        ..Default::default()
    };
    assert_eq!(s.approve_pr(&r, &both).unwrap_err().code, "invalid_body");
    assert_eq!(s.approve_pr(&r, &dir).unwrap_err().code, "invalid_body");
    assert_eq!(
        s.review_comment(&r, &BodyInput::default())
            .unwrap_err()
            .code,
        "missing_body"
    );
    assert_eq!(
        s.post_comment(&r, &BodyInput::default()).unwrap_err().code,
        "missing_body"
    );
    assert_eq!(
        s.reply(&r, "T1", &text("  ")).unwrap_err().code,
        "missing_body"
    );
    assert_eq!(
        s.reply(&r, " ", &text("x")).unwrap_err().code,
        "missing_body"
    );
    assert!(env.calls().is_empty());
}

#[test]
fn a_caller_body_file_is_passed_through_and_kept() {
    let env = Env::new(&[json!("")]);
    let path = env.root.join("body.md");
    fs::write(&path, "hi").unwrap();
    let body = BodyInput {
        file: path.display().to_string(),
        ..Default::default()
    };
    env.tracked()
        .svc()
        .post_comment(&PrRef::url(URL), &body)
        .unwrap();
    assert_eq!(
        env.argv(),
        [format!(
            "pr comment 7 --repo acme/app --body-file {}",
            path.display()
        )]
    );
    assert!(path.exists());
}

#[test]
fn reply_sends_the_body_on_stdin() {
    let env = Env::new(&[json!({"data": {}})]);
    let got = env
        .tracked()
        .svc()
        .reply(&PrRef::url(URL), "T1", &text("done; `rm`"))
        .unwrap();
    assert_eq!(got.thread_id, "T1");
    let calls = env.calls();
    assert_eq!(calls[0].0, "api graphql --input -");
    let v: Value = serde_json::from_str(&calls[0].1).unwrap();
    assert_eq!(
        v["variables"],
        json!({"threadId": "T1", "body": "done; `rm`"})
    );
    assert!(
        v["query"]
            .as_str()
            .unwrap()
            .contains("addPullRequestReviewThreadReply")
    );
}

fn comment(id: &str, at: &str) -> Value {
    json!({"id": id, "author": by("a"), "body": id, "createdAt": at, "updatedAt": at, "url": "u"})
}

#[test]
fn timeline_merges_and_paginates() {
    let t = |d: u32| format!("2026-01-0{d}T00:00:00Z");
    let env = Env::new(&[
        json!({"data": {"repository": {"pullRequest": {
            "comments": page(json!([comment("c1", &t(3))]), Some("c")),
            "reviews": page(json!([{"id": "r1", "author": null, "body": "", "state": "PENDING", "submittedAt": null, "url": ""}]), Some("r")),
            "reviewThreads": page(json!([{"id": "T1", "isResolved": false, "path": "a.rs", "line": 4,
                "comments": {"nodes": [comment("m1", &t(2)), comment("m2", &t(5))]}}]), Some("t")),
        }}}}),
        follow("comments", page(json!([comment("c2", &t(1))]), None)),
        follow(
            "reviews",
            page(
                json!([{"id": "r2", "author": by("b"), "body": "ok", "state": "APPROVED", "submittedAt": t(4), "url": "u"}]),
                None,
            ),
        ),
        follow(
            "reviewThreads",
            page(
                json!([{"id": "T2", "isResolved": true, "path": "b.rs", "line": null, "comments": {"nodes": []}}]),
                None,
            ),
        ),
    ]);
    let view = env.tracked().svc().pr_comments(&PrRef::url(URL)).unwrap();
    assert_eq!(view.unresolved_threads, 1);
    let order: Vec<(&str, &str)> = view
        .items
        .iter()
        .map(|i| {
            (
                i.kind,
                if i.kind == "thread" {
                    i.thread_id.as_str()
                } else {
                    i.id.as_str()
                },
            )
        })
        .collect();
    assert_eq!(
        order,
        [
            ("review", "r1"),
            ("thread", "T2"),
            ("comment", "c2"),
            ("thread", "T1"),
            ("comment", "c1"),
            ("review", "r2")
        ]
    );
    let t1 = &view.items[3];
    assert_eq!(
        (t1.id.as_str(), t1.body.as_str(), t1.replies.len()),
        ("m1", "m1", 2)
    );
    let after: Vec<Value> = env.calls()[1..]
        .iter()
        .map(|c| serde_json::from_str::<Value>(&c.1).unwrap()["variables"]["after"].clone())
        .collect();
    assert_eq!(after, ["c", "r", "t"]);
}

#[test]
fn re_request_splits_and_deduplicates() {
    let env = Env::new(&[json!(""), json!("")]);
    env.tracked().write(
        "state.yaml",
        &format!("prs:\n  {URL}:\n    snapshot:\n      state: OPEN\n      reviewRequests:\n        - {{kind: User, login: Ann}}\n        - {{kind: User, login: ann}}\n        - {{kind: Team, slug: core}}\n        - {{kind: Bot, login: bot}}\n"),
    );
    let got = env.svc().re_request(&PrRef::url(URL)).unwrap();
    assert!(!got.fallback);
    assert_eq!(
        env.argv(),
        [
            "api repos/acme/app/pulls/7/requested_reviewers -X POST -f reviewers[]=Ann -f reviewers[]=bot",
            "api repos/acme/app/pulls/7/requested_reviewers -X POST -f team_reviewers[]=core",
        ]
    );
}

#[test]
fn re_request_falls_back_to_past_reviewers_without_the_author() {
    let mut n = node(7);
    n["latestReviews"] = page(
        json!([{"author": by("Author")}, {"author": by("rev")}, {"author": null}, {"author": by("REV")}]),
        None,
    );
    let env = Env::new(&[batch(&[n]), json!("")]);
    let got = env.tracked().svc().re_request(&PrRef::url(URL)).unwrap();
    assert!(got.fallback);
    assert_eq!(got.users, ["rev"]);
    assert_eq!(env.argv().len(), 2);
}

#[test]
fn re_request_with_nobody_is_an_error() {
    let env = Env::new(&[batch(&[node(7)])]);
    let e = env
        .tracked()
        .svc()
        .re_request(&PrRef::url(URL))
        .unwrap_err();
    assert_eq!((e.code.as_str(), e.exit_code), ("no_reviewers", 2));
    assert_eq!(env.argv().len(), 1);
}

// --- merge -------------------------------------------------------------------

fn confirmed() -> MergeOptions {
    MergeOptions {
        confirmed: true,
        ..Default::default()
    }
}

fn blocked(edit: impl FnOnce(&mut Value)) -> WriteError {
    let mut n = node(7);
    edit(&mut n);
    // The second reply serves the same PR with the stack override on:
    // an override must never bypass a hard block.
    let env = Env::new(&[batch(&[n.clone()]), batch(&[n])]);
    let variants = [
        confirmed(),
        MergeOptions {
            override_stack: true,
            ..confirmed()
        },
    ];
    let mut first: Option<WriteError> = None;
    for (i, opts) in variants.into_iter().enumerate() {
        let e = env
            .tracked()
            .svc()
            .merge_pr(&PrRef::url(URL), &opts)
            .unwrap_err();
        assert_eq!(env.argv().len(), i + 1, "only the preflight fetch may run");
        assert!(
            env.argv().iter().all(|a| a == "api graphql --input -"),
            "gh pr merge must not run"
        );
        assert_eq!(e.exit_code, 4);
        if let Some(f) = &first {
            assert_eq!(
                (e.code.as_str(), e.message.as_str()),
                (f.code.as_str(), f.message.as_str())
            );
        } else {
            first = Some(e);
        }
    }
    first.unwrap()
}

fn set_checks(n: &mut Value, checks: Value) {
    n["commits"]["nodes"][0]["commit"]["statusCheckRollup"]["contexts"] = page(checks, None);
}

#[test]
fn block_already_merged_is_the_only_block() {
    let e = blocked(|n| {
        n["state"] = json!("MERGED");
        n["mergeable"] = json!("CONFLICTING");
        set_checks(n, json!([check("FAILURE")]));
    });
    assert_eq!(e.code, "already_merged");
    assert_eq!(e.message, "already_merged: PR is already merged");
}

#[test]
fn block_already_closed() {
    let e = blocked(|n| n["state"] = json!("CLOSED"));
    assert_eq!(e.message, "already_closed: PR is already closed (unmerged)");
}

#[test]
fn block_ci_failed() {
    let e = blocked(|n| set_checks(n, json!([check("FAILURE")])));
    assert_eq!(
        e.message,
        "ci_not_green: CI is failed (failing checks: build)"
    );
}

#[test]
fn block_ci_pending() {
    let e = blocked(|n| {
        set_checks(
            n,
            json!([{"__typename": "CheckRun", "name": "b", "status": "IN_PROGRESS"}]),
        )
    });
    assert_eq!(e.message, "ci_not_green: CI is ci_pending");
}

#[test]
fn block_zero_checks_on_a_require_ci_repo() {
    let e = blocked(|n| {
        // Still inside the CI start grace period; after it the merge is allowed (no_ci).
        n["createdAt"] = json!("2999-01-01T00:00:00Z");
        set_checks(n, json!([]))
    });
    assert_eq!(
        e.message,
        "ci_not_green: CI is ci_pending (zero checks on a require_ci repo)"
    );
}

#[test]
fn block_conflicting() {
    let e = blocked(|n| n["mergeable"] = json!("CONFLICTING"));
    assert_eq!(e.message, "conflicting: PR has merge conflicts");
}

#[test]
fn several_blocks_report_the_first_code_and_every_message() {
    let e = blocked(|n| {
        set_checks(n, json!([check("FAILURE")]));
        n["mergeable"] = json!("CONFLICTING");
    });
    assert_eq!(e.code, "ci_not_green");
    assert_eq!(
        e.message,
        "ci_not_green: CI is failed (failing checks: build); conflicting: PR has merge conflicts"
    );
}

#[test]
fn non_object_graphql_replies_are_gh_failures_not_panics() {
    let mut commits_array = node(7);
    commits_array["commits"] = json!([]);
    let mut commits_bad_last = node(7);
    commits_bad_last["commits"]["nodes"] = json!([[]]);
    let mut commits_bad_commit = node(7);
    commits_bad_commit["commits"]["nodes"][0]["commit"] = json!([]);
    let mut reviews_array = node(7);
    reviews_array["latestReviews"] = json!([]);
    let cases: Vec<Value> = vec![
        json!("[]"),
        json!({"data": []}),
        json!({"data": {"repository": []}}),
        json!({"data": {"repository": {"p7": []}}}),
        batch(&[commits_array]),
        batch(&[commits_bad_last]),
        batch(&[commits_bad_commit]),
        batch(&[reviews_array]),
    ];
    for case in cases {
        let env = Env::new(&[case]);
        let e = fetch(&env, &[7]).unwrap_err();
        assert_eq!(e.code, "gh_failure", "{e:?}");
        assert_eq!(e.exit_code, 3);
    }
}

#[test]
fn a_pagination_follow_up_with_a_non_object_repository_is_gh_failure() {
    let mut n = node(7);
    n["commits"]["nodes"][0]["commit"]["statusCheckRollup"]["contexts"] =
        page(json!([check("SUCCESS")]), Some("c1"));
    for bad in [
        json!({"data": {"repository": []}}),
        json!({"data": {"repository": null}}),
    ] {
        let env = Env::new(&[batch(&[n.clone()]), bad]);
        let e = fetch(&env, &[7]).unwrap_err();
        assert_eq!(e.code, "gh_failure", "{e:?}");
        assert_eq!(e.exit_code, 3);
    }
}

#[test]
fn a_fetch_for_the_wrong_number_never_merges() {
    let mut wrong = node(7);
    wrong["number"] = json!(8);
    let reply = json!({"data": {"repository": {"p7": wrong}}});
    let env = Env::new(&[reply]);
    let e = env
        .tracked()
        .svc()
        .merge_pr(&PrRef::url(URL), &confirmed())
        .unwrap_err();
    assert_eq!(e.code, "gh_failure");
    assert_eq!(env.argv(), ["api graphql --input -"]);
}

#[test]
fn a_failed_preflight_fetch_does_not_merge() {
    let env = Env::new(&[json!({"errors": [{"message": "nope"}]})]);
    let e = env
        .tracked()
        .svc()
        .merge_pr(&PrRef::url(URL), &confirmed())
        .unwrap_err();
    assert_eq!(e.code, "gh_failure");
    assert_eq!(env.argv().len(), 1);
}

#[test]
fn zero_checks_pass_when_ci_is_not_required() {
    let mut n = node(7);
    set_checks(&mut n, json!([]));
    let env = Env::new(&[batch(&[n]), json!("")]);
    env.tracked().write(
        "config.yaml",
        "repos:\n  - name: acme/app\n    require_ci: false\n",
    );
    let got = env.svc().merge_pr(&PrRef::url(URL), &confirmed()).unwrap();
    assert_eq!(got.ci_category, "none");
    assert_eq!(env.argv()[1], "pr merge 7 --repo acme/app --merge");
}

#[test]
fn unconfirmed_does_not_merge() {
    let env = Env::new(&[batch(&[node(7)])]);
    let e = env
        .tracked()
        .svc()
        .merge_pr(&PrRef::url(URL), &MergeOptions::default())
        .unwrap_err();
    assert_eq!((e.code.as_str(), e.exit_code), ("confirmation_required", 4));
    assert_eq!(env.argv().len(), 1);
}

#[test]
fn method_and_delete_branch_come_from_flags_then_config() {
    let env = Env::new(&[batch(&[node(7)]), json!("")]);
    env.tracked().write(
        "config.yaml",
        "merge:\n  method: squash\n  delete_branch: true\n",
    );
    let pf = env.svc().merge_preflight(&PrRef::url(URL)).unwrap();
    assert_eq!((pf.method.as_str(), pf.delete_branch), ("squash", true));
    env.serve(&[batch(&[node(7)]), json!("")]);
    env.svc().merge_pr(&PrRef::url(URL), &confirmed()).unwrap();
    assert_eq!(
        env.argv()[1],
        "pr merge 7 --repo acme/app --squash --delete-branch"
    );
    env.serve(&[batch(&[node(7)]), json!("")]);
    let opts = MergeOptions {
        method: "Rebase".into(),
        ..confirmed()
    };
    env.svc().merge_pr(&PrRef::url(URL), &opts).unwrap();
    assert_eq!(
        env.argv()[1],
        "pr merge 7 --repo acme/app --rebase --delete-branch"
    );
}

#[test]
fn delete_branch_yes_decodes_like_go_yaml() {
    let env = Env::new(&[batch(&[node(7)])]);
    env.tracked()
        .write("config.yaml", "merge:\n  delete_branch: yes\n");
    let pf = env.svc().merge_preflight(&PrRef::url(URL)).unwrap();
    assert!(pf.delete_branch);
}

#[test]
fn an_invalid_method_is_refused_before_any_gh_call() {
    let env = Env::new(&[]);
    let opts = MergeOptions {
        method: "yolo".into(),
        ..confirmed()
    };
    let e = env
        .tracked()
        .svc()
        .merge_pr(&PrRef::url(URL), &opts)
        .unwrap_err();
    assert_eq!((e.code.as_str(), e.exit_code), ("invalid_merge_method", 2));
    env.write("config.yaml", "merge:\n  method: yolo\n");
    let e = env.svc().merge_preflight(&PrRef::url(URL)).unwrap_err();
    assert_eq!(e.code, "invalid_merge_method");
    assert!(env.calls().is_empty());
}

#[test]
fn a_stack_blocked_pr_needs_the_override() {
    let env = Env::new(&[batch(&[node(7)])]);
    let u = |n: i64| format!("https://github.com/acme/app/pull/{n}");
    env.write(
        "tracking.yaml",
        &format!(
            "tracking_version: 1\nfeatures:\n  - name: Alpha\n    prs:\n      - {{url: \"{}\", stack: 2}}\n      - {{url: \"{}\", stack: 1}}\n      - {{url: \"{}\", stack: 1}}\n      - {{url: \"{}\", stack: 3}}\n",
            u(3), u(9), u(4), u(7)
        ),
    );
    let open = |n: i64| format!("  {}:\n    snapshot:\n      state: OPEN\n", u(n));
    env.write(
        "state.yaml",
        &format!("prs:\n{}{}{}", open(3), open(9), open(4)),
    );
    let r = PrRef::url(URL);
    let pf = env.svc().merge_preflight(&r).unwrap();
    assert!(pf.stack_blocked && pf.hard_blocks.is_empty());
    assert_eq!((pf.blocked_by, pf.lowest_position_blocker), (3, 4));
    assert_eq!(pf.blocking_prs, [3, 4, 9]);

    env.serve(&[batch(&[node(7)])]);
    let e = env.svc().merge_pr(&r, &confirmed()).unwrap_err();
    assert_eq!((e.code.as_str(), e.exit_code), ("stack_blocked", 4));
    assert_eq!(
        e.message,
        "stack_blocked: #7 is blocked by #3 (lowest-position blocker #4) in feature \"Alpha\" / acme/app"
    );
    assert_eq!(env.argv().len(), 1);

    env.serve(&[batch(&[node(7)]), json!("")]);
    let opts = MergeOptions {
        override_stack: true,
        ..confirmed()
    };
    let got = env.svc().merge_pr(&r, &opts).unwrap();
    assert!(got.stack_blocked);
    assert_eq!(env.argv()[1], "pr merge 7 --repo acme/app --merge");
}

// --- add with fetch ----------------------------------------------------------

#[test]
fn add_stacks_from_fetched_branches() {
    let mut top = node(8);
    top["baseRefName"] = json!("branch-7");
    let env = Env::new(&[batch(&[node(7)]), batch(&[top])]);
    let svc = env.svc();
    let urls = [
        URL.to_string(),
        "https://github.com/acme/app/pull/8".to_string(),
    ];
    let created = svc
        .create_feature("Alpha", &urls, Default::default())
        .unwrap();
    assert_eq!(env.argv().len(), 2);
    drop(created);
    assert_eq!(svc.resolve(&PrRef::url(&urls[0])).unwrap().stack, 1);
    assert_eq!(svc.resolve(&PrRef::url(&urls[1])).unwrap().stack, 2);

    // add: the sibling head comes from state.yaml, only the new PR is fetched
    let mut third = node(9);
    third["baseRefName"] = json!("branch-8");
    env.serve(&[batch(&[third])]);
    env.write(
        "state.yaml",
        "prs:\n  https://github.com/acme/app/pull/8:\n    snapshot:\n      headRefName: branch-8\n",
    );
    let u = "https://github.com/acme/app/pull/9".to_string();
    let got = svc.add_prs("Alpha", &[u], Default::default()).unwrap();
    assert_eq!(got.added[0].stack, 3);
    assert_eq!(env.argv().len(), 1);
}

#[test]
fn add_is_independent_when_the_fetch_fails_and_silent_with_an_explicit_stack() {
    let env = Env::new(&[]);
    let svc = env.svc();
    svc.create_feature("Alpha", &[], Default::default())
        .unwrap();
    let got = svc
        .add_prs("Alpha", &[URL.to_string()], Default::default())
        .unwrap();
    assert_eq!(got.added[0].stack, 0);
    env.serve(&[]);
    let opts = AddOptions {
        stack: Some(0),
        ..Default::default()
    };
    svc.add_prs(
        "Alpha",
        &["https://github.com/acme/app/pull/8".into()],
        opts,
    )
    .unwrap();
    assert!(env.calls().is_empty());
}

// --- same argv and GraphQL as Go ---------------------------------------------

fn go_binary() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("pr-manager-go-github");
        let status = Command::new("go")
            .args(["build", "-buildvcs=false", "-o"])
            .arg(&out)
            .arg(".")
            .current_dir(go_root())
            .status()
            .expect("these tests need `go` on PATH");
        assert!(status.success(), "go build failed");
        out
    })
}

fn go(env: &Env, args: &[&str]) -> Value {
    let out = Command::new(go_binary())
        .env_clear()
        .envs(env.vars())
        .arg("--config-dir")
        .arg(env.dir())
        .args(args)
        .arg("--json")
        .output()
        .unwrap();
    let v: Value = serde_json::from_slice(&out.stdout).unwrap_or_else(|_| {
        panic!(
            "{args:?}: {}{}",
            String::from_utf8_lossy(&out.stdout),
            String::from_utf8_lossy(&out.stderr)
        )
    });
    assert_eq!(v["ok"], true, "{args:?}: {v}");
    v["data"].clone()
}

/// Recorded calls with stdin parsed, minus the one intended query difference.
fn comparable(env: &Env) -> Vec<(String, Value)> {
    env.calls()
        .into_iter()
        .map(|(argv, stdin)| {
            // Both fields are Rust-only additions to the query.
            let stdin = stdin
                .replace(" comments(last: 1) { nodes { author { login } } }", "")
                .replace("committedDate ", "");
            (
                argv,
                serde_json::from_str(&stdin).unwrap_or(Value::String(stdin)),
            )
        })
        .collect()
}

#[test]
fn argv_graphql_and_json_match_go() {
    let mut paged = node(7);
    paged["commits"]["nodes"][0]["commit"]["statusCheckRollup"]["contexts"] =
        page(json!([check("SUCCESS")]), Some("c1"));
    paged["latestReviews"] = page(
        json!([{"author": by("rev"), "state": "APPROVED"}]),
        Some("r1"),
    );
    paged["reviewRequests"] = page(json!([]), Some("q1"));
    paged["reviewThreads"] = page(json!([thread(true, by("rev"))]), Some("t1"));
    let preflight = vec![
        batch(&[paged]),
        follow("commits", json!({"nodes": []})),
        follow("latestReviews", page(json!([]), None)),
        follow("reviewRequests", page(json!([]), None)),
        follow("reviewThreads", page(json!([]), None)),
    ];
    let with = |first: Vec<Value>| {
        let mut all = first;
        all.push(json!(""));
        all
    };
    let conversation = vec![
        json!({"data": {"repository": {"pullRequest": {
            "comments": page(json!([comment("c1", "2026-01-03T00:00:00Z")]), Some("c")),
            "reviews": page(json!([{"id": "r1", "author": null, "body": "", "state": "PENDING", "submittedAt": null, "url": ""}]), Some("r")),
            "reviewThreads": page(json!([{"id": "T1", "isResolved": false, "path": "a.rs", "line": 4,
                "comments": {"nodes": [comment("m1", "2026-01-02T00:00:00Z")]}}]), Some("t")),
        }}}}),
        follow("comments", page(json!([]), None)),
        follow("reviews", page(json!([]), None)),
        follow(
            "reviewThreads",
            page(
                json!([{"id": "T2", "isResolved": true, "path": "b.rs", "comments": {"nodes": []}}]),
                None,
            ),
        ),
    ];
    let env = Env::new(&[]);
    env.tracked();
    let body = env.root.join("body.md");
    fs::write(&body, "hi <there> & you").unwrap();
    let file = body.display().to_string();
    let input = BodyInput {
        file: file.clone(),
        ..Default::default()
    };
    let (s, r) = (env.svc(), PrRef::url(URL));
    fn out<T: serde::Serialize>(r: Result<T>) -> Value {
        serde_json::to_value(r.unwrap()).unwrap()
    }
    type Op<'a> = Box<dyn Fn() -> Value + 'a>;
    let mut requested = node(7);
    requested["reviewRequests"] = page(
        json!([{"requestedReviewer": {"__typename": "User", "login": "u"}}, {"requestedReviewer": {"__typename": "Team", "slug": "core"}}]),
        None,
    );
    let cases: Vec<(Vec<&str>, Vec<Value>, Op)> = vec![
        (
            vec!["pr", "open", URL],
            vec![json!("")],
            Box::new(|| out(s.open_pr(&r))),
        ),
        (
            vec!["pr", "diff", URL],
            vec![json!("patch"), batch(&[node(7)])],
            Box::new(|| out(s.diff_pr(&r))),
        ),
        (
            vec!["pr", "approve", URL],
            vec![json!("")],
            Box::new(|| out(s.approve_pr(&r, &BodyInput::default()))),
        ),
        (
            vec!["pr", "approve", URL, "--body-file", &file],
            vec![json!("")],
            Box::new(|| out(s.approve_pr(&r, &input))),
        ),
        (
            vec!["pr", "comment", URL, "--body-file", &file],
            vec![json!("")],
            Box::new(|| out(s.review_comment(&r, &input))),
        ),
        (
            vec!["pr", "re-request", URL],
            vec![batch(&[requested]), json!(""), json!("")],
            Box::new(|| out(s.re_request(&r))),
        ),
        (
            vec!["pr", "comments", URL],
            conversation,
            Box::new(|| out(s.pr_comments(&r))),
        ),
        (
            vec!["pr", "reply", URL, "--thread", "T1", "--body-file", &file],
            vec![json!({"data": {}})],
            Box::new(|| out(s.reply(&r, "T1", &input))),
        ),
        (
            vec![
                "pr",
                "merge",
                URL,
                "--yes",
                "--method",
                "squash",
                "--delete-branch",
            ],
            with(preflight),
            Box::new(|| {
                out(s.merge_pr(
                    &r,
                    &MergeOptions {
                        method: "squash".into(),
                        delete_branch: true,
                        ..confirmed()
                    },
                ))
            }),
        ),
    ];
    for (args, responses, op) in cases {
        env.serve(&responses);
        let go_data = go(&env, &args);
        let go_calls = comparable(&env);
        env.serve(&responses);
        let rust_data = op();
        assert_eq!(comparable(&env), go_calls, "calls of {args:?}");
        assert!(!go_calls.is_empty());
        assert_eq!(rust_data, go_data, "output of {args:?}");
    }
}

#[test]
fn service_and_client_are_send() {
    fn check<T: Send + Sync>() {}
    check::<Service>();
    check::<Gh>();
}

#[test]
fn awaiting_count_in_state_yaml_reaches_the_inbox() {
    let env = Env::new(&[]);
    env.tracked();
    let inbox = |extra: &str| {
        env.write(
            "state.yaml",
            &format!(
                "prs:\n  {URL}:\n    snapshot:\n      state: OPEN\n      unresolvedThreadCount: 2\n{extra}"
            ),
        );
        let now = chrono::Utc::now();
        let i = classify(&load(&env.dir(), now).unwrap(), now);
        (i.reply.len(), i.waiting.len())
    };
    assert_eq!(inbox(""), (1, 0));
    assert_eq!(inbox("      awaitingReplyCount: 0\n"), (0, 1));
    assert_eq!(inbox("      awaitingReplyCount: 1\n"), (1, 0));
}

#[test]
fn stack_detection_matches_go() {
    let url = |n: i64| format!("https://github.com/acme/app/pull/{n}");
    let stacked = |n: i64, base: &str| {
        let mut pr = node(n);
        pr["baseRefName"] = json!(base);
        batch(&[pr])
    };
    let create = [batch(&[node(7)]), stacked(8, "branch-7")];
    let add = [stacked(9, "branch-8")];
    let state = format!(
        "prs:\n  {}:\n    snapshot:\n      state: OPEN\n      headRefName: branch-8\n",
        url(8)
    );
    let (a, b, c) = (url(7), url(8), url(9));
    let run = |env: &Env, ops: [&dyn Fn(); 2]| {
        let mut calls = Vec::new();
        for (responses, op) in [&create[..], &add[..]].into_iter().zip(ops) {
            env.serve(responses);
            env.write("state.yaml", &state);
            op();
            calls.push(comparable(env));
        }
        let read = |f: &str| fs::read_to_string(env.dir().join(f)).unwrap();
        (calls, read("tracking.yaml"), read("config.yaml"))
    };
    let g = Env::new(&[]);
    let go_side = run(
        &g,
        [
            &|| {
                go(
                    &g,
                    &[
                        "feature",
                        "create",
                        "Alpha",
                        "--icon",
                        "🚀",
                        "--color",
                        "red",
                        "--add",
                        &a,
                        "--add",
                        &b,
                        "--skip-global-defaults",
                    ],
                );
            },
            &|| {
                go(
                    &g,
                    &[
                        "pr",
                        "add",
                        &c,
                        "--feature",
                        "Alpha",
                        "--skip-global-defaults",
                    ],
                );
            },
        ],
    );
    assert_eq!(
        go_side.0.iter().map(Vec::len).collect::<Vec<_>>(),
        [2, 1],
        "Go must fetch"
    );
    let r = Env::new(&[]);
    let svc = r.svc();
    let rust_side = run(
        &r,
        [
            &|| {
                let opts = CreateOptions {
                    icon: "🚀".into(),
                    color: "red".into(),
                    ..Default::default()
                };
                svc.create_feature("Alpha", &[a.clone(), b.clone()], opts)
                    .unwrap();
            },
            &|| {
                svc.add_prs("Alpha", std::slice::from_ref(&c), Default::default())
                    .unwrap();
            },
        ],
    );
    assert_eq!(rust_side, go_side);
}

// --- review requests act without tracking ------------------------------------

fn review_yaml(url: &str) -> String {
    format!(
        "version: 1\nprs:\n  \"{url}\":\n    author: bob\n    repo: acme/app\n    requested_at: 2026-06-01T10:00:00Z\n"
    )
}

#[test]
fn a_review_request_acts_without_tracking() {
    let env = Env::new(&[json!("")]);
    env.write("review.yaml", &review_yaml(URL));
    let got = env
        .svc()
        .approve_pr(&PrRef::url(URL), &BodyInput::default())
        .unwrap();
    assert_eq!((got.pr.repo.as_str(), got.pr.number), ("acme/app", 7));
    assert_eq!(env.argv(), ["pr review 7 --repo acme/app --approve"]);
}

#[test]
fn a_review_request_diff_works_without_tracking() {
    let env = Env::new(&[json!("the patch")]);
    env.write(
        "state.yaml",
        &format!("prs:\n  {URL}:\n    snapshot:\n      state: OPEN\n      additions: 1\n      deletions: 2\n      changedFiles: 3\n"),
    );
    env.write("review.yaml", &review_yaml(URL));
    let d = env.svc().diff_pr(&PrRef::url(URL)).unwrap();
    assert_eq!((d.patch.as_str(), d.files), ("the patch", 3));
}

#[test]
fn an_untracked_url_outside_review_still_fails_before_gh() {
    let env = Env::new(&[json!("")]);
    env.write(
        "review.yaml",
        &review_yaml("https://github.com/acme/app/pull/8"),
    );
    let err = env
        .svc()
        .approve_pr(&PrRef::url(URL), &BodyInput::default())
        .unwrap_err();
    assert!(
        err.message.contains("no tracked PR matches"),
        "{}",
        err.message
    );
    assert!(env.argv().is_empty(), "gh must not run");
}
