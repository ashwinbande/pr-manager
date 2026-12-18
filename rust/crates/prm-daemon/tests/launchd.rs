//! Launchd side: the plist bytes against Go's `GeneratePlist`, the manager's
//! install/uninstall/restart/status with a recording fake launchctl and a temp
//! HOME, and the binary's commands with a fake `launchctl` on PATH.
//! Nothing here touches the real `~/Library/LaunchAgents`, `~/.config` or launchctl.

mod common;

use prm_daemon::manager::{Launchctl, LaunchctlFailure, Manager};
use prm_daemon::plist;
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

/// A helper path that never exists: spawned daemons never show a real notification.
const NO_NOTIFY_HELPER: &str = "/nonexistent/pr-manager-notify";

/// A launchctl stand-in that records each call and can fail bootout or kickstart.
#[derive(Default)]
struct Fake {
    calls: RefCell<Vec<Vec<String>>>,
    fail_bootout: bool,
    fail_kickstart: bool,
}

impl Launchctl for Fake {
    fn run(&self, args: &[String]) -> Result<String, LaunchctlFailure> {
        self.calls.borrow_mut().push(args.to_vec());
        let fail = match args.first().map(String::as_str) {
            Some("bootout") => self.fail_bootout,
            Some("kickstart") => self.fail_kickstart,
            _ => false,
        };
        if fail {
            Err(LaunchctlFailure {
                status: "exit status 3".into(),
                output: "Boot-out failed: 3: No such process".into(),
            })
        } else {
            Ok(String::new())
        }
    }
}

/// A fresh directory under the target tmp dir.
fn fresh(tag: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join("launchd")
        .join(format!("{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).expect("tmp dir");
    dir
}

fn manager<'a>(
    home: &Path,
    config_dir: &Path,
    fake: &'a dyn Launchctl,
    captured: &str,
    env: &[(&str, &str)],
) -> Manager<'a> {
    Manager {
        config_dir: config_dir.to_path_buf(),
        home: home.to_path_buf(),
        uid: 501,
        binary: "/opt/tools dir/prm-daemon".into(),
        captured_path: captured.into(),
        environment: env
            .iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect::<BTreeMap<_, _>>(),
        launchctl: fake,
    }
}

/// The Go plistdiff helper, built once into the test target dir.
fn go_plistdiff() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let out = Path::new(env!("CARGO_TARGET_TMPDIR")).join("plistdiff");
        let status = Command::new("go")
            .current_dir(common::go_root())
            .args(["build", "-o"])
            .arg(&out)
            .arg("./paritytools/plistdiff")
            .status()
            .expect("these tests need `go` on PATH");
        assert!(
            status.success(),
            "go build of legacy-go/paritytools/plistdiff failed"
        );
        out
    })
}

#[test]
fn installed_plist_is_byte_identical_to_go() {
    // (name, home, config dir under home or absolute, captured PATH, env pairs)
    type Case = (
        &'static str,
        &'static str,
        &'static str,
        &'static str,
        Vec<(&'static str, &'static str)>,
    );
    let cases: Vec<Case> = vec![
        (
            "default-dir",
            "/h",
            "/h/.config/pr-manager",
            "/usr/bin:/bin",
            vec![],
        ),
        (
            "custom-dir-escapes",
            "/h",
            "/h/cfg dir & <x>/it's \"q\"",
            "/usr/bin",
            vec![("PATH", "/custom/bin:/x"), ("LANG", "en_US.UTF-8 <&>'\"")],
        ),
        (
            "dedupe-captured",
            "/h",
            "/h/.config/pr-manager/",
            "/a:/a::/b:/usr/bin",
            vec![],
        ),
        (
            "empty-captured",
            "/h",
            "/h/.config/other",
            "",
            vec![("ZED", "1"), ("ALPHA", "2")],
        ),
    ];
    for (name, home, cfg, captured, env) in cases {
        let root = fresh(&format!("plist-{name}"));
        let home = root.join("home").join(home.trim_start_matches('/'));
        let cfg = if cfg.starts_with("/h/") {
            home.join(cfg.trim_start_matches("/h/"))
        } else {
            PathBuf::from(cfg)
        };
        let fake = Fake::default();
        let m = manager(&home, &cfg, &fake, captured, &env);
        m.install()
            .unwrap_or_else(|e| panic!("{name}: install: {e}"));
        let rust_bytes = std::fs::read(plist::plist_path_for_home(&home)).expect("plist written");

        let mut args = vec![
            home.display().to_string(),
            cfg.display().to_string(),
            "/opt/tools dir/prm-daemon".to_string(),
            captured.to_string(),
        ];
        args.extend(env.iter().map(|(k, v)| format!("{k}={v}")));
        let go = Command::new(go_plistdiff())
            .args(&args)
            .output()
            .expect("run plistdiff");
        assert!(
            go.status.success(),
            "{name}: plistdiff: {}",
            String::from_utf8_lossy(&go.stderr)
        );
        assert_eq!(
            String::from_utf8_lossy(&rust_bytes),
            String::from_utf8_lossy(&go.stdout),
            "{name}: plist differs from Go"
        );
    }
}

