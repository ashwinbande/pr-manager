//! Tolerant decode of `tracking.yaml` (Go `store.DecodeTrackingTolerant`): the
//! skip lines and feature summaries match the Go decoder on the same files, a
//! bad block does not stop the poll for any repo, and structural errors still
//! abort. Synthetic files and fake `gh` only.

mod common;

use common::*;
use prm_daemon::config::Tracking;
use prm_daemon::{Deps, poll_once};
use std::path::Path;
use std::process::Command;
use std::sync::OnceLock;

/// The Go decoder, built once into the test target dir.
fn go_tolerant() -> &'static Path {
    static BIN: OnceLock<std::path::PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("tolerantdiff");
        let status = Command::new("go")
            .current_dir(go_root())
            .args(["build", "-o"])
            .arg(&out)
            .arg("./paritytools/tolerantdiff")
            .status()
            .expect("these tests need `go` on PATH");
        assert!(
            status.success(),
            "go build of legacy-go/paritytools/tolerantdiff failed"
        );
        out
    })
}

/// Removes Go's `line N: ` position prefixes, which the Rust side does not keep.
fn without_positions(text: &str) -> String {
    let mut out = String::new();
    let mut rest = text;
    while let Some(at) = rest.find("line ") {
        let digits = rest[at + 5..]
            .chars()
            .take_while(char::is_ascii_digit)
            .count();
        let after = &rest[at + 5 + digits..];
        if digits > 0 && after.starts_with(": ") {
            out.push_str(&rest[..at]);
            rest = &after[2..];
        } else {
            out.push_str(&rest[..at + 5]);
            rest = &rest[at + 5..];
        }
    }
    out.push_str(rest);
    out
}

