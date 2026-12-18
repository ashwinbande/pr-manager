//! A write to a hand-edited file leaves every byte outside the edited node as it was.

use prm_core::*;
use std::fs;
use std::path::PathBuf;
use std::sync::atomic::{AtomicUsize, Ordering};

const TRACKING: &str = r#"# my board — hand edited

tracking_version: 1   # keep
x_unknown_top: {keep: [1, 2], note: "ünïcode 🚀"}

features:
  # ---- the big one
  - name: Alpha
    archived: false
    icon: 🚀   # raw emoji, not escaped
    my_key: &anchor   odd   spacing
    also: *anchor
    vars: {env: prod}   # flow style
    prs:

      # first in the stack
      - url: https://github.com/acme/app/pull/1
        stack: 1
        note: 'don''t touch'   # unknown key
      - stack:   2
        url: https://github.com/acme/app/pull/2
        self_reviewed_at: 2026-01-05T10:00:00+05:30   # by hand
        extra:
          - a
          -   b

  # ---- parked
  - name: "Beta"
    archived:   true
    prs: []
    folded: >
      keep   this
      folded

# trailing thoughts
"#;

const CONFIG: &str = "# owner config
config_version: 1

poll_interval_seconds:   90   # odd spacing
repos:
    # indented by four, on purpose
    - name: acme/app
      require_ci: false   # no CI here
      mine: yes
vars:
    team: core   # who
unknown: {a: 1}
";

struct Dir(PathBuf);

impl Drop for Dir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

impl Dir {
    fn new(tracking: &str, config: &str) -> (Dir, Service) {
        static N: AtomicUsize = AtomicUsize::new(0);
        let p = std::env::temp_dir().join(format!(
            "prm-preserve-{}-{}",
            std::process::id(),
            N.fetch_add(1, Ordering::Relaxed)
        ));
        fs::create_dir_all(&p).unwrap();
        fs::write(p.join("tracking.yaml"), tracking).unwrap();
        fs::write(p.join("config.yaml"), config).unwrap();
        let mut s = Service::new(&p);
        s.now = Some("2026-02-03T04:05:06Z".parse().unwrap());
        (Dir(p), s)
    }

    fn read(&self, file: &str) -> String {
        fs::read_to_string(self.0.join(file)).unwrap()
    }
}

/// Runs `op` and asserts tracking.yaml equals the fixture with `from` replaced by `to`.
#[track_caller]
fn edits<T>(from: &str, to: &str, op: impl FnOnce(&Service) -> Result<T, WriteError>) {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    if let Err(e) = op(&s) {
        panic!("{}: {}", e.code, e.message);
    }
    assert_eq!(
        TRACKING.matches(from).count(),
        1,
        "anchor text not unique: {from}"
    );
    assert_eq!(dir.read("tracking.yaml"), TRACKING.replacen(from, to, 1));
    assert_eq!(dir.read("config.yaml"), CONFIG);
}

#[track_caller]
fn edits_config<T>(from: &str, to: &str, op: impl FnOnce(&Service) -> Result<T, WriteError>) {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    if let Err(e) = op(&s) {
        panic!("{}: {}", e.code, e.message);
    }
    assert_eq!(dir.read("config.yaml"), CONFIG.replacen(from, to, 1));
    assert_eq!(dir.read("tracking.yaml"), TRACKING);
}

fn one() -> PrRef {
    PrRef::url("acme/app#1")
}

fn two() -> PrRef {
    PrRef::url("acme/app#2")
}

fn var(k: &str, v: &str) -> VarAssignment {
    VarAssignment::new(k, v, false).unwrap()
}

#[test]
fn mark_adds_one_line() {
    edits(
        "        stack: 1\n",
        "        stack: 1\n        team_asked_at: 2026-02-03T04:05:06Z\n",
        |s| s.mark_team_asked(&one()),
    );
}

#[test]
fn unmark_removes_one_line() {
    edits(
        "        self_reviewed_at: 2026-01-05T10:00:00+05:30   # by hand\n",
        "        # self_reviewed_at: 2026-01-01T00:00:00Z  # optional: when you finished self-review\n",
        |s| s.unmark_self_reviewed(&two()),
    );
}

