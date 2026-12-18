//! Differential: the Go poller (`legacy-go/paritytools/polldiff`) and the Rust poll cycle, on
//! copies of one synthetic config dir and the same canned `gh` replies, write
//! the same `state.yaml` and fire the same events over several polls.

mod common;

use chrono::TimeDelta;
use common::*;
use prm_daemon::{Deps, poll_once};
use serde_json::{Value, json};

const STEP: u64 = 3600;

#[test]
fn go_and_rust_polls_agree_on_events_and_state() {
    let sb = Sandbox::new("diff");
    let bin = install_gh(&sb.root);
    let polls = scenario();

    let go_cfg = sb.join("go/cfg");
    let rs_cfg = sb.join("rs/cfg");
    write_config(&go_cfg);
    write_tracking(&go_cfg, true, "keep");
    copy_dir(&go_cfg, &rs_cfg);
    let go_replies = write_replies(&sb.join("go"), &polls);
    let rs_replies = write_replies(&sb.join("rs"), &polls);

    let go = go_polls(
        &bin,
        &go_replies,
        &sb.join("go/gh-state"),
        &sb.join("go/gh.log"),
        &go_cfg,
        polls.len(),
        START,
        STEP,
    );

    let recorder = Recorder::default();
    let mut rust = Vec::new();
    for i in 0..polls.len() {
        let now = start_time() + TimeDelta::seconds((STEP as usize * i) as i64);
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
    }

    assert_eq!(go.len(), rust.len());
    for (i, (g, r)) in go.iter().zip(&rust).enumerate() {
        assert_eq!(g["failures"], json!([]), "go poll {i} failed");
        assert_eq!(r["failures"], json!([]), "rust poll {i} failed");
        assert_eq!(g["fetched"], r["fetched"], "poll {i}: fetched count");
        assert_eq!(
            g["events"], r["events"],
            "poll {i}: events differ\ngo:   {}\nrust: {}",
            g["events"], r["events"]
        );
    }
    let fired: usize = go
        .iter()
        .map(|p| p["events"].as_array().map_or(0, Vec::len))
        .sum();
    assert!(
        fired >= 5,
        "the scenario must fire several events, got {fired}"
    );
    assert!(
        recorder
            .calls
            .lock()
            .expect("calls")
            .iter()
            .any(|call| call.iter().any(|a| a == "PR_MANAGER_NOTIFY_TITLE=digest")),
        "the digest schedule must fire its notify through the injected notifier"
    );
    // `awaitingReplyCount` is the optional Rust-only snapshot key from Task 4 (the
    // Go snapshot never writes it), so it is excluded from this comparison.
    let strip = |v| without_keys(v, &["awaitingReplyCount"]);
    let (go_state, rs_state) = (
        strip(state_semantic(&go_cfg)),
        strip(state_semantic(&rs_cfg)),
    );
    assert!(
        first_diff(&go_state, &rs_state, "state").is_none(),
        "state.yaml differs between the Go and Rust polls: {}",
        first_diff(&go_state, &rs_state, "state").unwrap_or_default()
    );
    assert!(
        go_state.to_string().contains("last_reminded_at"),
        "no reminder fired in the scenario, so reminder state is not compared"
    );
}
