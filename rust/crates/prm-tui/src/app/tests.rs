use super::md::strip_escapes;
use super::style::{MARQUEE_STEP, marquee_cell, marquee_offset};
use super::*;
use chrono::{DateTime, TimeDelta, Utc};
use prm_core::{
    CommentsView, DiffResult, Inbox, Pr, PrEntry, Row, RowKind, Time, TimelineItem, TimelineReply,
};
use ratatui::{
    Terminal,
    backend::TestBackend,
    crossterm::event::{KeyCode, KeyModifiers, MouseButton, MouseEvent, MouseEventKind},
};
use std::path::PathBuf;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

fn now() -> DateTime<Utc> {
    DateTime::from_timestamp(1_800_000_000, 0).unwrap()
}

fn pr(number: i64, title: &str) -> Pr {
    Pr {
        number,
        url: format!("u{number}"),
        title: title.into(),
        repo: "acme/api".into(),
        status: "ci_failed".into(),
        created_at: Some(Time((now() - TimeDelta::days(6)).fixed_offset())),
        ..Default::default()
    }
}

fn row(title: &str, kind: RowKind, prs: Vec<Pr>) -> Row {
    Row {
        title: title.into(),
        prs,
        feature: "alpha".into(),
        repo: None,
        color: Some("blue".into()),
        icon: "🚀".into(),
        kind,
    }
}

fn single(n: i64, title: &str) -> Row {
    row(title, RowKind::Pr, vec![pr(n, title)])
}

fn app(inbox: Inbox) -> App {
    let mut a = App::new(PathBuf::from("/nonexistent"));
    a.set(inbox, None);
    a
}

fn sample() -> Inbox {
    let mut reply = single(142, "Add rate limiting");
    reply.prs[0].unresolved_count = 3;
    Inbox {
        reply: vec![reply],
        ping: vec![row(
            "Billing · api",
            RowKind::Stack,
            vec![pr(11, "Invoice model"), pr(12, "Invoice export")],
        )],
        ship: vec![single(20, "Onboarding copy")],
        waiting: vec![single(30, "Cache warmup")],
    }
}

fn screen(a: &mut App, w: u16, h: u16) -> String {
    let mut t = Terminal::new(TestBackend::new(w, h)).unwrap();
    t.draw(|f| a.draw(f, now())).unwrap();
    let buf = t.backend().buffer();
    buf.content
        .chunks((w as usize).max(1))
        .map(|line| line.iter().map(|c| c.symbol()).collect::<String>() + "\n")
        .collect()
}

#[test]
fn home_keeps_a_long_pr_title_whole_on_a_wide_screen() {
    let title = "word ".repeat(27) + "words";
    assert_eq!(title.len(), 140);
    let inbox = Inbox {
        reply: vec![single(1, &title)],
        ..Default::default()
    };
    has(&screen(&mut app(inbox), 180, 30), &[&title]);
}

#[test]
fn sections_render_in_order() {
    let s = screen(&mut app(sample()), 100, 30);
    let at = |x: &str| s.find(x).unwrap_or_else(|| panic!("{x} missing in\n{s}"));
    assert!(at("Needs me 3") < at("Waiting 1"));
    assert!(at("Reply") < at("Ping"));
    assert!(at("Ping") < at("Ready to merge"));
    for x in [
        "#142",
        "3 threads",
        "6d",
        "2 PRs",
        "no review",
        "all approved",
        "q quit",
    ] {
        at(x);
    }
    assert!(!s.contains("Cache warmup"));
}

#[test]
fn empty_sections_hidden() {
    let inbox = Inbox {
        ship: vec![single(20, "Onboarding copy")],
        ..Default::default()
    };
    let s = screen(&mut app(inbox), 100, 30);
    assert!(s.contains("Ready to merge"));
    assert!(!s.contains("Reply") && !s.contains("Ping"));
}

#[test]
fn empty_tabs_say_so() {
    let mut a = app(Inbox::default());
    assert!(screen(&mut a, 100, 30).contains("Nothing needs you."));
    a.key(KeyCode::Tab);
    assert!(screen(&mut a, 100, 30).contains("Nothing waiting."));
}

#[test]
fn tab_switches_both_ways() {
    let mut a = app(sample());
    a.key(KeyCode::Tab);
    let s = screen(&mut a, 100, 30);
    assert!(s.contains("Cache warmup") && s.contains("CI failing"));
    assert!(!s.contains("Add rate limiting"));
    a.key(KeyCode::BackTab);
    assert!(screen(&mut a, 100, 30).contains("Add rate limiting"));
}

#[test]
fn enter_expands_and_collapses_a_stack() {
    let mut a = app(sample());
    a.key(KeyCode::Char('j'));
    assert!(!screen(&mut a, 100, 30).contains("Invoice export"));
    a.key(KeyCode::Enter);
    assert!(screen(&mut a, 100, 30).contains("Invoice export"));
    a.key(KeyCode::Char('j'));
    a.key(KeyCode::Char(' '));
    assert!(!screen(&mut a, 100, 30).contains("Invoice export"));
    assert_eq!(a.selected_title(), "Billing · api");
}

#[test]
fn selection_skips_headings() {
    let mut a = app(sample());
    assert_eq!(a.selected_title(), "Add rate limiting");
    a.key(KeyCode::Char('j'));
    assert_eq!(a.selected_title(), "Billing · api");
    a.key(KeyCode::Down);
    assert_eq!(a.selected_title(), "Onboarding copy");
    a.key(KeyCode::Down);
    assert_eq!(a.selected_title(), "Onboarding copy");
    a.key(KeyCode::Char('k'));
    a.key(KeyCode::Up);
    assert_eq!(a.selected_title(), "Add rate limiting");
}

#[test]
fn shift_c_copies_the_selected_pr_url() {
    let mut a = app(sample());
    assert_eq!(a.selected_title(), "Add rate limiting");
    a.key(KeyCode::Char('C'));
    assert_eq!(a.notice.as_deref(), Some("copied PR URL"));
}

#[test]
fn list_scrolls_to_the_selection() {
    let inbox = Inbox {
        reply: (1..=40)
            .map(|n| single(n, &format!("change {n:02}")))
            .collect(),
        ..Default::default()
    };
    let mut a = app(inbox);
    for _ in 0..39 {
        a.key(KeyCode::Char('j'));
        screen(&mut a, 100, 15);
    }
    assert!(screen(&mut a, 100, 15).contains("change 40"));
    for _ in 0..39 {
        a.key(KeyCode::Char('k'));
        screen(&mut a, 100, 15);
    }
    let s = screen(&mut a, 100, 15);
    assert!(s.contains("change 01") && s.contains("Reply"));
}

#[test]
fn selection_survives_a_reordering() {
    let mut a = app(sample());
    a.key(KeyCode::Char('j'));
    let mut next = sample();
    next.reply.push(single(143, "Another reply"));
    a.set(next, None);
    assert_eq!(a.selected_title(), "Billing · api");
}

#[test]
fn untitled_pr_shows_repo_and_number() {
    let inbox = Inbox {
        reply: vec![single(7, "")],
        ping: vec![row("Stack", RowKind::Stack, vec![pr(8, ""), pr(9, "")])],
        ..Default::default()
    };
    let mut a = app(inbox);
    a.key(KeyCode::Char('j'));
    a.key(KeyCode::Enter);
    let s = screen(&mut a, 100, 30);
    assert!(s.contains("acme/api#7") && s.contains("acme/api#8"));
}

#[test]
fn tiny_terminals_and_wide_titles() {
    let title = "修复登录页面的错误 🚀👩‍👩‍👧 ".repeat(8);
    let inbox = Inbox {
        reply: vec![single(1, &title)],
        ..Default::default()
    };
    let mut a = app(inbox);
    for (w, h) in [(20, 5), (1, 1), (0, 0), (60, 20), (170, 45)] {
        screen(&mut a, w, h);
    }
    let s = screen(&mut a, 100, 20);
    assert!(s.contains('…') && s.contains("changes asked"));
}

#[test]
fn truncates_by_display_width() {
    assert_eq!(truncate("abcdef", 4), "abc…");
    assert_eq!(truncate("漢字漢字", 5), "漢字…");
    assert_eq!(truncate("abc", 3), "abc");
    assert_eq!(truncate("abc", 0), "");
}

#[test]
fn ages() {
    let ago = |s| age(now() - TimeDelta::seconds(s), now());
    assert_eq!(ago(-5), "0m");
    assert_eq!(ago(5 * 60), "5m");
    assert_eq!(ago(8 * 3600), "8h");
    assert_eq!(ago(3 * 86400), "3d");
    assert_eq!(ago(65 * 86400), "2mo");
}

#[test]
fn ping_age_is_from_waiting_since_oldest_pr() {
    let t = |d| Some(Time((now() - TimeDelta::days(d)).fixed_offset()));
    let mut prs = vec![pr(1, "a"), pr(2, "b")];
    prs[0].waiting_since = t(4);
    prs[1].waiting_since = t(5);
    let inbox = Inbox {
        ping: vec![row("Stack", RowKind::Stack, prs)],
        ..Default::default()
    };
    assert!(screen(&mut app(inbox), 100, 30).contains("5d"));
}

#[test]
fn stale_data_warns() {
    let mut a = app(Inbox::default());
    let fresh = prm_core::Freshness {
        generated_at: Some(Time((now() - TimeDelta::minutes(42)).fixed_offset())),
        poll_error: "rate\nlimited".into(),
        stale: true,
        poll_interval_seconds: 90,
    };
    a.set(sample(), Some(fresh));
    let s = screen(&mut a, 120, 30);
    assert!(s.contains("polled 42m ago") && s.contains("rate limited"));
}