#[test]
fn replacing_a_value_keeps_its_trailing_comment() {
    edits("archived: false", "archived: true", |s| {
        s.archive_feature("Alpha", true)
    });
    edits("archived:   true", "archived: false", |s| {
        s.unarchive_feature("Beta")
    });
}

#[test]
fn set_on_merged_inserts_one_line() {
    edits(
        "    archived: false\n    icon:",
        "    archived: false\n    on_merged: remove\n    icon:",
        |s| s.set_on_merged("Alpha", "remove"),
    );
}

#[test]
fn set_var_in_a_flow_map_rewrites_only_that_map() {
    edits(
        "    vars: {env: prod}   # flow style\n",
        "    vars:   # flow style\n      env: prod\n      region: eu\n",
        |s| s.set_var(&Scope::Feature("Alpha".into()), &var("region", "eu")),
    );
}

#[test]
fn feature_reorder_moves_whole_blocks() {
    let (dir, s) = Dir::new(
        &TRACKING.replace("archived:   true", "archived: false"),
        CONFIG,
    );
    assert!(!s.move_feature("Beta", -1).unwrap().noop);
    let out = dir.read("tracking.yaml");
    let at = |needle: &str| {
        out.find(needle)
            .unwrap_or_else(|| panic!("lost {needle:?} in\n{out}"))
    };
    assert!(at("# ---- parked") < at("\"Beta\""));
    assert!(at("\"Beta\"") < at("# ---- the big one"));
    assert!(at("# ---- the big one") < at("name: Alpha"));
    let mut before: Vec<&str> = TRACKING
        .lines()
        .filter(|l| !l.trim().is_empty() && !l.contains("archived:   true"))
        .collect();
    let mut after: Vec<&str> = out
        .lines()
        .filter(|l| {
            !l.trim().is_empty() && !l.contains("    archived: false") || l.contains("icon")
        })
        .collect();
    before.retain(|l| !l.contains("    archived: false"));
    before.sort();
    after.sort();
    assert_eq!(before, after);
    assert!(s.move_feature("Beta", -1).unwrap().noop);
}

#[test]
fn set_stack_keeps_unknown_keys_and_comments() {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    s.set_stack(&two(), 1).unwrap();
    let out = dir.read("tracking.yaml");
    for kept in [
        "note: 'don''t touch'   # unknown key",
        "# first in the stack",
        "self_reviewed_at: 2026-01-05T10:00:00+05:30   # by hand",
        "          -   b",
        "my_key: &anchor   odd   spacing",
        "# trailing thoughts",
    ] {
        assert!(out.contains(kept), "lost {kept:?} in\n{out}");
    }
    assert!(out.find("pull/2").unwrap() < out.find("pull/1").unwrap());
    let v: serde_norway::Value = serde_norway::from_str(&out).unwrap();
    assert_eq!(v["features"][0]["prs"][0]["stack"].as_i64(), Some(1));
    assert_eq!(v["features"][0]["prs"][1]["stack"].as_i64(), Some(2));
}

#[test]
fn untrack_removes_one_item() {
    edits(
        "      - stack:   2\n        url: https://github.com/acme/app/pull/2\n        self_reviewed_at: 2026-01-05T10:00:00+05:30   # by hand\n        extra:\n          - a\n          -   b\n",
        "",
        |s| s.untrack(&two(), true),
    );
}

#[test]
fn move_pr_carries_unknown_keys() {
    let tracking = TRACKING.replace("archived:   true", "archived: false");
    let (dir, s) = Dir::new(&tracking, CONFIG);
    s.move_pr(&two(), "Beta").unwrap();
    let out = dir.read("tracking.yaml");
    let beta = out.find("\"Beta\"").unwrap();
    for kept in ["pull/2", "# by hand", "-   b"] {
        assert!(
            out.find(kept)
                .unwrap_or_else(|| panic!("lost {kept:?} in\n{out}"))
                > beta,
            "{kept}"
        );
    }
    assert!(out[..beta].contains("note: 'don''t touch'   # unknown key"));
    assert!(out.contains("folded: >\n      keep   this\n      folded\n"));
}

