//! Shared test support: temp sandboxes, a fake `gh` that serves canned replies
//! per repo, a recording notifier, synthetic config files, and the Go poll helper.

#![allow(dead_code)]

use prm_core::Gh;
use prm_core::hooks::NotifyExec;
use serde_json::{Value, json};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::{Arc, Mutex, OnceLock};

pub const START: &str = "2026-12-17T10:00:00Z";

/// A temp dir under `CARGO_TARGET_TMPDIR`, removed on drop.
pub struct Sandbox {
    pub root: PathBuf,
}

impl Sandbox {
    pub fn new(tag: &str) -> Sandbox {
        let nanos = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map_or(0, |d| d.as_nanos());
        let root = Path::new(env!("CARGO_TARGET_TMPDIR"))
            .join(format!("prm-daemon-{tag}-{}-{nanos}", std::process::id()));
        std::fs::create_dir_all(&root).expect("create sandbox");
        Sandbox { root }
    }

    pub fn join(&self, rel: &str) -> PathBuf {
        self.root.join(rel)
    }
}

impl Drop for Sandbox {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.root);
    }
}

/// The Go module root (`legacy-go/`).
pub fn go_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../legacy-go")
        .canonicalize()
        .expect("go root")
}

/// Copies the router to `<root>/bin/gh` and returns that directory.
pub fn install_gh(root: &Path) -> PathBuf {
    let bin = root.join("bin");
    std::fs::create_dir_all(&bin).expect("bin dir");
    let src = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/gh_router.py");
    let dst = bin.join("gh");
    std::fs::copy(&src, &dst).expect("copy gh router");
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(&dst, std::fs::Permissions::from_mode(0o755)).expect("chmod gh");
    bin
}

