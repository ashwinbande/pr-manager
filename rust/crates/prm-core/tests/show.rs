//! `golden.json` is `pr-manager pr show <url> --json | jq .data` from the Go binary on this fixture, keyed by URL.
use std::path::Path;

fn dir() -> &'static Path {
    Path::new(concat!(env!("CARGO_MANIFEST_DIR"), "/tests/fixtures/show"))
}

fn now() -> chrono::DateTime<chrono::Utc> {
    "2026-06-01T00:00:00Z".parse().unwrap()
}

#[test]
fn matches_go_for_every_pr() {
    let golden: serde_json::Map<String, serde_json::Value> =
        serde_json::from_str(include_str!("fixtures/show/golden.json")).unwrap();
    assert_eq!(golden.len(), 6);
    for (url, want) in golden {
        let got = serde_json::to_value(prm_core::show(dir(), &url, now()).unwrap()).unwrap();
        assert_eq!(got, want, "{url}");
    }
}

#[test]
fn resolves_by_canonical_url() {
    let v = prm_core::show(dir(), " https://GitHub.com/acme/api/pull/2 ", now()).unwrap();
    assert_eq!(v.number, 2);
}

#[test]
fn untracked_and_ambiguous_urls_are_errors() {
    let err = prm_core::show(dir(), "https://github.com/acme/api/pull/999", now()).unwrap_err();
    assert!(err.to_string().contains("no tracked PR matches"));

    let tmp = std::env::temp_dir().join(format!("prm-core-test-{}", std::process::id()));
    std::fs::create_dir_all(&tmp).unwrap();
    let url = "https://github.com/acme/api/pull/7";
    let tracking = format!(
        "features:\n  - name: a\n    prs: [{{url: '{url}'}}]\n  - name: b\n    prs: [{{url: '{url}'}}]\n"
    );
    std::fs::write(tmp.join("tracking.yaml"), tracking).unwrap();
    let ambiguous = prm_core::show(&tmp, url, now()).unwrap_err().to_string();
    let scoped = prm_core::show_in(&tmp, "b", url, now()).map(|v| v.feature);
    std::fs::remove_dir_all(&tmp).unwrap();
    assert!(ambiguous.contains("ambiguous"));
    assert_eq!(scoped.unwrap(), "b");
}
