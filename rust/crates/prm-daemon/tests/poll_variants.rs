//! Differential, Go vs Rust, for the tracking shapes the main scenario leaves out:
//! an archived feature that is later unarchived (Go `poll_archived_test.go`), and a
//! feature schedule with `mode: per_pr` that fans out per PR (Go
//! `poll_schedule_test.go`). Same canned `gh` replies, same config dir per side.

mod common;

use chrono::TimeDelta;
use common::*;
use prm_daemon::{Deps, poll_once};
use serde_json::{Value, json};

const STEP: u64 = 3600;
/// START + 2 steps: the first poll after the phase change.
const PHASE_TWO_START: &str = "2026-12-17T12:00:00Z";

const WIDGETS: &str = "https://github.com/acme/widgets/pull/101";
const WIDGETS_2: &str = "https://github.com/acme/widgets/pull/102";
const WIDGETS_3: &str = "https://github.com/acme/widgets/pull/103";
const GADGET_8: &str = "https://github.com/acme/gadgets/pull/8";

fn archived_tracking(archived: bool) -> String {
    format!(
        "tracking_version: 1\nfeatures:\n  - name: alpha\n    archived: {archived}\n    prs:\n      - url: {WIDGETS}\n        stack: 1\n      - url: {WIDGETS_2}\n        stack: 2\n      - url: {WIDGETS_3}\n        stack: 3\n  - name: beta\n    prs:\n      - url: {GADGET_8}\n        stack: 1\n"
    )
}

fn per_pr_tracking() -> String {
    format!(
        "tracking_version: 1\nfeatures:\n  - name: alpha\n    schedules:\n      fanout:\n        cron: \"*/30 * * * *\"\n        timezone: UTC\n        mode: per_pr\n        actions:\n          - notify:\n              title: fanout\n              body: alpha\n    prs:\n      - url: {WIDGETS}\n        stack: 1\n      - url: {WIDGETS_2}\n        stack: 2\n"
    )
}

/// One phase: a tracking file, and how many polls run under it.
struct Phase {
    tracking: String,
    polls: usize,
    start: &'static str,
}

/// Runs the phases on a Go config dir and a Rust copy, then compares events, fetch
/// counts and the settled state after every poll.
fn compare(tag: &str, phases: &[Phase]) -> (Vec<Value>, Recorder) {
    let sb = Sandbox::new(tag);
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let total: usize = phases.iter().map(|p| p.polls).sum();
    assert!(total <= polls.len(), "scenario has {} polls", polls.len());

    let go_cfg = sb.join("go/cfg");
    let rs_cfg = sb.join("rs/cfg");
    write_config(&go_cfg);
    copy_dir(&go_cfg, &rs_cfg);
    let go_replies = write_replies(&sb.join("go"), &polls);
    let rs_replies = write_replies(&sb.join("rs"), &polls);
    let (go_state, go_log) = (sb.join("go/gh-state"), sb.join("go/gh.log"));

    let mut go = Vec::new();
    let recorder = Recorder::default();
    let mut rust = Vec::new();
    let mut index: i64 = 0;
    for phase in phases {
        std::fs::write(go_cfg.join("tracking.yaml"), &phase.tracking).expect("go tracking");
        std::fs::write(rs_cfg.join("tracking.yaml"), &phase.tracking).expect("rs tracking");
        go.extend(go_polls(
            &bin,
            &go_replies,
            &go_state,
            &go_log,
            &go_cfg,
            phase.polls,
            phase.start,
            STEP,
        ));
        for _ in 0..phase.polls {
            let now = start_time() + TimeDelta::seconds(index * STEP as i64);
            let deps = Deps {
                gh: gh(
                    &bin,
                    &rs_replies,
                    &sb.join("rs/gh-state"),
                    &sb.join("rs/gh.log"),
                    "",
                ),
                notify: Box::new(recorder.clone()),
            };
            let cycle = poll_once(&rs_cfg, now, deps).expect("rust poll");
            let events: Vec<Value> = cycle
                .outcome
                .events
                .iter()
                .map(|f| serde_json::to_value(&f.event).expect("event json"))
                .collect();
            rust.push(json!({
                "events": events,
                "failures": cycle.outcome.failures.keys().collect::<Vec<_>>(),
                "fetched": cycle.outcome.fetched,
            }));
            index += 1;
        }
    }
    assert_eq!(go.len(), rust.len());
    for (i, (g, r)) in go.iter().zip(&rust).enumerate() {
        assert_eq!(g["failures"], json!([]), "{tag}: go poll {i} failed");
        assert_eq!(r["failures"], json!([]), "{tag}: rust poll {i} failed");
        assert_eq!(g["fetched"], r["fetched"], "{tag}: poll {i} fetched count");
        assert_eq!(g["events"], r["events"], "{tag}: poll {i} events differ");
    }
    let strip = |v| without_keys(v, &["awaitingReplyCount"]);
    let (g, r) = (
        strip(state_semantic(&go_cfg)),
        strip(state_semantic(&rs_cfg)),
    );
    assert!(
        first_diff(&g, &r, "state").is_none(),
        "{tag}: state.yaml differs: {}",
        first_diff(&g, &r, "state").unwrap_or_default()
    );
    (go, recorder)
}