#[test]
fn install_writes_the_plist_then_bootout_and_bootstrap() {
    let root = fresh("install");
    let home = root.join("home");
    let cfg = home.join(".config/pr-manager");
    let fake = Fake::default();
    let m = manager(&home, &cfg, &fake, "/usr/bin", &[]);
    let out = m.install().expect("install");
    assert!(Path::new(&out.plist_path).is_file());
    assert_eq!(
        *fake.calls.borrow(),
        vec![
            vec![
                "bootout".to_string(),
                "gui/501/com.pr-manager.daemon".to_string()
            ],
            vec![
                "bootstrap".to_string(),
                "gui/501".to_string(),
                out.plist_path.clone(),
            ],
        ]
    );
    // Default config dir: no --config-dir in ProgramArguments.
    assert_eq!(
        out.program_arguments,
        ["/opt/tools dir/prm-daemon", "daemon", "run"]
    );
}

#[test]
fn uninstall_tolerates_a_bootout_error_and_removes_the_plist() {
    let root = fresh("uninstall");
    let home = root.join("home");
    let cfg = root.join("cfg");
    let ok = Fake::default();
    manager(&home, &cfg, &ok, "/usr/bin", &[])
        .install()
        .expect("install");

    let failing = Fake {
        fail_bootout: true,
        ..Fake::default()
    };
    let out = manager(&home, &cfg, &failing, "/usr/bin", &[])
        .uninstall()
        .expect("uninstall");
    assert!(out.plist_removed);
    assert!(
        out.bootout_error
            .is_some_and(|e| e.contains("Boot-out failed"))
    );
    assert!(!plist::plist_path_for_home(&home).exists());

    let again = manager(&home, &cfg, &failing, "/usr/bin", &[])
        .uninstall()
        .expect("second uninstall");
    assert!(!again.plist_removed, "a missing plist is not an error");
}

#[test]
fn restart_names_daemon_not_loaded_when_kickstart_fails() {
    let root = fresh("restart");
    let home = root.join("home");
    let cfg = root.join("cfg");
    let fake = Fake::default();
    manager(&home, &cfg, &fake, "/usr/bin", &[])
        .restart()
        .expect("restart ok");
    assert_eq!(
        fake.calls.borrow()[0],
        ["kickstart", "-k", "gui/501/com.pr-manager.daemon"]
    );

    let failing = Fake {
        fail_kickstart: true,
        ..Fake::default()
    };
    let err = manager(&home, &cfg, &failing, "/usr/bin", &[])
        .restart()
        .expect_err("not loaded");
    assert!(err.starts_with("daemon not loaded"), "{err}");
    assert!(err.contains("pr-manager daemon install"), "{err}");
}