#[test]
fn malformed_yaml_keeps_rows_and_shows_the_error() {
    let dir = std::env::temp_dir().join(format!("prm-tui-test-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let url = "https://github.com/acme/api/pull/7";
    let tracking = format!("features:\n  - name: alpha\n    prs:\n      - url: {url}\n");
    std::fs::write(dir.join("tracking.yaml"), tracking).unwrap();
    let mut a = App::new(dir.clone());
    a.reload(now());
    a.key(KeyCode::Tab);
    assert!(screen(&mut a, 120, 30).contains("acme/api#7"));

    std::fs::write(dir.join("tracking.yaml"), "features: [unclosed").unwrap();
    assert!(a.files_changed());
    a.reload(now());
    assert!(!a.files_changed());
    let s = screen(&mut a, 120, 30);
    std::fs::remove_dir_all(&dir).unwrap();
    assert!(s.contains("acme/api#7") && s.contains("tracking.yaml"));
}

#[test]
fn side_columns_stay_without_any_timestamp() {
    let mut r = single(7, "");
    r.prs[0].created_at = None;
    r.prs[0].status = "unknown".into();
    let inbox = Inbox {
        waiting: vec![r],
        ..Default::default()
    };
    let mut a = app(inbox);
    a.key(KeyCode::Tab);
    let s = screen(&mut a, 100, 30);
    assert!(s.contains("#7") && s.contains("unknown"), "{s}");
}

#[test]
fn selection_follows_a_pr_to_another_section() {
    let ping = |reply: Vec<Row>, ping: Vec<Row>| Inbox {
        reply,
        ping,
        ..Default::default()
    };
    let mut a = app(ping(
        vec![single(1, "first")],
        vec![single(2, "other"), single(3, "moving")],
    ));
    a.key(KeyCode::Char('j'));
    a.key(KeyCode::Char('j'));
    assert_eq!(a.selected_title(), "moving");
    a.set(
        ping(
            vec![single(3, "moving"), single(1, "first")],
            vec![single(2, "other")],
        ),
        None,
    );
    assert_eq!(a.selected_title(), "moving");
}

/// A config dir on disk, for the screens that read through `prm_core`.
struct Dir(PathBuf);

impl Drop for Dir {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

const TRACKING: &str = r#"
features:
  - name: Checkout revamp
    icon: "🤝"
    color: green
    prs:
      - {url: "https://github.com/acme/api/pull/1", stack: 1}
      - {url: "https://github.com/acme/api/pull/2", stack: 2, self_reviewed_at: 2027-01-10T09:30:00Z}
      - {url: "https://github.com/acme/web/pull/3", team_asked_at: 2027-01-11T09:30:00Z}
      - {url: "https://github.com/acme/web/pull/4", snoozed_until: 2099-01-01T00:00:00Z}
  - name: Onboarding
    icon: "👥"
    color: magenta
    prs:
      - {url: "https://github.com/acme/api/pull/5"}
  - name: Empty one
  - name: Shelved
    archived: true
    prs:
      - {url: "https://github.com/acme/api/pull/6"}
"#;

const STATE: &str = r#"
generated_at: 2027-01-15T07:59:00Z
prs:
  "https://github.com/acme/api/pull/1":
    snapshot:
      title: Cart schema
      state: MERGED
      reviewDecision: APPROVED
      createdAt: 2027-01-01T08:00:00Z
  "https://github.com/acme/api/pull/2":
    waiting_since: 2027-01-14T08:00:00Z
    snapshot:
      title: Price rounding
      state: OPEN
      mergeable: MERGEABLE
      reviewDecision: CHANGES_REQUESTED
      baseRefName: feat/cart-schema
      headRefName: feat/price-rounding
      createdAt: 2027-01-12T08:00:00Z
      updatedAt: 2027-01-14T08:00:00Z
      additions: 412
      deletions: 37
      changedFiles: 9
      unresolvedThreadCount: 2
      checks:
        - {name: unit tests, kind: CheckRun, status: COMPLETED, conclusion: SUCCESS}
        - {name: e2e checkout, kind: CheckRun, status: COMPLETED, conclusion: FAILURE}
        - {name: preview deploy, kind: StatusContext, state: PENDING}
      latestReviews:
        - {authorLogin: octocat, state: CHANGES_REQUESTED, submittedAt: 2027-01-13T10:15:00Z}
      reviewRequests:
        - {kind: User, login: hubot}
        - {kind: Team, slug: payments}
  "https://github.com/acme/web/pull/3":
    snapshot:
      title: Checkout page
      state: OPEN
      mergeable: MERGEABLE
      reviewDecision: REVIEW_REQUIRED
      createdAt: 2027-01-12T08:00:00Z
      checks: [{name: build, kind: CheckRun, status: COMPLETED, conclusion: SUCCESS}]
      reviewRequests: [{kind: User, login: hubot}]
  "https://github.com/acme/web/pull/4":
    snapshot:
      title: Coupon field
      state: CLOSED
      createdAt: 2027-01-12T08:00:00Z
  "https://github.com/acme/api/pull/5":
    snapshot:
      title: Invite email
      state: OPEN
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      createdAt: 2027-01-09T08:00:00Z
      checks: [{name: build, kind: CheckRun, status: COMPLETED, conclusion: SUCCESS}]
"#;

/// An app over a fresh copy of the fixture, at the Home screen.
fn loaded(name: &str) -> (Dir, App) {
    let dir = std::env::temp_dir().join(format!("prm-tui-{name}-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    std::fs::write(dir.join("tracking.yaml"), TRACKING).unwrap();
    std::fs::write(dir.join("state.yaml"), STATE).unwrap();
    let mut a = App::new(dir.clone());
    a.reload(now());
    (Dir(dir), a)
}

fn keys(a: &mut App, codes: &[KeyCode]) {
    for c in codes {
        screen(a, 120, 50);
        a.key(*c);
    }
}

fn features_tab(a: &mut App) {
    keys(a, &[KeyCode::Tab, KeyCode::Tab]);
}

#[track_caller]
fn has(s: &str, all: &[&str]) {
    for x in all {
        assert!(s.contains(x), "{x:?} missing in\n{s}");
    }
}

#[track_caller]
fn lacks(s: &str, all: &[&str]) {
    for x in all {
        assert!(!s.contains(x), "{x:?} present in\n{s}");
    }
}

#[test]
fn features_tab_shows_cards_in_tracking_order() {
    let (_d, mut a) = loaded("cards");
    has(&screen(&mut a, 120, 40), &["Features 3"]);
    features_tab(&mut a);
    let s = screen(&mut a, 120, 40);
    has(
        &s,
        &[
            "╭─ 🤝",
            "Checkout revamp",
            "██░░░░░░░░",
            "1/4",
            "╰──",
            "api",
            "✓ ●",
            "1 merged · 1 CI failing",
            "web",
            "1 in review · 1 closed",
            "3d",
            "👥",
            "Onboarding",
            "0/1",
            "1 ready",
            "6d",
            "Empty one",
            "no PRs",
        ],
    );
    lacks(&s, &["Shelved"]);
    let at = |x: &str| s.find(x).unwrap();
    assert!(at("Checkout revamp") < at("Onboarding") && at("Onboarding") < at("Empty one"));
}

#[test]
fn card_borders_line_up() {
    let (_d, mut a) = loaded("borders");
    features_tab(&mut a);
    let mut t = Terminal::new(TestBackend::new(100, 40)).unwrap();
    t.draw(|f| a.draw(f, now())).unwrap();
    let buf = t.backend().buffer();
    let mut right = 0;
    for y in 0..40 {
        if let Some(c) = buf.cell((97, y))
            && ["╮", "│", "╯"].contains(&c.symbol())
        {
            right += 1;
        }
    }
    // 3 cards: 6 borders, plus 4 repo summary lines and 5 PR lines.
    assert_eq!(right, 15);
}

#[test]
fn no_features_says_so() {
    let mut a = app(Inbox::default());
    features_tab(&mut a);
    has(&screen(&mut a, 100, 30), &["No features tracked."]);
}

#[test]
fn cards_scroll_to_the_selection() {
    let (d, mut a) = loaded("cardscroll");
    let many: String = (1..=20)
        .map(|n| format!("  - name: feature {n:02}\n"))
        .collect();
    std::fs::write(d.0.join("tracking.yaml"), format!("features:\n{many}")).unwrap();
    a.reload(now());
    features_tab(&mut a);
    lacks(&screen(&mut a, 100, 20), &["feature 20"]);
    for _ in 0..19 {
        a.key(KeyCode::Char('j'));
        screen(&mut a, 100, 20);
    }
    has(&screen(&mut a, 100, 20), &["feature 20"]);
    for _ in 0..19 {
        a.key(KeyCode::Char('k'));
        screen(&mut a, 100, 20);
    }
    has(&screen(&mut a, 100, 20), &["feature 01"]);
}

#[test]
fn enter_on_a_card_opens_the_feature_tree() {
    let (_d, mut a) = loaded("tree");
    features_tab(&mut a);
    a.key(KeyCode::Enter);
    let s = screen(&mut a, 120, 40);
    has(
        &s,
        &[
            "Checkout revamp",
            "api",
            "web",
            "├─",
            "└─",
            "#1",
            "Cart schema",
            "1/2",
            "merged",
            "#2",
            "Price rounding",
            "2/2",
            "CI failing",
            "3d",
            "#3",
            "Checkout page",
            "in review",
            "#4",
            "Coupon field",
            "closed",
            "esc back",
        ],
    );
    lacks(&s, &["Onboarding", "q quit"]);
    a.key(KeyCode::Esc);
    has(&screen(&mut a, 120, 40), &["Onboarding", "q quit"]);
}

#[test]
fn enter_in_the_feature_view_opens_the_overview() {
    let (_d, mut a) = loaded("featurepr");
    features_tab(&mut a);
    keys(
        &mut a,
        &[KeyCode::Enter, KeyCode::Char('j'), KeyCode::Enter],
    );
    has(
        &screen(&mut a, 120, 70),
        &["Price rounding", "e2e checkout"],
    );
    a.key(KeyCode::Esc);
    let s = screen(&mut a, 120, 40);
    has(&s, &["Cart schema", "Coupon field"]);
    lacks(&s, &["e2e checkout"]);
    a.key(KeyCode::Esc);
    has(&screen(&mut a, 120, 40), &["Onboarding"]);
}

#[test]
fn overview_shows_the_whole_pr() {
    let (_d, mut a) = loaded("overview");
    // Reply holds #2 alone: threads and changes requested.
    a.key(KeyCode::Enter);
    let s = screen(&mut a, 120, 100);
    has(
        &s,
        &[
            "#2",
            "Price rounding",
            "acme/api",
            "Checkout revamp",
            "CI failing",
            "stack",
            "2/2",
            "#1",
            "Cart schema",
            "unit tests",
            "e2e checkout",
            "preview deploy",
            "octocat",
            "changes requested",
            "2027-01-13 10:15",
            "hubot",
            "team payments",
            "unresolved",
            "feat/price-rounding",
            "feat/cart-schema",
            "+412",
            "-37",
            "9 files",
            "MERGEABLE",
            "self reviewed",
            "2027-01-10 09:30",
            "waiting since",
            "require_ci",
            "effective_changes_requested",
            "changes_requested_bypassed",
            "review_decision",
            "conflicting",
            "ready",
            "cr_reviewers",
            "failing_checks",
            "blocked by",
            "generated",
            "stale",
            "esc back",
        ],
    );
}

#[test]
fn overview_shows_team_ask_snooze_and_missing_snapshot() {
    let (d, mut a) = loaded("flags");
    features_tab(&mut a);
    keys(
        &mut a,
        &[
            KeyCode::Enter,
            KeyCode::Char('j'),
            KeyCode::Char('j'),
            KeyCode::Enter,
        ],
    );
    has(
        &screen(&mut a, 120, 100),
        &["team asked", "2027-01-11 09:30"],
    );
    keys(&mut a, &[KeyCode::Esc, KeyCode::Char('j'), KeyCode::Enter]);
    has(
        &screen(&mut a, 120, 100),
        &["snoozed until", "2099-01-01 00:00"],
    );
    std::fs::write(d.0.join("state.yaml"), "poll_error: rate limited\n").unwrap();
    a.reload(now());
    has(
        &screen(&mut a, 120, 100),
        &["no snapshot yet", "rate limited"],
    );
}

#[test]
fn overview_scrolls() {
    let (_d, mut a) = loaded("ovscroll");
    a.key(KeyCode::Enter);
    lacks(&screen(&mut a, 120, 20), &["Freshness"]);
    a.key(KeyCode::Char('G'));
    has(&screen(&mut a, 120, 20), &["Freshness"]);
    a.key(KeyCode::Char('g'));
    lacks(&screen(&mut a, 120, 20), &["Freshness"]);
    for _ in 0..200 {
        a.key(KeyCode::Char('j'));
    }
    has(&screen(&mut a, 120, 20), &["Freshness"]);
    a.key(KeyCode::Char('k'));
    a.key(KeyCode::PageUp);
    a.key(KeyCode::PageUp);
    a.key(KeyCode::PageUp);
    a.key(KeyCode::PageUp);
    a.key(KeyCode::PageUp);
    lacks(&screen(&mut a, 120, 20), &["Freshness"]);
}

#[test]
fn enter_on_a_waiting_row_opens_the_overview() {
    let (_d, mut a) = loaded("waiting");
    keys(&mut a, &[KeyCode::Tab, KeyCode::Enter]);
    has(&screen(&mut a, 120, 100), &["Checkout page", "require_ci"]);
    a.key(KeyCode::Esc);
    has(&screen(&mut a, 120, 40), &["╭─ Waiting"]);
}

#[test]
fn enter_on_an_expanded_child_opens_the_overview() {
    let mut a = app(sample());
    keys(&mut a, &[KeyCode::Char('j'), KeyCode::Enter]);
    assert!(a.stack.is_empty());
    has(&screen(&mut a, 120, 40), &["Invoice export"]);
    // No config dir behind this app, so opening reports why it could not.
    keys(&mut a, &[KeyCode::Char('j'), KeyCode::Enter]);
    has(&screen(&mut a, 120, 40), &["invalid PR URL \"u11\""]);
}

#[test]
fn q_quits_only_from_home_and_esc_never_quits() {
    let (_d, mut a) = loaded("quit");
    assert!(!a.key(KeyCode::Esc));
    features_tab(&mut a);
    a.key(KeyCode::Enter);
    assert!(!a.key(KeyCode::Char('q')));
    a.key(KeyCode::Enter);
    assert_eq!(a.stack.len(), 2);
    assert!(!a.key(KeyCode::Char('q')));
    assert!(!a.key(KeyCode::Esc));
    assert!(!a.key(KeyCode::Esc));
    assert!(a.stack.is_empty());
    assert!(a.key(KeyCode::Char('q')));
}

#[test]
fn a_screen_closes_when_its_pr_or_feature_is_gone() {
    let (d, mut a) = loaded("gone");
    features_tab(&mut a);
    keys(&mut a, &[KeyCode::Enter, KeyCode::Enter]);
    assert_eq!(a.stack.len(), 2);
    let without = TRACKING.replace(
        "      - {url: \"https://github.com/acme/api/pull/1\", stack: 1}\n",
        "",
    );
    std::fs::write(d.0.join("tracking.yaml"), without).unwrap();
    a.reload(now());
    assert_eq!(a.stack.len(), 1);
    std::fs::write(d.0.join("tracking.yaml"), "features: [unclosed").unwrap();
    a.reload(now());
    assert_eq!(a.stack.len(), 1, "a parse error closes nothing");
    std::fs::write(d.0.join("tracking.yaml"), "features: []").unwrap();
    a.reload(now());
    assert!(a.stack.is_empty());
}

#[test]
fn feature_selection_survives_a_reordering() {
    let (d, mut a) = loaded("reorder");
    features_tab(&mut a);
    keys(&mut a, &[KeyCode::Char('j')]);
    let swapped = "features:\n  - name: New\n  - name: Another\n  - name: Onboarding\n    prs: [{url: 'https://github.com/acme/api/pull/5'}]\n";
    std::fs::write(d.0.join("tracking.yaml"), swapped).unwrap();
    a.reload(now());
    a.key(KeyCode::Enter);
    has(&screen(&mut a, 120, 40), &["Invite email"]);
}

#[test]
fn sections_are_boxed_with_icon_and_ci_dot() {
    let mut inbox = sample();
    inbox.reply[0].prs[0].ci_category = "failed".into();
    inbox.ship[0].prs[0].ci_category = "green".into();
    let mut a = app(inbox);
    let mut t = Terminal::new(TestBackend::new(100, 30)).unwrap();
    t.draw(|f| a.draw(f, now())).unwrap();
    let buf = t.backend().buffer().clone();
    let s = screen(&mut a, 100, 30);
    has(
        &s,
        &["╭─ Reply", "╭─ Ping", "╭─ Ready to merge", "╰──", "🚀"],
    );
    let fg_of = |line_with: &str, symbol: &str| {
        let y = s.lines().position(|l| l.contains(line_with)).unwrap() as u16;
        let x = (0..100).find(|x| buf.cell((*x, y)).unwrap().symbol() == symbol);
        buf.cell((x.unwrap(), y)).unwrap().fg
    };
    assert_eq!(fg_of("Add rate limiting", "●"), style::RED);
    assert_eq!(fg_of("Onboarding copy", "●"), style::GREEN);
    assert_eq!(
        fg_of("Add rate limiting", "3"),
        style::YELLOW,
        "threads are yellow"
    );
    assert_eq!(
        fg_of("Onboarding copy", "l"),
        style::GREEN,
        "ship detail is green"
    );
}

#[test]
fn waiting_detail_is_red_when_ci_fails() {
    let mut a = app(sample());
    a.key(KeyCode::Tab);
    let mut t = Terminal::new(TestBackend::new(100, 30)).unwrap();
    t.draw(|f| a.draw(f, now())).unwrap();
    let buf = t.backend().buffer();
    let failing = buf
        .content
        .windows(2)
        .find(|w| w[0].symbol() == "C" && w[1].symbol() == "I");
    assert_eq!(failing.unwrap()[0].fg, style::RED);
}

#[test]
fn tabs_cycle_through_all_five() {
    let (_d, mut a) = loaded("cycle");
    keys(&mut a, &[KeyCode::Tab]);
    has(&screen(&mut a, 120, 40), &["▐ Waiting"]);
    keys(&mut a, &[KeyCode::Tab]);
    has(&screen(&mut a, 120, 40), &["▐ Features 3 ▌"]);
    keys(&mut a, &[KeyCode::Tab]);
    has(&screen(&mut a, 120, 40), &["▐ Notifications 0 ▌"]);
    keys(&mut a, &[KeyCode::Tab]);
    has(&screen(&mut a, 120, 40), &["▐ Review 0 ▌"]);
    keys(&mut a, &[KeyCode::Tab]);
    has(&screen(&mut a, 120, 40), &["▐ Needs me"]);
    keys(&mut a, &[KeyCode::BackTab]);
    has(&screen(&mut a, 120, 40), &["▐ Review 0 ▌"]);
}

#[test]
fn every_screen_survives_tiny_terminals() {
    let (_d, mut a) = loaded("tiny");
    let sizes = |a: &mut App| {
        for (w, h) in [(20, 5), (1, 1), (0, 0), (9, 30), (60, 12), (200, 60)] {
            screen(a, w, h);
        }
    };
    sizes(&mut a);
    a.key(KeyCode::Tab);
    sizes(&mut a);
    a.key(KeyCode::Tab);
    sizes(&mut a);
    a.key(KeyCode::Enter);
    sizes(&mut a);
    a.key(KeyCode::Enter);
    assert_eq!(a.stack.len(), 2);
    sizes(&mut a);
}

#[test]
fn a_url_tracked_in_two_features_is_two_rows() {
    let (d, mut a) = loaded("twice");
    let tracking = r#"
features:
  - name: first
    prs:
      - {url: "https://github.com/acme/api/pull/3"}
  - name: second
    prs:
      - {url: "https://github.com/acme/api/pull/3"}
      - {url: "https://github.com/acme/api/pull/9"}
"#;
    std::fs::write(d.0.join("tracking.yaml"), tracking).unwrap();
    a.reload(now());
    keys(&mut a, &[KeyCode::Tab, KeyCode::Char('j'), KeyCode::Enter]);
    has(&screen(&mut a, 120, 100), &["second", "#3"]);
    lacks(&screen(&mut a, 120, 100), &["first"]);
    keys(&mut a, &[KeyCode::Esc, KeyCode::Char('j'), KeyCode::Enter]);
    has(&screen(&mut a, 120, 100), &["#9"]);
}

// --- search and mouse ---

fn typed(a: &mut App, text: &str) {
    for c in text.chars() {
        keys(a, &[KeyCode::Char(c)]);
    }
}

fn search(a: &mut App, text: &str) {
    keys(a, &[KeyCode::Char('/')]);
    typed(a, text);
}

fn mouse(a: &mut App, kind: MouseEventKind, x: usize, y: usize) -> bool {
    screen(a, 120, 50);
    a.mouse(MouseEvent {
        kind,
        column: x as u16,
        row: y as u16,
        modifiers: KeyModifiers::NONE,
    })
    .quit
}

/// Screen position of the first occurrence of `text`.
#[track_caller]
fn find(a: &mut App, text: &str) -> (usize, usize) {
    let s = screen(a, 120, 50);
    for (y, line) in s.lines().enumerate() {
        if let Some(at) = line.find(text) {
            // Wide characters occupy two cells, the second rendered as a space.
            return (line[..at].chars().count(), y);
        }
    }
    panic!("{text:?} missing in\n{s}");
}

#[track_caller]
fn click(a: &mut App, text: &str) -> bool {
    let (x, y) = find(a, text);
    mouse(a, MouseEventKind::Down(MouseButton::Left), x, y)
}

#[test]
fn match_rules() {
    let mut p = pr(142, "Add Rate limiting");
    p.reviewers = vec!["octocat".into()];
    let hit = |p: &Pr, q: &str| {
        let s = search::Search {
            query: q.into(),
            ..Default::default()
        };
        s.matches(p)
    };
    assert!(!hit(&p, "rate"), "title needs a snapshot");
    assert!(!hit(&p, "octocat"), "reviewers need a snapshot");
    assert!(hit(&p, "14") && hit(&p, "U14"));
    p.snapshot_present = true;
    assert!(hit(&p, "  rATE  octo 42 "));
    assert!(!hit(&p, "rate nope"), "every token must hit");
    assert!(
        !hit(&p, "limitingoctocat"),
        "a token stays inside one field"
    );
    assert!(hit(&p, "   "));
}

fn searchable() -> Inbox {
    let mut inbox = sample();
    for rows in [
        &mut inbox.reply,
        &mut inbox.ping,
        &mut inbox.ship,
        &mut inbox.waiting,
    ] {
        for p in rows.iter_mut().flat_map(|r| &mut r.prs) {
            p.snapshot_present = true;
        }
    }
    inbox
}

#[test]
fn slash_filters_needs_me_live() {
    let mut a = app(searchable());
    search(&mut a, "onboard");
    let s = screen(&mut a, 120, 50);
    has(
        &s,
        &[
            "/ onboard▌",
            "matches 1 of 4 PRs",
            "(x)",
            "Ready to merge",
            "Onboarding copy",
        ],
    );
    lacks(&s, &["Add rate limiting", "Billing", "Reply", "Ping"]);
}

#[test]
fn a_filtered_stack_shows_only_the_matching_children() {
    let mut a = app(searchable());
    search(&mut a, "export");
    let s = screen(&mut a, 120, 50);
    has(&s, &["Billing · api", "└─", "Invoice export"]);
    lacks(&s, &["Invoice model", "├─"]);
}

#[test]
fn enter_after_filtering_opens_the_row_on_screen() {
    let (_d, mut a) = loaded("search-enter");
    features_tab(&mut a);
    search(&mut a, "invite");
    keys(&mut a, &[KeyCode::Enter]);
    assert!(a.stack.is_empty(), "enter only stops editing");
    keys(&mut a, &[KeyCode::Enter]);
    assert!(matches!(&a.stack[..], [Screen::Feature { name, .. }] if name == "Onboarding"));
}

#[test]
fn slash_filters_waiting() {
    let mut a = app(searchable());
    keys(&mut a, &[KeyCode::Tab]);
    search(&mut a, "zzz");
    let s = screen(&mut a, 120, 50);
    has(&s, &["No matches.", "matches 0 of 1 PRs"]);
    lacks(&s, &["Cache warmup", "Nothing waiting"]);
}

#[test]
fn slash_filters_feature_cards() {
    let (_d, mut a) = loaded("search-cards");
    features_tab(&mut a);
    search(&mut a, "invite");
    let s = screen(&mut a, 120, 50);
    has(&s, &["Onboarding", "matches 1 of 5 PRs"]);
    lacks(&s, &["Checkout revamp", "Empty one"]);
}

#[test]
fn slash_hides_sibling_prs_in_feature_cards() {
    let (_d, mut a) = loaded("search-prs");
    features_tab(&mut a);
    search(&mut a, "price");
    let s = screen(&mut a, 120, 50);
    has(&s, &["Price rounding", "matches 1 of 5 PRs"]);
    lacks(&s, &["Cart schema", "Checkout page", "Coupon field"]);
}

#[test]
fn highlight_marks_token_hits_ignoring_case() {
    let parts = |query: &str, text: &str| {
        let s = search::Search {
            query: query.into(),
            ..Default::default()
        };
        s.highlight(text, DIM)
            .into_iter()
            .map(|sp| (sp.content.to_string(), sp.style.fg == Some(YELLOW)))
            .collect::<Vec<_>>()
    };
    let plain = |t: &str| (t.to_string(), false);
    let hit = |t: &str| (t.to_string(), true);
    // Overlapping tokens "abc" and "bcd" cover "AbCd" as one run.
    assert_eq!(
        parts("abc BCD", "xAbCdy"),
        vec![plain("x"), hit("AbCd"), plain("y")]
    );
    // Multi-byte text: the cut falls on a char boundary.
    assert_eq!(parts("ab", "é–ab"), vec![plain("é–"), hit("ab")]);
    assert_eq!(parts("zz", "abc"), vec![plain("abc")]);
    let off = search::Search::default().highlight("abc", DIM);
    assert_eq!(off.len(), 1);
    assert_eq!(off[0].style, DIM);
}

#[test]
fn command_keys_are_text_while_editing() {
    let mut a = app(searchable());
    search(&mut a, "qjk /");
    assert!(!a.key(KeyCode::Char('q')));
    keys(&mut a, &[KeyCode::Tab]);
    assert_eq!(a.tab, 0);
    has(&screen(&mut a, 120, 50), &["/ qjk /q▌"]);
    keys(&mut a, &[KeyCode::Backspace]);
    has(&screen(&mut a, 120, 50), &["/ qjk /▌"]);
}

#[test]
fn enter_and_esc_stop_editing_and_keep_the_query() {
    for stop in [KeyCode::Enter, KeyCode::Esc] {
        let mut a = app(searchable());
        search(&mut a, "onboard");
        keys(&mut a, &[stop]);
        let s = screen(&mut a, 120, 50);
        has(&s, &["/ onboard", "(x)"]);
        lacks(&s, &["▌  matches", "Add rate limiting"]);
    }
}

#[test]
fn esc_on_home_keeps_the_query() {
    let mut a = app(searchable());
    search(&mut a, "onboard");
    keys(&mut a, &[KeyCode::Enter, KeyCode::Esc]);
    has(&screen(&mut a, 120, 50), &["/ onboard", "(x)"]);
}

#[test]
fn footer_hints_while_editing_only_stop_editing() {
    for hint in ["esc done", "enter done"] {
        let mut a = app(searchable());
        search(&mut a, "onboard");
        click(&mut a, hint);
        has(&screen(&mut a, 120, 50), &["/ onboard", "(x)"]);
        assert!(!a.search[0].editing);
        assert!(
            a.notice.is_none() && a.stack.is_empty(),
            "{hint} opened the row"
        );
    }
}

#[test]
fn one_query_per_tab_kept_across_tabs_and_reloads() {
    let mut a = app(searchable());
    search(&mut a, "onboard");
    keys(&mut a, &[KeyCode::Enter, KeyCode::Tab]);
    let s = screen(&mut a, 120, 50);
    has(&s, &["Cache warmup"]);
    lacks(&s, &["onboard"]);
    search(&mut a, "cache");
    keys(&mut a, &[KeyCode::Enter, KeyCode::BackTab]);
    a.set(searchable(), None);
    let s = screen(&mut a, 120, 50);
    has(&s, &["/ onboard", "Onboarding copy"]);
    lacks(&s, &["Add rate limiting", "cache"]);
    keys(&mut a, &[KeyCode::Tab]);
    has(&screen(&mut a, 120, 50), &["/ cache"]);
}

#[test]
fn search_line_on_a_short_terminal() {
    let mut a = app(searchable());
    lacks(&screen(&mut a, 80, 6), &["/ search"]);
    search(&mut a, "onb");
    let s = screen(&mut a, 80, 6);
    assert!(s.lines().last().unwrap().contains("/ onb▌"), "{s}");
}

#[test]
fn a_long_query_keeps_its_tail_and_the_clear_button() {
    let mut a = app(searchable());
    search(&mut a, &("x".repeat(60) + "tail"));
    let s = screen(&mut a, 40, 20);
    has(&s, &["tail▌", "(x)"]);
}

#[test]
fn click_a_tab() {
    let mut a = app(sample());
    click(&mut a, "Waiting 1");
    assert_eq!(a.tab, 1);
    click(&mut a, "Features 0");
    assert_eq!(a.tab, 2);
    click(&mut a, "Needs me");
    assert_eq!(a.tab, 0);
}

#[test]
fn click_selects_a_row_and_a_second_click_is_enter() {
    let mut a = app(sample());
    click(&mut a, "Billing");
    assert_eq!(a.selected_title(), "Billing · api");
    lacks(&screen(&mut a, 120, 50), &["Invoice export"]);
    click(&mut a, "Billing");
    has(&screen(&mut a, 120, 50), &["Invoice export"]);
}

#[test]
fn click_on_borders_and_blank_space_does_nothing() {
    let mut a = app(sample());
    click(&mut a, "Ready to merge");
    let down = MouseEventKind::Down(MouseButton::Left);
    mouse(&mut a, down, 5, 45);
    assert_eq!(a.selected_title(), "Add rate limiting");
    assert!(a.stack.is_empty());
}

#[test]
fn click_selects_a_card_and_a_second_click_opens_it() {
    let (_d, mut a) = loaded("click-card");
    features_tab(&mut a);
    click(&mut a, "Onboarding");
    assert!(a.stack.is_empty());
    click(&mut a, "Onboarding");
    assert!(matches!(&a.stack[..], [Screen::Feature { name, .. }] if name == "Onboarding"));
}

#[test]
fn click_in_the_feature_tree() {
    let (_d, mut a) = loaded("click-tree");
    features_tab(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    click(&mut a, "Checkout page");
    assert_eq!(a.stack.len(), 1);
    click(&mut a, "Checkout page");
    assert!(matches!(a.stack.last(), Some(Screen::Pr(pr)) if pr.url.ends_with("/3")));
}

#[test]
fn feature_card_lists_each_pr_under_its_repo() {
    let (_d, mut a) = loaded("card-tree");
    features_tab(&mut a);
    let s = screen(&mut a, 100, 40);
    has(&s, &["Cart schema", "#1", "Price rounding", "#2"]);
    let line = s.lines().find(|l| l.contains("Cart schema")).unwrap();
    assert!(line.contains("├─ "), "{line}");
    assert!(s.contains("└─ "), "{s}");
}

#[test]
fn click_on_a_pr_line_selects_its_feature_card() {
    let (_d, mut a) = loaded("click-card-pr");
    features_tab(&mut a);
    click(&mut a, "Onboarding");
    click(&mut a, "Price rounding");
    click(&mut a, "Price rounding");
    assert!(matches!(&a.stack[..], [Screen::Feature { name, .. }] if name == "Checkout revamp"));
}

#[test]
fn wheel_moves_a_list() {
    let mut a = app(sample());
    mouse(&mut a, MouseEventKind::ScrollDown, 10, 10);
    assert_eq!(a.selected_title(), "Billing · api");
    mouse(&mut a, MouseEventKind::ScrollUp, 10, 10);
    assert_eq!(a.selected_title(), "Add rate limiting");
}

#[test]
fn wheel_scrolls_the_overview() {
    let (_d, mut a) = loaded("wheel");
    features_tab(&mut a);
    keys(&mut a, &[KeyCode::Enter, KeyCode::Enter]);
    let scroll = |a: &App| match a.stack.last() {
        Some(Screen::Pr(pr)) => pr.scroll,
        _ => panic!("not on the Overview"),
    };
    let ev = |a: &mut App, kind| {
        screen(a, 120, 12);
        a.mouse(MouseEvent {
            kind,
            column: 5,
            row: 5,
            modifiers: KeyModifiers::NONE,
        });
    };
    ev(&mut a, MouseEventKind::ScrollDown);
    assert_eq!(scroll(&a), 3);
    ev(&mut a, MouseEventKind::ScrollUp);
    assert_eq!(scroll(&a), 0);
}

#[test]
fn motion_needs_no_redraw() {
    let mut a = app(sample());
    screen(&mut a, 120, 50);
    let e = a.mouse(MouseEvent {
        kind: MouseEventKind::Moved,
        column: 3,
        row: 3,
        modifiers: KeyModifiers::NONE,
    });
    assert!(!e.redraw && !e.quit);
}

#[test]
fn footer_hints_are_clickable() {
    let mut a = app(sample());
    let (x, y) = find(&mut a, "j/k move");
    let down = MouseEventKind::Down(MouseButton::Left);
    mouse(&mut a, down, x, y);
    assert_eq!(a.selected_title(), "Billing · api");
    mouse(&mut a, down, x + 2, y);
    assert_eq!(a.selected_title(), "Add rate limiting");
    click(&mut a, "tab switch");
    assert_eq!(a.tab, 1);
    assert!(click(&mut a, "q quit"));
}

#[test]
fn footer_back_is_clickable() {
    let (_d, mut a) = loaded("click-back");
    features_tab(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    click(&mut a, "esc back");
    assert!(a.stack.is_empty());
}

#[test]
fn click_the_search_line_and_its_clear_button() {
    let mut a = app(searchable());
    click(&mut a, "/ search");
    typed(&mut a, "onboard");
    has(&screen(&mut a, 120, 50), &["/ onboard▌"]);
    click(&mut a, "Onboarding copy");
    lacks(&screen(&mut a, 120, 50), &["▌  matches"]);
    a.stack.clear();
    click(&mut a, "(x)");
    has(&screen(&mut a, 120, 50), &["Add rate limiting", "/ search"]);
}

#[test]
fn clearing_a_search_from_a_child_selects_its_row() {
    let mut inbox = searchable();
    // Two rows ahead of the stack, so the filtered index points at an unrelated row.
    inbox.reply.push(single(143, "Unrelated"));
    let mut a = app(inbox);
    search(&mut a, "export");
    keys(&mut a, &[KeyCode::Enter, KeyCode::Char('j')]);
    let entries = a.home_entries();
    assert!(
        entries[a.cursors[0].position(&a.home_keys())]
            .child
            .is_some()
    );
    click(&mut a, "(x)");
    assert_eq!(a.selected_title(), "Billing · api");
}

#[test]
fn a_paste_while_editing_is_search_text() {
    let mut a = app(searchable());
    search(&mut a, "a");
    a.paste("foo\rq\nb\u{1b}\tz");
    assert_eq!(a.search[0].query, "afoo q bz");
    assert!(a.search[0].editing);
}

#[test]
fn a_paste_outside_editing_is_dropped() {
    let mut a = app(searchable());
    a.paste("foo\rq");
    assert_eq!(a.search[0].query, "");
    assert!(!a.search[0].editing);
    search(&mut a, "onboard");
    keys(&mut a, &[KeyCode::Enter]);
    a.paste("x");
    assert_eq!(a.search[0].query, "onboard");

    // A screen above Home hides the search line, whatever its state.
    let (_d, mut a) = loaded("paste-screen");
    features_tab(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    a.search[FEATURES].editing = true;
    a.paste("x");
    assert_eq!(a.search[FEATURES].query, "");
}

// --- PR screen: Diff and Comments tabs ---

struct Gate {
    released: Mutex<bool>,
    cv: Condvar,
    calls: AtomicUsize,
}

#[derive(Default)]
struct Fake {
    patch: String,
    /// Rendered command of the one action-log record; "gh pr merge" when empty.
    log_command: String,
    items: Vec<TimelineItem>,
    log: Arc<Mutex<Vec<String>>>,
    post_err: Arc<Mutex<Option<String>>>,
    gate: Option<Arc<Gate>>,
    features: Vec<String>,
    custom_actions: Vec<(String, bool, String)>,
    review_actions: Vec<(String, bool, String)>,
    notifications: Vec<prm_core::Notification>,
    keybindings: Vec<(String, String)>,
    preflight: Option<prm_core::MergePreflight>,
    action_err: Arc<Mutex<Option<String>>>,
}

impl pr::PrFetcher for Fake {
    fn diff(&self, url: &str) -> Result<DiffResult, String> {
        self.log.lock().unwrap().push(format!("diff {url}"));
        if let Some(g) = &self.gate
            && g.calls.fetch_add(1, Ordering::SeqCst) == 0
        {
            let mut released = g.released.lock().unwrap();
            while !*released {
                released = g.cv.wait(released).unwrap();
            }
        }
        Ok(DiffResult {
            patch: self.patch.clone(),
            additions: 1,
            deletions: 1,
            files: 1,
        })
    }
    fn comments(&self, url: &str) -> Result<CommentsView, String> {
        self.log.lock().unwrap().push(format!("comments {url}"));
        Ok(CommentsView {
            pr: PrEntry {
                url: url.to_string(),
                ..Default::default()
            },
            items: self.items.clone(),
            unresolved_threads: 1,
        })
    }
    fn post_comment(&self, url: &str, body: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("post {url} {body}"));
        match &*self.post_err.lock().unwrap() {
            Some(e) => Err(e.clone()),
            None => Ok(()),
        }
    }
    fn reply(&self, url: &str, thread_id: &str, body: &str) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("reply {url} {thread_id} {body}"));
        match &*self.post_err.lock().unwrap() {
            Some(e) => Err(e.clone()),
            None => Ok(()),
        }
    }
    fn open(&self, url: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("open {url}"));
        Ok(())
    }
}

fn clear_preflight(url: &str) -> prm_core::MergePreflight {
    prm_core::MergePreflight {
        pr: PrEntry {
            url: url.to_string(),
            repo: "acme/api".into(),
            number: 0,
            ..Default::default()
        },
        feature: "alpha".into(),
        review_decision: "APPROVED".into(),
        state: "OPEN".into(),
        is_draft: false,
        mergeable: "MERGEABLE".into(),
        ci_category: "green".into(),
        check_count: 0,
        failing_checks: vec![],
        unresolved_count: 0,
        conflicting: false,
        hard_blocks: vec![],
        stack_blocked: false,
        blocked_by: 0,
        lowest_position_blocker: 0,
        blocking_prs: vec![],
        method: "merge".into(),
        delete_branch: false,
    }
}

fn fail(f: &Fake) -> Result<(), String> {
    match &*f.action_err.lock().unwrap() {
        Some(e) => Err(e.clone()),
        None => Ok(()),
    }
}

impl super::client::Client for Fake {
    fn approve(&self, url: &str, body: &str) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("approve {url} {body}"));
        hold(&self.gate);
        fail(self)
    }
    fn merge_preflight(&self, url: &str) -> Result<prm_core::MergePreflight, String> {
        self.log.lock().unwrap().push(format!("preflight {url}"));
        hold(&self.gate);
        Ok(self
            .preflight
            .clone()
            .unwrap_or_else(|| clear_preflight(url)))
    }
    fn merge(&self, url: &str, override_stack: bool) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("merge {url} override={override_stack}"));
        fail(self)
    }
    fn re_request(&self, url: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("rerequest {url}"));
        fail(self)
    }
    fn snooze_for(&self, url: &str, days: i64) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("snooze {url} {days}"));
        fail(self)
    }
    fn unsnooze(&self, url: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("unsnooze {url}"));
        fail(self)
    }
    fn mark_self_reviewed(&self, url: &str) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("self-reviewed {url}"));
        fail(self)
    }
    fn unmark_self_reviewed(&self, url: &str) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("unself-reviewed {url}"));
        fail(self)
    }
    fn mark_team_asked(&self, url: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("team-asked {url}"));
        fail(self)
    }
    fn untrack(&self, url: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("untrack {url}"));
        fail(self)
    }
    fn move_pr(&self, url: &str, to: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("move {url} {to}"));
        fail(self)
    }
    fn set_stack(&self, url: &str, position: i64) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("stack {url} {position}"));
        fail(self)
    }
    fn create_feature(&self, name: &str, urls: &[String]) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("create {name} {}", urls.join(" ")));
        fail(self)
    }
    fn add_prs(&self, feature: &str, urls: &[String]) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("add {feature} {}", urls.join(" ")));
        fail(self)
    }
    fn archive_feature(&self, name: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("archive {name}"));
        fail(self)
    }
    fn unarchive_feature(&self, name: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("unarchive {name}"));
        fail(self)
    }
    fn move_feature(&self, name: &str, delta: isize) -> Result<(), String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("move-feature {name} {delta}"));
        fail(self)
    }
    fn list_features(&self) -> Result<Vec<String>, String> {
        Ok(self.features.clone())
    }
    fn list_custom_actions(
        &self,
        _url: Option<&str>,
        _feature: Option<&str>,
    ) -> Result<Vec<(String, bool, String)>, String> {
        Ok(self.custom_actions.clone())
    }
    fn list_review_actions(&self) -> Result<Vec<(String, bool, String)>, String> {
        Ok(self.review_actions.clone())
    }
    fn open_config_file(&self, name: &str) -> Result<(), String> {
        self.log.lock().unwrap().push(format!("open-file {name}"));
        Ok(())
    }
    fn notification_history(&self) -> Result<super::client::NotifView, String> {
        Ok(super::client::NotifView {
            notifications: self.notifications.clone(),
            history_days: 3,
        })
    }
    fn action_log(&self, url: &str) -> Result<Vec<super::client::LogEntry>, String> {
        self.log.lock().unwrap().push(format!("log {url}"));
        let command = if self.log_command.is_empty() {
            "gh pr merge".to_string()
        } else {
            self.log_command.clone()
        };
        Ok(vec![super::client::LogEntry {
            ts: "2027-01-01T00:00:00Z".into(),
            event: "merge".into(),
            via: "keybinding".into(),
            rendered_command: command,
            ..Default::default()
        }])
    }
    fn daemon_status(&self) -> Result<super::client::DaemonStatus, String> {
        Ok(super::client::DaemonStatus::default())
    }
    fn poll_daemon(&self) -> Result<i32, String> {
        self.log.lock().unwrap().push("poll".to_string());
        fail(self).map(|()| 0)
    }
    fn keybindings(&self) -> Result<Vec<(String, String)>, String> {
        Ok(self.keybindings.clone())
    }
    fn prepare_action(
        &self,
        _url: Option<&str>,
        _feature: Option<&str>,
        name: &str,
    ) -> Result<super::client::PreparedAction, String> {
        Ok(super::client::PreparedAction {
            name: name.into(),
            level: "pr".into(),
            confirm: true,
            rendered: "echo ship".into(),
            entry: Default::default(),
        })
    }
    fn prepare_review_action(
        &self,
        _url: &str,
        name: &str,
    ) -> Result<super::client::PreparedAction, String> {
        let confirm = self
            .review_actions
            .iter()
            .find(|a| a.0 == name)
            .is_some_and(|a| a.1);
        Ok(super::client::PreparedAction {
            name: name.into(),
            level: "review".into(),
            confirm,
            rendered: format!("echo {name}"),
            entry: Default::default(),
        })
    }
    fn run_prepared(
        &self,
        action: &super::client::PreparedAction,
        _confirmed: bool,
    ) -> Result<String, String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("run-action {}", action.name));
        fail(self).map(|()| format!("action {} queued for pr", action.name))
    }
    fn run_keybinding(
        &self,
        _url: Option<&str>,
        _feature: Option<&str>,
        command: &str,
    ) -> Result<super::client::CommandResult, String> {
        self.log
            .lock()
            .unwrap()
            .push(format!("run-keybinding {command}"));
        fail(self).map(|()| super::client::CommandResult::default())
    }
}