fn kinds(polls: &[Value]) -> Vec<String> {
    polls
        .iter()
        .flat_map(|p| p["events"].as_array().cloned().unwrap_or_default())
        .filter_map(|e| e["event"].as_str().map(str::to_string))
        .collect()
}

#[test]
fn archived_feature_is_not_fetched_and_unarchive_seeds_silently() {
    // Two polls archived (no fetch, no events), then unarchived: each PR seeds again.
    let (go, _) = compare(
        "archived",
        &[
            Phase {
                tracking: archived_tracking(true),
                polls: 2,
                start: START,
            },
            Phase {
                tracking: archived_tracking(false),
                polls: 1,
                start: PHASE_TWO_START,
            },
        ],
    );
    assert_eq!(
        go[0]["fetched"],
        json!(1),
        "archived PRs are not fetched; beta is"
    );
    assert_eq!(go[1]["fetched"], json!(1));
    let alpha_events = |poll: &Value| {
        poll["events"].as_array().map_or(0, |evs| {
            evs.iter()
                .filter(|e| e["context"]["feature"] == "alpha")
                .count()
        })
    };
    assert_eq!(
        alpha_events(&go[0]),
        0,
        "archived polls fire nothing for the feature"
    );
    assert_eq!(
        alpha_events(&go[1]),
        0,
        "archived polls fire nothing for the feature"
    );
    assert_eq!(
        alpha_events(&go[2]),
        0,
        "the first poll after unarchive seeds silently"
    );
    // alpha's three PRs are fetched again; beta's PR is terminal and not refetched.
    assert_eq!(
        go[2]["fetched"],
        json!(3),
        "unarchived PRs are fetched again"
    );
}

#[test]
fn per_pr_feature_schedule_fans_out_to_each_pr() {
    let (go, recorder) = compare(
        "per-pr",
        &[Phase {
            tracking: per_pr_tracking(),
            polls: 3,
            start: START,
        }],
    );
    let due = kinds(&go).iter().filter(|k| *k == "schedule_due").count();
    assert!(due >= 1, "the per_pr schedule must fire");
    let calls = recorder.calls.lock().expect("calls");
    let fanout_runs = calls
        .iter()
        .filter(|c| c.iter().any(|a| a == "PR_MANAGER_NOTIFY_TITLE=fanout"))
        .count();
    // Both PRs are OPEN and not draft, so each fired slot emits one event per PR (D4).
    assert!(
        due >= 2 && due % 2 == 0,
        "two universe-A PRs per slot, got {due} events"
    );
    assert_eq!(fanout_runs, due, "one run per fan-out event");
}
