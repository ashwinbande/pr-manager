// Tests assert on the serialized JSON (the Go contract) plus the serde-skipped fields.
use chrono::{DateTime, Utc};
use serde_json::{Value, json};
use std::path::PathBuf;
use std::sync::atomic::{AtomicUsize, Ordering};

struct Dir(PathBuf);
impl Drop for Dir {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

fn dir(files: &[(&str, &str)]) -> Dir {
    static N: AtomicUsize = AtomicUsize::new(0);
    let n = N.fetch_add(1, Ordering::Relaxed);
    let p = std::env::temp_dir().join(format!("prm-core-test-{}-{n}", std::process::id()));
    std::fs::create_dir_all(&p).unwrap();
    for (name, body) in files {
        std::fs::write(p.join(name), body).unwrap();
    }
    Dir(p)
}

fn load(d: &Dir) -> prm_core::ListView {
    prm_core::load(
        &d.0,
        "2026-06-01T12:00:00Z".parse::<DateTime<Utc>>().unwrap(),
    )
    .unwrap()
}

fn json_of(files: &[(&str, &str)]) -> Value {
    serde_json::to_value(load(&dir(files))).unwrap()
}

fn url(n: usize) -> String {
    format!("https://github.com/acme/api/pull/{n}")
}

fn tracking(prs: &[&str]) -> String {
    let mut s = String::from("features:\n  - name: demo\n    prs:\n");
    for (i, extra) in prs.iter().enumerate() {
        s += &format!("      - url: {}\n", url(i + 1));
        for line in extra.lines() {
            s += &format!("        {line}\n");
        }
    }
    s
}

fn state(snaps: &[&str]) -> String {
    let mut s = String::from("state_version: 1\ngenerated_at: 2026-06-01T11:59:00Z\nprs:\n");
    for (i, snap) in snaps.iter().enumerate() {
        s += &format!("  {}:\n    snapshot:\n", url(i + 1));
        for line in snap.lines() {
            s += &format!("      {line}\n");
        }
    }
    s
}

fn view(t: &str, s: &str) -> Value {
    json_of(&[("tracking.yaml", t), ("state.yaml", s)])
}

fn status(track: &str, snap: &str) -> String {
    let v = view(&tracking(&[track]), &state(&[snap]));
    v["features"][0]["repos"][0]["prs"][0]["status"]
        .as_str()
        .unwrap()
        .to_string()
}

macro_rules! status_row {
    ($name:ident, $track:expr, $snap:expr) => {
        #[test]
        fn $name() {
            assert_eq!(status($track, $snap), stringify!($name));
        }
    };
}

status_row!(merged, "", "state: MERGED\nisDraft: true");
status_row!(closed, "", "state: CLOSED\nmergeable: CONFLICTING");
status_row!(
    draft,
    "",
    "state: OPEN\nisDraft: true\nmergeable: CONFLICTING"
);
status_row!(
    conflict,
    "",
    "state: OPEN\nmergeable: CONFLICTING\nchecks: [{kind: CheckRun, status: COMPLETED, conclusion: FAILURE}]"
);
status_row!(
    ci_failed,
    "",
    "state: OPEN\nreviewDecision: CHANGES_REQUESTED\nchecks: [{kind: StatusContext, state: ERROR}]"
);
status_row!(
    changes_requested,
    "",
    "state: OPEN\nreviewDecision: CHANGES_REQUESTED\nchecks: [{state: SUCCESS}]"
);
status_row!(
    ci_pending,
    "",
    "state: OPEN\nreviewDecision: APPROVED\nchecks: []"
);
status_row!(
    ready_to_merge,
    "",
    "state: OPEN\nreviewDecision: APPROVED\nchecks: [{kind: CheckRun, status: COMPLETED, conclusion: SUCCESS}]"
);
status_row!(
    approved,
    "",
    "state: OPEN\nreviewDecision: APPROVED\nunresolvedThreadCount: 2\nchecks: [{kind: StatusContext, state: SUCCESS}]"
);
status_row!(
    awaiting_review,
    "",
    "state: OPEN\nchecks: [{state: SUCCESS}]\nreviewRequests: [{kind: User, login: alice}]"
);
status_row!(
    pending_team_ask,
    "self_reviewed_at: 2026-05-01T00:00:00Z",
    "state: OPEN\nchecks: [{state: SUCCESS}]"
);
status_row!(self_review, "", "state: OPEN\nchecks: [{state: SUCCESS}]");

#[test]
fn team_asked_is_awaiting_review() {
    let t = "self_reviewed_at: 2026-05-01T00:00:00Z\nteam_asked_at: 2026-05-02T00:00:00Z";
    assert_eq!(
        status(t, "state: OPEN\nchecks: [{state: SUCCESS}]"),
        "awaiting_review"
    );
}

#[test]
fn require_ci_false_makes_no_checks_green() {
    let v = json_of(&[
        (
            "config.yaml",
            "repos:\n  - name: acme/api\n    require_ci: false\n",
        ),
        ("tracking.yaml", &tracking(&[""])),
        (
            "state.yaml",
            &state(&["state: OPEN\nreviewDecision: APPROVED"]),
        ),
    ]);
    let pr = &v["features"][0]["repos"][0]["prs"][0];
    assert_eq!(pr["status"], "ready_to_merge");
    assert_eq!(pr["ci_category"], "none");
}

fn changes_requested_flag(snap: &str, persisted: &str) -> bool {
    let s = state(&[snap]) + persisted;
    let d = dir(&[("tracking.yaml", &tracking(&[""])), ("state.yaml", &s)]);
    load(&d).features[0].repos[0].prs[0].changes_requested
}

#[test]
fn rerequest_of_whole_cr_set_bypasses() {
    let base = "state: OPEN\nreviewDecision: CHANGES_REQUESTED\nlatestReviews: [{authorLogin: Alice, state: CHANGES_REQUESTED}]\n";
    assert!(changes_requested_flag(base, ""));
    let re = format!("{base}reviewRequests: [{{kind: User, login: alice}}]");
    assert!(!changes_requested_flag(&re, ""));
    // bob is persisted and not re-requested
    assert!(changes_requested_flag(&re, "    cr_reviewers: [bob]\n"));
}

#[test]
fn approval_drops_persisted_reviewer() {
    let snap = "state: OPEN\nreviewDecision: CHANGES_REQUESTED\nlatestReviews: [{authorLogin: bob, state: APPROVED}]\nreviewRequests: [{kind: User, login: alice}]";
    assert!(!changes_requested_flag(
        snap,
        "    cr_reviewers: [alice, bob]\n"
    ));
}

#[test]
fn latest_review_per_author_wins() {
    let snap = "state: OPEN\nreviewDecision: CHANGES_REQUESTED\nreviewRequests: [{kind: User, login: alice}]\nlatestReviews:\n  - {authorLogin: bob, state: CHANGES_REQUESTED, submittedAt: 2026-05-01T00:00:00Z}\n  - {authorLogin: bob, state: APPROVED, submittedAt: 2026-05-02T00:00:00Z}\n  - {authorLogin: bob, state: CHANGES_REQUESTED, submittedAt: 0001-01-01T00:00:00Z}";
    assert!(!changes_requested_flag(snap, "    cr_reviewers: [alice]\n"));
}

#[test]
fn tracked_without_snapshot_is_unknown() {
    let s = format!(
        "prs:\n  {}:\n    waiting_since: 2026-05-03T04:05:06.5+05:30\n",
        url(1)
    );
    let v = view(&tracking(&["", ""]), &s);
    let f = &v["features"][0];
    let pr = &f["repos"][0]["prs"][0];
    assert_eq!(pr["status"], "unknown");
    assert_eq!(pr["ci_category"], "unknown");
    assert_eq!(pr["snapshot_present"], false);
    assert_eq!(pr["waiting_since"], "2026-05-03T04:05:06.5+05:30");
    assert_eq!(f["unknown_count"], 2);
    assert_eq!(f["open_count"], 0);
    assert_eq!(f["done"], false);
    assert_eq!(f["status_counts"].as_object().unwrap().len(), 13);
}

#[test]
fn unquoted_numeric_title_is_a_string() {
    let v = view(&tracking(&[""]), &state(&["state: OPEN\ntitle: 123"]));
    assert_eq!(v["features"][0]["repos"][0]["prs"][0]["title"], "123");
}

#[test]
fn undecodable_snapshot_is_unknown_only_for_that_pr() {
    let v = view(
        &tracking(&["", ""]),
        &state(&["state: OPEN\nchecks: nope", "state: MERGED"]),
    );
    let prs = &v["features"][0]["repos"][0]["prs"];
    assert_eq!(prs[0]["status"], "unknown");
    assert_eq!(prs[1]["status"], "merged");
}

fn stacked(first: &str, pos: (i64, i64)) -> Value {
    let (a, b) = (format!("stack: {}", pos.0), format!("stack: {}", pos.1));
    let v = view(&tracking(&[&a, &b]), &state(&[first, "state: OPEN"]));
    let prs = v["features"][0]["repos"][0]["prs"].as_array().unwrap();
    prs.iter().find(|p| p["number"] == 2).unwrap().clone()
}

#[test]
fn position_2_blocked_by_open_position_1() {
    let p = stacked("state: OPEN", (1, 2));
    assert_eq!(p["stack_blocked"], true);
    assert_eq!(p["blocked_by"], 1);
    assert_eq!(p["blocking_prs"], json!([1]));
    assert_eq!(p["stack_total"], 2);
}

#[test]
fn not_blocked_when_position_1_merged() {
    let p = stacked("state: MERGED", (1, 2));
    assert_eq!(p["stack_blocked"], false);
    assert!(p.get("blocked_by").is_none());
    assert!(p.get("blocking_prs").is_none());
}

#[test]
fn stack_0_never_blocked_and_never_blocks() {
    assert_eq!(stacked("state: OPEN", (1, 0))["stack_blocked"], false);
    assert_eq!(stacked("state: OPEN", (0, 2))["stack_blocked"], false);
}

#[test]
fn missing_state_loads_stale() {
    let v = json_of(&[("tracking.yaml", &tracking(&[""]))]);
    assert_eq!(
        v["freshness"],
        json!({"generated_at": null, "poll_error": "", "stale": true, "poll_interval_seconds": 90})
    );
    assert_eq!(v["features"][0]["repos"][0]["prs"][0]["status"], "unknown");
}

#[test]
fn empty_and_absent_files_load() {
    let v = json_of(&[
        ("tracking.yaml", ""),
        ("state.yaml", ""),
        ("config.yaml", "# nothing\n"),
    ]);
    assert_eq!(v["features"], json!([]));
    assert_eq!(json_of(&[])["features"], json!([]));
}

#[test]
fn empty_state_shows_tracked_prs_as_unknown() {
    let v = view(&tracking(&[""]), "");
    assert_eq!(v["features"][0]["repos"][0]["prs"][0]["status"], "unknown");
    assert_eq!(v["freshness"]["stale"], true);
}

#[test]
fn malformed_yaml_and_newer_versions_are_errors() {
    for (f, body) in [
        ("tracking.yaml", "features: [\n"),
        ("state.yaml", "state_version: 2\n"),
        ("config.yaml", "config_version: 9\n"),
    ] {
        let d = dir(&[(f, body)]);
        let e = prm_core::load(&d.0, Utc::now()).unwrap_err();
        assert!(e.to_string().contains(f), "{e}");
    }
}

#[test]
fn freshness_rule() {
    let fresh = |cfg: &str, st: &str| {
        json_of(&[("config.yaml", cfg), ("state.yaml", st)])["freshness"].clone()
    };
    let at = "generated_at: 2026-06-01T17:25:30.75+05:30\n"; // 11:55:30 UTC, 270s old
    let f = fresh("", at);
    assert_eq!(f["generated_at"], "2026-06-01T11:55:30Z");
    assert_eq!(f["stale"], false);
    assert_eq!(fresh("poll_interval_seconds: 89", at)["stale"], true);
    assert_eq!(fresh("", &format!("{at}poll_error: boom\n"))["stale"], true);
    assert_eq!(
        fresh("poll_interval_seconds: 1", at)["poll_interval_seconds"],
        15
    );
    assert_eq!(
        fresh("poll_interval_seconds: 99999", at)["poll_interval_seconds"],
        3600
    );
}

#[test]
fn snapshot_without_created_at_or_author_loads() {
    let v = view(
        &tracking(&["", "", ""]),
        &state(&[
            "state: OPEN\ntitle: Old one\nmergeable: null",
            "state: OPEN\ncreatedAt: 2026-05-01T10:00:00.9+01:00",
            "state: OPEN\ncreatedAt: 0001-01-01T00:00:00Z",
        ]),
    );
    let prs = &v["features"][0]["repos"][0]["prs"];
    assert_eq!(prs[0]["title"], "Old one");
    assert!(prs[0].get("created_at").is_none());
    assert_eq!(prs[1]["created_at"], "2026-05-01T09:00:00Z");
    assert!(prs[2].get("created_at").is_none());
}

fn timeout(cfg: &str, feature: &str, pr: &str) -> i64 {
    let t = format!(
        "features:\n  - name: demo\n{feature}    prs:\n      - url: {}\n{pr}",
        url(1)
    );
    let d = dir(&[("config.yaml", cfg), ("tracking.yaml", &t)]);
    load(&d).features[0].repos[0].prs[0].reminder_timeout_hours
}

#[test]
fn reminder_timeout_precedence() {
    let cfg = "reminder: {timeout_hours: 12}";
    let feat = "    reminder: {timeout_hours: 6}\n";
    let pr = "        reminder: {timeout_hours: 3}\n";
    assert_eq!(timeout(cfg, feat, pr), 3);
    assert_eq!(timeout(cfg, feat, ""), 6);
    assert_eq!(timeout(cfg, "", ""), 12);
    assert_eq!(timeout("", "", ""), 48);
    assert_eq!(
        timeout(cfg, feat, "        reminder: {repeat_hours: 3}\n"),
        6
    );
}

#[test]
fn skipped_fields() {
    let d = dir(&[
        ("tracking.yaml", &tracking(&["", ""])),
        (
            "state.yaml",
            &state(&["state: OPEN\nisDraft: true", "state: MERGED"]),
        ),
    ]);
    let l = load(&d);
    let prs = &l.features[0].repos[0].prs;
    assert!(prs[0].is_open && prs[0].is_draft);
    assert!(!prs[1].is_open && !prs[1].is_draft);
    let v = serde_json::to_value(&l).unwrap();
    for k in [
        "changes_requested",
        "is_draft",
        "is_open",
        "reminder_timeout_hours",
    ] {
        assert!(v["features"][0]["repos"][0]["prs"][0].get(k).is_none());
    }
}

#[test]
fn ordering_archiving_decoration_and_empty_features() {
    let t = r#"features:
  - name: gone
    archived: true
    prs:
      - url: https://github.com/acme/first-seen/pull/1
  - name: empty
    icon: "  x "
    color: blue
  - name: live
    prs:
      - url: not-a-url
      - url: https://github.com/acme/web/pull/9
      - url: https://github.com/acme/api/pull/5
        stack: 2
        snoozed_until: 2026-06-02T00:00:00Z
      - url: https://github.com/acme/api/pull/4
        stack: 1
      - url: https://github.com/acme/first-seen/pull/2
"#;
    let v = json_of(&[
        ("tracking.yaml", t),
        ("config.yaml", "repos:\n  - name: acme/api\n"),
    ]);
    let f = v["features"].as_array().unwrap();
    assert_eq!(f.len(), 2);
    assert_eq!(f[0]["name"], "empty");
    assert_eq!(f[0]["icon"], "x");
    assert_eq!(f[0]["color"], "blue");
    assert_eq!(f[0]["repos"], json!([]));
    assert!(f[0].get("worst_status").is_none());
    let repos: Vec<_> = f[1]["repos"]
        .as_array()
        .unwrap()
        .iter()
        .map(|r| r["repo"].clone())
        .collect();
    assert_eq!(repos, ["acme/api", "acme/first-seen", "acme/web", ""]);
    let api = &f[1]["repos"][0]["prs"];
    assert_eq!(api[0]["number"], 4);
    assert_eq!(api[1]["snoozed"], true);
    assert_eq!(api[1]["snoozed_until"], "2026-06-02T00:00:00Z");
}

#[test]
fn reviewers_and_rollup() {
    let v = view(
        &tracking(&["", "", ""]),
        &state(&[
            "state: OPEN\nreviewRequests: [{kind: Team, slug: core}, {kind: User, login: alice}]\nlatestReviews: [{authorLogin: alice, state: COMMENTED}, {authorLogin: bob, state: COMMENTED}]\nchecks: [{state: PENDING}]",
            "state: OPEN\nisDraft: true",
            "state: CLOSED",
        ]),
    );
    let r = &v["features"][0]["repos"][0];
    assert_eq!(r["prs"][0]["reviewers"], json!(["core", "alice", "bob"]));
    assert_eq!(r["worst_status"], "draft");
    assert_eq!(r["pr_count"], 3);
    assert_eq!(r["open_count"], 2);
    assert_eq!(r["closed_count"], 1);
}

#[test]
fn review_visible_pr_is_left_out_of_tabs_snoozed_one_is_not() {
    let review = "version: 1\nprs:\n  https://github.com/acme/api/pull/1:\n    author: bob\n  https://github.com/acme/api/pull/2:\n    author: bob\n    snoozed_until: 2026-07-01T00:00:00Z\n";
    let d = dir(&[
        ("tracking.yaml", &tracking(&["", ""])),
        ("review.yaml", review),
    ]);
    // The TUI opt-in hides PR 1; the default (CLI) load keeps it.
    let now: DateTime<Utc> = "2026-06-01T12:00:00Z".parse().unwrap();
    let tui = prm_core::load_for_tui(&d.0, now).unwrap();
    let prs = &tui.features[0].repos[0].prs;
    let urls: Vec<&str> = prs.iter().map(|p| p.url.as_str()).collect();
    assert_eq!(
        urls,
        vec![url(2)],
        "PR 1 is in Review, PR 2 is snoozed there"
    );

    let cli = load(&d).features[0].repos[0].prs.len();
    assert_eq!(cli, 2, "the default load keeps the review PR");

    // A broken review.yaml must not fail the load.
    let d = dir(&[
        ("tracking.yaml", &tracking(&[""])),
        ("review.yaml", "prs: [\n"),
    ]);
    assert_eq!(
        prm_core::load_for_tui(&d.0, now).unwrap().features[0].repos[0]
            .prs
            .len(),
        1
    );
}

#[test]
fn zero_checks_on_a_require_ci_repo_becomes_no_ci_after_the_grace_period() {
    let row = |times: &str| {
        let snap = format!("state: OPEN\nreviewDecision: APPROVED\n{times}");
        let v = view(&tracking(&[""]), &state(&[&snap]));
        let pr = &v["features"][0]["repos"][0]["prs"][0];
        (pr["status"].clone(), pr["ci_category"].clone())
    };
    assert_eq!(
        row("createdAt: 2020-01-01T00:00:00Z"),
        ("ready_to_merge".into(), "no_ci".into())
    );
    // A recent head commit restarts the grace period, even on an old PR.
    assert_eq!(
        row("createdAt: 2020-01-01T00:00:00Z\nheadCommittedAt: 2999-01-01T00:00:00Z"),
        ("ci_pending".into(), "ci_pending".into())
    );
}

#[test]
fn ready_to_merge_fires_when_the_grace_period_ends() {
    use prm_core::engine::{EventValue, Input, detect};
    let snap = prm_core::PullRequest {
        state: "OPEN".into(),
        review_decision: "APPROVED".into(),
        head_ref_oid: "abc".into(),
        ..Default::default()
    };
    // No time at all reads as ci_pending; a creation time long past reads as no_ci.
    let mut current = snap.clone();
    current.created_at = Some(prm_core::Time("2020-01-01T00:00:00Z".parse().unwrap()));
    let mut input = Input {
        previous: Some(current.clone()),
        current,
        require_ci: true,
        ..Default::default()
    };
    let stored = EventValue {
        observed: "ci_pending".into(),
        ..Default::default()
    };
    input.event_values.insert("status_changed".into(), stored);
    let out = detect(&input, chrono::Utc::now());
    let fired = format!("{:?}", out.events);
    assert!(fired.contains("ready_to_merge"), "{fired}");
}