#[test]
fn status_reads_the_installed_plist_and_reports_no_daemon() {
    let root = fresh("status");
    let home = root.join("home");
    let cfg = root.join("cfg");
    std::fs::create_dir_all(&cfg).expect("cfg");
    let fake = Fake::default();
    let before = manager(&home, &cfg, &fake, "/usr/bin", &[])
        .status()
        .expect("status");
    assert!(!before.installed);
    assert_eq!(before.pid_file_pid, None);

    manager(&home, &cfg, &fake, "/usr/bin", &[("PATH", "/custom/bin")])
        .install()
        .expect("install");
    let after = manager(&home, &cfg, &fake, "/usr/bin", &[])
        .status()
        .expect("status");
    assert!(after.installed);
    assert_eq!(after.plist_environment_path, "/custom/bin");
    // The config dir is not the default, so ProgramArguments names it.
    assert_eq!(
        after.program_arguments,
        [
            "/opt/tools dir/prm-daemon",
            "daemon",
            "run",
            "--config-dir",
            &cfg.display().to_string()
        ]
    );
    assert_eq!(after.poll_interval_seconds, 90);
}

#[test]
fn poll_without_a_daemon_is_a_not_running_error() {
    let root = fresh("poll");
    let fake = Fake::default();
    let m = manager(
        &root.join("home"),
        &root.join("cfg"),
        &fake,
        "/usr/bin",
        &[],
    );
    let err = m.poll().expect_err("no daemon");
    assert!(err.not_running, "{:?}", err.message);
    assert!(
        err.message.starts_with("daemon not running"),
        "{}",
        err.message
    );
}

/// A fake `launchctl` on PATH that appends its argv to a log and exits 0.
fn fake_launchctl_on_path(root: &Path) -> (PathBuf, PathBuf) {
    use std::os::unix::fs::PermissionsExt;
    let bin = root.join("fakebin");
    std::fs::create_dir_all(&bin).expect("fakebin");
    let log = root.join("launchctl.log");
    let exe = bin.join("launchctl");
    std::fs::write(
        &exe,
        format!("#!/bin/sh\necho \"$@\" >> '{}'\nexit 0\n", log.display()),
    )
    .expect("script");
    std::fs::set_permissions(&exe, std::fs::Permissions::from_mode(0o755)).expect("chmod");
    (bin, log)
}

#[test]
fn binary_install_and_uninstall_use_only_the_fake_launchctl_and_temp_home() {
    let root = fresh("binary");
    let home = root.join("home");
    let cfg = root.join("cfg");
    let (bin, log) = fake_launchctl_on_path(&root);
    let path = format!("{}:/usr/bin:/bin", bin.display());
    let run = |args: &[&str]| {
        Command::new(env!("CARGO_BIN_EXE_prm-daemon"))
            .args(args)
            .arg("--config-dir")
            .arg(&cfg)
            .env("HOME", &home)
            .env("PATH", &path)
            .env("PR_MANAGER_NOTIFY_HELPER", NO_NOTIFY_HELPER)
            .output()
            .expect("run prm-daemon")
    };

    let install = run(&["install"]);
    assert!(
        install.status.success(),
        "{}",
        String::from_utf8_lossy(&install.stderr)
    );
    let text = String::from_utf8_lossy(&install.stdout).to_string();
    assert!(
        text.starts_with("installed com.pr-manager.daemon\n"),
        "{text}"
    );
    assert!(text.ends_with("loaded: yes\n"), "{text}");
    assert!(plist::plist_path_for_home(&home).is_file());
    let calls = std::fs::read_to_string(&log).expect("launchctl log");
    assert!(calls.contains("bootout gui/"), "{calls}");
    assert!(calls.contains("bootstrap gui/"), "{calls}");

    let status = run(&["status"]);
    assert!(status.status.success());
    assert!(String::from_utf8_lossy(&status.stdout).contains("installed: yes"));

    let uninstall = run(&["uninstall"]);
    assert!(
        uninstall.status.success(),
        "{}",
        String::from_utf8_lossy(&uninstall.stderr)
    );
    assert!(String::from_utf8_lossy(&uninstall.stdout).contains("plist removed: yes"));
    assert!(!plist::plist_path_for_home(&home).exists());
}
