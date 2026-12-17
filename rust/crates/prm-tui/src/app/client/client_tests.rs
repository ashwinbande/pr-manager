//! The real reads behind `ServiceFetcher`: `actions.log`, notification
//! history, the daemon screen, config keybindings and gh error text. Each test
//! uses its own temp dir. Nothing here runs `gh` or signals a process.

use super::{Client, gh_error};
use crate::app::ServiceFetcher;
use chrono::{SecondsFormat, TimeDelta, Utc};
use prm_core::Service;
use std::path::PathBuf;

const URL_A: &str = "https://github.com/acme/app/pull/1";
const URL_B: &str = "https://github.com/acme/app/pull/12";
/// A pid no process has: `kill(pid, 0)` fails, so the pidfile is stale.
const DEAD_PID: i32 = 999_999;

fn dir(name: &str) -> PathBuf {
    let d = std::env::temp_dir().join(format!("prm-client-{name}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&d);
    std::fs::create_dir_all(&d).unwrap();
    d
}

fn fetcher(d: &PathBuf) -> ServiceFetcher {
    ServiceFetcher(Service::new(d))
}

/// An RFC3339 timestamp `days` before now, as the Go writer emits it.
fn ago(days: i64) -> String {
    (Utc::now() - TimeDelta::days(days)).to_rfc3339_opts(SecondsFormat::Secs, true)
}

#[test]
fn action_log_reads_jsonl_for_one_pr_only() {
    let d = dir("actionlog");
    let lines = [
        format!(
            r#"{{"ts":"{}","event":"merge","pr_url":"{URL_A}","rendered_command":"gh pr merge 1","exit_code":0,"via":"keybinding","stdout_tail":"ok\n"}}"#,
            ago(1)
        ),
        "{not json".to_string(),
        String::new(),
        format!(
            r#"{{"ts":"{}","event":"merge","pr_url":"{URL_B}","rendered_command":"other PR","exit_code":0,"via":"daemon"}}"#,
            ago(1)
        ),
        format!(
            r#"{{"ts":"not a time","event":"merge","pr_url":"{URL_A}","rendered_command":"bad ts"}}"#
        ),
        format!(
            r#"{{"ts":"{}","event":"notify","pr_url":"{URL_A}","rendered_command":"second","exit_code":1,"via":"daemon"}}"#,
            ago(0)
        ),
        r#"{"ts":"2027-01-"#.to_string(),
    ];
    std::fs::write(d.join("actions.log"), lines.join("\n")).unwrap();

    let entries = fetcher(&d).action_log(URL_A).unwrap();
    let cmds: Vec<&str> = entries
        .iter()
        .map(|e| e.rendered_command.as_str())
        .collect();
    // Exact URL match (URL_A is a prefix of URL_B), oldest first, bad lines skipped.
    assert_eq!(cmds, ["gh pr merge 1", "second"]);
    assert_eq!(entries[0].stdout_tail, "ok\n");
    assert_eq!(entries[1].exit_code, 1);
}

#[test]
fn notification_history_keeps_only_fired_notifications_in_window() {
    let d = dir("notifs");
    let notify = |ts: String, extra: &str| {
        format!(
            r#"{{"ts":"{ts}","event":"merge","pr_url":"{URL_A}","feature":"f1","kind":"notify","rendered_command":"body-{extra}","notify_title":"raw","rendered_notify_title":"title-{extra}","exit_code":0,"via":"daemon","source":"completion"}}"#
        )
    };
    let lines = [
        notify(ago(1), "first"),
        notify(ago(5), "too old"),
        format!(
            r#"{{"ts":"{}","kind":"notify","rendered_command":"failed","exit_code":1,"via":"daemon"}}"#,
            ago(0)
        ),
        format!(
            r#"{{"ts":"{}","kind":"notify","rendered_command":"test fire","exit_code":0,"via":"hooks-test"}}"#,
            ago(0)
        ),
        format!(
            r#"{{"ts":"{}","rendered_command":"a command run","exit_code":0,"via":"daemon"}}"#,
            ago(0)
        ),
        "garbage".to_string(),
        notify(ago(0), "second"),
    ];
    std::fs::write(d.join("actions.log"), lines.join("\n")).unwrap();

    let view = fetcher(&d).notification_history().unwrap();
    assert_eq!(view.history_days, 3);
    let got: Vec<(&str, &str, &str)> = view
        .notifications
        .iter()
        .map(|n| (n.title.as_str(), n.body.as_str(), n.source.as_str()))
        .collect();
    // Newest first: the later line is first.
    assert_eq!(
        got,
        [
            ("title-second", "body-second", "completion"),
            ("title-first", "body-first", "completion"),
        ]
    );
    assert_eq!(view.notifications[0].pr_url, URL_A);
    assert_eq!(view.notifications[0].feature, "f1");
}

#[test]
fn notification_window_and_source_come_from_config() {
    let d = dir("notifwindow");
    let line = format!(
        r#"{{"ts":"{}","kind":"notify","rendered_command":"two days","exit_code":0,"via":"daemon"}}"#,
        ago(2)
    );
    std::fs::write(d.join("actions.log"), &line).unwrap();

    // No config.yaml: the default 3-day window keeps a 2-day-old entry.
    assert_eq!(
        fetcher(&d)
            .notification_history()
            .unwrap()
            .notifications
            .len(),
        1
    );

    std::fs::write(d.join("config.yaml"), "notifications_history_days: 1\n").unwrap();
    let view = fetcher(&d).notification_history().unwrap();
    assert_eq!(view.history_days, 1);
    assert!(view.notifications.is_empty());

    std::fs::write(d.join("config.yaml"), "notifications_history_days: 0\n").unwrap();
    let err = fetcher(&d).notification_history().unwrap_err();
    assert!(err.contains("notifications_history_days"), "{err}");
}

#[test]
fn daemon_status_reports_poll_state_and_stale_pid() {
    let d = dir("daemon-stale");
    std::fs::write(d.join("daemon.pid"), format!("{DEAD_PID}\n")).unwrap();
    std::fs::write(
        d.join("state.yaml"),
        format!(
            "generated_at: {}\npoll_error: gh exploded\nconsecutive_poll_failures: 2\n",
            ago(0)
        ),
    )
    .unwrap();
    std::fs::write(d.join("config.yaml"), "poll_interval_seconds: 120\n").unwrap();

    let st = fetcher(&d).daemon_status().unwrap();
    assert_eq!(st.pid, Some(DEAD_PID));
    assert!(!st.running, "a dead pid is not running");
    assert!(st.pid_error.is_empty());
    assert!(st.last_poll.is_some());
    assert_eq!(st.poll_error, "gh exploded");
    assert_eq!(st.consecutive_failures, 2);
    assert_eq!(st.poll_interval_seconds, 120);
}

#[test]
fn daemon_status_defaults_when_files_are_missing() {
    let d = dir("daemon-empty");
    let st = fetcher(&d).daemon_status().unwrap();
    assert_eq!(st.pid, None);
    assert!(st.pid_error.is_empty());
    assert!(st.last_poll.is_none());
    assert!(st.poll_error.is_empty());
    assert_eq!(st.poll_interval_seconds, 90);
}

#[test]
fn daemon_status_flags_bad_pidfile_and_fails_on_bad_state() {
    let d = dir("daemon-bad");
    std::fs::write(d.join("daemon.pid"), "abc\n").unwrap();
    let st = fetcher(&d).daemon_status().unwrap();
    assert!(st.pid_error.contains("not a PID"), "{}", st.pid_error);

    std::fs::write(d.join("state.yaml"), "generated_at: [\n").unwrap();
    assert!(fetcher(&d).daemon_status().is_err());
}

#[test]
fn poll_daemon_refuses_without_a_live_pid() {
    let d = dir("daemon-poll");
    let err = fetcher(&d).poll_daemon().unwrap_err();
    assert!(err.starts_with("daemon not running: no pidfile"), "{err}");

    std::fs::write(d.join("daemon.pid"), format!("{DEAD_PID}")).unwrap();
    let err = fetcher(&d).poll_daemon().unwrap_err();
    assert!(err.contains("not alive"), "{err}");
}

#[test]
fn keybindings_normalise_and_reject_bad_keys() {
    let d = dir("keybindings");
    // No config.yaml is not an error.
    assert!(fetcher(&d).keybindings().unwrap().is_empty());

    std::fs::write(
        d.join("config.yaml"),
        "keybindings:\n  w: echo w\n  F5: echo f5\n  ctrl+X: echo x\n",
    )
    .unwrap();
    let mut got = fetcher(&d).keybindings().unwrap();
    got.sort();
    assert_eq!(
        got,
        [
            ("ctrl+x".to_string(), "echo x".to_string()),
            ("f5".to_string(), "echo f5".to_string()),
            ("w".to_string(), "echo w".to_string()),
        ]
    );

    let cases = [
        ("j: echo", "reserved"),
        ("tab: echo", "invalid keybinding"),
        ("y: echo\n  Y: echo", ""),
        ("F5: a\n  f5: b", "collides"),
        ("ctrl+s: a", "reserved"),
    ];
    for (body, want) in cases {
        std::fs::write(d.join("config.yaml"), format!("keybindings:\n  {body}\n")).unwrap();
        let res = fetcher(&d).keybindings();
        if want.is_empty() {
            // Upper and lower case single keys are distinct keys.
            assert!(res.is_ok(), "{body}: {res:?}");
        } else {
            let err = res.unwrap_err();
            assert!(err.contains(want), "{body}: {err}");
        }
    }
}

#[test]
fn keybinding_runs_a_real_command_in_the_config_dir() {
    let d = dir("keybinding-run");
    let out = fetcher(&d)
        .run_keybinding(None, None, "printf '%s' ok > kb.txt")
        .unwrap();
    assert_eq!(out.exit_code, 0, "{out:?}");
    assert_eq!(std::fs::read_to_string(d.join("kb.txt")).unwrap(), "ok");
    let log = std::fs::read_to_string(d.join("actions.log")).unwrap();
    assert!(log.contains(r#""via":"keybinding""#), "{log}");
}

#[test]
fn gh_error_shows_gh_message_not_the_command_line() {
    let raw = "gh pr comment 7 --repo acme/app --body-file /tmp/pr-manager-body-9.txt: exit status 1: GraphQL: Could not resolve to a node";
    assert_eq!(gh_error(raw), "GraphQL: Could not resolve to a node");

    let bare = "gh pr review 7 --repo acme/app --approve: exit status 4";
    assert_eq!(gh_error(bare), "gh failed (exit status 4)");

    assert_eq!(gh_error("comment body required"), "comment body required");
}

#[test]
fn notification_history_for_the_tui_keeps_only_the_newest_500_fired() {
    let d = dir("notifcap");
    // 600 fired records, oldest first, then records that do not count as fired.
    let mut lines: Vec<String> = (0..600)
        .map(|i| {
            let ts = (Utc::now() - TimeDelta::seconds(600 - i)).to_rfc3339_opts(SecondsFormat::Secs, true);
            format!(
                r#"{{"ts":"{ts}","kind":"notify","rendered_command":"body-{i}","rendered_notify_title":"title-{i}","exit_code":0,"via":"daemon"}}"#
            )
        })
        .collect();
    lines.push(format!(
        r#"{{"ts":"{}","kind":"notify","rendered_command":"failed","exit_code":1,"via":"daemon"}}"#,
        ago(0)
    ));
    std::fs::write(d.join("actions.log"), lines.join("\n")).unwrap();

    let view = fetcher(&d).notification_history().unwrap();
    let titles: Vec<&str> = view
        .notifications
        .iter()
        .map(|n| n.title.as_str())
        .collect();
    assert_eq!(titles.len(), 500);
    assert_eq!(titles[0], "title-599", "newest first");
    assert_eq!(titles[499], "title-100", "the oldest 100 are dropped");
}
