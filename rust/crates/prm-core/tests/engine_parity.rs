//! Differential test: Go's `internal/engine.Detect` (built from `legacy-go/paritytools/enginediff`)
//! and `prm_core::engine::detect` run the same multi-poll scenarios from
//! `tests/fixtures/engine/*.yaml`. Each poll's events, dedup values and lifecycle
//! state must match as JSON. Reproduce one scenario by hand with:
//! `cd legacy-go && go run ./paritytools/enginediff ../rust/crates/prm-core/tests/fixtures/engine/<name>.yaml`

use prm_core::engine::{Input, detect};
use prm_core::{PullRequest, Reminder, Sibling, Time, TrackedPr};
use serde::Deserialize;
use serde_json::Value;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

#[derive(Deserialize)]
struct Scenario {
    feature: String,
    repo: String,
    url: String,
    require_ci: bool,
    tracked: TrackedPr,
    feature_reminder: Option<Reminder>,
    config_reminder: Reminder,
    steps: Vec<Step>,
}

#[derive(Deserialize)]
struct Step {
    now: Time,
    pr: PullRequest,
    tracked: Option<TrackedPr>,
    siblings: Option<Vec<Sib>>,
}

#[derive(Deserialize)]
struct Sib {
    number: i64,
    position: i64,
    state: String,
}

fn go_binary() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let root = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../legacy-go");
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("enginediff");
        let status = Command::new("go")
            .args(["build", "-buildvcs=false", "-o"])
            .arg(&out)
            .arg("./paritytools/enginediff")
            .current_dir(root)
            .status()
            .expect("these tests need `go` on PATH");
        assert!(
            status.success(),
            "go build of legacy-go/paritytools/enginediff failed"
        );
        out
    })
}

fn siblings(list: &[Sib]) -> Vec<Sibling> {
    list.iter()
        .map(|s| Sibling {
            number: s.number,
            position: s.position,
            open: s.state == "OPEN",
        })
        .collect()
}

/// Runs the scenario through the Rust engine, carrying state between polls the
/// same way `legacy-go/paritytools/enginediff/main.go` does.
fn run_rust(sc: &Scenario) -> Vec<Value> {
    let mut out = Vec::new();
    let mut prev: Option<PullRequest> = None;
    let mut tracked = sc.tracked.clone();
    let mut sibs: Vec<Sibling> = Vec::new();
    let mut before_sibs: Vec<Sibling> = Vec::new();
    let mut values = Default::default();
    let mut waiting: Option<Time> = None;
    let mut last_remind: Option<Time> = None;
    let mut epoch = 0;
    let mut persisted: Vec<String> = Vec::new();
    let mut last_poll: Option<Time> = None;
    for step in &sc.steps {
        if let Some(t) = &step.tracked {
            tracked = t.clone();
        }
        if let Some(s) = &step.siblings {
            sibs = siblings(s);
        }
        let input = Input {
            url: sc.url.clone(),
            feature: sc.feature.clone(),
            repo: sc.repo.clone(),
            previous: prev.clone(),
            current: step.pr.clone(),
            tracked: tracked.clone(),
            require_ci: sc.require_ci,
            feature_reminder: sc.feature_reminder.clone(),
            config_reminder: sc.config_reminder.clone(),
            persisted_cr_reviewers: persisted.clone(),
            waiting_since: waiting,
            last_reminded_at: last_remind,
            unresolved_epoch: epoch,
            event_values: values,
            before_siblings: before_sibs.clone(),
            after_siblings: sibs.clone(),
            baseline: false,
            unarchiving: false,
            last_poll_at: last_poll,
        };
        let res = detect(&input, step.now.0.with_timezone(&chrono::Utc));
        out.push(serde_json::to_value(&res).unwrap());

        prev = Some(step.pr.clone());
        values = res.event_values;
        waiting = res.waiting_since;
        last_remind = res.last_reminded_at;
        epoch = res.unresolved_epoch;
        persisted = res.cr_reviewers;
        last_poll = Some(step.now);
        before_sibs = sibs.clone();
    }
    out
}

#[test]
fn engine_matches_go_on_scenarios() {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/engine");
    let mut paths: Vec<PathBuf> = fs::read_dir(&dir)
        .expect("scenario directory")
        .map(|e| e.unwrap().path())
        .filter(|p| p.extension().is_some_and(|e| e == "yaml"))
        .collect();
    paths.sort();
    assert!(!paths.is_empty(), "no scenarios in {}", dir.display());
    for path in paths {
        let name = path.file_name().unwrap().to_string_lossy().into_owned();
        let text = fs::read_to_string(&path).unwrap();
        let sc: Scenario =
            serde_norway::from_str(&text).unwrap_or_else(|e| panic!("{name}: scenario yaml: {e}"));
        let rust = run_rust(&sc);
        let go = Command::new(go_binary())
            .arg(&path)
            .output()
            .expect("run enginediff");
        assert!(
            go.status.success(),
            "{name}: enginediff failed: {}",
            String::from_utf8_lossy(&go.stderr)
        );
        let golden: Vec<Value> = serde_json::from_slice(&go.stdout).expect("enginediff json");
        assert_eq!(rust.len(), golden.len(), "{name}: step count");
        for (i, (r, g)) in rust.iter().zip(&golden).enumerate() {
            assert_eq!(
                r,
                g,
                "{name} step {i}\nrust: {}\ngo:   {}",
                serde_json::to_string_pretty(r).unwrap(),
                serde_json::to_string_pretty(g).unwrap()
            );
        }
    }
}
