//! Differential test for hook rendering and the action log. Go's
//! `internal/hooks.Render` and `hooks.ReadTail` (built from `legacy-go/paritytools/hookdiff`)
//! run on the same inputs as prm-core's hooks module. Hostile titles, branch
//! names and comment bodies must render to the same text in both, and the log
//! that Rust writes must read back through Go's `ReadTail`.
//! Reproduce one case by hand with:
//! `cd legacy-go && go run ./paritytools/hookdiff render <cases.json>`

use prm_core::engine::Context;
use prm_core::hooks::{LogEntry, LogWriter, render};
use serde::Deserialize;
use serde_json::{Value, json};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

fn go_binary() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let root = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../legacy-go");
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("hookdiff");
        let status = Command::new("go")
            .args(["build", "-buildvcs=false", "-o"])
            .arg(&out)
            .arg("./paritytools/hookdiff")
            .current_dir(root)
            .status()
            .expect("these tests need `go` on PATH");
        assert!(
            status.success(),
            "go build of legacy-go/paritytools/hookdiff failed"
        );
        out
    })
}

fn tmp_dir(tag: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("hooks-parity-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

/// Context with a hostile title and branch-like content. None of it is a real PR.
fn ctx() -> Context {
    Context {
        event: "ci_failed".into(),
        pr_url: "https://example.invalid/o/r/pull/1".into(),
        pr_number: 1,
        title: "fix: $(touch PWNED) `touch PWNED` 'quoted' \"dq\"; rm -rf x\nnext line".into(),
        repo: "owner/repo".into(),
        feature: "feat/branch name".into(),
        reviewers: vec!["alice".into(), "bob".into()],
        failing_checks: vec!["build (ubuntu)".into()],
        status: "OPEN".into(),
        blocked_by: 7,
        feature_pr_count: 2,
        prs: vec!["https://example.invalid/o/r/pull/1".into()],
        ..Context::default()
    }
}

/// Commands whose rendering both sides must agree on.
fn commands() -> Vec<(&'static str, Value)> {
    let vars = json!({
        "list": ["a", "b c", "it's"],
        "map": {"k": "v<&>", "n": 3},
        "empty": "",
        "nil": null,
        "path": "/tmp/x y",
    });
    vec![
        ("echo {{title}}", vars.clone()),
        ("echo {{feature}} {{repo}}", vars.clone()),
        ("printf '%s' {{title}} > out.txt", vars.clone()),
        (
            "echo {{reviewers}}|{{failing_checks}}|{{prs}}",
            vars.clone(),
        ),
        (
            "echo {{blocked_by}}-{{waiting}}-{{unresolved_count}}",
            vars.clone(),
        ),
        ("echo {{vars.list}}", vars.clone()),
        ("echo {{vars.map}}", vars.clone()),
        ("echo {{vars.empty}}x", vars.clone()),
        ("echo {{vars.nil}}x", vars.clone()),
        ("cd {{vars.path}} && ls", vars.clone()),
        ("echo \"$PR_MANAGER_TITLE\"", vars.clone()),
        ("echo \"$PR_MANAGER_VAR_PATH\"", vars.clone()),
        ("echo \\{{title}}", vars.clone()),
        ("echo {{ title }}", vars.clone()),
        ("echo {{vars.missing}}", vars.clone()),
        ("echo \"{{title}}\"", vars.clone()),
        ("echo {{nope}}", vars.clone()),
        ("echo {{title}", vars.clone()),
        ("echo 'unterminated", vars.clone()),
        ("echo $PR_MANAGER_UNKNOWN", vars.clone()),
        ("echo {{title}}; echo {{repo}} | cat", vars.clone()),
        ("echo {{title}} # {{feature}}", vars.clone()),
    ]
}

#[derive(Deserialize, Debug, PartialEq)]
struct GoResult {
    ok: Option<String>,
    unset: Option<String>,
    error: Option<String>,
}

fn go_render(cases: &Value, dir: &Path) -> Vec<GoResult> {
    let file = dir.join("cases.json");
    std::fs::write(&file, serde_json::to_vec(cases).unwrap()).unwrap();
    let out = Command::new(go_binary())
        .arg("render")
        .arg(&file)
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    serde_json::from_slice(&out.stdout).unwrap()
}

#[test]
fn rendering_matches_go_on_hostile_inputs() {
    let dir = tmp_dir("render");
    let vars = commands();
    let cases: Vec<Value> = vars
        .iter()
        .map(|(cmd, v)| {
            let map: serde_json::Map<String, Value> = v.as_object().unwrap().clone();
            json!({"command": cmd, "ctx": ctx(), "vars": map})
        })
        .collect();
    let go = go_render(&Value::Array(cases), &dir);
    assert_eq!(go.len(), vars.len());
    let mut mismatches = Vec::new();
    for ((cmd, v), want) in vars.iter().zip(go) {
        let map: std::collections::BTreeMap<String, Value> = v
            .as_object()
            .unwrap()
            .iter()
            .map(|(k, v)| (k.clone(), v.clone()))
            .collect();
        let mine = match render(cmd, &ctx(), &map) {
            Ok(text) => GoResult {
                ok: Some(text),
                unset: None,
                error: None,
            },
            Err(prm_core::hooks::RenderError::UnsetVar { var, .. }) => GoResult {
                ok: None,
                unset: Some(var.clone()),
                error: Some(format!("unset {var}")),
            },
            Err(e) => GoResult {
                ok: None,
                unset: None,
                error: Some(e.to_string()),
            },
        };
        let same = match (&want.ok, &mine.ok) {
            (Some(a), Some(b)) => a == b,
            (None, None) => {
                want.unset == mine.unset && want.error.is_some() == mine.error.is_some()
            }
            _ => false,
        };
        if !same {
            mismatches.push(format!("{cmd:?}\n  go:   {want:?}\n  rust: {mine:?}"));
        }
    }
    assert!(
        mismatches.is_empty(),
        "renderer differs from Go:\n{}",
        mismatches.join("\n")
    );
}

#[test]
fn rust_written_log_reads_back_through_go_read_tail() {
    let dir = tmp_dir("log");
    let path = dir.join("actions.log");
    let writer = LogWriter::new(&path);
    let entry = LogEntry {
        ts: "2026-12-17T10:00:00.5Z".into(),
        event: "ci_failed".into(),
        pr_url: "https://example.invalid/o/r/pull/1".into(),
        rendered_command: "echo '<&>\u{2028}it'\\''s'".into(),
        exit_code: 3,
        stdout_tail: "out <tail>\n".into(),
        via: "daemon".into(),
        feature: "feat".into(),
        ..LogEntry::default()
    };
    writer.append(&entry).unwrap();
    writer
        .append(&LogEntry {
            outcome: "skipped_unset_var".into(),
            var: "repo_path".into(),
            via: "keybinding".into(),
            ..entry.clone()
        })
        .unwrap();

    let out = Command::new(go_binary())
        .arg("readtail")
        .arg(&path)
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    let back: Vec<LogEntry> =
        serde_json::from_slice(&out.stdout).expect("Go ReadTail output is JSON LogEntry");
    assert_eq!(back.len(), 2);
    assert_eq!(back[0].rendered_command, entry.rendered_command);
    assert_eq!(back[0].exit_code, 3);
    assert_eq!(back[0].stdout_tail, entry.stdout_tail);
    assert_eq!(back[1].outcome, "skipped_unset_var");
    assert_eq!(back[1].var, "repo_path");
    assert_eq!(back[1].via, "keybinding");
}

#[test]
fn go_json_escaping_matches_go_marshal() {
    // The bytes Go's json.Marshal writes for HTML characters and separators.
    let line = prm_core::hooks::go_json_line(&LogEntry {
        rendered_command: "<>&\u{2028}\u{2029}\u{8}\u{c}".into(),
        ..LogEntry::default()
    })
    .unwrap();
    let bs = '\\';
    let escaped = format!("{bs}u003c{bs}u003e{bs}u0026{bs}u2028{bs}u2029{bs}b{bs}f");
    let want = format!("\"rendered_command\":\"{escaped}\"");
    assert!(line.contains(&want), "{line}");
}