fn settle(a: &mut App) {
    for _ in 0..500 {
        a.pump();
        if !a.pending_fetch() {
            return;
        }
        std::thread::sleep(std::time::Duration::from_millis(2));
    }
    panic!("fetch did not settle");
}

fn item(kind: &'static str, author: &str, body: &str) -> TimelineItem {
    TimelineItem {
        kind,
        author: author.to_string(),
        body: body.to_string(),
        ..Default::default()
    }
}

fn sample_items() -> Vec<TimelineItem> {
    vec![
        item(
            "comment",
            "ann",
            "# Heading\n\nSome **bold** and `code`.\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n[site](https://example.test/x)\n\n```\nraw <line>\n```",
        ),
        item("review", "rev", "looks fine"),
        TimelineItem {
            kind: "thread",
            thread_id: "T1".into(),
            path: "src/x.rs".into(),
            line: 42,
            author: "ann".into(),
            body: "please fix".into(),
            replies: vec![
                TimelineReply {
                    id: "r1".into(),
                    author: "ann".into(),
                    body: "please fix".into(),
                    created_at: Time::default(),
                    url: String::new(),
                },
                TimelineReply {
                    id: "r2".into(),
                    author: "rev".into(),
                    body: "on it".into(),
                    created_at: Time::default(),
                    url: String::new(),
                },
            ],
            ..Default::default()
        },
    ]
}

