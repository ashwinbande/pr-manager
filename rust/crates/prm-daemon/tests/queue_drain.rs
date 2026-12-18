//! The queue drain's outcomes, called directly: expired and stale entries never run,
//! a skip marker is logged, undecodable tracking keeps every entry queued, and the
//! stale temp sweep removes only old `.tmp` files (Rust and Go temp names).
//! Go `action_queue_test.go` is the reference for each case.

mod common;

use chrono::{DateTime, SecondsFormat, TimeDelta, Utc};
use common::*;
use prm_core::engine::Context;
use prm_core::hooks::{QueuedAction, Runner, enqueue};
use prm_daemon::drain::drain;
use std::path::Path;
use std::time::{Duration, SystemTime};

const WIDGET_101: &str = "https://github.com/acme/widgets/pull/101";

fn tracking(dir: &Path, text: &str) {
    std::fs::write(dir.join("tracking.yaml"), text).expect("tracking");
}

fn entry(feature: &str, pr_url: &str, at: DateTime<Utc>, marker: &Path) -> QueuedAction {
    let command = format!("echo ran >> '{}'", marker.display());
    QueuedAction {
        schema_version: 1,
        kind_of_entry: "run".into(),
        action: "mark".into(),
        level: if pr_url.is_empty() { "feature" } else { "pr" }.into(),
        on: "feature".into(),
        enqueued_at: at.to_rfc3339_opts(SecondsFormat::Nanos, true),
        kind: "command".into(),
        command: command.clone(),
        rendered_command: command,
        timeout_seconds: 30,
        pr_url: pr_url.into(),
        feature: feature.into(),
        context: Context {
            event: "action".into(),
            feature: feature.into(),
            ..Default::default()
        },
        ..QueuedAction::default()
    }
}

/// Drains once at `now`. Returns the daemon.log-style lines the drain produced.
fn drain_once(dir: &Path, now: DateTime<Utc>) -> Vec<String> {
    let recorder = Recorder::default();
    let mut runner = Runner::new(dir, Box::new(recorder));
    runner.now = Some(now);
    let mut lines = Vec::new();
    drain(dir, now, &runner, &|| false, &mut |l| lines.push(l));
    lines
}

fn actions(dir: &Path) -> Vec<String> {
    std::fs::read_to_string(dir.join("actions.log"))
        .unwrap_or_default()
        .lines()
        .map(str::to_string)
        .collect()
}

fn queued(dir: &Path) -> usize {
    std::fs::read_dir(dir.join("action-queue")).map_or(0, |d| {
        d.flatten()
            .filter(|e| e.file_name().to_string_lossy().ends_with(".json"))
            .count()
    })
}

#[test]
fn an_entry_older_than_a_day_expires_unexecuted() {
    let sb = Sandbox::new("drain-expired");
    let dir = sb.join("cfg");
    std::fs::create_dir_all(&dir).expect("dir");
    tracking(
        &dir,
        &format!("features:\n  - name: alpha\n    prs:\n      - url: {WIDGET_101}\n"),
    );
    let marker = sb.join("marker");
    let now = start_time();
    enqueue(
        &dir,
        &entry("alpha", "", now - TimeDelta::hours(25), &marker),
    )
    .expect("enqueue");

    drain_once(&dir, now);
    assert!(!marker.exists(), "an expired entry must not run");
    assert_eq!(queued(&dir), 0, "the file is removed after its record");
    assert!(
        actions(&dir)
            .iter()
            .any(|l| l.contains("\"outcome\":\"expired\"")),
        "{:?}",
        actions(&dir)
    );
}

#[test]
fn an_entry_whose_feature_is_gone_is_stale_and_unexecuted() {
    let sb = Sandbox::new("drain-stale");
    let dir = sb.join("cfg");
    std::fs::create_dir_all(&dir).expect("dir");
    tracking(
        &dir,
        &format!("features:\n  - name: alpha\n    prs:\n      - url: {WIDGET_101}\n"),
    );
    let marker = sb.join("marker");
    let now = start_time();
    enqueue(&dir, &entry("gone", "", now, &marker)).expect("enqueue");
    enqueue(
        &dir,
        &entry(
            "alpha",
            "https://github.com/acme/widgets/pull/999",
            now,
            &marker,
        ),
    )
    .expect("enqueue");

    drain_once(&dir, now);
    assert!(!marker.exists(), "stale entries must not run");
    assert_eq!(queued(&dir), 0);
    let log = actions(&dir).join("\n");
    assert_eq!(
        log.matches("\"outcome\":\"stale_snapshot\"").count(),
        2,
        "{log}"
    );
}

