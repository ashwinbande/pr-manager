//! Differential tests: each operation runs through the Go CLI and through
//! `Service` on two copies of a synthetic config dir, and the files must match.
//! Go only ever sees temp dirs, a temp HOME and a `gh` that fails.

use prm_core::*;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;
use std::sync::atomic::{AtomicUsize, Ordering};

struct Temp(PathBuf);

impl Temp {
    fn new() -> Temp {
        static N: AtomicUsize = AtomicUsize::new(0);
        let p = std::env::temp_dir().join(format!(
            "prm-service-{}-{}",
            std::process::id(),
            N.fetch_add(1, Ordering::Relaxed)
        ));
        fs::create_dir_all(&p).unwrap();
        Temp(p)
    }
}

impl Drop for Temp {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn go_binary() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let root = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../legacy-go");
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("pr-manager-go");
        let status = Command::new("go")
            .args(["build", "-buildvcs=false", "-o"])
            .arg(&out)
            .arg(".")
            .current_dir(root)
            .status()
            .expect("these tests need `go` on PATH");
        assert!(status.success(), "go build failed");
        out
    })
}

struct Go {
    root: Temp,
}

impl Go {
    fn new() -> Go {
        let root = Temp::new();
        for d in ["bin", "home", "cfg"] {
            fs::create_dir(root.0.join(d)).unwrap();
        }
        let gh = root.0.join("bin/gh");
        fs::write(&gh, "#!/bin/sh\nexit 1\n").unwrap();
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&gh, fs::Permissions::from_mode(0o755)).unwrap();
        Go { root }
    }

    fn dir(&self) -> PathBuf {
        self.root.0.join("cfg")
    }

    fn command(&self, args: &[&str]) -> Command {
        let mut c = Command::new(go_binary());
        c.env_clear()
            .env(
                "PATH",
                format!("{}:/usr/bin:/bin", self.root.0.join("bin").display()),
            )
            .env("HOME", self.root.0.join("home"))
            .arg("--config-dir")
            .arg(self.dir())
            .args(args)
            .arg("--json");
        c
    }

    /// `Ok`, or the Go error's (code, message).
    fn run(&self, args: &[&str]) -> Result<(), (String, String)> {
        let out = self.command(args).output().unwrap();
        let text = if out.stdout.is_empty() {
            &out.stderr
        } else {
            &out.stdout
        };
        let v: serde_json::Value = serde_json::from_slice(text)
            .unwrap_or_else(|_| panic!("{args:?}: {}", String::from_utf8_lossy(text)));
        if v["ok"] == true {
            return Ok(());
        }
        let field = |k: &str| v["error"][k].as_str().unwrap_or_default().to_string();
        Err((field("code"), field("message")))
    }
}

/// Replaces RFC3339 second timestamps: the two sides run at different instants.
fn normalise(text: &str) -> String {
    let shape = b"0000-00-00T00:00:00Z";
    let b = text.as_bytes();
    let mut out = Vec::new();
    let mut i = 0;
    while i < b.len() {
        let hit = b.len() - i >= shape.len()
            && shape.iter().zip(&b[i..]).all(|(s, c)| {
                if *s == b'0' {
                    c.is_ascii_digit()
                } else {
                    s == c
                }
            });
        if hit {
            out.extend_from_slice(b"<time>");
            i += shape.len();
        } else {
            out.push(b[i]);
            i += 1;
        }
    }
    String::from_utf8(out).unwrap()
}

fn read(dir: &Path, file: &str) -> String {
    fs::read_to_string(dir.join(file)).unwrap_or_default()
}

struct Pair {
    go: Go,
    rs: Temp,
    svc: Service,
}

impl Pair {
    fn new() -> Pair {
        let rs = Temp::new();
        Pair {
            go: Go::new(),
            svc: Service::new(&rs.0),
            rs,
        }
    }

    fn step<T>(&self, args: &[&str], op: impl FnOnce(&Service) -> Result<T, WriteError>) {
        let go = self.go.run(args);
        let rs = op(&self.svc)
            .map(|_| ())
            // shortcut: legacy-go does not know the Rust-only review_requested event; drop it from the known list before comparing.
            .map_err(|e| {
                (
                    e.code.to_string(),
                    e.message.replace(", review_requested", ""),
                )
            });
        assert_eq!(rs, go, "outcome of {args:?}");
        for f in ["tracking.yaml", "config.yaml"] {
            let (g, r) = (
                normalise(&read(&self.go.dir(), f)),
                normalise(&read(&self.rs.0, f)),
            );
            assert!(g == r, "{f} after {args:?}\n----- go\n{g}\n----- rust\n{r}");
        }
    }
}

fn url(repo: &str, n: u32) -> String {
    format!("https://github.com/{repo}/pull/{n}")
}

fn pr(raw: &str) -> PrRef {
    PrRef::url(raw)
}

fn feat(name: &str) -> Scope {
    Scope::Feature(name.into())
}

fn on_pr(raw: &str) -> Scope {
    Scope::Pr(pr(raw))
}

fn created(icon: &str, color: &str) -> CreateOptions {
    CreateOptions {
        icon: icon.into(),
        color: color.into(),
        ..Default::default()
    }
}

fn cmd(c: &str) -> HookInput {
    HookInput {
        command: Some(c.into()),
        ..Default::default()
    }
}

fn notify(body: &str) -> HookInput {
    HookInput {
        notify_body: Some(body.into()),
        ..Default::default()
    }
}