fn pr_app(name: &str, fake: Fake) -> (Dir, App) {
    let (d, mut a) = loaded(name);
    a.set_fetcher(Arc::new(fake));
    a.key(KeyCode::Enter);
    (d, a)
}

#[test]
fn pr_screen_tabs_and_diff_colors() {
    let fake = Fake {
        patch: "diff --git a/x b/x\n+added line\n-removed line\n@@ -1 +1 @@\n context\n".into(),
        ..Default::default()
    };
    let (_d, mut a) = pr_app("tabs", fake);
    let s = screen(&mut a, 120, 40);
    has(&s, &["Overview", "Diff", "Comments"]);
    a.key(KeyCode::Tab);
    settle(&mut a);
    let mut t = Terminal::new(TestBackend::new(120, 40)).unwrap();
    t.draw(|f| a.draw(f, now())).unwrap();
    let buf = t.backend().buffer().clone();
    let s2 = screen(&mut a, 120, 40);
    has(&s2, &["+added line", "-removed line", "@@ -1 +1 @@"]);
    let fg_of = |text: &str, at: usize| {
        let y = s2.lines().position(|l| l.contains(text)).unwrap() as u16;
        let x = s2.lines().nth(y as usize).unwrap().find(text).unwrap() + at;
        buf.cell((x as u16, y)).unwrap().fg
    };
    assert_eq!(fg_of("+added line", 0), style::GREEN);
    assert_eq!(fg_of("-removed line", 0), style::RED);
    a.key(KeyCode::BackTab);
    has(&screen(&mut a, 120, 40), &["Price rounding"]);
}

#[test]
fn comments_timeline_renders_markdown() {
    let fake = Fake {
        items: sample_items(),
        ..Default::default()
    };
    let (_d, mut a) = pr_app("md", fake);
    a.key(KeyCode::Tab);
    a.key(KeyCode::Tab);
    settle(&mut a);
    let s = screen(&mut a, 120, 60);
    has(
        &s,
        &[
            "Comments 3",
            "@ann",
            "Heading",
            "bold",
            "code",
            "• one",
            "• two",
            "site",
            "raw <line>",
            "@rev",
            "looks fine",
            "src/x.rs:42",
            "[unresolved]",
            "please fix",
            "on it",
        ],
    );
    assert!(s.contains("1") && s.contains("2"), "table cells in\n{s}");
}

#[test]
fn send_comment_then_reply_captures_url_and_thread() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        items: sample_items(),
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = pr_app("send", fake);
    a.key(KeyCode::Tab);
    a.key(KeyCode::Tab);
    settle(&mut a);
    a.key(KeyCode::Char('c'));
    typed(&mut a, "hello world");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    let url = "https://github.com/acme/api/pull/2";
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("post {url} hello world")),
        "{:?}",
        log.lock().unwrap()
    );
    // Latest item is the thread; Esc leaves typing, Enter opens the reply.
    a.key(KeyCode::Esc);
    a.key(KeyCode::Enter);
    typed(&mut a, "reply text");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("reply {url} T1 reply text")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn a_failed_send_keeps_the_typed_text() {
    let fake = Fake {
        items: sample_items(),
        post_err: Arc::new(Mutex::new(Some("boom send failed".into()))),
        ..Default::default()
    };
    let (_d, mut a) = pr_app("keeps", fake);
    a.key(KeyCode::Tab);
    a.key(KeyCode::Tab);
    settle(&mut a);
    a.key(KeyCode::Char('c'));
    typed(&mut a, "keep me");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    let s = screen(&mut a, 120, 60);
    has(&s, &["keep me", "boom send failed"]);
}

