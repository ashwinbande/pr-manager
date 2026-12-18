//! State handoff between the Go and Rust pollers, a failing `gh` for one repo,
//! and `on_merged: remove`. Synthetic dirs and fake `gh` only.

mod common;

use chrono::TimeDelta;
use common::*;
use prm_daemon::{Deps, poll_once};
use serde_json::Value;

const STEP: u64 = 3600;
const GADGET_7: &str = "https://github.com/acme/gadgets/pull/7";
const GADGET_8: &str = "https://github.com/acme/gadgets/pull/8";

fn at(i: i64) -> chrono::DateTime<chrono::Utc> {
    start_time() + TimeDelta::seconds(i * STEP as i64)
}

#[allow(clippy::too_many_arguments)]
fn rust_poll(
    bin: &std::path::Path,
    cfg: &std::path::Path,
    replies: &std::path::Path,
    state: &std::path::Path,
    log: &std::path::Path,
    fail: &str,
    i: i64,
    rec: &Recorder,
) -> prm_daemon::Cycle {
    let deps = Deps {
        gh: gh(bin, replies, state, log, fail),
        notify: Box::new(rec.clone()),
    };
    poll_once(cfg, at(i), deps).expect("rust poll")
}

/// The state with the timestamps a poll always rewrites, and the Rust-only optional key.
fn settled(dir: &std::path::Path) -> Value {
    without_keys(
        state_semantic(dir),
        &["generated_at", "last_poll_at", "awaitingReplyCount"],
    )
}

/// The settled state of a pure Go run over all three polls: what the Rust no-fire
/// poll (and a Go no-fire poll) must reach. Some dedupe values legitimately
/// change on the third poll, so the comparison is against this run, not the input.
fn pure_go_reference(
    sb: &Sandbox,
    bin: &std::path::Path,
    polls: &[common::Poll],
    tracking: fn(&std::path::Path),
) -> Value {
    let cfg = sb.join("ref/cfg");
    write_config(&cfg);
    tracking(&cfg);
    let replies = write_replies(&sb.join("ref/replies"), polls);
    let go = go_polls(
        bin,
        &replies,
        &sb.join("ref/gh-state"),
        &sb.join("ref/gh.log"),
        &cfg,
        3,
        START,
        STEP,
    );
    assert_eq!(
        go[2]["events"],
        serde_json::json!([]),
        "the reference third poll must fire nothing"
    );
    settled(&cfg)
}

#[test]
fn go_written_state_then_rust_poll_fires_nothing() {
    go_then_rust_fires_nothing("go-then-rust", plain_tracking);
}

/// Review regression: schedules and `on_merged: remove` were never exercised on the
/// Go-to-Rust handoff. Same check, with both configured.
#[test]
fn go_written_state_with_schedules_and_on_merged_remove_fires_nothing() {
    go_then_rust_fires_nothing("go-then-rust-rich", rich_tracking);
}

fn plain_tracking(dir: &std::path::Path) {
    write_tracking(dir, false, "keep");
}

/// Schedules and `on_merged: remove` configured. The cron never comes due in the
/// window, because a due schedule fires on the Go side too (see the reference check).
fn rich_tracking(dir: &std::path::Path) {
    write_tracking(dir, true, "remove");
    let path = dir.join("tracking.yaml");
    let text = std::fs::read_to_string(&path).expect("read tracking");
    std::fs::write(&path, text.replace("*/30 * * * *", "0 0 1 1 *")).expect("write tracking");
}

fn go_then_rust_fires_nothing(name: &str, tracking: fn(&std::path::Path)) {
    let sb = Sandbox::new(name);
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let reference = pure_go_reference(&sb, &bin, &polls, tracking);

    let cfg = sb.join("cfg");
    write_config(&cfg);
    tracking(&cfg);
    let replies = write_replies(&sb.join("replies"), &polls);
    let (state, log) = (sb.join("gh-state"), sb.join("gh.log"));
    let go = go_polls(&bin, &replies, &state, &log, &cfg, 2, START, STEP);
    assert!(
        go.iter()
            .any(|p| !p["events"].as_array().expect("events").is_empty()),
        "the Go seed and transition polls should fire events"
    );

    let rec = Recorder::default();
    let cycle = rust_poll(&bin, &cfg, &replies, &state, &log, "", 2, &rec);
    assert!(
        cycle.outcome.failures.is_empty(),
        "rust poll failed: {:?}",
        cycle.outcome.failures
    );
    assert!(
        cycle.outcome.events.is_empty(),
        "rust fired on unchanged data: {:?}",
        cycle
            .outcome
            .events
            .iter()
            .map(|f| &f.event.event)
            .collect::<Vec<_>>()
    );
    assert!(
        rec.calls.lock().expect("calls").is_empty(),
        "a notifier call happened"
    );
    assert!(
        actions_log(&cfg).is_empty(),
        "actions.log written: {:?}",
        actions_log(&cfg)
    );

    let after = settled(&cfg);
    assert!(
        first_diff(&reference, &after, "state").is_none(),
        "{}",
        first_diff(&reference, &after, "state").unwrap_or_default()
    );
}

