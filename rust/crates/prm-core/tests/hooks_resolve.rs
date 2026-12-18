//! Hook resolution (global, feature, PR merge order and feature-mode dedup),
//! the custom-action cascade, and the action queue file format. Inputs are
//! synthetic config and tracking YAML in temp dirs.

use prm_core::engine::Context;
use prm_core::hooks::{
    Body, QueuedAction, effective_actions, enqueue, list_queued, queue_dir, resolve_pr_event,
};
use serde_norway::Value;
use std::collections::HashSet;
use std::path::{Path, PathBuf};

fn yaml(s: &str) -> Value {
    serde_norway::from_str(s).unwrap()
}

fn tmp_dir(tag: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("hooks-resolve-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

fn commands(runs: &[prm_core::hooks::ResolvedRun]) -> Vec<(&'static str, String)> {
    runs.iter()
        .map(|r| match &r.body {
            Body::Command(c) => (r.scope, c.clone()),
            Body::Notify { body, .. } => (r.scope, format!("notify:{body}")),
        })
        .collect()
}

#[test]
fn global_then_feature_then_pr_in_order_with_timeouts() {
    let config = yaml(
        r#"
hook_defaults:
  timeout_seconds: 12
hooks:
  ci_failed:
    - command: "echo global"
vars:
  g: gv
"#,
    );
    let feature = yaml(
        r#"
name: feat
hooks:
  ci_failed:
    - command: "echo feature"
      timeout_seconds: 3
"#,
    );
    let pr = yaml(
        r#"
url: https://example.invalid/o/r/pull/1
hooks:
  ci_failed:
    - notify:
        title: T
        body: "b {{title}}"
"#,
    );
    let ctx = Context {
        event: "ci_failed".into(),
        ..Context::default()
    };
    let mut fired = HashSet::new();
    let (runs, skips) = resolve_pr_event(
        &config,
        "feat",
        &feature,
        &pr,
        "ci_failed",
        (&ctx, &ctx),
        &mut fired,
    );
    assert!(skips.is_empty(), "{skips:?}");
    assert_eq!(
        commands(&runs),
        vec![
            ("global", "echo global".into()),
            ("feature", "echo feature".into()),
            ("pr", "notify:b {{title}}".into())
        ]
    );
    assert_eq!(
        runs[0].timeout_seconds, 12,
        "hook_defaults applies when the hook sets none"
    );
    assert_eq!(runs[1].timeout_seconds, 3, "the hook's own timeout wins");
    assert_eq!(runs[0].vars.get("g").and_then(|v| v.as_str()), Some("gv"));
}

#[test]
fn feature_mode_hook_fires_once_per_feature_and_event() {
    let config = yaml("{}");
    let feature = yaml(
        r#"
hooks:
  ci_failed:
    - command: "echo once"
      mode: feature
    - command: "echo per pr"
"#,
    );
    let ctx = Context::default();
    let mut fired = HashSet::new();
    let (first, _) = resolve_pr_event(
        &config,
        "f",
        &feature,
        &yaml("{}"),
        "ci_failed",
        (&ctx, &ctx),
        &mut fired,
    );
    let (second, _) = resolve_pr_event(
        &config,
        "f",
        &feature,
        &yaml("{}"),
        "ci_failed",
        (&ctx, &ctx),
        &mut fired,
    );
    assert_eq!(commands(&first).len(), 2);
    assert_eq!(
        commands(&second),
        vec![("feature", "echo per pr".into())],
        "feature-mode must not repeat"
    );
}

#[test]
fn invalid_entries_are_skipped_with_a_reason() {
    let config = yaml(
        r#"
hooks:
  ci_failed:
    - command: "x"
      mode: per_pr
    - command: ""
"#,
    );
    let ctx = Context::default();
    let mut fired = HashSet::new();
    let (runs, skips) = resolve_pr_event(
        &config,
        "f",
        &yaml("{}"),
        &yaml("{}"),
        "ci_failed",
        (&ctx, &ctx),
        &mut fired,
    );
    assert!(runs.is_empty());
    assert_eq!(skips.len(), 2, "{skips:?}");
}

#[test]
fn action_cascade_later_level_replaces_by_name() {
    let global = yaml(
        r#"
actions:
  - name: open
    on: pr
    command: "echo global"
  - name: only-global
    on: pr
    command: "echo g"
"#,
    );
    let feature = yaml(
        r#"
actions:
  - name: open
    on: pr
    confirm: true
    command: "echo feature"
"#,
    );
    let pr = yaml(
        r#"
actions:
  - name: other-row
    on: feature
    command: "echo f"
"#,
    );
    let list = effective_actions(&global, &feature, Some(&pr), "pr");
    let names: Vec<(&str, &str)> = list.iter().map(|a| (a.name.as_str(), a.level)).collect();
    assert_eq!(names, vec![("only-global", "global"), ("open", "feature")]);
    assert!(list[1].confirm, "the feature-level action wins");
    assert_eq!(list[1].body, Body::Command("echo feature".into()));
}

#[test]
fn action_with_both_or_neither_body_is_not_runnable() {
    let global = yaml(
        r#"
actions:
  - name: both
    on: pr
    command: "x"
    notify: {body: "y"}
  - name: neither
    on: pr
"#,
    );
    assert!(effective_actions(&global, &yaml("{}"), None, "pr").is_empty());
}

#[test]
fn queue_round_trip_writes_0600_files_in_a_0700_dir() {
    use std::os::unix::fs::PermissionsExt;
    let dir = tmp_dir("queue");
    let entry = QueuedAction {
        schema_version: 1,
        kind_of_entry: "run".into(),
        action: "open-it".into(),
        level: "pr".into(),
        on: "pr".into(),
        enqueued_at: "2026-12-17T10:00:00.123456789Z".into(),
        kind: "command".into(),
        command: "echo {{title}}".into(),
        rendered_command: "echo 'T'".into(),
        timeout_seconds: 30,
        pr_url: "https://example.invalid/o/r/pull/1".into(),
        ..QueuedAction::default()
    };
    let path = enqueue(&dir, &entry).unwrap();
    assert_eq!(
        std::fs::metadata(&path).unwrap().permissions().mode() & 0o777,
        0o600
    );
    assert_eq!(
        std::fs::metadata(queue_dir(&dir))
            .unwrap()
            .permissions()
            .mode()
            & 0o777,
        0o700
    );
    let name = path.file_name().unwrap().to_string_lossy().into_owned();
    assert!(
        name.starts_with("20261217T100000.123456Z-open-it-"),
        "{name}"
    );

    let (good, bad) = list_queued(&dir);
    assert!(bad.is_empty());
    assert_eq!(good.len(), 1);
    assert_eq!(good[0].entry.rendered_command, "echo 'T'");
    assert_eq!(good[0].entry.schema_version, 1);
}