#[test]
fn a_stale_diff_response_is_discarded() {
    let gate = Arc::new(Gate {
        released: Mutex::new(false),
        cv: Condvar::new(),
        calls: AtomicUsize::new(0),
    });
    let fake = Fake {
        patch: "+fresh patch\n".into(),
        gate: Some(gate.clone()),
        ..Default::default()
    };
    let (_d, mut a) = pr_app("stale", fake);
    a.key(KeyCode::Tab);
    // The first fetch is still blocked in the fake.
    assert!(a.pending_fetch());
    a.key(KeyCode::Esc);
    assert!(a.stack.is_empty(), "esc drops the PR screen and its diff");
    *gate.released.lock().unwrap() = true;
    gate.cv.notify_all();
    settle(&mut a);
    a.key(KeyCode::Enter);
    a.key(KeyCode::Tab);
    settle(&mut a);
    has(&screen(&mut a, 120, 40), &["+fresh patch"]);
}

#[test]
fn escape_sequences_are_stripped_from_remote_text() {
    assert_eq!(strip_escapes("\x1b[31mred\x1b[0m"), "red");
    assert_eq!(strip_escapes("a\u{7}b\u{0}c"), "abc");
    assert_eq!(
        strip_escapes("\x1b]8;;https://x.test\u{7}link\x1b]8;;\u{7}"),
        "link"
    );
    let fake = Fake {
        patch: "\x1b[31m+BADPOISON\x1b[0m plain\n".into(),
        items: vec![item("comment", "ann", "\x1b[31mPOISONBODY\x1b[0m text")],
        ..Default::default()
    };
    let (_d, mut a) = pr_app("esc", fake);
    a.key(KeyCode::Tab);
    settle(&mut a);
    let s = screen(&mut a, 120, 40);
    has(&s, &["BADPOISON"]);
    assert!(!s.contains('\u{1b}'), "escape in diff:\n{s:?}");
    a.key(KeyCode::Tab);
    settle(&mut a);
    let s = screen(&mut a, 120, 40);
    has(&s, &["POISONBODY"]);
    assert!(!s.contains('\u{1b}'), "escape in comments:\n{s:?}");
}

#[test]
fn o_opens_the_selected_pr_in_the_browser_from_the_inbox() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = loaded("o-home");
    a.set_fetcher(Arc::new(fake));
    a.key(KeyCode::Char('o'));
    assert!(
        log.lock().unwrap().iter().any(|l| l.starts_with("open ")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn o_opens_the_selected_pr_in_the_browser_from_a_feature() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = loaded("o-feature");
    a.set_fetcher(Arc::new(fake));
    a.key(KeyCode::Tab);
    a.key(KeyCode::Tab);
    a.key(KeyCode::Enter);
    assert!(matches!(a.stack.last(), Some(Screen::Feature { .. })));
    a.key(KeyCode::Char('o'));
    assert!(log.lock().unwrap().iter().any(|l| l.starts_with("open ")));
}

#[test]
fn an_oversize_diff_is_capped_and_offers_the_browser() {
    let patch = "+0123456789\n".repeat(200_000);
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        patch,
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = pr_app("big", fake);
    a.key(KeyCode::Tab);
    settle(&mut a);
    let s = screen(&mut a, 120, 40);
    has(&s, &["too large", "open in browser"]);
    let retained = match a.stack.last() {
        Some(Screen::Pr(pr)) => pr.retained_diff_lines(),
        _ => 0,
    };
    assert!(retained <= pr::MAX_DIFF_LINES, "retained {retained}");
    assert!(retained > 0);
    a.key(KeyCode::Char('o'));
    assert!(
        log.lock().unwrap().iter().any(|l| l.starts_with("open ")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn comments_with_200_items_open_at_the_latest() {
    let items: Vec<TimelineItem> = (1..=200)
        .map(|n| item("comment", "ann", &format!("message {n:03}")))
        .collect();
    let fake = Fake {
        items,
        ..Default::default()
    };
    let (_d, mut a) = pr_app("many", fake);
    a.key(KeyCode::Tab);
    a.key(KeyCode::Tab);
    settle(&mut a);
    let s = screen(&mut a, 120, 40);
    has(&s, &["Comments 200", "message 200"]);
    a.key(KeyCode::Char('g'));
    has(&screen(&mut a, 120, 40), &["message 001"]);
}

/// The first screen line that carries the selection bar.
fn bar_line(s: &str) -> Option<String> {
    s.lines().find(|l| l.contains('┃')).map(str::to_string)
}

/// Opens the Comments tab of a PR with `items`, at the latest comment.
fn comments_app(name: &str, items: Vec<TimelineItem>) -> (Dir, App) {
    let (d, mut a) = pr_app(
        name,
        Fake {
            items,
            ..Default::default()
        },
    );
    a.key(KeyCode::Tab);
    a.key(KeyCode::Tab);
    settle(&mut a);
    (d, a)
}

/// Items: a 30-paragraph comment, then three short ones.
fn tall_app(name: &str) -> (Dir, App) {
    let body = (1..=30)
        .map(|n| format!("para {n:02}"))
        .collect::<Vec<_>>()
        .join("\n\n");
    comments_app(
        name,
        vec![
            item("comment", "ann", &body),
            item("comment", "bo", "short one"),
            item("comment", "cy", "short two"),
            item("comment", "dee", "short three"),
        ],
    )
}

#[test]
fn selection_bar_moves_with_k() {
    let (_d, mut a) = comments_app(
        "bar",
        vec![
            item("comment", "ann", "ann says hi"),
            item("comment", "bo", "bo says hi"),
            item("comment", "cy", "cy says hi"),
        ],
    );
    assert!(bar_line(&screen(&mut a, 120, 40)).unwrap().contains("@cy"));
    a.key(KeyCode::Char('k'));
    let s = screen(&mut a, 120, 40);
    assert!(bar_line(&s).unwrap().contains("@bo"), "{s}");
    assert!(
        !s.lines().any(|l| l.contains('┃') && l.contains("@cy")),
        "{s}"
    );
}

#[test]
fn j_reaches_every_line_of_a_tall_comment() {
    let (_d, mut a) = tall_app("tall-down");
    screen(&mut a, 120, 30);
    a.key(KeyCode::Char('g'));
    let mut seen = String::new();
    for _ in 0..80 {
        seen += &screen(&mut a, 120, 30);
        a.key(KeyCode::Char('j'));
    }
    for n in 1..=30 {
        has(&seen, &[&format!("para {n:02}")]);
    }
}

#[test]
fn switch_tab_to_comments_opens_the_latest_in_view() {
    let items: Vec<TimelineItem> = (1..=200)
        .map(|n| item("comment", "ann", &format!("message {n:03}")))
        .collect();
    let (_d, mut a) = pr_app(
        "switch-to",
        Fake {
            items,
            ..Default::default()
        },
    );
    a.switch_tab_to(2);
    settle(&mut a);
    let s = screen(&mut a, 120, 40);
    has(&s, &["message 200"]);
    assert!(bar_line(&s).unwrap().contains("@ann"), "{s}");
}

#[test]
fn k_reaches_every_line_of_a_tall_comment() {
    let (_d, mut a) = tall_app("tall-up");
    screen(&mut a, 120, 30);
    a.key(KeyCode::Char('G'));
    let mut seen = String::new();
    for _ in 0..80 {
        seen += &screen(&mut a, 120, 30);
        a.key(KeyCode::Up);
    }
    for n in 1..=30 {
        has(&seen, &[&format!("para {n:02}")]);
    }
}

#[test]
fn wheel_notch_moves_the_view_three_lines() {
    let (_d, mut a) = tall_app("wheel-notch");
    screen(&mut a, 120, 30);
    a.key(KeyCode::Char('g'));
    let ev = |a: &mut App, kind| {
        screen(a, 120, 30);
        a.mouse(MouseEvent {
            kind,
            column: 5,
            row: 5,
            modifiers: KeyModifiers::NONE,
        });
    };
    let before: Vec<String> = screen(&mut a, 120, 30)
        .lines()
        .map(str::to_string)
        .collect();
    ev(&mut a, MouseEventKind::ScrollDown);
    let after_s = screen(&mut a, 120, 30);
    let after: Vec<String> = after_s.lines().map(str::to_string).collect();
    // The timeline sits between the tab line and the composer's top border.
    let first = before.iter().position(|l| l.contains("Overview")).unwrap() + 1;
    let end = before.iter().position(|l| l.contains('╭')).unwrap();
    // Every timeline row moves up by exactly 3.
    for r in first..end - 3 {
        assert_eq!(
            after[r],
            before[r + 3],
            "row {r} after one notch\n{after_s}"
        );
    }
    let bar = bar_line(&after_s).expect("bar still drawn");
    assert!(!bar.contains("@bo") && !bar.contains("@dee"), "{after_s}");
    assert!(after_s.lines().any(|l| l.contains('┃')), "{after_s}");
}

#[test]
fn enter_after_a_far_wheel_replies_to_a_visible_comment() {
    let items = (1..=12)
        .map(|n| TimelineItem {
            kind: "thread",
            thread_id: format!("T{n}"),
            path: "src/x.rs".into(),
            line: n,
            author: format!("u{n:02}"),
            body: format!("note {n}"),
            ..Default::default()
        })
        .collect();
    let (_d, mut a) = comments_app("wheel-far", items);
    for _ in 0..10 {
        screen(&mut a, 120, 30);
        a.mouse(MouseEvent {
            kind: MouseEventKind::ScrollUp,
            column: 5,
            row: 5,
            modifiers: KeyModifiers::NONE,
        });
    }
    let s = screen(&mut a, 120, 30);
    let bar = bar_line(&s).expect("bar on a visible comment");
    let at = bar.find('@').expect("bar header has an author");
    let who = bar[at..at + 4].to_string();
    assert_ne!(who, "@u12", "{s}");
    a.key(KeyCode::Enter);
    has(&screen(&mut a, 120, 30), &[&format!("reply to {who}")]);
}

// --- Task 6: palette, dialogs, screens --------------------------------------

fn action_app(name: &str, fake: Fake) -> (Dir, App) {
    let (d, mut a) = loaded(name);
    a.set_fetcher(Arc::new(fake));
    // The notification history is read on reload, so reload once the fetcher is set.
    a.reload(now());
    (d, a)
}

fn palette_exec(a: &mut App, query: &str) {
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    typed(a, query);
    a.key(KeyCode::Enter);
}

const URL2: &str = "https://github.com/acme/api/pull/2";

#[test]
fn palette_filters_by_context() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6ctx", fake);
    // A PR (#2) is selected: PR-scoped commands are offered.
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    has(&screen(&mut a, 120, 50), &["Approve…", "Merge…", "Untrack"]);
    a.key(KeyCode::Esc);
    // On the Features tab with a card selected, PR-only commands vanish.
    features_tab(&mut a);
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    let s = screen(&mut a, 120, 50);
    has(&s, &["Archive feature", "Add PRs…"]);
    lacks(&s, &["Approve…", "Merge…"]);
}

#[test]
fn approve_composer_submits() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6approve", fake);
    palette_exec(&mut a, "approve");
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["approve", "ctrl+s submit"]);
    typed(&mut a, "nice work");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("approve {URL2} nice work")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn merge_confirm_and_stack_override() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6merge", fake);
    a.key(KeyCode::Char('m'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["merge", "y merge"]);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("merge {URL2} override=false")),
        "{:?}",
        log.lock().unwrap()
    );

    // Stack-blocked: needs a second confirm to override.
    let mut pf = clear_preflight(URL2);
    pf.stack_blocked = true;
    pf.blocked_by = 1;
    let log2 = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log2.clone(),
        preflight: Some(pf),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6merge2", fake);
    a.key(KeyCode::Char('m'));
    settle(&mut a);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["merge anyway?"]);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log2.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("merge {URL2} override=true")),
        "{:?}",
        log2.lock().unwrap()
    );
}

#[test]
fn untrack_confirm_and_cancel() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6untrack", fake);
    a.key(KeyCode::Char('x'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["untrack", "y confirm"]);
    a.key(KeyCode::Esc);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .all(|l| !l.starts_with("untrack ")),
        "{:?}",
        log.lock().unwrap()
    );
    a.key(KeyCode::Char('x'));
    settle(&mut a);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("untrack {URL2}")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn rerequest_confirm() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6rereq", fake);
    palette_exec(&mut a, "rerequest");
    settle(&mut a);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("rerequest {URL2}")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn snooze_menu_and_custom_days() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6snooze", fake);
    a.key(KeyCode::Char('z'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["1h", "custom days…"]);
    a.key(KeyCode::Char('j')); // 1d
    a.key(KeyCode::Enter);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("snooze {URL2} 1")),
        "{:?}",
        log.lock().unwrap()
    );
    a.key(KeyCode::Char('z'));
    settle(&mut a);
    keys(
        &mut a,
        &[KeyCode::Char('j'), KeyCode::Char('j'), KeyCode::Char('j')],
    );
    a.key(KeyCode::Enter); // custom days…
    typed(&mut a, "3");
    a.key(KeyCode::Enter);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("snooze {URL2} 3")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn new_feature_prompt_and_paste() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6newfeat", fake);
    a.key(KeyCode::Char('n'));
    settle(&mut a);
    typed(&mut a, "Cool thing");
    a.key(KeyCode::Enter);
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["paste PR URLs"]);
    a.paste("https://github.com/acme/api/pull/99\n");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l.starts_with("create Cool thing https://github.com/acme/api/pull/99")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn add_prs_multi() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6addprs", fake);
    a.key(KeyCode::Char('p'));
    has(&screen(&mut a, 120, 50), &["add PRs to feature"]);
    a.paste("https://github.com/acme/api/pull/77\n");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "add Checkout revamp https://github.com/acme/api/pull/77"),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn move_picker() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        features: vec!["alpha".into(), "beta".into()],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6move", fake);
    a.key(KeyCode::Char('f'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["move", "alpha"]);
    a.key(KeyCode::Enter);
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("move {URL2} alpha")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn palette_opens_config_and_tracking_files() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6openfiles", fake);
    palette_exec(&mut a, "open config");
    settle(&mut a);
    palette_exec(&mut a, "open tracking");
    settle(&mut a);
    let log = log.lock().unwrap();
    assert!(log.iter().any(|l| l == "open-file config.yaml"), "{log:?}");
    assert!(
        log.iter().any(|l| l == "open-file tracking.yaml"),
        "{log:?}"
    );
}

