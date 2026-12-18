//! `review_requested` is a global-only event: feature and PR scopes refuse it.
use prm_core::validate::{Doc, validate_all};
use prm_core::{HookInput, PrRef, Scope, Service};

const URL: &str = "https://github.com/acme/app/pull/7";
const MESSAGE: &str = "review_requested is global-only (config.yaml hooks)";

fn cmd(c: &str) -> HookInput {
    HookInput {
        command: Some(c.into()),
        ..Default::default()
    }
}

fn tracked_dir(tag: &str) -> std::path::PathBuf {
    let dir = std::env::temp_dir().join(format!("prm-review-event-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    std::fs::write(
        dir.join("tracking.yaml"),
        format!("features:\n  - name: Alpha\n    prs:\n      - url: {URL}\n        stack: 0\n"),
    )
    .unwrap();
    dir
}

#[test]
fn add_hook_refuses_review_requested_at_feature_and_pr_scope() {
    let dir = tracked_dir("scope");
    let svc = Service::new(&dir);
    for scope in [Scope::Feature("Alpha".into()), Scope::Pr(PrRef::url(URL))] {
        let err = svc
            .add_hook(&scope, "review_requested", &cmd("echo hi"))
            .unwrap_err();
        assert_eq!(err.message, MESSAGE);
        assert_eq!(err.code, "event_not_bindable");
    }
    std::fs::remove_dir_all(&dir).unwrap();
}

#[test]
fn validate_refuses_review_requested_in_tracking_hooks() {
    let config = Doc {
        path: "config.yaml",
        text: "config_version: 1\n",
    };
    let tracking_text = format!(
        "features:\n  - name: Alpha\n    hooks:\n      review_requested:\n        - command: echo x\n    prs:\n      - url: {URL}\n"
    );
    let tracking = Doc {
        path: "tracking.yaml",
        text: &tracking_text,
    };
    let report = validate_all(config, Some(tracking), false).unwrap();
    assert!(
        report
            .tracking_issues
            .iter()
            .any(|i| i.message.contains("global-only")),
        "{:?}",
        report.tracking_issues
    );
}

#[test]
fn global_config_hook_accepts_review_requested() {
    let text = "config_version: 1\nhooks:\n  review_requested:\n    - command: echo x\n";
    let report = prm_core::validate::validate(
        Doc {
            path: "config.yaml",
            text,
        },
        false,
    )
    .unwrap();
    assert!(!report.has_errors(), "{:?}", report.errors);
}