fn add(p: &Pair, feature: &str, u: &str, stack: Option<i64>) {
    let n = stack.map(|n| n.to_string());
    let mut args = vec![
        "pr",
        "add",
        u,
        "--feature",
        feature,
        "--skip-global-defaults",
    ];
    if let Some(n) = &n {
        args.extend(["--stack", n]);
    }
    p.step(&args, |s| {
        s.add_prs(
            feature,
            &[u.to_string()],
            AddOptions {
                stack,
                ..Default::default()
            },
        )
    });
}

fn two_features() -> Pair {
    let p = Pair::new();
    p.step(
        &[
            "feature", "create", "Alpha", "--icon", "🚀", "--color", "red",
        ],
        |s| s.create_feature("Alpha", &[], created("🚀", "red")),
    );
    p.step(
        &[
            "feature",
            "create",
            "Beta Two",
            "--icon",
            "🏔️",
            "--color",
            "blue",
            "--on-merged",
            "remove",
        ],
        |s| {
            s.create_feature(
                "Beta Two",
                &[],
                CreateOptions {
                    on_merged: "remove".into(),
                    ..created("🏔️", "blue")
                },
            )
        },
    );
    p
}

#[test]
fn features() {
    let p = two_features();
    p.step(&["feature", "create", "Alpha"], |s| {
        s.create_feature("Alpha", &[], Default::default())
    });
    p.step(&["feature", "create", "Alpha", "--color", "gray"], |s| {
        s.create_feature("Alpha", &[], created("", "gray"))
    });
    p.step(&["feature", "create", "Bad", "--color", "#fff"], |s| {
        s.create_feature("Bad", &[], created("", "#fff"))
    });
    p.step(&["feature", "set-on-merged", "Alpha", "remove"], |s| {
        s.set_on_merged("Alpha", "remove")
    });
    p.step(&["feature", "set-on-merged", "Alpha", "keep"], |s| {
        s.set_on_merged("Alpha", "keep")
    });
    p.step(&["feature", "set-on-merged", "Alpha", "sometimes"], |s| {
        s.set_on_merged("Alpha", "sometimes")
    });
    p.step(&["feature", "archive", "Alpha"], |s| {
        s.archive_feature("Alpha", false)
    });
    p.step(&["feature", "archive", "Alpha", "--yes"], |s| {
        s.archive_feature("Alpha", true)
    });
    p.step(&["feature", "create", "Alpha"], |s| {
        s.create_feature("Alpha", &[], Default::default())
    });
    let u = url("acme/app", 1);
    p.step(
        &[
            "pr",
            "add",
            &u,
            "--feature",
            "Alpha",
            "--skip-global-defaults",
        ],
        |s| s.add_prs("Alpha", std::slice::from_ref(&u), Default::default()),
    );
    p.step(&["feature", "unarchive", "Alpha"], |s| {
        s.unarchive_feature("Alpha")
    });
    p.step(&["feature", "unarchive", "Alpha"], |s| {
        s.unarchive_feature("Alpha")
    });
    p.step(&["feature", "unarchive", "Nope"], |s| {
        s.unarchive_feature("Nope")
    });
}

#[test]
fn create_with_prs_vars_and_marks() {
    let p = two_features();
    let (a, b) = (url("acme/app", 20), url("other/lib", 21));
    p.step(
        &[
            "feature",
            "create",
            "Gamma",
            "--icon",
            "🎯",
            "--color",
            "green",
            "--add",
            &a,
            "--add",
            &b,
            "--var",
            "k=v",
            "--self-reviewed",
            "--snooze-until",
            "2099-01-01T00:00:00Z",
            "--skip-global-defaults",
        ],
        |s| {
            let add = AddOptions {
                vars: vec![VarAssignment::new("k", "v", false)?],
                self_reviewed: true,
                snooze_until: Some("2099-01-01T00:00:00Z".parse().unwrap()),
                ..Default::default()
            };
            s.create_feature(
                "Gamma",
                &[a.clone(), b.clone()],
                CreateOptions {
                    add,
                    ..created("🎯", "green")
                },
            )
        },
    );
    p.step(
        &[
            "feature",
            "create",
            "Delta",
            "--add",
            &a,
            "--skip-global-defaults",
        ],
        |s| s.create_feature("Delta", std::slice::from_ref(&a), Default::default()),
    );
    let c = url("acme/app", 22);
    p.step(
        &[
            "feature",
            "create",
            "Gamma",
            "--add",
            &c,
            "--skip-global-defaults",
        ],
        |s| s.create_feature("Gamma", std::slice::from_ref(&c), Default::default()),
    );
}