#[test]
fn archive_unarchive_confirm() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6archive", fake);
    features_tab(&mut a);
    palette_exec(&mut a, "archive feature");
    settle(&mut a);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l.starts_with("archive Checkout revamp")),
        "{:?}",
        log.lock().unwrap()
    );
    // An active feature is not offered Unarchive; an archived one is hidden from the tree.
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    lacks(&screen(&mut a, 120, 50), &["Unarchive feature"]);
    a.key(KeyCode::Esc);
    a.open_confirm("unarchive", "", "Shelved");
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock().unwrap().iter().any(|l| l == "unarchive Shelved"),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn custom_action_menu_runs_through_seam() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        custom_actions: vec![("ship-it".into(), true, String::new())],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6custom", fake);
    a.key(KeyCode::Char('u'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["ship-it", "[confirm]"]);
    a.key(KeyCode::Enter);
    settle(&mut a);
    has(
        &screen(&mut a, 120, 50),
        &["run custom action", "y confirm"],
    );
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "run-action ship-it"),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn custom_action_menu_shows_the_label_and_runs_the_id() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        custom_actions: vec![("ping-slack".into(), true, "Ping reviewer (Slack)".into())],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6label", fake);
    a.key(KeyCode::Char('u'));
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["Ping reviewer (Slack)"]);
    a.key(KeyCode::Enter);
    settle(&mut a);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "run-action ping-slack"),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn quit_confirm_requires_y() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6quit", fake);
    palette_exec(&mut a, "quit");
    a.key(KeyCode::Enter); // reflex guard: Enter never quits
    assert!(!a.quit);
    a.key(KeyCode::Char('y'));
    assert!(a.quit);
}

#[test]
fn help_daemon_log_notification_screens() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        notifications: vec![prm_core::Notification {
            ts: chrono::DateTime::parse_from_rfc3339("2026-12-12T12:44:00Z").unwrap(),
            title: "Merge window".into(),
            body: "PR is ready".into(),
            pr_url: URL2.into(),
            feature: String::new(),
            source: "notify".into(),
            action: String::new(),
            event: "merge".into(),
            scope: String::new(),
            schedule: String::new(),
            via: "keybinding".into(),
        }],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6screens", fake);
    a.key(KeyCode::Char('?'));
    has(&screen(&mut a, 120, 50), &["keymap"]);
    a.key(KeyCode::Esc);
    a.key(KeyCode::Char('D'));
    has(&screen(&mut a, 120, 50), &["daemon"]);
    a.key(KeyCode::Esc);
    a.key(KeyCode::Char('L'));
    has(&screen(&mut a, 120, 50), &["actions.log"]);
    a.key(KeyCode::Esc);
    a.key(KeyCode::Char('N'));
    has(&screen(&mut a, 120, 50), &["Notifications", "Merge window"]);
    a.key(KeyCode::Char('/'));
    typed(&mut a, "ready");
    has(&screen(&mut a, 120, 50), &["Merge window"]);
    a.key(KeyCode::Enter); // exit search
    a.key(KeyCode::Enter); // open the selected notification
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("open {URL2}")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn jk_reorder_features() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6jk", fake);
    features_tab(&mut a);
    a.key(KeyCode::Char('K'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "move-feature Checkout revamp -1"),
        "{:?}",
        log.lock().unwrap()
    );
    a.key(KeyCode::Char('J'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "move-feature Checkout revamp 1"),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn reload_while_confirm_open_keeps_url() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6reload", fake);
    a.key(KeyCode::Char('x')); // untrack confirm captures URL2
    // Selection context changes underneath (simulates a reload).
    a.set(Inbox::default(), None);
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("untrack {URL2}")),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn header_ready_blocked_counts() {
    let mut p = pr(1, "ready pr");
    p.status = "ready_to_merge".into();
    p.snapshot_present = true;
    let mut b = pr(2, "blocked pr");
    b.stack_blocked = true;
    let inbox = Inbox {
        ship: vec![row("R", RowKind::Pr, vec![p])],
        waiting: vec![row("B", RowKind::Pr, vec![b])],
        ..Default::default()
    };
    let a = app(inbox);
    assert_eq!(a.header_counts(), (1, 1));
}

/// Draws at an injected clock, so tests need no sleeps.
fn screen_at(a: &mut App, w: u16, h: u16, at: Instant) -> String {
    let mut t = Terminal::new(TestBackend::new(w, h)).unwrap();
    t.draw(|f| a.draw_at(f, now(), at)).unwrap();
    let buf = t.backend().buffer();
    buf.content
        .chunks((w as usize).max(1))
        .map(|line| line.iter().map(|c| c.symbol()).collect::<String>() + "\n")
        .collect()
}

/// A clock for a test: the marquee restarts at its head on the next draw.
fn clock(a: &mut App) -> Instant {
    a.marquee_focus.clear();
    Instant::now()
}

/// Screens at each marquee step for a while, from `t0`.
fn screens_over_time(a: &mut App, t0: Instant, w: u16, h: u16) -> Vec<String> {
    (0..300)
        .map(|k| screen_at(a, w, h, t0 + MARQUEE_STEP * k))
        .collect()
}

#[track_caller]
fn tail_shows_later(a: &mut App, t0: Instant, w: u16, h: u16, tail: &str) {
    let screens = screens_over_time(a, t0, w, h);
    assert!(
        !screens[0].contains(tail),
        "tail shows at the head:\n{}",
        screens[0]
    );
    assert!(
        screens.iter().any(|s| s.contains(tail)),
        "tail {tail:?} never shows"
    );
}

#[test]
fn marquee_offset_holds_scrolls_and_wraps() {
    let ms = |n: u64| Duration::from_millis(n);
    // Over 10 columns: 1.2 s held at the head, 2 s of scroll, 1.2 s at the tail, then the head.
    assert_eq!(marquee_offset(ms(0), 10), 0);
    assert_eq!(marquee_offset(ms(1199), 10), 0, "head hold");
    assert_eq!(
        marquee_offset(ms(1200), 10),
        1,
        "scroll starts after the hold"
    );
    assert_eq!(marquee_offset(ms(2000), 10), 5, "middle");
    assert_eq!(marquee_offset(ms(2999), 10), 9);
    assert_eq!(marquee_offset(ms(3000), 10), 10, "tail");
    assert_eq!(marquee_offset(ms(4199), 10), 10, "tail hold");
    assert_eq!(marquee_offset(ms(4200), 10), 0, "jump back to the head");
    assert_eq!(marquee_offset(ms(5400), 10), 1, "and scroll again");
}

#[test]
fn marquee_cell_wide_chars_keep_width() {
    // 26 columns of wide characters; the window is 7 columns.
    let s = "漢字かなカナ😀テスト終わり";
    let at = |ms: u64| marquee_cell(s, 7, Duration::from_millis(ms));
    assert_eq!(at(0), "漢字か…", "head is cut as `cell` cuts it");
    assert_eq!(
        at(1200),
        " 字かな",
        "a wide character cut at the start is one space"
    );
    assert_eq!(
        at(4800),
        " 終わり",
        "tail reads, one space for the cut wide character"
    );
    for k in 0..200 {
        let w = at(k * 200).width();
        assert_eq!(w, 7, "step {k} is {w} columns");
    }
}

#[test]
fn marquee_scrolls_selected_row() {
    let title = "the quick brown fox jumps over the lazy dog again and again ZQXEND";
    let inbox = Inbox {
        reply: vec![single(9, title)],
        ..Default::default()
    };
    let mut a = app(inbox);
    let t0 = clock(&mut a);
    tail_shows_later(&mut a, t0, 60, 20, "ZQXEND");
}

#[test]
fn marquee_features_card_name_scrolls() {
    let (_d, mut a) = loaded("marq_feat");
    features_tab(&mut a);
    a.features[0].name = "Checkout revamp for the whole long rollout ZQXEND".into();
    let t0 = clock(&mut a);
    tail_shows_later(&mut a, t0, 60, 20, "ZQXEND");
}

#[test]
fn marquee_feature_tree_pr_title_scrolls() {
    let (_d, mut a) = loaded("marq_tree");
    features_tab(&mut a);
    a.features[0].repos[0].prs[0].title = "a pull request title that is far too long ZQXEND".into();
    a.key(KeyCode::Enter);
    let t0 = clock(&mut a);
    tail_shows_later(&mut a, t0, 60, 20, "ZQXEND");
}

#[test]
fn marquee_notification_title_and_body_scroll() {
    let long = |tail: &str| {
        format!(
            "{} {tail}",
            "a notification sentence that runs on and on and on and on and on"
        )
    };
    let fake = Fake {
        notifications: vec![prm_core::Notification {
            ts: chrono::DateTime::parse_from_rfc3339("2026-12-12T12:44:00Z").unwrap(),
            title: long("ZQXTITLE"),
            body: long("ZQXBODY"),
            pr_url: URL2.into(),
            feature: String::new(),
            source: "notify".into(),
            action: String::new(),
            event: "merge".into(),
            scope: String::new(),
            schedule: String::new(),
            via: "keybinding".into(),
        }],
        ..Default::default()
    };
    let (_d, mut a) = action_app("marq_notif", fake);
    a.key(KeyCode::Char('N'));
    let t0 = clock(&mut a);
    let screens = screens_over_time(&mut a, t0, 60, 24);
    for tail in ["ZQXTITLE", "ZQXBODY"] {
        assert!(!screens[0].contains(tail), "{tail} shows at the head");
        assert!(
            screens.iter().any(|s| s.contains(tail)),
            "{tail} never shows"
        );
    }
}

#[test]
fn marquee_pr_header_title_scrolls() {
    let (_d, mut a) = pr_app("marq_hdr", Fake::default());
    if let Some(Screen::Pr(p)) = a.stack.last_mut() {
        p.view.title = "a pull request title that is far too long for the header ZQXEND".into();
        p.view.snapshot_present = true;
    }
    // The overview body wraps the same title, so only the header line is checked.
    let header = |s: &str| {
        s.lines()
            .find(|l| l.contains('‹'))
            .unwrap_or("")
            .to_string()
    };
    let t0 = clock(&mut a);
    let screens = screens_over_time(&mut a, t0, 60, 20);
    assert!(!header(&screens[0]).contains("ZQXEND"), "{}", screens[0]);
    assert!(
        screens.iter().any(|s| header(s).contains("ZQXEND")),
        "header title never shows the tail"
    );
}

#[test]
fn marquee_stops_behind_an_overlay_and_when_nothing_overflows() {
    let long = "the quick brown fox jumps over the lazy dog again and again ZQXEND";
    let mut a = app(Inbox {
        reply: vec![single(9, long)],
        ..Default::default()
    });
    let t0 = clock(&mut a);
    screen_at(&mut a, 60, 20, t0);
    assert!(a.animating(), "a long selected title moves");
    a.key(KeyCode::Char('?'));
    screen_at(&mut a, 60, 20, t0);
    assert!(!a.animating(), "no movement behind the help overlay");
    a.key(KeyCode::Esc);

    let mut short = app(Inbox {
        reply: vec![single(9, "short title")],
        ..Default::default()
    });
    let t0 = clock(&mut short);
    screen_at(&mut short, 60, 20, t0);
    assert!(!short.animating(), "nothing overflows, so no redraws");
}

#[test]
fn marquee_restarts_when_the_selection_changes() {
    let long = "the quick brown fox jumps over the lazy dog again and again ZQXEND";
    let mut a = app(Inbox {
        reply: vec![single(9, long), single(10, "short")],
        ..Default::default()
    });
    let t0 = clock(&mut a);
    let head = screen_at(&mut a, 60, 20, t0);
    let later = screen_at(&mut a, 60, 20, t0 + MARQUEE_STEP * 40);
    assert_ne!(head, later, "the marquee moved");
    let t1 = t0 + MARQUEE_STEP * 40;
    a.key(KeyCode::Down);
    screen_at(&mut a, 60, 20, t1);
    a.key(KeyCode::Up);
    assert_eq!(
        screen_at(&mut a, 60, 20, t1),
        head,
        "a new selection starts at the head"
    );
}

#[test]
fn oversize_diff_notice_shows_real_total_lines() {
    let patch = "+0123456789\n".repeat(12_000);
    let fake = Fake {
        patch,
        ..Default::default()
    };
    let (_d, mut a) = pr_app("bigreal", fake);
    a.key(KeyCode::Tab);
    settle(&mut a);
    let s = screen(&mut a, 120, 40);
    assert!(s.contains("of 12000 lines"), "{s}");
}

#[test]
fn custom_keybinding_runs_from_config() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        keybindings: vec![("w".into(), "echo hi".into())],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6kbnd", fake);
    a.key(KeyCode::Char('w'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "run-keybinding echo hi"),
        "{:?}",
        log.lock().unwrap()
    );
}

/// Blocks the first call that passes through `gate` until the test releases it.
fn hold(gate: &Option<Arc<Gate>>) {
    if let Some(g) = gate
        && g.calls.fetch_add(1, Ordering::SeqCst) == 0
    {
        let mut released = g.released.lock().unwrap();
        while !*released {
            released = g.cv.wait(released).unwrap();
        }
    }
}

fn release(gate: &Arc<Gate>) {
    *gate.released.lock().unwrap() = true;
    gate.cv.notify_all();
}

fn new_gate() -> Arc<Gate> {
    Arc::new(Gate {
        released: Mutex::new(false),
        cv: Condvar::new(),
        calls: AtomicUsize::new(0),
    })
}

#[test]
fn merge_dialog_checks_in_background_and_y_waits() {
    let gate = new_gate();
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        gate: Some(gate.clone()),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6bgmerge", fake);
    a.key(KeyCode::Char('m'));
    // The preflight is blocked in the fake; the dialog is open and says so.
    has(&screen(&mut a, 120, 50), &["checking..."]);
    assert!(a.pending_fetch());
    a.key(KeyCode::Char('y'));
    assert!(
        !log.lock().unwrap().iter().any(|l| l.starts_with("merge ")),
        "y before the preflight must not merge: {:?}",
        log.lock().unwrap()
    );
    release(&gate);
    settle(&mut a);
    has(&screen(&mut a, 120, 50), &["y merge"]);
}

#[test]
fn late_preflight_for_a_closed_dialog_is_dropped() {
    let gate = new_gate();
    let fake = Fake {
        gate: Some(gate.clone()),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6latepf", fake);
    a.key(KeyCode::Char('m'));
    a.key(KeyCode::Esc);
    assert!(a.overlay.is_none());
    release(&gate);
    settle(&mut a);
    assert!(
        a.overlay.is_none(),
        "a late preflight must not reopen the dialog"
    );
}

#[test]
fn approve_failure_keeps_the_typed_text() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        ..Default::default()
    };
    let err = fake.action_err.clone();
    *err.lock().unwrap() = Some("GraphQL: review rejected".into());
    let (_d, mut a) = action_app("t6approvefail", fake);
    palette_exec(&mut a, "approve");
    typed(&mut a, "nice work");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    settle(&mut a);
    let s = screen(&mut a, 120, 50);
    has(&s, &["nice work", "GraphQL: review rejected"]);
    assert!(
        a.overlay.is_some(),
        "the composer stays open after a failed approve"
    );
}