/// One poll's canned replies: (repo, GraphQL nodes requested from that repo).
pub type Poll = Vec<(&'static str, Vec<Value>)>;

/// Writes the replies for every poll under `<root>/responses/<owner>__<name>/NNN.json`.
/// A repo's replies are numbered in the order its calls happen.
pub fn write_replies(root: &Path, polls: &[Poll]) -> PathBuf {
    let base = root.join("responses");
    let mut counts: std::collections::BTreeMap<String, usize> = Default::default();
    for poll in polls {
        for (repo, nodes) in poll {
            let key = repo.replace('/', "__");
            let n = counts.entry(key.clone()).or_insert(0);
            *n += 1;
            let dir = base.join(&key);
            std::fs::create_dir_all(&dir).expect("reply dir");
            let body = reply(nodes);
            std::fs::write(dir.join(format!("{:03}.json", n)), body.to_string())
                .expect("write reply");
        }
    }
    base
}

fn reply(nodes: &[Value]) -> Value {
    let mut repo = serde_json::Map::new();
    for node in nodes {
        let n = node["number"].as_i64().expect("node number");
        repo.insert(format!("p{n}"), node.clone());
    }
    json!({ "data": { "repository": repo } })
}

/// A PR node in the shape the GraphQL fetch decodes.
#[allow(clippy::too_many_arguments)]
pub fn pr(
    repo: &str,
    number: i64,
    state: &str,
    decision: &str,
    draft: bool,
    conflicting: bool,
    checks: &[(&str, &str)],
    threads: &[bool],
    changes_by: Option<&str>,
) -> Value {
    let check_nodes: Vec<Value> = checks
        .iter()
        .map(|(name, conclusion)| {
            json!({"__typename": "CheckRun", "name": name, "status": "COMPLETED", "conclusion": conclusion,
                   "completedAt": "2026-12-17T09:50:00Z", "startedAt": "2026-12-17T09:40:00Z"})
        })
        .collect();
    let mut reviews = vec![
        json!({"author": {"__typename": "User", "login": "alice"}, "state": "APPROVED",
        "submittedAt": "2026-12-17T09:00:00Z", "commitOid": "head"}),
    ];
    if let Some(login) = changes_by {
        reviews = vec![
            json!({"author": {"__typename": "User", "login": login}, "state": "CHANGES_REQUESTED",
            "submittedAt": "2026-12-17T09:30:00Z", "commitOid": "head"}),
        ];
    }
    let thread_nodes: Vec<Value> = threads.iter().map(|r| json!({"isResolved": r})).collect();
    json!({
        "number": number,
        "title": format!("synthetic PR {number}"),
        "url": format!("https://github.com/{repo}/pull/{number}"),
        "author": {"__typename": "User", "login": "dev"},
        "state": state,
        "isDraft": draft,
        "mergeable": if conflicting { "CONFLICTING" } else { "MERGEABLE" },
        "reviewDecision": decision,
        "headRefOid": format!("head{number}"),
        "baseRefOid": format!("base{number}"),
        "baseRefName": "main",
        "headRefName": format!("feat/{number}"),
        // Future: keeps zero-check PRs inside the CI start grace period, as legacy Go has no `no_ci`.
        "createdAt": "2999-12-10T10:00:00Z",
        "updatedAt": "2026-12-17T09:00:00Z",
        "additions": 10,
        "deletions": 2,
        "changedFiles": 1,
        "commits": {"nodes": [{"commit": {"statusCheckRollup": {"contexts": {"nodes": check_nodes,
            "pageInfo": {"hasNextPage": false, "endCursor": "c"}}}}}]},
        "latestReviews": {"nodes": reviews, "pageInfo": {"hasNextPage": false, "endCursor": "r"}},
        "reviewRequests": {"nodes": [{"requestedReviewer": {"__typename": "User", "login": "bob"}}],
            "pageInfo": {"hasNextPage": false, "endCursor": "q"}},
        "reviewThreads": {"nodes": thread_nodes, "pageInfo": {"hasNextPage": false, "endCursor": "t"}},
    })
}

/// Recording notifier: each notify call keeps its argv and its environment entries.
#[derive(Clone, Default)]
pub struct Recorder {
    pub calls: Arc<Mutex<Vec<Vec<String>>>>,
}

impl NotifyExec for Recorder {
    fn exec(&self, argv: &[String], env: &[String]) -> (i64, String) {
        self.calls
            .lock()
            .expect("recorder lock")
            .push(argv.iter().chain(env).cloned().collect());
        (0, String::new())
    }
}

/// A `gh` handle that runs the router under `bin`, with replies from `responses`.
pub fn gh(bin: &Path, responses: &Path, state: &Path, log: &Path, fail: &str) -> Gh {
    let mut env = vec![
        (
            "FAKE_GH_RESPONSES".to_string(),
            responses.display().to_string(),
        ),
        ("FAKE_GH_STATE".to_string(), state.display().to_string()),
        ("FAKE_GH_LOG".to_string(), log.display().to_string()),
    ];
    if !fail.is_empty() {
        env.push(("FAKE_GH_FAIL".to_string(), fail.to_string()));
    }
    Gh {
        program: bin.join("gh"),
        env,
        max_pages: 100,
        timeout: std::time::Duration::from_secs(30),
    }
}

/// Writes the synthetic `config.yaml`. Reminders use a 2 h timeout.
pub fn write_config(dir: &Path) {
    std::fs::create_dir_all(dir).expect("config dir");
    std::fs::write(
        dir.join("config.yaml"),
        "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: acme/widgets\n  - name: acme/gadgets\n    require_ci: false\nreminder:\n  timeout_hours: 2\n  repeat_hours: 2\n",
    )
    .expect("write config");
}

/// Writes the synthetic `tracking.yaml`. `schedules` adds a feature schedule.
pub fn write_tracking(dir: &Path, schedules: bool, on_merged_gadgets: &str) {
    let schedule = if schedules {
        "    schedules:\n      digest:\n        cron: \"*/30 * * * *\"\n        actions:\n          - notify:\n              title: digest\n              body: alpha\n"
    } else {
        ""
    };
    let text = format!(
        "tracking_version: 1\nfeatures:\n  - name: alpha\n    prs:\n      - url: https://github.com/acme/widgets/pull/101\n        stack: 1\n      - url: https://github.com/acme/widgets/pull/102\n        stack: 2\n        team_asked_at: 2026-12-17T09:00:00Z\n      - url: https://github.com/acme/widgets/pull/103\n        stack: 3\n        team_asked_at: 2026-12-17T09:00:00Z\n      - url: https://github.com/acme/gadgets/pull/7\n{schedule}  - name: beta\n    on_merged: {on_merged_gadgets}\n    prs:\n      - url: https://github.com/acme/gadgets/pull/8\n"
    );
    std::fs::write(dir.join("tracking.yaml"), text).expect("write tracking");
}

/// Builds the Go poll helper once and returns its path.
pub fn go_helper() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("polldiff");
        let status = Command::new("go")
            .current_dir(go_root())
            .args(["build", "-o"])
            .arg(&out)
            .arg("./paritytools/polldiff")
            .status()
            .expect("these tests need `go` on PATH");
        assert!(
            status.success(),
            "go build of legacy-go/paritytools/polldiff failed"
        );
        out
    })
}