#[test]
fn add_pr_only_appends() {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    let url = "https://github.com/acme/app/pull/3".to_string();
    s.add_prs("Alpha", &[url], AddOptions::default()).unwrap();
    let out = dir.read("tracking.yaml");
    let split = TRACKING.find("          -   b\n").unwrap() + "          -   b\n".len();
    assert!(out.starts_with(&TRACKING[..split]), "{out}");
    assert!(out.ends_with(&TRACKING[split..]), "{out}");
    let added = &out[split..out.len() - (TRACKING.len() - split)];
    assert!(
        added.starts_with(
            "      - url: https://github.com/acme/app/pull/3\n        stack: 0\n        # vars:"
        ),
        "{added}"
    );
    assert_eq!(
        dir.read("config.yaml"),
        CONFIG,
        "known repo must not touch config"
    );
}

#[test]
fn a_new_repo_appends_to_config_in_the_owners_indentation() {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    s.add_prs(
        "Alpha",
        &["https://github.com/other/lib/pull/3".to_string()],
        AddOptions::default(),
    )
    .unwrap();
    assert_eq!(
        dir.read("config.yaml"),
        CONFIG.replace(
            "      mine: yes\n",
            "      mine: yes\n    - name: other/lib\n      require_ci: true\n"
        )
    );
}

#[test]
fn create_feature_only_appends() {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    let opts = CreateOptions {
        icon: "🎯".into(),
        color: "green".into(),
        ..Default::default()
    };
    s.create_feature("Gamma", &[], opts).unwrap();
    let out = dir.read("tracking.yaml");
    let split = TRACKING.find("\n# trailing thoughts").unwrap();
    assert!(out.starts_with(&TRACKING[..split]), "{out}");
    assert!(out.ends_with(&TRACKING[split..]), "{out}");
    assert!(
        out.contains("  - name: Gamma\n    archived: false\n"),
        "{out}"
    );
}

#[test]
fn config_var_edits_touch_one_line() {
    edits_config(
        "    team: core   # who\n",
        "    team: infra   # who\n",
        |s| s.set_var(&Scope::Global, &var("team", "infra")),
    );
    edits_config(
        "    team: core   # who\n",
        "    team: core   # who\n    region: eu\n",
        |s| s.set_var(&Scope::Global, &var("region", "eu")),
    );
}

#[test]
fn noops_and_refusals_write_nothing() {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    assert!(s.mark_self_reviewed(&two()).unwrap().noop);
    assert!(s.unsnooze(&one()).unwrap().noop);
    assert!(
        s.set_var(&Scope::Global, &var("team", "core"))
            .unwrap()
            .noop
    );
    assert!(s.unset_var(&Scope::Global, "absent").unwrap().noop);
    assert_eq!(
        s.untrack(&one(), false).unwrap_err().code,
        "confirmation_required"
    );
    assert_eq!(
        s.set_stack(&one(), 9).unwrap_err().code,
        "invalid_stack_position"
    );
    assert_eq!(dir.read("tracking.yaml"), TRACKING);
    assert_eq!(dir.read("config.yaml"), CONFIG);
    assert!(!dir.0.join("tracking.yaml.lock").exists());
}

#[test]
fn a_malformed_file_is_left_alone() {
    let bad = "features:\n  - name: Alpha\n   prs: [\n";
    let (dir, s) = Dir::new(bad, CONFIG);
    assert!(s.create_feature("Gamma", &[], Default::default()).is_err());
    assert_eq!(dir.read("tracking.yaml"), bad);
}

