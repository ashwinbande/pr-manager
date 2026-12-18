//! `review_actions:` from config.yaml on a Review-tab PR: the list, the
//! prepare path (placeholders, unknown action, PR not in review.yaml, unset
//! var skip). The PR is the review.yaml fixture PR #2 with no tracking.

use prm_core::Service;
use prm_core::Time;
use prm_core::review::{ReviewEntry, ReviewState};
use std::path::PathBuf;

const URL: &str = "https://github.com/acme/api/pull/2";

const CONFIG: &str = "config_version: 1
vars:
  team: platform
review_actions:
  - name: greet
    label: Say hi
    command: echo {{author}} {{repo}} {{pr_number}} {{vars.team}}
  - name: notice
    notify:
      title: review {{pr_number}}
      body: by {{author}}
  - name: needs_var
    command: echo {{vars.missing}}
";

/// A config dir with CONFIG, an empty tracking.yaml and review.yaml holding PR #2.
fn review_dir(tag: &str) -> PathBuf {
    let dir = std::env::temp_dir().join(format!("prm-review-actions-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    std::fs::write(dir.join("config.yaml"), CONFIG).unwrap();
    std::fs::write(dir.join("tracking.yaml"), "features: []\n").unwrap();
    let state: serde_norway::Value =
        serde_norway::from_str(include_str!("fixtures/show/state.yaml")).unwrap();
    let mut st = ReviewState::default();
    st.prs.insert(
        URL.into(),
        ReviewEntry {
            snapshot: Some(state["prs"][URL]["snapshot"].clone()),
            author: "bob".into(),
            repo: "acme/api".into(),
            requested_at: Some(Time("2026-05-30T00:00:00Z".parse().unwrap())),
            ..Default::default()
        },
    );
    st.save(&dir).unwrap();
    dir
}

#[test]
fn list_returns_the_configured_review_actions_sorted_by_name() {
    let dir = review_dir("list");
    let view = Service::new(&dir).list_review_actions().unwrap();
    let names: Vec<&str> = view.actions.iter().map(|a| a.name.as_str()).collect();
    assert_eq!(names, ["greet", "needs_var", "notice"]);
    assert!(
        view.actions
            .iter()
            .all(|a| a.level == "global" && a.on == "review")
    );
    let greet = view.actions.iter().find(|a| a.name == "greet").unwrap();
    assert_eq!(greet.label, "Say hi");
    let notice = view.actions.iter().find(|a| a.name == "notice").unwrap();
    assert_eq!(notice.kind, "notify");
    assert_eq!(notice.notify_body, "by {{author}}");
}

#[test]
fn prepare_renders_author_repo_number_and_global_vars() {
    let dir = review_dir("render");
    let p = Service::new(&dir)
        .prepare_action_for_review(URL, "greet")
        .unwrap();
    assert!(!p.skipped());
    assert_eq!(p.entry.feature, "");
    assert_eq!(p.entry.pr_url, URL);
    assert_eq!(p.entry.level, "global");
    assert_eq!(p.rendered, "echo 'bob' 'acme/api' '2' 'platform'");
}

#[test]
fn prepare_renders_a_notify_action() {
    let dir = review_dir("notify");
    let p = Service::new(&dir)
        .prepare_action_for_review(URL, "notice")
        .unwrap();
    assert!(p.rendered.contains("review 2"), "{}", p.rendered);
    assert!(p.rendered.contains("by bob"), "{}", p.rendered);
}

#[test]
fn an_unset_var_skips_the_action() {
    let dir = review_dir("unset");
    let p = Service::new(&dir)
        .prepare_action_for_review(URL, "needs_var")
        .unwrap();
    assert!(p.skipped());
}

#[test]
fn unknown_action_is_an_error() {
    let dir = review_dir("unknown");
    assert!(
        Service::new(&dir)
            .prepare_action_for_review(URL, "nope")
            .is_err()
    );
}

#[test]
fn a_pr_not_in_review_yaml_is_an_error() {
    let dir = review_dir("absent");
    let other = "https://github.com/acme/api/pull/99";
    assert!(
        Service::new(&dir)
            .prepare_action_for_review(other, "greet")
            .is_err()
    );
}