#[test]
fn add_stack_move_untrack() {
    let p = two_features();
    let u: Vec<String> = (1..=5).map(|n| url("acme/app", n)).collect();
    add(&p, "Alpha", &u[0], None);
    add(&p, "Alpha", &u[1], Some(1));
    add(&p, "Alpha", &u[2], Some(1));
    add(&p, "Alpha", &u[3], Some(2));
    add(&p, "Alpha", &u[4], Some(9));
    add(&p, "Alpha", &u[0], None);
    add(&p, "Beta Two", &u[0], None);
    add(&p, "Nope", &u[4], None);
    add(&p, "Alpha", "https://example.com/x", None);
    add(&p, "Beta Two", &url("other/lib", 9), Some(0));

    for (r, n) in [
        ("acme/app#1", 2),
        ("acme/app#2", 1),
        ("acme/app#2", 1),
        ("acme/app#3", 4),
        ("acme/app#3", 0),
        ("acme/app#4", 7),
    ] {
        p.step(&["pr", "stack", r, &n.to_string()], |s| {
            s.set_stack(&pr(r), n)
        });
    }
    p.step(
        &["pr", "move-feature", "acme/app#2", "--feature", "Beta Two"],
        |s| s.move_pr(&pr("acme/app#2"), "Beta Two"),
    );
    p.step(
        &["pr", "move-feature", "acme/app#4", "--feature", "Beta Two"],
        |s| s.move_pr(&pr("acme/app#4"), "Beta Two"),
    );
    p.step(
        &["pr", "move-feature", "acme/app#4", "--feature", "Beta Two"],
        |s| s.move_pr(&pr("acme/app#4"), "Beta Two"),
    );
    p.step(
        &["pr", "move-feature", "acme/app#4", "--feature", "Nope"],
        |s| s.move_pr(&pr("acme/app#4"), "Nope"),
    );
    p.step(&["pr", "untrack", "acme/app#2"], |s| {
        s.untrack(&pr("acme/app#2"), false)
    });
    p.step(&["pr", "untrack", "acme/app#2", "--yes"], |s| {
        s.untrack(&pr("acme/app#2"), true)
    });
    p.step(&["pr", "untrack", "acme/app#2", "--yes"], |s| {
        s.untrack(&pr("acme/app#2"), true)
    });
    p.step(&["pr", "untrack", "acme/app#3", "--yes"], |s| {
        s.untrack(&pr("acme/app#3"), true)
    });
    p.step(&["pr", "untrack", "acme/app#1", "--yes"], |s| {
        s.untrack(&pr("acme/app#1"), true)
    });
}

#[test]
fn reference_errors() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    add(&p, "Alpha", &url("other/lib", 1), None);
    for r in [
        "1",
        "7",
        "acme/app#9",
        "nobody/none#1",
        "bad#1",
        "acme/app#x",
        "what",
        "https://github.com/acme/app",
    ] {
        p.step(&["pr", "unsnooze", r], |s| s.unsnooze(&pr(r)));
    }
    p.step(&["pr", "unsnooze", "1", "--repo", "other/lib"], |s| {
        s.unsnooze(&PrRef {
            raw: "1".into(),
            repo: "other/lib".into(),
        })
    });
    p.step(
        &["pr", "unsnooze", "acme/app#1", "--repo", "other/lib"],
        |s| {
            s.unsnooze(&PrRef {
                raw: "acme/app#1".into(),
                repo: "other/lib".into(),
            })
        },
    );
}

#[test]
fn marks_and_snooze() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    let r = "acme/app#1";
    p.step(&["pr", "mark", "self-reviewed", r], |s| {
        s.mark_self_reviewed(&pr(r))
    });
    p.step(&["pr", "mark", "self-reviewed", r], |s| {
        s.mark_self_reviewed(&pr(r))
    });
    p.step(&["pr", "mark", "team-asked", r], |s| {
        s.mark_team_asked(&pr(r))
    });
    p.step(&["pr", "snooze", r, "--for", "2d"], |s| {
        s.snooze_for(&pr(r), parse_snooze_duration("2d").unwrap())
    });
    p.step(
        &["pr", "snooze", r, "--until", "2099-01-01T00:00:00Z"],
        |s| s.snooze_until(&pr(r), "2099-01-01T00:00:00Z".parse().unwrap()),
    );
    p.step(
        &["pr", "snooze", r, "--until", "2001-01-01T00:00:00Z"],
        |s| s.snooze_until(&pr(r), "2001-01-01T00:00:00Z".parse().unwrap()),
    );
    p.step(&["pr", "unsnooze", r], |s| s.unsnooze(&pr(r)));
    p.step(&["pr", "unsnooze", r], |s| s.unsnooze(&pr(r)));
    p.step(&["pr", "mark", "self-reviewed", r, "--unset"], |s| {
        s.unmark_self_reviewed(&pr(r))
    });
    p.step(&["pr", "mark", "self-reviewed", r, "--unset"], |s| {
        s.unmark_self_reviewed(&pr(r))
    });
}

#[test]
fn vars() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    let set = |scope: Scope, k: &'static str, v: &'static str, list: bool| {
        move |s: &Service| s.set_var(&scope, &VarAssignment::new(k, v, list)?)
    };
    p.step(
        &["config", "set-var", "team", "core"],
        set(Scope::Global, "team", "core", false),
    );
    p.step(
        &["config", "set-var", "team", "core"],
        set(Scope::Global, "team", "core", false),
    );
    p.step(
        &["config", "set-var", "team", "infra"],
        set(Scope::Global, "team", "infra", false),
    );
    p.step(
        &["config", "set-var", "who", "a,b", "--as-list"],
        set(Scope::Global, "who", "a,b", true),
    );
    p.step(
        &["config", "set-var", "bad key", "1"],
        set(Scope::Global, "bad key", "1", false),
    );
    p.step(
        &["feature", "set-var", "Alpha", "env", "prod"],
        set(feat("Alpha"), "env", "prod", false),
    );
    p.step(
        &["feature", "set-var", "Alpha", "TEAM", "x"],
        set(feat("Alpha"), "TEAM", "x", false),
    );
    p.step(
        &["feature", "set-var", "Alpha", "region", "eu"],
        set(feat("Alpha"), "region", "eu", false),
    );
    p.step(
        &["pr", "set-var", "acme/app#1", "ticket", "X-1"],
        set(on_pr("acme/app#1"), "ticket", "X-1", false),
    );
    p.step(
        &["pr", "set-var", "acme/app#1", "ENV", "x"],
        set(on_pr("acme/app#1"), "ENV", "x", false),
    );
    p.step(&["feature", "unset-var", "Alpha", "env"], |s| {
        s.unset_var(&feat("Alpha"), "env")
    });
    p.step(&["feature", "unset-var", "Alpha", "region"], |s| {
        s.unset_var(&feat("Alpha"), "region")
    });
    p.step(&["feature", "unset-var", "Alpha", "region"], |s| {
        s.unset_var(&feat("Alpha"), "region")
    });
    p.step(&["pr", "unset-var", "acme/app#1", "ticket"], |s| {
        s.unset_var(&on_pr("acme/app#1"), "ticket")
    });
    p.step(&["config", "unset-var", "who"], |s| {
        s.unset_var(&Scope::Global, "who")
    });
    p.step(&["config", "unset-var", "team"], |s| {
        s.unset_var(&Scope::Global, "team")
    });
}

