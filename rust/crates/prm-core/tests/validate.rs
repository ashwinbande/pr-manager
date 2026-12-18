//! Config validation (Go `config.Validate` and daemon `ValidateConfig`) on synthetic text.

use prm_core::validate::{Doc, daemon_check, validate};

fn doc(text: &str) -> Doc<'_> {
    Doc {
        path: "config.yaml",
        text,
    }
}

#[test]
fn unknown_top_level_key_is_a_warning_and_an_error_in_strict_mode() {
    let text = "config_version: 1\nbogus_key: 1\n";
    let lenient = validate(doc(text), false).unwrap();
    assert!(!lenient.has_errors());
    assert_eq!(lenient.warnings.len(), 1, "{:?}", lenient.warnings);
    assert!(lenient.warnings[0].message.contains("bogus_key"));

    let strict = validate(doc(text), true).unwrap();
    assert!(strict.has_errors());
    assert!(strict.errors[0].message.contains("bogus_key"));
}

#[test]
fn config_version_above_one_is_an_error_with_the_go_message() {
    let report = validate(doc("config_version: 2\n"), false).unwrap();
    assert!(report.has_errors());
    assert_eq!(
        report.errors[0].message,
        "unsupported schema version: config_version is 2 in config.yaml, but this build supports version 1"
    );
}

#[test]
fn hook_entry_without_command_or_notify_reports_its_line() {
    let text = "config_version: 1\nhooks:\n  pr_merged:\n    - timeout_seconds: 5\n";
    let report = validate(doc(text), false).unwrap();
    let issue = report
        .errors
        .iter()
        .find(|i| i.message == "hook entry must have command or notify")
        .expect("missing hook-entry error");
    assert_eq!(issue.line, 4);
}

#[test]
fn unknown_hook_event_is_an_error() {
    let text = "config_version: 1\nhooks:\n  not_an_event:\n    - command: echo x\n";
    let report = validate(doc(text), false).unwrap();
    assert!(report.has_errors(), "{:?}", report.errors);
}

#[test]
fn daemon_check_names_a_missing_config() {
    let dir = std::env::temp_dir().join(format!("prm-validate-missing-{}", std::process::id()));
    let err = daemon_check(&dir).unwrap_err();
    assert!(
        err.starts_with("invalid config: config.yaml not found at "),
        "{err}"
    );
    assert!(err.ends_with("(run 'pr-manager config init')"), "{err}");
}