#[test]
fn an_unreadable_tracking_file_keeps_every_entry_queued() {
    let sb = Sandbox::new("drain-keep");
    let dir = sb.join("cfg");
    std::fs::create_dir_all(&dir).expect("dir");
    tracking(&dir, "features: [unclosed\n");
    let marker = sb.join("marker");
    let now = start_time();
    enqueue(&dir, &entry("alpha", "", now, &marker)).expect("enqueue");

    let lines = drain_once(&dir, now);
    assert_eq!(
        queued(&dir),
        1,
        "nothing is dropped while tracking cannot be read"
    );
    assert!(!marker.exists());
    assert!(
        lines
            .iter()
            .any(|l| l.starts_with("action queue: cannot read tracking (")
                && l.ends_with("1 entries stay queued")),
        "{lines:?}"
    );
}

#[test]
fn only_old_temp_files_are_swept_in_both_naming_schemes() {
    let sb = Sandbox::new("drain-sweep");
    let dir = sb.join("cfg");
    let queue = dir.join("action-queue");
    std::fs::create_dir_all(&queue).expect("queue");
    tracking(&dir, "features: []\n");
    let old = SystemTime::now() - Duration::from_secs(2 * 3600);
    let fresh = SystemTime::now();
    // Rust writes `.<name>.tmp`; Go writes `<name>.tmp`. Both end in `.tmp`.
    let names = [
        (".20261217T100000.000000Z-mark-aa.json.tmp", old),
        ("20261217T100000.000000Z-mark-bb.json.tmp", old),
        ("20261217T100000.000000Z-mark-cc.json.tmp", fresh),
    ];
    for (name, when) in names {
        let path = queue.join(name);
        std::fs::write(&path, "{}").expect("tmp");
        std::fs::File::options()
            .write(true)
            .open(&path)
            .and_then(|f| f.set_modified(when))
            .expect("age the file");
    }

    drain_once(&dir, Utc::now());
    assert!(!queue.join(names[0].0).exists(), "old Rust temp is swept");
    assert!(!queue.join(names[1].0).exists(), "old Go temp is swept");
    assert!(
        queue.join(names[2].0).exists(),
        "a fresh temp may belong to a live writer"
    );
}

#[test]
fn a_review_entry_still_in_review_yaml_runs() {
    let sb = Sandbox::new("drain-review-runs");
    let dir = sb.join("cfg");
    std::fs::create_dir_all(&dir).expect("dir");
    tracking(&dir, "features: []\n");
    std::fs::write(
        dir.join("review.yaml"),
        format!("version: 1\nprs:\n  '{WIDGET_101}':\n    author: someone\n"),
    )
    .expect("review");
    let marker = sb.join("marker");
    let now = start_time();
    enqueue(&dir, &entry("", WIDGET_101, now, &marker)).expect("enqueue");

    drain_once(&dir, now);
    assert!(marker.exists(), "a review entry in review.yaml must run");
    assert!(
        !actions(&dir)
            .iter()
            .any(|l| l.contains("\"outcome\":\"stale_snapshot\"")),
        "{:?}",
        actions(&dir)
    );
}

#[test]
fn a_review_entry_gone_from_review_yaml_is_stale_and_unexecuted() {
    let sb = Sandbox::new("drain-review-stale");
    let dir = sb.join("cfg");
    std::fs::create_dir_all(&dir).expect("dir");
    tracking(&dir, "features: []\n");
    std::fs::write(dir.join("review.yaml"), "version: 1\nprs: {}\n").expect("review");
    let marker = sb.join("marker");
    let now = start_time();
    enqueue(&dir, &entry("", WIDGET_101, now, &marker)).expect("enqueue");

    drain_once(&dir, now);
    assert!(
        !marker.exists(),
        "a review entry gone from review.yaml must not run"
    );
    assert_eq!(queued(&dir), 0);
    assert!(
        actions(&dir)
            .iter()
            .any(|l| l.contains("\"outcome\":\"stale_snapshot\"")),
        "{:?}",
        actions(&dir)
    );
}