/// Scalar quoting must match yaml.v3, or the other app reads a different value.
#[test]
fn var_values_are_written_as_go_writes_them() {
    let p = two_features();
    let values = [
        "",
        " x",
        "x ",
        "a: b",
        "a:b",
        "#x",
        "a #b",
        "yes",
        "no",
        "on",
        "true",
        "null",
        "~",
        "007",
        "1.0",
        "1e3",
        "0x1F",
        "+3",
        ".inf",
        "2026-01-02",
        "two\nlines",
        "tab\there",
        "it's",
        "say \"hi\"",
        "é",
        "🚀",
        "@handle",
        "`x`",
        "[a]",
        "{a}",
        "!bang",
        "&anchor",
        "*star",
        "%pct",
        "|pipe",
        ">gt",
        "a\\b",
    ];
    for (i, v) in values.iter().enumerate() {
        let key = format!("k{i:02}");
        p.step(&["feature", "set-var", "Alpha", &key, v], |s| {
            s.set_var(
                &feat("Alpha"),
                &VarAssignment::new(&format!("k{i:02}"), v, false)?,
            )
        });
    }
}

#[test]
fn hooks() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    let f = feat("Alpha");
    let timed = HookInput {
        timeout: Some(10),
        ..cmd("echo {{pr_url}}")
    };
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "ci_failed",
            "--command",
            "echo {{pr_url}}",
            "--timeout",
            "10",
        ],
        |s| s.add_hook(&f, "ci_failed", &timed),
    );
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "ci_failed",
            "--command",
            "echo {{pr_url}}",
            "--timeout",
            "10",
        ],
        |s| s.add_hook(&f, "ci_failed", &timed),
    );
    let titled = HookInput {
        notify_title: Some("T".into()),
        ..notify("done")
    };
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "all_ci_passed",
            "--notify-body",
            "done",
            "--notify-title",
            "T",
        ],
        |s| s.add_hook(&f, "all_ci_passed", &titled),
    );
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "ci_failed",
            "--notify-body",
            "red {{title}}",
        ],
        |s| s.add_hook(&f, "ci_failed", &notify("red {{title}}")),
    );
    let once = HookInput {
        mode: Some("feature".into()),
        ..cmd("echo once")
    };
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "pr_merged",
            "--command",
            "echo once",
            "--mode",
            "feature",
        ],
        |s| s.add_hook(&f, "pr_merged", &once),
    );
    p.step(
        &["feature", "add-hook", "Alpha", "nope", "--command", "echo"],
        |s| s.add_hook(&f, "nope", &cmd("echo")),
    );
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "ci_failed",
            "--command",
            "echo '{{title}}'",
        ],
        |s| s.add_hook(&f, "ci_failed", &cmd("echo '{{title}}'")),
    );
    p.step(&["feature", "remove-hook", "Alpha", "ci_failed"], |s| {
        s.remove_hook(&f, "ci_failed", None)
    });
    p.step(
        &[
            "feature",
            "remove-hook",
            "Alpha",
            "ci_failed",
            "--index",
            "5",
        ],
        |s| s.remove_hook(&f, "ci_failed", Some(5)),
    );
    p.step(
        &[
            "feature",
            "remove-hook",
            "Alpha",
            "ci_failed",
            "--index",
            "0",
        ],
        |s| s.remove_hook(&f, "ci_failed", Some(0)),
    );
    p.step(&["feature", "remove-hook", "Alpha", "all_ci_passed"], |s| {
        s.remove_hook(&f, "all_ci_passed", None)
    });
    p.step(&["feature", "remove-hook", "Alpha", "pr_merged"], |s| {
        s.remove_hook(&f, "pr_merged", None)
    });
    p.step(&["feature", "remove-hook", "Alpha", "ci_failed"], |s| {
        s.remove_hook(&f, "ci_failed", None)
    });
    p.step(&["feature", "remove-hook", "Alpha", "ci_failed"], |s| {
        s.remove_hook(&f, "ci_failed", None)
    });
    let e = on_pr("acme/app#1");
    p.step(
        &[
            "pr",
            "add-hook",
            "acme/app#1",
            "pr_merged",
            "--command",
            "echo hi",
        ],
        |s| s.add_hook(&e, "pr_merged", &cmd("echo hi")),
    );
    p.step(
        &[
            "pr",
            "add-hook",
            "acme/app#1",
            "all_approved",
            "--command",
            "echo hi",
        ],
        |s| s.add_hook(&e, "all_approved", &cmd("echo hi")),
    );
    p.step(&["pr", "remove-hook", "acme/app#1", "pr_merged"], |s| {
        s.remove_hook(&e, "pr_merged", None)
    });
}