/// Runs the Go poller for `polls` steps and returns one JSON object per poll.
#[allow(clippy::too_many_arguments)]
pub fn go_polls(
    bin: &Path,
    responses: &Path,
    state: &Path,
    log: &Path,
    config_dir: &Path,
    polls: usize,
    start: &str,
    step_seconds: u64,
) -> Vec<Value> {
    let path = format!(
        "{}:{}",
        bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let out = Command::new(go_helper())
        .args([
            config_dir.display().to_string(),
            polls.to_string(),
            start.to_string(),
            step_seconds.to_string(),
        ])
        .env("PATH", path)
        .env("FAKE_GH_RESPONSES", responses)
        .env("FAKE_GH_STATE", state)
        .env("FAKE_GH_LOG", log)
        .output()
        .expect("run polldiff");
    assert!(
        out.status.success(),
        "polldiff failed: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout)
        .lines()
        .map(|l| serde_json::from_str(l).expect("polldiff json line"))
        .collect()
}

/// Reads `state.yaml` as a YAML value, with every RFC 3339 string put in one canonical form.
pub fn state_semantic(dir: &Path) -> Value {
    let text = std::fs::read_to_string(dir.join("state.yaml")).expect("read state.yaml");
    let v: serde_norway::Value = serde_norway::from_str(&text).expect("parse state.yaml");
    canonical(serde_json::to_value(v).expect("state as json"))
}

fn canonical(v: Value) -> Value {
    match v {
        Value::String(s) => match chrono::DateTime::parse_from_rfc3339(&s) {
            Ok(t) => Value::String(
                t.with_timezone(&chrono::Utc)
                    .to_rfc3339_opts(chrono::SecondsFormat::AutoSi, true),
            ),
            Err(_) => Value::String(s),
        },
        Value::Array(items) => Value::Array(items.into_iter().map(canonical).collect()),
        Value::Object(map) => {
            Value::Object(map.into_iter().map(|(k, v)| (k, canonical(v))).collect())
        }
        other => other,
    }
}

/// The `actions.log` lines written under `dir` (none when the file is absent).
pub fn actions_log(dir: &Path) -> Vec<String> {
    std::fs::read_to_string(dir.join("actions.log"))
        .map(|t| t.lines().map(str::to_string).collect())
        .unwrap_or_default()
}

/// Copies every file of a config dir (the same synthetic input for both sides).
pub fn copy_dir(from: &Path, to: &Path) {
    std::fs::create_dir_all(to).expect("copy target");
    for entry in std::fs::read_dir(from).expect("read source") {
        let entry = entry.expect("entry");
        std::fs::copy(entry.path(), to.join(entry.file_name())).expect("copy file");
    }
}

pub fn start_time() -> chrono::DateTime<chrono::Utc> {
    chrono::DateTime::parse_from_rfc3339(START)
        .expect("start")
        .with_timezone(&chrono::Utc)
}

/// Three polls over the synthetic tracking: seed, a transition, then the same data again.
/// Poll 1 moves widget PR 101 to approved, widget PR 102 to changes-requested with a
/// failing check, gadget PR 7 to conflicting, and gadget PR 8 to merged. Poll 2 repeats
/// poll 1; gadget PR 8 is terminal by then and is not requested.
pub fn scenario() -> Vec<Poll> {
    let w = "acme/widgets";
    let g = "acme/gadgets";
    let w_seed = vec![
        pr(
            w,
            101,
            "OPEN",
            "REVIEW_REQUIRED",
            false,
            false,
            &[("ci / test", "SUCCESS")],
            &[false],
            None,
        ),
        pr(
            w,
            102,
            "OPEN",
            "REVIEW_REQUIRED",
            false,
            false,
            &[],
            &[],
            None,
        ),
        pr(
            w,
            103,
            "OPEN",
            "REVIEW_REQUIRED",
            false,
            false,
            &[],
            &[],
            None,
        ),
    ];
    let g_seed = vec![
        pr(
            g,
            7,
            "OPEN",
            "REVIEW_REQUIRED",
            false,
            false,
            &[],
            &[false],
            None,
        ),
        pr(
            g,
            8,
            "OPEN",
            "REVIEW_REQUIRED",
            false,
            false,
            &[],
            &[],
            None,
        ),
    ];
    let w_move = || {
        vec![
            pr(
                w,
                101,
                "OPEN",
                "APPROVED",
                false,
                false,
                &[("ci / test", "SUCCESS")],
                &[false],
                None,
            ),
            pr(
                w,
                102,
                "OPEN",
                "CHANGES_REQUESTED",
                false,
                false,
                &[("ci / test", "FAILURE")],
                &[true],
                Some("carol"),
            ),
            pr(
                w,
                103,
                "OPEN",
                "REVIEW_REQUIRED",
                false,
                false,
                &[],
                &[],
                None,
            ),
        ]
    };
    let g_move = || {
        vec![
            pr(
                g,
                7,
                "OPEN",
                "REVIEW_REQUIRED",
                false,
                true,
                &[],
                &[false],
                None,
            ),
            pr(
                g,
                8,
                "MERGED",
                "REVIEW_REQUIRED",
                false,
                false,
                &[],
                &[],
                None,
            ),
        ]
    };
    let g_after = || {
        vec![pr(
            g,
            7,
            "OPEN",
            "REVIEW_REQUIRED",
            false,
            true,
            &[],
            &[false],
            None,
        )]
    };
    vec![
        vec![(w, w_seed), (g, g_seed)],
        vec![(w, w_move()), (g, g_move())],
        vec![(w, w_move()), (g, g_after())],
    ]
}

/// `value` with the given object keys removed at every depth.
pub fn without_keys(value: Value, keys: &[&str]) -> Value {
    match value {
        Value::Object(map) => Value::Object(
            map.into_iter()
                .filter(|(k, _)| !keys.contains(&k.as_str()))
                .map(|(k, v)| (k, without_keys(v, keys)))
                .collect(),
        ),
        Value::Array(items) => {
            Value::Array(items.into_iter().map(|v| without_keys(v, keys)).collect())
        }
        other => other,
    }
}

/// The first path where two JSON values differ, with both sides at that path.
pub fn first_diff(a: &Value, b: &Value, path: &str) -> Option<String> {
    match (a, b) {
        (Value::Object(x), Value::Object(y)) => {
            let mut keys: Vec<&String> = x.keys().chain(y.keys()).collect();
            keys.sort();
            keys.dedup();
            keys.into_iter().find_map(|k| {
                let p = format!("{path}.{k}");
                match (x.get(k), y.get(k)) {
                    (Some(l), Some(r)) => first_diff(l, r, &p),
                    (l, r) => Some(format!("{p}: go={l:?} rust={r:?}")),
                }
            })
        }
        (Value::Array(x), Value::Array(y)) if x.len() == y.len() => x
            .iter()
            .zip(y)
            .enumerate()
            .find_map(|(i, (l, r))| first_diff(l, r, &format!("{path}[{i}]"))),
        _ if a == b => None,
        _ => Some(format!("{path}: go={a} rust={b}")),
    }
}