#[test]
fn second_approve_is_blocked_while_the_first_is_in_flight() {
    let gate = new_gate();
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        gate: Some(gate.clone()),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6doubleapprove", fake);
    palette_exec(&mut a, "approve");
    typed(&mut a, "lgtm");
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    assert!(a.pending_fetch());
    assert_eq!(a.notice.as_deref(), Some("working..."));
    a.key_mods(KeyCode::Char('s'), KeyModifiers::CONTROL);
    typed(&mut a, "!");
    release(&gate);
    settle(&mut a);
    let approves: Vec<String> = log
        .lock()
        .unwrap()
        .iter()
        .filter(|l| l.starts_with("approve "))
        .cloned()
        .collect();
    assert_eq!(approves.len(), 1, "{approves:?}");
    assert!(approves[0].ends_with("lgtm"), "{approves:?}");
    assert!(a.overlay.is_none());
}

#[test]
fn ctrl_and_function_key_bindings_run() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        keybindings: vec![
            ("ctrl+x".into(), "echo ctrl".into()),
            ("f5".into(), "echo f5".into()),
        ],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t6ctrlkb", fake);
    a.key_mods(KeyCode::Char('x'), KeyModifiers::CONTROL);
    a.key(KeyCode::F(5));
    settle(&mut a);
    let mut ran: Vec<String> = log
        .lock()
        .unwrap()
        .iter()
        .filter(|l| l.starts_with("run-keybinding"))
        .cloned()
        .collect();
    // Each run is its own background thread, so the order of the two is not fixed.
    ran.sort();
    assert_eq!(ran, ["run-keybinding echo ctrl", "run-keybinding echo f5"]);
}

#[test]
fn remote_title_escape_payload_is_not_rendered() {
    // Review regression: ratatui drops the ESC byte, but the payload stayed visible.
    let evil = "Fix \x1b]0;PWNED\x07 and \x1b[2J layout";
    let inbox = Inbox {
        reply: vec![single(142, evil)],
        ..Default::default()
    };
    let s = screen(&mut app(inbox), 100, 30);
    assert!(s.contains("Fix"), "title missing in\n{s}");
    assert!(!s.contains("PWNED"), "OSC payload rendered in\n{s}");
    assert!(!s.contains("2J"), "CSI payload rendered in\n{s}");
}

#[test]
fn overview_title_escape_payload_is_not_rendered() {
    // Review regression: the PR overview wrapped the raw title, so an OSC payload showed.
    let dir = std::env::temp_dir().join(format!("prm-tui-osc-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    std::fs::write(dir.join("tracking.yaml"), TRACKING).unwrap();
    // YAML double-quoted, so \u001b is an escape byte once parsed.
    let state = STATE.replace(
        "title: Price rounding",
        "title: \"Price \\u001b]0;PWNED\\u0007 rounding\"",
    );
    std::fs::write(dir.join("state.yaml"), state).unwrap();
    let _guard = Dir(dir.clone());
    let mut a = App::new(dir.clone());
    a.reload(now());
    a.key(KeyCode::Enter);
    let s = screen(&mut a, 120, 100);
    assert!(s.contains("Price"), "title missing in\n{s}");
    assert!(!s.contains("PWNED"), "OSC payload rendered in\n{s}");
}

#[test]
fn notification_text_escape_payload_is_not_rendered() {
    // Review regression: notification text carries remote PR titles, and the row
    // printed the OSC payload as visible text.
    let fake = Fake {
        notifications: vec![prm_core::Notification {
            ts: chrono::DateTime::parse_from_rfc3339("2026-12-12T12:44:00Z").unwrap(),
            title: "Merge window".into(),
            body: "ready \x1b]0;PWNED\x07 now".into(),
            pr_url: URL2.into(),
            feature: String::new(),
            source: "notify".into(),
            action: String::new(),
            event: "merge".into(),
            scope: String::new(),
            schedule: String::new(),
            via: "keybinding".into(),
        }],
        ..Default::default()
    };
    let (_d, mut a) = action_app("t-notif-esc", fake);
    a.key(KeyCode::Char('N'));
    let s = screen(&mut a, 120, 50);
    assert!(s.contains("Merge window"), "row missing in\n{s}");
    assert!(!s.contains("PWNED"), "OSC payload rendered in\n{s}");
}

#[test]
fn action_log_command_escape_payload_is_not_rendered() {
    // Review regression: the log header printed the rendered command (it holds PR
    // titles) without stripping escapes.
    let fake = Fake {
        log_command: "echo \x1b]0;PWNED\x07 done".into(),
        ..Default::default()
    };
    let (_d, mut a) = action_app("t-log-esc", fake);
    a.key(KeyCode::Char('L'));
    let s = screen(&mut a, 120, 50);
    assert!(s.contains("echo"), "log header missing in\n{s}");
    assert!(!s.contains("PWNED"), "OSC payload rendered in\n{s}");
}

// --- overlays, footer and help ---

/// The text of each row of a buffer, one symbol per cell.
fn grid(buf: &ratatui::buffer::Buffer) -> Vec<Vec<String>> {
    let w = buf.area.width as usize;
    buf.content()
        .chunks(w)
        .map(|row| row.iter().map(|c| c.symbol().to_string()).collect())
        .collect()
}

#[test]
fn a_modal_clears_the_screen_behind_it() {
    let mut a = app(sample());
    let area = ratatui::layout::Rect::new(0, 0, 100, 30);
    let mut buf = ratatui::buffer::Buffer::with_lines(vec!["X".repeat(100); 30]);
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    a.draw_overlay(&mut buf, area, now());
    let g = grid(&buf);
    let top = g
        .iter()
        .position(|row| row.concat().contains("╭─ commands"))
        .expect("modal title");
    let x0 = g[top].iter().position(|c| c == "╭").unwrap();
    let x1 = g[top].iter().rposition(|c| c == "╮").unwrap();
    let bottom = (top..30).find(|&y| g[y][x0] == "╰").expect("modal bottom");
    for row in &g[top..=bottom] {
        assert!(
            !row[x0..=x1].iter().any(|c| c == "X"),
            "background showed through:\n{}",
            row.concat()
        );
    }
}

#[test]
fn palette_offers_only_what_applies_and_shows_keys() {
    let (_d, mut a) = action_app("t12palette", Fake::default());
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    let s = screen(&mut a, 120, 50);
    // PR #2 is already self-reviewed in the fixture: Unmark, not Mark.
    has(&s, &["Unmark self-reviewed", "Snooze…"]);
    lacks(&s, &["Unsnooze", "Unarchive feature"]);
    let row = s.lines().find(|l| l.contains("Snooze…")).unwrap();
    let row = row.trim_end_matches([' ', '│']);
    assert!(
        row.ends_with(" z"),
        "shortcut not at the right edge: {row:?}"
    );
    // Typing filters the list; the modal keeps the same keys.
    typed(&mut a, "merge");
    let s = screen(&mut a, 120, 50);
    has(&s, &["Merge…"]);
    lacks(&s, &["Snooze…"]);
}

#[test]
fn an_open_overlay_puts_its_keys_in_the_footer() {
    let mut a = app(sample());
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    let s = screen(&mut a, 120, 40);
    let footer = s.lines().last().unwrap();
    assert!(
        footer.contains("type to filter") && footer.contains("esc close"),
        "{footer}"
    );
    assert!(
        !footer.contains("enter open"),
        "home keys under a modal: {footer}"
    );
}

#[test]
fn home_footer_names_the_palette_and_help() {
    let mut a = app(sample());
    let s = screen(&mut a, 120, 40);
    let footer = s.lines().last().unwrap();
    has(footer, &["ctrl+k commands", "? help"]);
    // The idle search line is gone: the row above the footer is body, not search.
    let above = s.lines().rev().nth(1).unwrap();
    assert!(!above.contains("/ search"), "{above}");
}

#[test]
fn an_empty_search_names_the_tab_that_matches() {
    let mut a = app(sample());
    keys(&mut a, &[KeyCode::Tab]);
    search(&mut a, "142");
    has(
        &screen(&mut a, 120, 50),
        &["No matches.", "Matches on Needs me."],
    );
}

#[test]
fn help_is_grouped_without_dev_notes() {
    let mut a = app(sample());
    keys(&mut a, &[KeyCode::Char('?')]);
    let s = screen(&mut a, 120, 60);
    has(
        &s,
        &["Move", "PR", "Feature", "App", "ctrl+k", "command palette"],
    );
    lacks(&s, &["Task 7", "(Task", "toggle"]);
}

#[test]
fn a_diff_without_snapshot_numbers_counts_its_patch() {
    let patch = "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-old\n+new\n+more\n";
    let d = pr::cap_diff(DiffResult {
        patch: patch.into(),
        additions: 0,
        deletions: 0,
        files: 0,
    });
    assert_eq!((d.additions, d.deletions, d.files), (2, 1, 1));
}

#[test]
fn a_click_behind_a_modal_does_nothing() {
    let mut a = app(sample());
    a.key_mods(KeyCode::Char('k'), KeyModifiers::CONTROL);
    click(&mut a, "Waiting 1");
    assert_eq!(a.tab, 0, "the tab behind the palette changed");
    // The footer still answers: the palette's own keys are clickable.
    click(&mut a, "esc close");
    assert!(a.overlay.is_none());
}

// --- notifications tab ---

fn notif(ts: &str, title: &str, body: &str, url: &str) -> prm_core::Notification {
    prm_core::Notification {
        ts: DateTime::parse_from_rfc3339(ts).unwrap(),
        title: title.into(),
        body: body.into(),
        pr_url: url.into(),
        feature: String::new(),
        source: "notify".into(),
        action: String::new(),
        event: "merge".into(),
        scope: String::new(),
        schedule: String::new(),
        via: "keybinding".into(),
    }
}

/// Two notifications, newest first, as the history returns them.
fn two_notifs(log: Arc<Mutex<Vec<String>>>) -> Fake {
    Fake {
        log,
        notifications: vec![
            notif("2026-12-17T07:43:00Z", "Merge window", "PR is ready", URL2),
            notif("2026-12-16T09:00:00Z", "Older one", "", ""),
        ],
        ..Default::default()
    }
}

/// True when one screen line has the selection marker and `text`.
fn marked(s: &str, text: &str) -> bool {
    s.lines().any(|l| l.contains('▌') && l.contains(text))
}

fn notifs_tab(a: &mut App) {
    keys(a, &[KeyCode::Tab, KeyCode::Tab, KeyCode::Tab]);
}

#[test]
fn notifications_tab_lists_cards_newest_first() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-cards", two_notifs(log));
    notifs_tab(&mut a);
    let s = screen(&mut a, 120, 50);
    assert!(s.lines().last().unwrap().contains("enter open PR"), "{s}");
    assert!(!s.contains("space expand"), "{s}");
    click(&mut a, "Needs me");
    click(&mut a, "Notifications");
    has(&screen(&mut a, 120, 50), &["▐ Notifications 2 ▌"]);
    let when = DateTime::parse_from_rfc3339("2026-12-17T07:43:00Z").unwrap();
    let first = super::notifications::stamp(when, &chrono::Local);
    has(
        &s,
        &[
            "▐ Notifications 2 ▌",
            first.as_str(),
            "Merge window",
            "PR is ready",
            "Older one",
        ],
    );
    assert!(marked(&s, &first), "newest card is selected\n{s}");
    let at = |t: &str| s.find(t).unwrap();
    assert!(at("Merge window") < at("Older one"), "newest first\n{s}");
    // One blank line between the two cards.
    let line = s.lines().position(|l| l.contains("Older one")).unwrap();
    let card_top = s.lines().position(|l| l.contains("╭")).unwrap();
    assert!(card_top < line);
}

#[test]
fn notification_title_and_date_share_the_top_border() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-border", two_notifs(log));
    notifs_tab(&mut a);
    let s = screen(&mut a, 120, 50);
    let when = DateTime::parse_from_rfc3339("2026-12-17T07:43:00Z").unwrap();
    let first = super::notifications::stamp(when, &chrono::Local);
    let top = s.lines().find(|l| l.contains("Merge window")).unwrap();
    assert!(top.contains('╭'), "{top}");
    assert!(top.contains(&first), "date on the title line\n{s}");
    assert!(
        top.find("Merge window") < top.find(&first),
        "date right of title\n{top}"
    );
    assert!(
        !s.lines()
            .any(|l| l.contains("Merge window") && l.contains("PR is ready"))
    );
}

#[test]
fn notification_cards_move_with_keys_and_clicks() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-move", two_notifs(log));
    notifs_tab(&mut a);
    keys(&mut a, &[KeyCode::Char('j')]);
    assert!(marked(&screen(&mut a, 120, 50), "Older one"));
    click(&mut a, "PR is ready");
    assert!(marked(&screen(&mut a, 120, 50), "Merge window"));
}

#[test]
fn enter_opens_the_notification_pr_and_empty_url_gives_a_notice() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-open", two_notifs(log.clone()));
    notifs_tab(&mut a);
    a.key(KeyCode::Enter);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == &format!("open {URL2}"))
    );
    keys(&mut a, &[KeyCode::Char('j')]);
    a.key(KeyCode::Enter);
    let s = screen(&mut a, 120, 50);
    has(
        &s,
        &["no PR to open for this notification", "▐ Notifications 2 ▌"],
    );
}

#[test]
fn notifications_search_matches_title_body_and_url() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-search", two_notifs(log));
    notifs_tab(&mut a);
    a.key(KeyCode::Char('/'));
    typed(&mut a, "pull/2");
    let s = screen(&mut a, 120, 50);
    has(&s, &["matches 1 of 2 notifications", "Merge window"]);
    assert!(!s.contains("Older one"), "{s}");
    click(&mut a, "(x)");
    a.key(KeyCode::Char('/'));
    typed(&mut a, "zzz");
    has(&screen(&mut a, 120, 50), &["No matches."]);
    click(&mut a, "(x)");
    has(&screen(&mut a, 120, 50), &["Older one", "Merge window"]);
}

#[test]
fn n_and_palette_switch_to_the_tab_and_pop_the_stack() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-switch", two_notifs(log));
    a.key(KeyCode::Char('N'));
    has(&screen(&mut a, 120, 50), &["▐ Notifications 2 ▌"]);
    a.key(KeyCode::Esc);
    features_tab(&mut a);
    a.key(KeyCode::Enter); // open a feature
    assert!(!a.stack.is_empty());
    palette_exec(&mut a, "notifications");
    assert!(a.stack.is_empty());
    has(&screen(&mut a, 120, 50), &["▐ Notifications 2 ▌"]);
}