#[test]
fn crlf_files_keep_every_original_line() {
    let crlf = TRACKING.replace('\n', "\r\n");
    let (dir, s) = Dir::new(&crlf, CONFIG);
    match s.set_on_merged("Alpha", "remove") {
        Ok(_) => {
            let out = dir.read("tracking.yaml");
            let without: String = out
                .split_inclusive('\n')
                .filter(|l| !l.contains("on_merged: remove"))
                .collect();
            assert_eq!(without, crlf);
        }
        Err(_) => assert_eq!(dir.read("tracking.yaml"), crlf),
    }
}

#[test]
fn no_final_newline() {
    let t = "tracking_version: 1\nfeatures:\n  - name: A\n    prs: []";
    let (dir, s) = Dir::new(t, CONFIG);
    s.set_on_merged("A", "remove").unwrap();
    let out = dir.read("tracking.yaml");
    assert!(out.contains("on_merged: remove"), "{out}");
    let v: serde_norway::Value = serde_norway::from_str(&out).unwrap();
    assert_eq!(v["features"][0]["name"].as_str(), Some("A"));
}

#[test]
fn ui_state_round_trip() {
    let (dir, s) = Dir::new(TRACKING, CONFIG);
    let mut ui = s.load_ui().unwrap();
    ui.collapsed.push(CollapsedEntry {
        feature: "Alpha".into(),
        repo: Some("acme/app".into()),
    });
    ui.done_auto_collapsed.push("Beta".into());
    s.save_ui(&ui).unwrap();
    let back = s.load_ui().unwrap();
    assert_eq!(back.collapsed.len(), 1);
    assert_eq!(back.collapsed[0].repo.as_deref(), Some("acme/app"));
    assert_eq!(back.done_auto_collapsed, ["Beta"]);
    assert_eq!(dir.read("tracking.yaml"), TRACKING);
}

// ---- regressions from review: owner comments must survive, or the edit is refused

#[track_caller]
fn rewrites<T>(
    file: &str,
    before: &str,
    after: &str,
    op: impl FnOnce(&Service) -> Result<T, WriteError>,
) {
    let (dir, s) = if file == "config.yaml" {
        Dir::new(TRACKING, before)
    } else {
        Dir::new(before, CONFIG)
    };
    if let Err(e) = op(&s) {
        panic!("{}: {}", e.code, e.message);
    }
    assert_eq!(dir.read(file), after);
}

#[track_caller]
fn refused<T>(tracking: &str, op: impl FnOnce(&Service) -> Result<T, WriteError>) -> String {
    let (dir, s) = Dir::new(tracking, CONFIG);
    let Err(e) = op(&s) else {
        panic!("edit was not refused:\n{}", dir.read("tracking.yaml"));
    };
    assert_eq!(dir.read("tracking.yaml"), tracking, "a refused edit wrote");
    e.message
}

fn create(s: &Service) -> Result<FeatureResult, WriteError> {
    let opts = CreateOptions {
        icon: "🎯".into(),
        color: "green".into(),
        ..Default::default()
    };
    s.create_feature("New", &[], opts)
}

#[test]
fn filling_a_null_features_key_keeps_commented_out_features() {
    let parked = "  # - name: Old\n  #   prs: []\n    # deeper note\n";
    let t = format!("tracking_version: 1\nfeatures:\n{parked}");
    let (dir, s) = Dir::new(&t, CONFIG);
    s.set_var(&Scope::Global, &var("unrelated", "1")).unwrap();
    let opts = CreateOptions {
        icon: "🎯".into(),
        color: "green".into(),
        ..Default::default()
    };
    s.create_feature("New", &[], opts).unwrap();
    let out = dir.read("tracking.yaml");
    assert!(
        out.starts_with("tracking_version: 1\nfeatures:\n  - name: New\n"),
        "{out}"
    );
    assert!(out.ends_with(parked), "{out}");
}

#[test]
fn filling_an_empty_flow_list_keeps_the_indented_comment_below() {
    let t = "tracking_version: 1\nfeatures: []   # none yet\n  # - name: Old\n";
    let (dir, s) = Dir::new(t, CONFIG);
    let opts = CreateOptions {
        icon: "🎯".into(),
        color: "green".into(),
        ..Default::default()
    };
    s.create_feature("New", &[], opts).unwrap();
    let out = dir.read("tracking.yaml");
    assert!(
        out.starts_with("tracking_version: 1\nfeatures:   # none yet\n  - name: New\n"),
        "{out}"
    );
    assert!(out.ends_with("  # - name: Old\n"), "{out}");
}

