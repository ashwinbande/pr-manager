//! `on_merged: remove` through the whole cycle: the removal waits while the
//! merged PR's hook fails, then goes ahead on a later poll. Mirrors Go
//! `daemon_onmerged_test.go` (`TestRunCycleDefersRemovalOnHookFailure`,
//! `TestRunCycleRemovesAfterHooksAndRenumbers`). Synthetic dirs and fake `gh` only.

mod common;

use chrono::TimeDelta;
use common::*;
use prm_daemon::{Deps, poll_once};

const STEP: i64 = 3600;
const MERGED: &str = "https://github.com/acme/gadgets/pull/8";

/// Poll 0 sees the PR open, polls 1 and 2 see it merged.
fn replies() -> Vec<Poll> {
    let g = "acme/gadgets";
    let open = |state: &str| pr(g, 8, state, "REVIEW_REQUIRED", false, false, &[], &[], None);
    vec![
        vec![(g, vec![open("OPEN")])],
        vec![(g, vec![open("MERGED")])],
        vec![(g, vec![open("MERGED")])],
    ]
}

/// One PR in a feature with `on_merged: remove`, and a `pr_merged` hook that exits with `hook`.
fn write_dir(dir: &std::path::Path, hook: &str) {
    std::fs::create_dir_all(dir).expect("config dir");
    std::fs::write(
        dir.join("config.yaml"),
        format!(
            "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: acme/gadgets\nhooks:\n  pr_merged:\n    - command: \"{hook}\"\n"
        ),
    )
    .expect("config");
    std::fs::write(
        dir.join("tracking.yaml"),
        format!(
            "tracking_version: 1\nfeatures:\n  - name: beta\n    on_merged: remove\n    prs:\n      - url: {MERGED}\n        stack: 1\n"
        ),
    )
    .expect("tracking");
}

fn run_poll(
    sb: &Sandbox,
    cfg: &std::path::Path,
    i: i64,
    replies_dir: &std::path::Path,
    rec: &Recorder,
) -> prm_daemon::Cycle {
    let bin = install_gh(&sb.root);
    let deps = Deps {
        gh: gh(
            &bin,
            replies_dir,
            &sb.join("gh-state"),
            &sb.join("gh.log"),
            "",
        ),
        notify: Box::new(rec.clone()),
    };
    let now = start_time() + TimeDelta::seconds(i * STEP);
    poll_once(cfg, now, deps).expect("poll")
}

fn tracked(cfg: &std::path::Path) -> bool {
    std::fs::read_to_string(cfg.join("tracking.yaml"))
        .expect("tracking")
        .contains(MERGED)
}

#[test]
fn removal_waits_for_a_failing_merged_hook_then_goes_ahead() {
    let sb = Sandbox::new("on-merged-defer");
    let cfg = sb.join("cfg");
    write_dir(&cfg, "exit 3");
    let replies_dir = write_replies(&sb.join("replies"), &replies());
    let rec = Recorder::default();

    let first = run_poll(&sb, &cfg, 0, &replies_dir, &rec);
    assert!(first.removed.is_empty());
    assert!(tracked(&cfg), "the open PR stays tracked");

    let merged = run_poll(&sb, &cfg, 1, &replies_dir, &rec);
    assert!(
        merged
            .outcome
            .events
            .iter()
            .any(|f| f.event.event == "pr_merged"),
        "the merge fires pr_merged"
    );
    assert!(
        merged.removed.is_empty(),
        "the failing hook defers the removal"
    );
    assert!(tracked(&cfg), "still tracked while the hook fails");
    let log = std::fs::read_to_string(cfg.join("daemon.log")).unwrap_or_default();
    assert!(
        log.contains(&format!(
            "merged-remove deferred for {MERGED} (feature \"beta\"): its hooks were skipped or failed this poll; will retry next poll"
        )),
        "{log}"
    );

    // The event is spent, so the hook does not run again. The removal is retried and succeeds.
    let retry = run_poll(&sb, &cfg, 2, &replies_dir, &rec);
    assert_eq!(retry.removed, vec![MERGED.to_string()]);
    assert!(!tracked(&cfg), "removed on the next poll");
}

#[test]
fn a_passing_merged_hook_removes_in_the_same_poll() {
    let sb = Sandbox::new("on-merged-remove");
    let cfg = sb.join("cfg");
    write_dir(&cfg, "true");
    let replies_dir = write_replies(&sb.join("replies"), &replies());
    let rec = Recorder::default();

    run_poll(&sb, &cfg, 0, &replies_dir, &rec);
    let merged = run_poll(&sb, &cfg, 1, &replies_dir, &rec);
    assert_eq!(merged.removed, vec![MERGED.to_string()]);
    assert!(!tracked(&cfg));
    let log = std::fs::read_to_string(cfg.join("daemon.log")).unwrap_or_default();
    assert!(
        log.contains(&format!("merged-remove removed {MERGED} from tracking")),
        "{log}"
    );
}