#[test]
fn schedules() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    let e = on_pr("acme/app#1");
    let daily = ScheduleInput {
        cron: "0 9 * * *".into(),
        timezone: "UTC".into(),
        expiry: "1h".into(),
        action: cmd("echo s"),
        ..Default::default()
    };
    let add_daily = [
        "pr",
        "add-schedule",
        "acme/app#1",
        "daily",
        "--cron",
        "0 9 * * *",
        "--tz",
        "UTC",
        "--expiry",
        "1h",
        "--command",
        "echo s",
    ];
    p.step(&add_daily, |s| s.add_schedule(&e, "daily", &daily));
    p.step(&add_daily, |s| s.add_schedule(&e, "daily", &daily));
    p.step(
        &[
            "pr",
            "add-schedule-action",
            "acme/app#1",
            "daily",
            "--notify-body",
            "ping",
        ],
        |s| s.add_schedule_action(&e, "daily", &notify("ping")),
    );
    p.step(
        &[
            "pr",
            "add-schedule-action",
            "acme/app#1",
            "daily",
            "--notify-body",
            "ping",
        ],
        |s| s.add_schedule_action(&e, "daily", &notify("ping")),
    );
    p.step(
        &[
            "pr",
            "add-schedule-action",
            "acme/app#1",
            "nightly",
            "--notify-body",
            "ping",
        ],
        |s| s.add_schedule_action(&e, "nightly", &notify("ping")),
    );
    p.step(
        &["pr", "remove-schedule-action", "acme/app#1", "daily"],
        |s| s.remove_schedule_action(&e, "daily", None),
    );
    p.step(
        &[
            "pr",
            "remove-schedule-action",
            "acme/app#1",
            "daily",
            "--index",
            "0",
        ],
        |s| s.remove_schedule_action(&e, "daily", Some(0)),
    );
    p.step(
        &["pr", "remove-schedule-action", "acme/app#1", "daily"],
        |s| s.remove_schedule_action(&e, "daily", None),
    );
    let f = feat("Alpha");
    let weekly = ScheduleInput {
        cron: "@weekly".into(),
        mode: Some("per_pr".into()),
        action: notify("x"),
        ..Default::default()
    };
    p.step(
        &[
            "feature",
            "add-schedule",
            "Alpha",
            "weekly",
            "--cron",
            "@weekly",
            "--notify-body",
            "x",
            "--mode",
            "per_pr",
        ],
        |s| s.add_schedule(&f, "weekly", &weekly),
    );
    let hourly = ScheduleInput {
        cron: "@hourly".into(),
        action: cmd("echo h"),
        ..Default::default()
    };
    p.step(
        &[
            "feature",
            "add-schedule",
            "Alpha",
            "hourly",
            "--cron",
            "@hourly",
            "--command",
            "echo h",
        ],
        |s| s.add_schedule(&f, "hourly", &hourly),
    );
    p.step(&["feature", "remove-schedule", "Alpha", "weekly"], |s| {
        s.remove_schedule(&f, "weekly")
    });
    p.step(&["feature", "remove-schedule", "Alpha", "weekly"], |s| {
        s.remove_schedule(&f, "weekly")
    });
    p.step(&["feature", "remove-schedule", "Alpha", "hourly"], |s| {
        s.remove_schedule(&f, "hourly")
    });
    p.step(&["pr", "remove-schedule", "acme/app#1", "daily"], |s| {
        s.remove_schedule(&e, "daily")
    });
}

#[test]
fn actions() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    let act = |name: &str, on: &str, confirm: bool, action: HookInput| ActionInput {
        name: name.into(),
        on: on.into(),
        confirm,
        action,
    };
    let build = act(
        "build",
        "pr",
        true,
        HookInput {
            timeout: Some(5),
            ..cmd("make {{pr_number}}")
        },
    );
    let add_build = [
        "config",
        "add-action",
        "--name",
        "build",
        "--on",
        "pr",
        "--confirm",
        "--command",
        "make {{pr_number}}",
        "--timeout",
        "5",
    ];
    p.step(&add_build, |s| s.add_action(&Scope::Global, &build));
    p.step(&add_build, |s| s.add_action(&Scope::Global, &build));
    p.step(
        &[
            "config",
            "add-action",
            "--name",
            "build",
            "--on",
            "pr",
            "--command",
            "make other",
        ],
        |s| {
            s.add_action(
                &Scope::Global,
                &act("build", "pr", false, cmd("make other")),
            )
        },
    );
    p.step(
        &[
            "feature",
            "add-action",
            "Alpha",
            "--name",
            "tell",
            "--on",
            "feature",
            "--notify-body",
            "y",
        ],
        |s| s.add_action(&feat("Alpha"), &act("tell", "feature", false, notify("y"))),
    );
    p.step(
        &[
            "feature",
            "add-action",
            "Alpha",
            "--name",
            "two",
            "--on",
            "pr",
            "--command",
            "echo 2",
        ],
        |s| s.add_action(&feat("Alpha"), &act("two", "pr", false, cmd("echo 2"))),
    );
    p.step(
        &[
            "pr",
            "add-action",
            "acme/app#1",
            "--name",
            "lint",
            "--on",
            "pr",
            "--command",
            "echo l",
        ],
        |s| {
            s.add_action(
                &on_pr("acme/app#1"),
                &act("lint", "pr", false, cmd("echo l")),
            )
        },
    );
    p.step(
        &[
            "pr",
            "add-action",
            "acme/app#1",
            "--name",
            "all",
            "--on",
            "feature",
            "--command",
            "echo l",
        ],
        |s| {
            s.add_action(
                &on_pr("acme/app#1"),
                &act("all", "feature", false, cmd("echo l")),
            )
        },
    );
    p.step(
        &["feature", "remove-action", "Alpha", "--name", "tell"],
        |s| s.remove_action(&feat("Alpha"), "tell"),
    );
    p.step(
        &["feature", "remove-action", "Alpha", "--name", "two"],
        |s| s.remove_action(&feat("Alpha"), "two"),
    );
    p.step(
        &["feature", "remove-action", "Alpha", "--name", "two"],
        |s| s.remove_action(&feat("Alpha"), "two"),
    );
    p.step(
        &["pr", "remove-action", "acme/app#1", "--name", "lint"],
        |s| s.remove_action(&on_pr("acme/app#1"), "lint"),
    );
    p.step(&["config", "remove-action", "--name", "build"], |s| {
        s.remove_action(&Scope::Global, "build")
    });
}