#[test]
fn filling_a_null_prs_key_keeps_the_commented_out_pr() {
    let parked = "      # - url: https://github.com/acme/app/pull/9\n      #   stack: 0\n";
    let t = format!("tracking_version: 1\nfeatures:\n  - name: A\n    prs:\n{parked}");
    let (dir, s) = Dir::new(&t, CONFIG);
    s.add_prs(
        "A",
        &["https://github.com/acme/app/pull/3".to_string()],
        AddOptions::default(),
    )
    .unwrap();
    let out = dir.read("tracking.yaml");
    assert!(
        out.contains("    prs:\n      - url: https://github.com/acme/app/pull/3\n"),
        "{out}"
    );
    assert!(out.ends_with(parked), "{out}");
}

#[test]
fn filling_a_null_defaults_key_keeps_the_commented_out_template() {
    rewrites(
        "config.yaml",
        "config_version: 1\ndefaults:\n  # hooks:\n  #   ci_failed: []\n    # stamps: {}\n",
        "config_version: 1\ndefaults:\n  vars:\n    k: v\n  # hooks:\n  #   ci_failed: []\n    # stamps: {}\n",
        |s| s.set_var(&Scope::Defaults, &var("k", "v")),
    );
}

const ONLY_PR: &str = "tracking_version: 1
features:
  - name: A
    prs:   # the stack
      # - url: https://github.com/acme/app/pull/8
      #   stack: 0
      - url: https://github.com/acme/app/pull/1
        stack: 1
      # - url: https://github.com/acme/app/pull/9
        # stack: 2
  - name: B
    prs: []
";

#[test]
fn untracking_the_only_pr_keeps_commented_out_prs() {
    rewrites(
        "tracking.yaml",
        ONLY_PR,
        &ONLY_PR
            .replace("    prs:   # the stack\n", "    prs: []   # the stack\n")
            .replace(
                "      - url: https://github.com/acme/app/pull/1\n        stack: 1\n",
                "",
            ),
        |s| s.untrack(&one(), true),
    );
}

#[test]
fn moving_the_only_pr_keeps_commented_out_prs() {
    let item = "      - url: https://github.com/acme/app/pull/1\n        stack: 1\n";
    rewrites(
        "tracking.yaml",
        ONLY_PR,
        &ONLY_PR
            .replace("    prs:   # the stack\n", "    prs: []   # the stack\n")
            .replace(item, "")
            .replace("    prs: []\n", &format!("    prs:\n{item}")),
        |s| s.move_pr(&one(), "B"),
    );
}

#[test]
fn unsetting_the_only_var_keeps_commented_out_vars() {
    rewrites(
        "config.yaml",
        "config_version: 1\nvars:\n  # before: 1\n  only: x\n  # after: 2\npoll_interval_seconds: 90\n",
        "config_version: 1\n  # before: 1\n  # after: 2\npoll_interval_seconds: 90\n",
        |s| s.unset_var(&Scope::Global, "only"),
    );
}

#[test]
fn deleting_the_last_key_of_a_nested_map_keeps_its_comments() {
    rewrites(
        "config.yaml",
        "config_version: 1\ndefaults:\n  # keep above\n  vars:\n    only: x\n  # keep below\n",
        "config_version: 1\n  # keep above\n  # keep below\n",
        |s| s.unset_var(&Scope::Defaults, "only"),
    );
}

#[test]
fn unsnooze_keeps_a_commented_out_pr_with_mixed_indent() {
    let t = "tracking_version: 1
features:
  - name: A
    prs:
      - url: https://github.com/acme/app/pull/1
        stack: 1
        snoozed_until: 2030-01-01T00:00:00Z
      # - url: https://github.com/acme/app/pull/2
          # vars:
            # k: v
      #   stack: 2
          # note
";
    rewrites(
        "tracking.yaml",
        t,
        &t.replace(
            "        snoozed_until: 2030-01-01T00:00:00Z\n",
            "        # snoozed_until: 2026-01-01T00:00:00Z  # optional: suppress reminder_due until this time\n",
        ),
        |s| s.unsnooze(&one()),
    );
}