#[test]
fn rust_written_state_then_go_poll_fires_nothing() {
    let sb = Sandbox::new("rust-then-go");
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let reference = pure_go_reference(&sb, &bin, &polls, plain_tracking);

    let cfg = sb.join("cfg");
    write_config(&cfg);
    write_tracking(&cfg, false, "keep");
    let replies = write_replies(&sb.join("replies"), &polls);
    let (state, log) = (sb.join("gh-state"), sb.join("gh.log"));
    let rec = Recorder::default();
    for i in 0..2 {
        let cycle = rust_poll(&bin, &cfg, &replies, &state, &log, "", i, &rec);
        assert!(cycle.outcome.failures.is_empty(), "rust poll {i} failed");
    }

    let go = go_polls(
        &bin,
        &replies,
        &state,
        &log,
        &cfg,
        1,
        &at(2).to_rfc3339(),
        STEP,
    );
    assert_eq!(
        go[0]["events"],
        serde_json::json!([]),
        "Go fired on unchanged data after a Rust write"
    );
    assert_eq!(go[0]["failures"], serde_json::json!([]));
    let after = settled(&cfg);
    assert!(
        first_diff(&reference, &after, "state").is_none(),
        "{}",
        first_diff(&reference, &after, "state").unwrap_or_default()
    );
}

#[test]
fn failing_gh_for_one_repo_keeps_its_state_and_fires_nothing() {
    let sb = Sandbox::new("failing-repo");
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let cfg = sb.join("cfg");
    write_config(&cfg);
    write_tracking(&cfg, false, "keep");
    // The failed poll never recorded PR 8 as merged, so the recovery poll fetches it again.
    let mut polls = polls;
    polls[2][1].1 = vec![
        pr(
            "acme/gadgets",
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
            "acme/gadgets",
            8,
            "MERGED",
            "REVIEW_REQUIRED",
            false,
            false,
            &[],
            &[],
            None,
        ),
    ];
    let replies = write_replies(&sb.join("replies"), &polls);
    let (state, log) = (sb.join("gh-state"), sb.join("gh.log"));
    let rec = Recorder::default();

    let seed = rust_poll(&bin, &cfg, &replies, &state, &log, "", 0, &rec);
    assert!(seed.outcome.failures.is_empty());
    let seeded = state_semantic(&cfg);
    let gadget_snapshot = seeded["prs"][GADGET_7]["snapshot"].clone();
    let gadget_values = seeded["prs"][GADGET_7]["event_values"].clone();
    let generated_before = seeded["generated_at"].clone();
    assert!(
        !gadget_snapshot.is_null() && !gadget_values.is_null(),
        "seed must store the gadget PR"
    );

    // Gadget calls: 1 = seed, 2 = poll 1 (fails here), 3 = poll 2.
    let failing = rust_poll(
        &bin,
        &cfg,
        &replies,
        &state,
        &log,
        "acme/gadgets:2",
        1,
        &rec,
    );
    assert!(
        failing.outcome.failures.contains_key("acme/gadgets"),
        "gadgets failure not recorded: {:?}",
        failing.outcome.failures
    );
    assert!(
        failing
            .outcome
            .events
            .iter()
            .all(|f| !f.event.context.pr_url.contains("/gadgets/")),
        "a failed repo fired events"
    );
    assert!(
        failing
            .outcome
            .events
            .iter()
            .any(|f| f.event.context.pr_url.contains("/widgets/")),
        "the healthy repo should still fire its transition events"
    );
    let failed = state_semantic(&cfg);
    assert_eq!(
        failed["prs"][GADGET_7]["snapshot"], gadget_snapshot,
        "failed repo lost its snapshot"
    );
    assert_eq!(
        failed["prs"][GADGET_7]["event_values"], gadget_values,
        "failed repo lost its dedup state"
    );
    assert_eq!(
        failed["generated_at"], generated_before,
        "generated_at advanced on a failed poll"
    );
    assert!(
        failed["poll_error"]
            .as_str()
            .unwrap_or("")
            .contains("acme/gadgets"),
        "poll_error: {}",
        failed["poll_error"]
    );
    assert_eq!(failed["consecutive_poll_failures"], 1);
    assert_eq!(failed["next_poll_delay_seconds"], 180);

    let recovered = rust_poll(&bin, &cfg, &replies, &state, &log, "", 2, &rec);
    assert!(
        recovered.outcome.failures.is_empty(),
        "{:?}",
        recovered.outcome.failures
    );
    let ok = state_semantic(&cfg);
    assert_eq!(
        ok["consecutive_poll_failures"],
        Value::Null,
        "the failure counter must reset"
    );
    assert!(
        ok.get("poll_error")
            .is_none_or(|e| e.as_str().unwrap_or("").is_empty())
    );
}