#[test]
fn defaults() {
    let p = two_features();
    add(&p, "Alpha", &url("acme/app", 1), None);
    add(&p, "Beta Two", &url("acme/app", 2), None);
    let d = Scope::Defaults;
    p.step(
        &[
            "config",
            "defaults",
            "add-hook",
            "ci_failed",
            "--command",
            "echo d",
        ],
        |s| s.add_hook(&d, "ci_failed", &cmd("echo d")),
    );
    p.step(
        &[
            "config",
            "defaults",
            "add-hook",
            "pr_merged",
            "--notify-body",
            "merged",
        ],
        |s| s.add_hook(&d, "pr_merged", &notify("merged")),
    );
    let daily = ScheduleInput {
        cron: "@daily".into(),
        action: cmd("echo s"),
        ..Default::default()
    };
    p.step(
        &[
            "config",
            "defaults",
            "add-schedule",
            "daily",
            "--cron",
            "@daily",
            "--command",
            "echo s",
        ],
        |s| s.add_schedule(&d, "daily", &daily),
    );
    p.step(&["config", "defaults", "set-var", "team", "core"], |s| {
        s.set_var(&d, &VarAssignment::new("team", "core", false)?)
    });
    p.step(
        &["config", "defaults", "set-var", "who", "a,b", "--as-list"],
        |s| s.set_var(&d, &VarAssignment::new("who", "a,b", true)?),
    );
    let u = url("acme/app", 5);
    p.step(&["pr", "add", &u, "--feature", "Alpha"], |s| {
        s.add_prs(
            "Alpha",
            std::slice::from_ref(&u),
            AddOptions {
                with_defaults: true,
                ..Default::default()
            },
        )
    });
    p.step(&["pr", "apply-defaults", "acme/app#1"], |s| {
        s.apply_defaults(&on_pr("acme/app#1"))
    });
    p.step(&["pr", "apply-defaults", "acme/app#1"], |s| {
        s.apply_defaults(&on_pr("acme/app#1"))
    });
    p.step(&["feature", "apply-defaults", "Beta Two"], |s| {
        s.apply_defaults(&feat("Beta Two"))
    });
    let (a, b) = (url("acme/app", 6), url("acme/app", 7));
    p.step(
        &[
            "feature", "create", "Gamma", "--icon", "🎯", "--color", "green", "--add", &a, "--add",
            &b,
        ],
        |s| {
            let add = AddOptions {
                with_defaults: true,
                ..Default::default()
            };
            s.create_feature(
                "Gamma",
                &[a.clone(), b.clone()],
                CreateOptions {
                    add,
                    ..created("🎯", "green")
                },
            )
        },
    );
    p.step(&["config", "defaults", "unset-var", "who"], |s| {
        s.unset_var(&d, "who")
    });
    p.step(&["config", "defaults", "unset-var", "team"], |s| {
        s.unset_var(&d, "team")
    });
    p.step(&["config", "defaults", "remove-hook", "ci_failed"], |s| {
        s.remove_hook(&d, "ci_failed", None)
    });
    p.step(
        &[
            "config",
            "defaults",
            "add-schedule-action",
            "daily",
            "--notify-body",
            "also",
        ],
        |s| s.add_schedule_action(&d, "daily", &notify("also")),
    );
    p.step(
        &[
            "config",
            "defaults",
            "remove-schedule-action",
            "daily",
            "--index",
            "0",
        ],
        |s| s.remove_schedule_action(&d, "daily", Some(0)),
    );
    p.step(&["config", "defaults", "remove-schedule", "daily"], |s| {
        s.remove_schedule(&d, "daily")
    });
    p.step(&["config", "defaults", "remove-hook", "pr_merged"], |s| {
        s.remove_hook(&d, "pr_merged", None)
    });
}

