//! Ported from Go `internal/hooks/hooks_test.go` (TestRenderEscapesAndEmptyTokens,
//! TestRenderFailsSafeOnQuotedUnknownAndUnterminated, TestHostileTitle...), plus
//! hostile PR titles, branch names and comment bodies.

use super::*;

fn ctx(title: &str) -> Context {
    Context {
        event: "ci_failed".into(),
        pr_url: "https://example.invalid/o/r/pull/7002".into(),
        pr_number: 7002,
        title: title.into(),
        repo: "owner/repo".into(),
        feature: "feat/x".into(),
        waiting_hours: 49,
        config_dir: "/cfg dir".into(),
        ..Context::default()
    }
}

fn none() -> VarMap {
    VarMap::new()
}

/// Go `TestRenderEscapesAndEmptyTokens`: empty values, quotes, `$(...)`, concatenation.
#[test]
fn escapes_and_empty_tokens() {
    let c = Context {
        pr_number: 7002,
        waiting_hours: 49,
        title: "email/meeting APIs v2".into(),
        config_dir: "/cfg dir".into(),
        ..Context::default()
    };
    assert_eq!(
        render(
            "echo {{reviewer}} {{blocked_by}} {{pr_number}} {{waiting}} {{title}}",
            &c,
            &none()
        )
        .unwrap(),
        "echo '' '' '7002' '49' 'email/meeting APIs v2'"
    );
    let hostile = Context {
        title: "it's $(id)".into(),
        ..c.clone()
    };
    assert_eq!(
        render("echo {{title}}", &hostile, &none()).unwrap(),
        r"echo 'it'\''s $(id)'"
    );
    assert_eq!(
        render(
            "--flag={{title}} {{config_dir}}/notify.sh",
            &hostile,
            &none()
        )
        .unwrap(),
        r"--flag='it'\''s $(id)' '/cfg dir'/notify.sh"
    );
}

/// Hostile PR titles, branch names and comment bodies: each must come out as one
/// literal shell word.
#[test]
fn hostile_values_stay_one_literal_word() {
    let cases: &[(&str, &str)] = &[
        ("fix: $(rm -rf /)", r"'fix: $(rm -rf /)'"),
        ("a `id` b", r"'a `id` b'"),
        ("say \"hi\"", r#"'say "hi"'"#),
        ("it's", r"'it'\''s'"),
        ("x'; touch P; echo '", r"'x'\''; touch P; echo '\'''"),
        ("two\nlines", "'two\nlines'"),
        ("a;b|c&d>e<f", "'a;b|c&d>e<f'"),
        ("", "''"),
        ("feat/branch name", "'feat/branch name'"),
        ("$HOME ${PATH}", "'$HOME ${PATH}'"),
        ("\\back", "'\\back'"),
    ];
    for (value, want) in cases {
        let c = Context {
            title: (*value).into(),
            ..Context::default()
        };
        let got = render("echo {{title}}", &c, &none()).unwrap();
        assert_eq!(got, format!("echo {want}"), "value {value:?}");
    }
}

/// Commands the scanner or renderer must refuse, so nothing executes.
#[test]
fn fails_safe_on_quoted_unknown_unterminated() {
    let c = ctx("t");
    for bad in [
        "printf %s '{{title}}' > out.txt",
        r#"printf %s "Hello {{title}}" > out.txt"#,
        "printf %s {{bogus}} > out.txt",
        "printf %s {{title > out.txt",
        "printf %s {{}} > out.txt",
    ] {
        assert!(render(bad, &c, &none()).is_err(), "must refuse {bad:?}");
    }
}

#[test]
fn escaped_placeholder_stays_literal() {
    assert_eq!(
        render(r"echo \{{title}}", &ctx("t"), &none()).unwrap(),
        r"echo \{{title}}"
    );
}

#[test]
fn unset_var_is_reported_as_unset_not_failed() {
    match render("echo {{vars.repo_path}}", &ctx("t"), &none()) {
        Err(RenderError::UnsetVar { var, .. }) => assert_eq!(var, "repo_path"),
        other => panic!("want UnsetVar, got {other:?}"),
    }
}

#[test]
fn go_quote_matches_strconv_for_error_text() {
    assert_eq!(go_quote("a\"b\\c\n\u{1b}"), r#""a\"b\\c\n\x1b""#);
}