#[test]
fn merged_pr_is_removed_from_tracking_and_comments_survive() {
    let sb = Sandbox::new("on-merged");
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let cfg = sb.join("cfg");
    write_config(&cfg);
    std::fs::write(
        cfg.join("tracking.yaml"),
        "tracking_version: 1\n# owner note: keep this line\nfeatures:\n  - name: alpha\n    prs:\n      - url: https://github.com/acme/widgets/pull/101\n        stack: 1\n      - url: https://github.com/acme/widgets/pull/102\n        stack: 2\n      - url: https://github.com/acme/gadgets/pull/7\n  - name: beta\n    on_merged: remove\n    prs:\n      - url: https://github.com/acme/gadgets/pull/8\n",
    )
    .expect("write tracking");
    let replies = write_replies(&sb.join("replies"), &polls);
    let (state, log) = (sb.join("gh-state"), sb.join("gh.log"));
    let rec = Recorder::default();

    rust_poll(&bin, &cfg, &replies, &state, &log, "", 0, &rec);
    let merged = rust_poll(&bin, &cfg, &replies, &state, &log, "", 1, &rec);
    assert_eq!(
        merged.removed,
        vec![GADGET_8.to_string()],
        "PR 8 should be removed after its merge poll"
    );
    let tracking = std::fs::read_to_string(cfg.join("tracking.yaml")).expect("tracking");
    assert!(
        !tracking.contains("gadgets/pull/8"),
        "PR 8 still tracked:\n{tracking}"
    );
    assert!(
        tracking.contains("# owner note: keep this line"),
        "comment lost:\n{tracking}"
    );
    assert!(
        tracking.contains("gadgets/pull/7") && tracking.contains("name: beta"),
        "other entries lost:\n{tracking}"
    );

    let after = rust_poll(&bin, &cfg, &replies, &state, &log, "", 2, &rec);
    assert!(
        after.outcome.failures.is_empty(),
        "{:?}",
        after.outcome.failures
    );
    let state_after = state_semantic(&cfg);
    assert!(
        state_after["prs"].get(GADGET_8).is_none(),
        "PR 8 state should be pruned once untracked"
    );
}

#[test]
fn hooks_run_from_the_poll_snapshot_and_invalid_entries_are_logged() {
    let sb = Sandbox::new("hooks");
    let bin = install_gh(&sb.root);
    let polls = scenario();
    let cfg = sb.join("cfg");
    write_config(&cfg);
    std::fs::write(
        cfg.join("config.yaml"),
        "config_version: 1\nrepos:\n  - name: acme/widgets\n  - name: acme/gadgets\nhooks:\n  ci_failed:\n    - notify:\n        title: CI broken\n        body: failed\n    - command: echo from-hook\n    - command: echo both\n      notify:\n        title: t\n        body: b\n",
    )
    .expect("write config");
    write_tracking(&cfg, false, "keep");
    let replies = write_replies(&sb.join("replies"), &polls);
    let (state, log) = (sb.join("gh-state"), sb.join("gh.log"));
    let rec = Recorder::default();

    rust_poll(&bin, &cfg, &replies, &state, &log, "", 0, &rec);
    let transition = rust_poll(&bin, &cfg, &replies, &state, &log, "", 1, &rec);
    let ci_failed = transition
        .outcome
        .events
        .iter()
        .filter(|f| f.event.event == "ci_failed")
        .count();
    assert_eq!(ci_failed, 1, "the scenario fires one ci_failed");

    let calls = rec.calls.lock().expect("calls").clone();
    let titled = calls
        .iter()
        .filter(|c| c.iter().any(|a| a == "PR_MANAGER_NOTIFY_TITLE=CI broken"))
        .count();
    assert_eq!(titled, ci_failed, "one notify hook run per ci_failed event");

    let actions = actions_log(&cfg).join("\n");
    assert!(
        actions.contains("echo from-hook"),
        "command hook not logged:\n{actions}"
    );
    let daemon = std::fs::read_to_string(cfg.join("daemon.log")).unwrap_or_default();
    assert!(
        daemon.contains("has both command and notify"),
        "invalid hook not logged:\n{daemon}"
    );
    assert!(
        !actions.contains("echo both"),
        "the invalid hook must not run"
    );
}

#[test]
fn a_hung_gh_is_killed_at_its_timeout() {
    let sb = Sandbox::new("gh-timeout");
    let slow = sb.join("bin/slow-gh");
    std::fs::create_dir_all(sb.join("bin")).expect("bin");
    std::fs::write(&slow, "#!/bin/sh\nsleep 30\n").expect("write slow gh");
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(&slow, std::fs::Permissions::from_mode(0o755)).expect("chmod");
    let gh = prm_core::Gh {
        program: slow,
        env: Vec::new(),
        max_pages: 100,
        timeout: std::time::Duration::from_secs(1),
    };
    let started = std::time::Instant::now();
    let err = gh
        .fetch_prs("acme/widgets", &[101])
        .expect_err("a hung gh must fail");
    assert!(err.to_string().contains("timed out"), "error: {err}");
    assert!(
        started.elapsed() < std::time::Duration::from_secs(20),
        "the child was not killed"
    );
}