#[test]
fn go_and_rust_writers_share_the_lock() {
    let p = Pair::new();
    let dir = p.go.dir();
    let svc = Service::new(&dir);
    svc.create_feature("Alpha", &[], created("🚀", "red"))
        .unwrap();
    const N: usize = 40;
    std::thread::scope(|scope| {
        scope.spawn(|| {
            for i in 0..N {
                p.go.run(&["feature", "set-var", "Alpha", &format!("go{i}"), "v"])
                    .unwrap();
            }
        });
        for t in 0..2 {
            let dir = dir.clone();
            scope.spawn(move || {
                let svc = Service::new(&dir);
                for i in 0..N {
                    let a = VarAssignment::new(&format!("rust{t}x{i}"), "v", false).unwrap();
                    svc.set_var(&feat("Alpha"), &a).unwrap();
                }
            });
        }
    });
    let v: serde_norway::Value = serde_norway::from_str(&read(&dir, "tracking.yaml")).unwrap();
    assert_eq!(v["features"][0]["vars"].as_mapping().unwrap().len(), 3 * N);
    assert!(!dir.join("tracking.yaml.lock").exists());
}

#[test]
fn a_lock_held_by_a_live_process_times_out_without_writing() {
    let dir = Temp::new();
    let mut svc = Service::new(&dir.0);
    svc.create_feature("Alpha", &[], created("🚀", "red"))
        .unwrap();
    let before = read(&dir.0, "tracking.yaml");
    let lock = format!(
        "pid: {}\ntimestamp: 2026-01-01T00:00:00Z\ntoken: someone-else\n",
        std::process::id()
    );
    fs::write(dir.0.join("tracking.yaml.lock"), &lock).unwrap();
    svc.lock_timeout = std::time::Duration::from_millis(200);
    assert!(svc.set_on_merged("Alpha", "remove").is_err());
    assert_eq!(read(&dir.0, "tracking.yaml"), before);
    assert_eq!(read(&dir.0, "tracking.yaml.lock"), lock);
}

#[test]
fn stack_comes_from_base_and_head_branches() {
    let dir = Temp::new();
    let svc = Service::new(&dir.0);
    svc.create_feature("Alpha", &[], created("🚀", "red"))
        .unwrap();
    let add = |n: u32, base: &str, head: &str| {
        let u = url("acme/app", n);
        let opts = AddOptions {
            branches: [(
                u.clone(),
                Branches {
                    base: base.into(),
                    head: head.into(),
                },
            )]
            .into(),
            ..Default::default()
        };
        svc.add_prs("Alpha", &[u], opts).unwrap().added[0].stack
    };
    assert_eq!(add(1, "main", "one"), 0);
    fs::write(
        dir.0.join("state.yaml"),
        "prs:\n  https://github.com/acme/app/pull/1:\n    snapshot:\n      headRefName: one\n  https://github.com/acme/app/pull/2:\n    snapshot:\n      headRefName: two\n",
    )
    .unwrap();
    assert_eq!(add(2, "one", "two"), 2);
    assert_eq!(svc.resolve(&pr("acme/app#1")).unwrap().stack, 1);
    assert_eq!(add(3, "two", "three"), 3);
    assert_eq!(add(4, "main", "four"), 0);
}

#[test]
fn var_values_with_a_leading_dash() {
    let p = Pair::new();
    let values = ["-3", "- item", "-", "--flag", "-x"];
    let args: Vec<String> = values
        .iter()
        .enumerate()
        .map(|(i, v)| format!("k{i}={v}"))
        .collect();
    let mut argv = vec!["feature", "create", "Z", "--icon", "🚀", "--color", "red"];
    for a in &args {
        argv.extend(["--var", a.as_str()]);
    }
    p.step(&argv, |s| {
        let mut opts = created("🚀", "red");
        for (i, v) in values.iter().enumerate() {
            opts.add
                .vars
                .push(VarAssignment::new(&format!("k{i}"), v, false)?);
        }
        s.create_feature("Z", &[], opts)
    });
}

