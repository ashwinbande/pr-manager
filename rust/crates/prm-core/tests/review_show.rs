//! `review_show` on a review.yaml entry with no tracking. The snapshot is the
//! tracked fixture's PR #2 (5 checks, 3 reviews), so the golden derivation applies.
use prm_core::review::{ReviewEntry, ReviewState};
use prm_core::{Time, review_show};
use std::path::PathBuf;

const URL: &str = "https://github.com/acme/api/pull/2";

fn now() -> chrono::DateTime<chrono::Utc> {
    "2026-06-01T00:00:00Z".parse().unwrap()
}

/// A config dir with an empty tracking.yaml and a review.yaml holding PR #2's snapshot.
fn untracked_dir(tag: &str) -> PathBuf {
    let dir = std::env::temp_dir().join(format!("prm-review-show-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    let fixture = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/fixtures/show");
    std::fs::copy(format!("{fixture}/config.yaml"), dir.join("config.yaml")).unwrap();
    std::fs::write(dir.join("tracking.yaml"), "features: []\n").unwrap();

    let state: serde_norway::Value =
        serde_norway::from_str(include_str!("fixtures/show/state.yaml")).unwrap();
    let snapshot = state["prs"][URL]["snapshot"].clone();
    assert!(!snapshot.is_null(), "fixture has a snapshot for {URL}");
    let mut st = ReviewState::default();
    st.prs.insert(
        URL.into(),
        ReviewEntry {
            snapshot: Some(snapshot),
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
fn review_show_fills_checks_reviews_and_derivation() {
    let dir = untracked_dir("fill");
    let v = review_show(&dir, URL, now()).unwrap();
    let snap = v.snapshot.as_ref().expect("snapshot is filled");
    assert_eq!(snap.checks.len(), 5);
    assert_eq!(snap.latest_reviews.len(), 3);
    assert!(!snap.failing_checks.is_empty());
    assert_eq!(v.derivation.review_decision, "CHANGES_REQUESTED");
    assert_eq!(v.derivation.ci_category, "failed");
    assert_eq!(v.derivation.failing_checks, snap.failing_checks);
    assert!(v.feature.is_empty() && v.stack == 0 && v.vars.is_none());
    assert!(v.hooks.is_none() && v.actions.is_none());

    // Same snapshot fields as the tracked golden for this PR.
    let golden: serde_json::Map<String, serde_json::Value> =
        serde_json::from_str(include_str!("fixtures/show/golden.json")).unwrap();
    let want = &golden[URL];
    assert_eq!(
        serde_json::to_value(&v.derivation).unwrap()["review_decision"],
        want["derivation"]["review_decision"]
    );
    assert_eq!(
        serde_json::to_value(snap).unwrap()["checks"],
        want["snapshot"]["checks"]
    );
    std::fs::remove_dir_all(&dir).unwrap();
}

#[test]
fn review_show_rejects_urls_not_in_review_yaml() {
    let dir = untracked_dir("missing");
    let err = review_show(&dir, "https://github.com/acme/api/pull/999", now()).unwrap_err();
    assert!(err.to_string().contains("not in review.yaml"), "{err}");
    std::fs::remove_dir_all(&dir).unwrap();
}