#[test]
fn untrack_keeps_a_commented_out_pr_with_mixed_indent() {
    let parked = "      # - url: https://github.com/acme/app/pull/3\n          # vars:\n      #   stack: 2\n          # note\n";
    let item = "      - url: https://github.com/acme/app/pull/1\n        stack: 1\n";
    let t = format!(
        "tracking_version: 1\nfeatures:\n  - name: A\n    prs:\n{item}{parked}      - url: https://github.com/acme/app/pull/2\n        stack: 2\n"
    );
    rewrites(
        "tracking.yaml",
        &t,
        &t.replace(item, "")
            .replace("        stack: 2\n", "        stack: 1\n"),
        |s| s.untrack(&one(), true),
    );
}

#[test]
fn a_flow_map_with_scalars_that_would_change_is_refused() {
    for body in [
        "release: 1.10",
        "mask: 0o755",
        "big: 1e3",
        "1.10: x",
        "flag: True",
    ] {
        let t = format!(
            "tracking_version: 1\nfeatures:\n  - name: A\n    vars: {{{body}}}\n    prs: []\n"
        );
        let msg = refused(&t, |s| {
            s.set_var(&Scope::Feature("A".into()), &var("k", "v"))
        });
        assert!(
            msg.contains("tracking.yaml") && msg.contains("line 4"),
            "{body}: {msg}"
        );
    }
}

#[test]
fn a_flow_list_with_scalars_that_would_change_is_refused() {
    let t = "tracking_version: 1\nfeatures: [{name: A, v: 1.10}]\n";
    let msg = refused(t, create);
    assert!(msg.contains("1.10") && msg.contains("line 2"), "{msg}");
}

#[test]
fn a_value_that_is_an_alias_is_not_edited() {
    let t = "tracking_version: 1\nx: &c remove\ny: &v\n  a: b\nfeatures:\n  - name: A\n    on_merged: *c\n    vars: *v\n    prs: []\n";
    let msg = refused(t, |s| s.set_on_merged("A", "keep"));
    assert!(msg.contains("alias") && msg.contains("line 7"), "{msg}");
    let msg = refused(t, |s| {
        s.set_var(&Scope::Feature("A".into()), &var("k", "v"))
    });
    assert!(msg.contains("alias"), "{msg}");
}

#[test]
fn a_document_marker_with_a_comment_stays() {
    rewrites(
        "config.yaml",
        "--- # owner settings\n",
        "--- # owner settings\nvars:\n  k: v\n",
        |s| s.set_var(&Scope::Global, &var("k", "v")),
    );
}

#[test]
fn a_feature_name_ending_in_an_arrow_is_not_a_block_scalar() {
    let parked = "      # - url: https://github.com/acme/app/pull/9\n";
    let t = format!("tracking_version: 1\nfeatures:\n  - name: Ship ->\n    prs:\n{parked}");
    let (dir, s) = Dir::new(&t, CONFIG);
    let url = "https://github.com/acme/app/pull/3".to_string();
    s.add_prs("Ship ->", &[url], AddOptions::default()).unwrap();
    let out = dir.read("tracking.yaml");
    assert!(
        out.contains("      - url: https://github.com/acme/app/pull/3\n"),
        "{out}"
    );
    assert!(out.ends_with(parked), "{out}");
}

#[test]
fn an_apostrophe_in_a_plain_value_does_not_hide_its_comment() {
    rewrites(
        "config.yaml",
        "config_version: 1\nvars:\n  k: rock 'n roll   # owner note\n",
        "config_version: 1\nvars:\n  k: v   # owner note\n",
        |s| s.set_var(&Scope::Global, &var("k", "v")),
    );
}