#[test]
fn feature_and_pr_keys_do_nothing_on_the_notifications_tab() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let (_d, mut a) = action_app("notif-inert", two_notifs(log.clone()));
    notifs_tab(&mut a);
    for c in [
        'a', 'm', 'S', 'T', 'z', 'x', 'L', 'u', 'p', 'f', 'A', 'J', 'K', '[', ']',
    ] {
        a.key(KeyCode::Char(c));
        assert!(a.overlay.is_none(), "{c:?} opened an overlay");
        assert!(a.stack.is_empty(), "{c:?} opened a screen");
    }
    assert!(log.lock().unwrap().is_empty(), "{:?}", log.lock().unwrap());
}

#[test]
fn appended_notification_shows_after_files_changed_and_reload() {
    let (d, mut a) = loaded("notif-reload");
    a.set_fetcher(Arc::new(ServiceFetcher(prm_core::Service::new(&d.0))));
    a.reload(Utc::now());
    a.key(KeyCode::Char('N'));
    assert!(!screen(&mut a, 120, 50).contains("title-x"));
    let ts = Utc::now().to_rfc3339();
    let line = format!(
        r#"{{"ts":"{ts}","kind":"notify","rendered_command":"body-x","rendered_notify_title":"title-x","exit_code":0,"via":"daemon","source":"completion","event":"merge","pr_url":"{URL2}","feature":"alpha"}}"#
    );
    std::fs::write(d.0.join("actions.log"), line).unwrap();
    assert!(a.files_changed());
    a.reload(Utc::now());
    assert!(screen(&mut a, 120, 50).contains("title-x"));
}

#[test]
fn notifications_error_and_empty_states_show_in_the_body() {
    let (_d, mut a) = loaded("notif-err");
    a.key(KeyCode::Char('N'));
    has(
        &screen(&mut a, 120, 50),
        &["error: no GitHub client is configured"],
    );

    let (_d2, mut b) = action_app("notif-empty", Fake::default());
    b.key(KeyCode::Char('N'));
    has(
        &screen(&mut b, 120, 50),
        &["No notifications in the last 3 days."],
    );
}

#[test]
fn card_title_is_local_date_and_time_in_the_given_zone() {
    let ts = DateTime::parse_from_rfc3339("2026-12-17T07:43:00Z").unwrap();
    let utc = chrono::FixedOffset::east_opt(0).unwrap();
    let plus = chrono::FixedOffset::east_opt(5 * 3600 + 30 * 60).unwrap();
    assert_eq!(super::notifications::stamp(ts, &utc), "Dec 17 07:43");
    assert_eq!(super::notifications::stamp(ts, &plus), "Dec 17 13:13");
}

#[test]
fn help_names_the_notifications_tab() {
    let lines = super::screens::help_static_lines();
    assert!(lines.contains(&("N", "notifications tab (enter opens the PR)")));
    assert!(lines.contains(&("/", "search this tab")));
}

#[test]
fn selected_notification_card_scrolls_into_view() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let notifications = (0..30)
        .map(|i| notif("2026-12-17T07:43:00Z", &format!("card {i:02}"), "", URL2))
        .collect();
    let fake = Fake {
        log,
        notifications,
        ..Default::default()
    };
    let (_d, mut a) = action_app("notif-scroll", fake);
    notifs_tab(&mut a);
    for _ in 0..29 {
        a.key(KeyCode::Char('j'));
    }
    assert!(screen(&mut a, 120, 30).contains("card 29"));
}

// --- Review tab ------------------------------------------------------------

const REVIEW_YAML: &str = r#"version: 1
prs:
  "https://github.com/acme/api/pull/101":
    author: bob
    repo: acme/api
    requested_at: 2026-06-01T10:00:00Z
    snapshot: {number: 101, title: Add rate limit, state: OPEN}
  "https://github.com/acme/api/pull/102":
    author: bob
    repo: acme/api
    requested_at: 2026-06-01T11:00:00Z
    snapshot: {number: 102, title: Fix invoice export, state: OPEN}
  "https://github.com/acme/web/pull/7":
    author: carol
    repo: acme/web
    requested_at: 2026-06-01T09:00:00Z
    snapshot: {number: 7, title: Dark mode toggle, state: OPEN}
"#;

/// A tracked-free app whose `review.yaml` is `yaml`.
fn review_app(name: &str, yaml: &str) -> (Dir, App) {
    let (d, mut a) = loaded(name);
    std::fs::write(d.0.join("review.yaml"), yaml).unwrap();
    a.reload(now());
    (d, a)
}

fn to_review(a: &mut App) {
    for _ in 0..4 {
        keys(a, &[KeyCode::Tab]);
    }
}

/// A Review-tab app whose fake client serves `review_actions` for `u`.
fn review_action_app(name: &str, fake: Fake) -> (Dir, App) {
    let (d, mut a) = review_app(name, REVIEW_YAML);
    a.set_fetcher(Arc::new(fake));
    a.reload(now());
    (d, a)
}

#[test]
fn review_u_menu_lists_review_actions_not_tracked_ones() {
    let fake = Fake {
        review_actions: vec![
            ("slack-approved".into(), true, String::new()),
            ("orca-security-review".into(), false, String::new()),
        ],
        custom_actions: vec![("tracked-only".into(), false, String::new())],
        ..Default::default()
    };
    let (_d, mut a) = review_action_app("review-u-menu", fake);
    to_review(&mut a);
    has(&screen(&mut a, 120, 40), &["u actions"]);
    a.key(KeyCode::Char('u'));
    settle(&mut a);
    let s = screen(&mut a, 120, 50);
    has(&s, &["slack-approved", "[confirm]", "orca-security-review"]);
    assert!(!s.contains("tracked-only"), "{s}");
}

#[test]
fn review_u_confirm_action_shows_dialog_then_queues() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        review_actions: vec![("slack-approved".into(), true, String::new())],
        ..Default::default()
    };
    let (_d, mut a) = review_action_app("review-u-confirm", fake);
    to_review(&mut a);
    a.key(KeyCode::Char('u'));
    settle(&mut a);
    a.key(KeyCode::Enter);
    settle(&mut a);
    has(
        &screen(&mut a, 120, 50),
        &["run custom action", "y confirm"],
    );
    a.key(KeyCode::Char('y'));
    settle(&mut a);
    assert!(
        log.lock()
            .unwrap()
            .iter()
            .any(|l| l == "run-action slack-approved"),
        "{:?}",
        log.lock().unwrap()
    );
}

#[test]
fn review_u_plain_action_queues_at_once() {
    let log = Arc::new(Mutex::new(Vec::new()));
    let fake = Fake {
        log: log.clone(),
        review_actions: vec![("orca-security-review".into(), false, String::new())],
        ..Default::default()
    };
    let (_d, mut a) = review_action_app("review-u-plain", fake);
    to_review(&mut a);
    a.key(KeyCode::Char('u'));
    settle(&mut a);
    a.key(KeyCode::Enter);
    settle(&mut a);
    has(
        &screen(&mut a, 120, 50),
        &["action orca-security-review queued"],
    );
    assert!(a.overlay.is_none(), "a plain action must not open a dialog");
}

#[test]
fn review_u_without_review_actions_says_how_to_add_them() {
    let fake = Fake {
        custom_actions: vec![("tracked-only".into(), false, String::new())],
        ..Default::default()
    };
    let (_d, mut a) = review_action_app("review-u-none", fake);
    to_review(&mut a);
    a.key(KeyCode::Char('u'));
    settle(&mut a);
    has(
        &screen(&mut a, 120, 40),
        &["no review actions: add review_actions: to config.yaml"],
    );
    assert!(a.overlay.is_none(), "no empty menu on a review row");
}

#[test]
fn review_tab_is_last_and_counts_visible_prs() {
    let (_d, mut a) = review_app("review-count", REVIEW_YAML);
    has(&screen(&mut a, 120, 40), &["Notifications 0", "Review 3"]);
    to_review(&mut a);
    has(&screen(&mut a, 120, 40), &["▐ Review 3 ▌"]);
}

#[test]
fn review_rows_group_by_author_with_repo() {
    let (_d, mut a) = review_app("review-groups", REVIEW_YAML);
    to_review(&mut a);
    let s = screen(&mut a, 120, 40);
    has(&s, &["bob", "carol", "api#101", "api#102", "web#7"]);
    let at = |x: &str| s.find(x).unwrap_or_else(|| panic!("{x} missing in\n{s}"));
    assert!(at("bob") < at("carol"), "authors sorted:\n{s}");
    assert!(at("Add rate limit") < at("Fix invoice export"));
    lacks(&s, &["Cache warmup", "Onboarding copy"]);
}

#[test]
fn review_empty_state_and_snoozed_count() {
    let (_d, mut a) = review_app("review-empty", "");
    to_review(&mut a);
    has(&screen(&mut a, 120, 40), &["No PRs need your review."]);

    let snoozed = REVIEW_YAML.replace(
        "    author: carol\n",
        "    author: carol\n    snoozed_until: 2099-01-01T00:00:00Z\n",
    );
    let (_d2, mut b) = review_app("review-hidden", &snoozed);
    to_review(&mut b);
    let s = screen(&mut b, 120, 40);
    has(&s, &["Review 2", "bob", "1 snoozed"]);
    lacks(&s, &["Dark mode toggle"]);
}

#[test]
fn review_snooze_moves_pr_out() {
    let (_d, mut a) = review_app("review-snooze", REVIEW_YAML);
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Char('z')]);
    keys(&mut a, &[KeyCode::Char('j'), KeyCode::Enter]); // 1d
    let s = screen(&mut a, 120, 40);
    lacks(&s, &["Add rate limit"]);
    has(&s, &["Review 2", "1 snoozed", "Fix invoice export"]);
    let saved = std::fs::read_to_string(_d.0.join("review.yaml")).unwrap();
    assert!(saved.contains("snoozed_until"), "{saved}");
}

#[test]
fn review_enter_opens_untracked_pr_and_refuses_tracked_actions() {
    let (_d, mut a) = review_app("review-open", REVIEW_YAML);
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    assert_eq!(a.stack.len(), 1);
    has(&screen(&mut a, 120, 40), &["#101", "Add rate limit"]);
    keys(&mut a, &[KeyCode::Esc]);
    assert!(a.stack.is_empty());

    keys(&mut a, &[KeyCode::Char('x')]);
    has(&screen(&mut a, 120, 40), &["not available for review PRs"]);
    keys(&mut a, &[KeyCode::Char('m')]);
    has(&screen(&mut a, 120, 40), &["not available for review PRs"]);
    assert!(a.overlay.is_none(), "no dialog may open on a review row");
}

#[test]
fn review_overview_shows_checks_from_the_snapshot() {
    let yaml = REVIEW_YAML.replace(
        "snapshot: {number: 101, title: Add rate limit, state: OPEN}",
        "snapshot: {number: 101, title: Add rate limit, state: OPEN, reviewDecision: APPROVED, checks: [{name: lint-web, kind: CheckRun, status: COMPLETED, conclusion: FAILURE}]}",
    );
    let (_d, mut a) = review_app("review-checks", &yaml);
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    let s = screen(&mut a, 120, 100);
    has(&s, &["#101", "lint-web", "CI failing"]);
}

#[test]
fn open_review_screen_closes_when_its_entry_is_gone() {
    let (d, mut a) = review_app("review-gone", REVIEW_YAML);
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    assert_eq!(a.stack.len(), 1);
    std::fs::write(d.0.join("review.yaml"), "version: 1\nprs: {}\n").unwrap();
    a.reload(now());
    assert!(a.stack.is_empty(), "the screen follows its entry out");
}

#[test]
fn review_comments_tab_loads_without_a_tracking_error() {
    let (d, mut a) = review_app("review-comments", REVIEW_YAML);
    // A gh stand-in that answers every GraphQL call with an empty conversation.
    let gh = d.0.join("gh");
    std::fs::write(
        &gh,
        "#!/bin/sh\necho '{\"data\":{\"repository\":{\"pullRequest\":{}}}}'\n",
    )
    .unwrap();
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(&gh, std::fs::Permissions::from_mode(0o755)).unwrap();
    let mut svc = prm_core::Service::new(&d.0);
    svc.gh = Some(prm_core::Gh {
        program: gh,
        ..Default::default()
    });
    a.set_fetcher(Arc::new(ServiceFetcher(svc)));
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    keys(&mut a, &[KeyCode::Tab, KeyCode::Tab]);
    assert!(
        matches!(a.stack.last(), Some(Screen::Pr(p)) if p.tab == super::pr::PrTab::Comments),
        "on the Comments tab"
    );
    assert!(a.notice.is_none(), "no notice: {:?}", a.notice);
    let s = screen(&mut a, 120, 60);
    lacks(&s, &["no tracked PR", "not available", "no GitHub client"]);
}

#[test]
fn review_screen_survives_a_reload_error_other_than_removal() {
    let (d, mut a) = review_app("review-reload-error", REVIEW_YAML);
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Enter]);
    assert_eq!(a.stack.len(), 1);
    // A corrupt review.yaml fails the Review screen's re-read (not a removal): the screen stays.
    std::fs::write(d.0.join("review.yaml"), "version: 1\nprs: [\n").unwrap();
    a.reload(now());
    assert_eq!(a.stack.len(), 1, "the screen stays open");
    assert!(a.notice.is_some(), "a notice explains the failure");
}

#[test]
fn a_tracked_pr_pending_in_review_is_hidden_from_home() {
    // acme/api #2 ("Price rounding") is in Needs me on the Home tab.
    let (d, mut a) = loaded("review-dedupe");
    has(&screen(&mut a, 120, 60), &["Price rounding"]);
    std::fs::write(
        d.0.join("review.yaml"),
        "version: 1\nprs:\n  \"https://github.com/acme/api/pull/2\":\n    author: bob\n    repo: acme/api\n    requested_at: 2026-06-01T10:00:00Z\n",
    )
    .unwrap();
    a.reload(now());
    lacks(&screen(&mut a, 120, 60), &["Price rounding"]);
}

#[test]
fn review_copy_url_and_search_match_author() {
    let (_d, mut a) = review_app("review-search", REVIEW_YAML);
    to_review(&mut a);
    keys(&mut a, &[KeyCode::Char('C')]);
    has(&screen(&mut a, 120, 40), &["copied PR URL"]);
    search(&mut a, "carol");
    keys(&mut a, &[KeyCode::Enter]);
    let s = screen(&mut a, 120, 40);
    has(&s, &["carol", "Dark mode toggle"]);
    lacks(&s, &["Add rate limit"]);
}