fn go_lines(dir: &Path) -> Vec<String> {
    let out = Command::new(go_tolerant())
        .arg(dir)
        .output()
        .expect("run tolerantdiff");
    assert!(
        out.status.success(),
        "tolerantdiff failed: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout)
        .lines()
        .map(without_positions)
        .collect()
}

/// What the Rust decode reports, in the same shape the Go helper prints.
fn rust_lines(dir: &Path) -> Vec<String> {
    match Tracking::load(dir) {
        Err(failed) => {
            let mut lines = failed.skipped.clone();
            lines.push("ERROR".into());
            lines
        }
        Ok(tr) => {
            let mut lines = tr.skipped.clone();
            for f in &tr.features {
                let len = |v: &serde_json::Value| v.as_object().map_or(0, serde_json::Map::len);
                lines.push(format!(
                    "feature {:?} hooks={} vars={} schedules={} prs={} on_merged={:?}",
                    f.name,
                    len(&f.hooks),
                    len(&f.vars),
                    len(&f.schedules),
                    f.prs.len(),
                    f.on_merged
                ));
                for pr in &f.prs {
                    lines.push(format!(
                        "  pr {} hooks={} vars={} schedules={}",
                        pr.url,
                        len(&pr.hooks),
                        len(&pr.vars),
                        len(&pr.schedules)
                    ));
                }
            }
            lines
        }
    }
}

const BLOCK_SHAPES: &str = "tracking_version: 1
features:
  - name: alpha
    on_merged:
      - keep
    icon: {x: 1}
    vars: [1, 2]
    hooks: \"x\"
    schedules:
      digest:
        cron: \"*/30 * * * *\"
        actions:
          - notify: {title: t, body: b}
          - 7
      empty:
        cron: \"* * * * *\"
        actions: []
      bad_cron_type:
        cron: [x]
        actions:
          - command: \"true\"
    prs:
      - url: https://github.com/acme/widgets/pull/101
        stack: 1
        hooks:
          ci_failed:
            - command: echo ok
            - command: [x]
          pr_merged:
            - command: [x]
          pr_added: []
          pr_closed:
        vars:
          title: t
          nested:
            a: 1
  - name: beta
    hooks:
      ci_failed:
        - command: echo beta
";

/// Each entry is (name, tracking.yaml text). Structural cases must end in `ERROR` on both sides.
fn cases() -> Vec<(&'static str, String)> {
    vec![
        ("block_shapes", BLOCK_SHAPES.to_string()),
        (
            "empty_name_is_allowed",
            "features:\n  - name:\n    prs:\n      - url: https://github.com/acme/widgets/pull/101\n".into(),
        ),
        ("archived_not_a_bool", "features:\n  - name: alpha\n    archived: \"yes\"\n".into()),
        (
            "stack_not_an_int",
            "features:\n  - name: alpha\n    prs:\n      - url: https://github.com/acme/widgets/pull/101\n        stack: x\n".into(),
        ),
        (
            "timestamp_not_a_time",
            "features:\n  - name: alpha\n    prs:\n      - url: https://github.com/acme/widgets/pull/101\n        team_asked_at: soon\n".into(),
        ),
        ("version_2_is_unsupported", "tracking_version: 2\nfeatures: []\n".into()),
        (
            "pr_without_url",
            "features:\n  - name: alpha\n    prs:\n      - stack: 1\n".into(),
        ),
    ]
}

#[test]
fn skip_lines_and_summaries_match_the_go_decoder() {
    for (name, text) in cases() {
        let sb = Sandbox::new(&format!("tolerant-{name}"));
        std::fs::write(sb.root.join("tracking.yaml"), &text).expect("write tracking");
        let go = go_lines(&sb.root);
        let rust = rust_lines(&sb.root);
        assert_eq!(rust, go, "case {name}:\n{text}");
    }
}

#[test]
fn block_shape_cases_really_skip_units() {
    // Guard against an empty comparison: the main case must produce skips on both sides.
    let sb = Sandbox::new("tolerant-guard");
    std::fs::write(sb.root.join("tracking.yaml"), BLOCK_SHAPES).expect("write tracking");
    let lines = rust_lines(&sb.root);
    assert!(
        lines.len() >= 10,
        "expected many skip lines, got {lines:#?}"
    );
    assert!(
        lines.contains(
            &"skipped hooks entry feature \"alpha\": cannot unmarshal scalar into a hooks mapping"
                .to_string()
        ),
        "{lines:#?}"
    );
}

#[test]
fn a_bad_block_does_not_stop_the_poll_for_any_repo() {
    let sb = Sandbox::new("tolerant-poll");
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let cfg = sb.join("cfg");
    write_config(&cfg);
    // The full tracking file, plus a feature-level hooks block that is the wrong shape.
    write_tracking(&cfg, false, "keep");
    let text = std::fs::read_to_string(cfg.join("tracking.yaml")).expect("read tracking");
    std::fs::write(
        cfg.join("tracking.yaml"),
        text.replacen(
            "  - name: alpha\n",
            "  - name: alpha\n    hooks: \"x\"\n",
            1,
        ),
    )
    .expect("write tracking");
    let replies = write_replies(&sb.join("replies"), &polls[..1]);
    let (state, log) = (sb.join("gh-state"), sb.join("gh.log"));
    let deps = Deps {
        gh: gh(&bin, &replies, &state, &log, ""),
        notify: Box::new(Recorder::default()),
    };
    let cycle = poll_once(&cfg, start_time(), deps).expect("a bad block must not abort the poll");
    assert!(
        cycle.outcome.failures.is_empty(),
        "{:?}",
        cycle.outcome.failures
    );
    assert_eq!(cycle.outcome.fetched, 5, "every tracked PR is fetched");
    let daemon = std::fs::read_to_string(cfg.join("daemon.log")).unwrap_or_default();
    assert!(
        daemon.contains(
            "skipped hooks entry feature \"alpha\": cannot unmarshal scalar into a hooks mapping"
        ),
        "{daemon}"
    );
    assert_eq!(
        daemon.matches("skipped hooks entry").count(),
        1,
        "one line per skipped unit, once per poll:\n{daemon}"
    );
}