#[test]
fn hooks_and_schedules_on_add_and_create() {
    let p = two_features();
    let hooks_json = r#"[{"event":"ci_failed","command":"echo x","timeout_seconds":7},{"event":"pr_merged","notify":{"body":"in"}}]"#;
    let hooks: Vec<HookSpec> = serde_json::from_str(hooks_json).unwrap();
    let u = url("acme/app", 1);
    p.step(
        &[
            "pr",
            "add",
            &u,
            "--feature",
            "Alpha",
            "--hook",
            hooks_json,
            "--skip-global-defaults",
        ],
        |s| {
            s.add_prs(
                "Alpha",
                std::slice::from_ref(&u),
                AddOptions {
                    hooks: hooks.clone(),
                    strict_add: true,
                    ..Default::default()
                },
            )
        },
    );
    p.step(
        &[
            "pr",
            "add",
            &u,
            "--feature",
            "Alpha",
            "--hook",
            hooks_json,
            "--skip-global-defaults",
        ],
        |s| {
            s.add_prs(
                "Alpha",
                std::slice::from_ref(&u),
                AddOptions {
                    hooks: hooks.clone(),
                    strict_add: true,
                    ..Default::default()
                },
            )
        },
    );
    p.step(
        &[
            "pr",
            "add",
            &u,
            "--feature",
            "Alpha",
            "--var",
            "k=v",
            "--skip-global-defaults",
        ],
        |s| {
            let vars = vec![VarAssignment::new("k", "v", false)?];
            s.add_prs(
                "Alpha",
                std::slice::from_ref(&u),
                AddOptions {
                    vars,
                    ..Default::default()
                },
            )
        },
    );
    let twice_json =
        r#"[{"event":"ci_failed","command":"echo x"},{"event":"ci_failed","command":"echo x"}]"#;
    let twice: Vec<HookSpec> = serde_json::from_str(twice_json).unwrap();
    let v = url("acme/app", 2);
    p.step(
        &[
            "pr",
            "add",
            &v,
            "--feature",
            "Alpha",
            "--hook",
            twice_json,
            "--skip-global-defaults",
        ],
        |s| {
            s.add_prs(
                "Alpha",
                std::slice::from_ref(&v),
                AddOptions {
                    hooks: twice.clone(),
                    strict_add: true,
                    ..Default::default()
                },
            )
        },
    );
    let sched_json = r#"[{"name":"weekly","cron":"@weekly","scope":"feature","mode":"per_pr","actions":[{"notify":{"body":"w"}}]},{"name":"daily","cron":"@daily","scope":"pr","expiry":"1h","actions":[{"command":"echo d"},{"notify":{"title":"T","body":"b"}}]}]"#;
    let schedules: Vec<ScheduleSpec> = serde_json::from_str(sched_json).unwrap();
    p.step(
        &[
            "feature",
            "create",
            "Gamma",
            "--icon",
            "🎯",
            "--color",
            "green",
            "--add",
            &v,
            "--schedule",
            sched_json,
            "--skip-global-defaults",
        ],
        |s| {
            let add = AddOptions {
                schedules: schedules.clone(),
                strict_add: true,
                ..Default::default()
            };
            s.create_feature(
                "Gamma",
                std::slice::from_ref(&v),
                CreateOptions {
                    add,
                    ..created("🎯", "green")
                },
            )
        },
    );
    p.step(
        &["feature", "create", "Gamma", "--schedule", sched_json],
        |s| {
            let add = AddOptions {
                schedules: schedules.clone(),
                strict_add: true,
                ..Default::default()
            };
            s.create_feature(
                "Gamma",
                &[],
                CreateOptions {
                    add,
                    ..Default::default()
                },
            )
        },
    );
}

#[test]
fn defaults_bulk_writers() {
    let p = two_features();
    let hooks_json = r#"[{"event":"ci_failed","command":"echo x"},{"event":"pr_merged","notify":{"body":"in"}}]"#;
    let hooks: Vec<HookSpec> = serde_json::from_str(hooks_json).unwrap();
    p.step(
        &["config", "defaults", "add-hooks", "--hooks", hooks_json],
        |s| s.add_default_hooks(&hooks),
    );
    p.step(
        &["config", "defaults", "add-hooks", "--hooks", hooks_json],
        |s| s.add_default_hooks(&hooks),
    );
    let sched_json = r#"[{"name":"daily","cron":"@daily","actions":[{"command":"echo d"}]},{"name":"weekly","cron":"@weekly","actions":[{"notify":{"body":"w"}}]}]"#;
    let schedules: Vec<ScheduleSpec> = serde_json::from_str(sched_json).unwrap();
    p.step(
        &[
            "config",
            "defaults",
            "add-schedules",
            "--schedules",
            sched_json,
        ],
        |s| s.add_default_schedules(&schedules),
    );
    p.step(
        &[
            "config",
            "defaults",
            "add-schedules",
            "--schedules",
            sched_json,
        ],
        |s| s.add_default_schedules(&schedules),
    );
}

/// `#` lines inside a literal block are script text, not comments.
#[test]
fn removing_a_multi_line_value_leaves_none_of_it_behind() {
    let p = two_features();
    let f = feat("Alpha");
    let script = "# step one\necho x\n# done";
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "ci_failed",
            "--command",
            script,
        ],
        |s| s.add_hook(&f, "ci_failed", &cmd(script)),
    );
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "pr_merged",
            "--command",
            "echo m",
        ],
        |s| s.add_hook(&f, "pr_merged", &cmd("echo m")),
    );
    p.step(&["feature", "remove-hook", "Alpha", "ci_failed"], |s| {
        s.remove_hook(&f, "ci_failed", None)
    });
    p.step(
        &[
            "feature",
            "add-hook",
            "Alpha",
            "ci_failed",
            "--command",
            script,
        ],
        |s| s.add_hook(&f, "ci_failed", &cmd(script)),
    );
    p.step(&["feature", "remove-hook", "Alpha", "pr_merged"], |s| {
        s.remove_hook(&f, "pr_merged", None)
    });
    p.step(&["feature", "remove-hook", "Alpha", "ci_failed"], |s| {
        s.remove_hook(&f, "ci_failed", None)
    });
    let var = "#!/bin/sh\necho hi\n# end";
    p.step(&["feature", "set-var", "Alpha", "script", var], |s| {
        s.set_var(&f, &VarAssignment::new("script", var, false)?)
    });
    p.step(&["feature", "set-var", "Alpha", "other", "x"], |s| {
        s.set_var(&f, &VarAssignment::new("other", "x", false)?)
    });
    p.step(&["feature", "unset-var", "Alpha", "script"], |s| {
        s.unset_var(&f, "script")
    });
    p.step(&["feature", "set-var", "Alpha", "script", var], |s| {
        s.set_var(&f, &VarAssignment::new("script", var, false)?)
    });
    p.step(&["feature", "set-var", "Alpha", "script", "plain"], |s| {
        s.set_var(&f, &VarAssignment::new("script", "plain", false)?)
    });
    p.step(&["feature", "unset-var", "Alpha", "other"], |s| {
        s.unset_var(&f, "other")
    });
    p.step(&["feature", "unset-var", "Alpha", "script"], |s| {
        s.unset_var(&f, "script")
    });
}
