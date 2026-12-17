//! The launchd manager: install, uninstall, restart, status and poll (Go
//! `internal/daemon/manager.go`). Every `launchctl` call goes through the
//! `Launchctl` seam, and the LaunchAgents path comes from `home`, so tests use
//! a fake launchctl and a temp home.

use crate::plist::{self, PlistParams};
use crate::state::State;
use chrono::{DateTime, Utc};
use prm_core::{Service, Time, pid_alive, write_atomic};
use serde::Serialize;
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

/// Sibling lean daemon binary. Install prefers it when it sits next to the main binary.
pub const LEAN_DAEMON_BINARY: &str = "prm-daemon";

/// Why a launchctl call failed: the exit status text and the command output.
#[derive(Debug, Clone, PartialEq)]
pub struct LaunchctlFailure {
    pub status: String,
    pub output: String,
}

/// Runs `launchctl <args>`. `Ok` carries the output on exit 0.
pub trait Launchctl {
    fn run(&self, args: &[String]) -> Result<String, LaunchctlFailure>;
}

/// The real launchctl, found on PATH. Only the binary uses it.
pub struct SystemLaunchctl;

impl Launchctl for SystemLaunchctl {
    fn run(&self, args: &[String]) -> Result<String, LaunchctlFailure> {
        let out = std::process::Command::new("launchctl")
            .args(args)
            .output()
            .map_err(|e| LaunchctlFailure {
                status: format!("cannot run launchctl: {e}"),
                output: String::new(),
            })?;
        let text = format!(
            "{}{}",
            String::from_utf8_lossy(&out.stdout),
            String::from_utf8_lossy(&out.stderr)
        );
        if out.status.success() {
            Ok(text)
        } else {
            let status = match out.status.code() {
                Some(code) => format!("exit status {code}"),
                None => "terminated by signal".to_string(),
            };
            Err(LaunchctlFailure {
                status,
                output: text,
            })
        }
    }
}

/// Collapses output to one line, capped at 500 characters (Go `condense`).
pub fn condense(s: &str) -> String {
    let joined = s.split_whitespace().collect::<Vec<_>>().join(" ");
    if joined.chars().count() > 500 {
        let cut: String = joined.chars().take(500).collect();
        format!("{cut}...")
    } else {
        joined
    }
}

/// Inputs for the manager. `binary` empty means this process's own executable.
pub struct Manager<'a> {
    pub config_dir: PathBuf,
    pub home: PathBuf,
    pub uid: u32,
    pub binary: String,
    /// The PATH this process was started with (Go: `CapturedPATH`).
    pub captured_path: String,
    pub environment: BTreeMap<String, String>,
    pub launchctl: &'a dyn Launchctl,
}

/// Result of `install` (Go `InstallResult`).
#[derive(Debug, PartialEq, Serialize)]
pub struct Installed {
    pub label: String,
    pub plist_path: String,
    pub binary_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub binary_warning: String,
    pub program_arguments: Vec<String>,
    pub plist_environment_path: String,
    pub config_dir: String,
    pub daemon_log_path: String,
    pub loaded: bool,
}

/// Result of `uninstall` (Go `UninstallResult`). `bootout_error` is a tolerated launchctl failure.
#[derive(Debug, PartialEq)]
pub struct Uninstalled {
    pub plist_path: PathBuf,
    pub plist_removed: bool,
    pub bootout_error: Option<String>,
}

/// The next schedule slot across all entries (Go `NextSchedule`).
#[derive(Debug, PartialEq, Serialize)]
pub struct NextSchedule {
    pub name: String,
    pub scope: String,
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub pr_url: String,
    pub next_due: Time,
}

/// What `status` reports (Go `Status`). Field names are the JSON keys.
#[derive(Debug, Default, PartialEq, Serialize)]
pub struct Status {
    pub label: String,
    pub config_dir: String,
    pub plist_path: String,
    pub installed: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub plist_error: String,
    pub plist_environment_path: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub program_arguments: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub binary_path: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub binary_warning: String,
    pub loaded: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub loaded_error: String,
    pub pid_file: String,
    pub pid_file_pid: Option<i32>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub pid_file_error: String,
    pub running: bool,
    pub daemon_log_path: String,
    pub last_poll_at: Option<Time>,
    pub poll_error: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub poll_error_at: Option<Time>,
    pub consecutive_poll_failures: i64,
    pub next_poll_delay_seconds: i64,
    pub poll_interval_seconds: i64,
    pub next_poll_at: Option<Time>,
    pub next_poll_unknown: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub next_poll_unknown_reason: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub state_error: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub next_schedule: Option<NextSchedule>,
}

/// Result of `poll`: the daemon PID that was signalled.
#[derive(Debug, PartialEq)]
pub struct Polled {
    pub pid: i32,
}

/// Why `poll` did not signal. `not_running` is Go's `ErrNotRunning`.
#[derive(Debug, PartialEq)]
pub struct PollError {
    pub not_running: bool,
    pub message: String,
}

impl Manager<'_> {
    /// `<home>/Library/LaunchAgents/com.pr-manager.daemon.plist`.
    pub fn plist_path(&self) -> PathBuf {
        plist::plist_path_for_home(&self.home)
    }

    /// The plist environment: the config environment, with PATH resolved.
    pub fn resolved_environment(&self) -> BTreeMap<String, String> {
        let mut env = self.environment.clone();
        let over = self
            .environment
            .get("PATH")
            .map(String::as_str)
            .unwrap_or("");
        env.insert("PATH".into(), plist::build_path(&self.captured_path, over));
        env
    }

    fn domain(&self) -> String {
        format!("gui/{}", self.uid)
    }

    fn domain_target(&self) -> String {
        format!("gui/{}/{}", self.uid, plist::LABEL)
    }

    fn launchctl(&self, args: &[&str]) -> Result<String, LaunchctlFailure> {
        let owned: Vec<String> = args.iter().map(|s| s.to_string()).collect();
        self.launchctl.run(&owned)
    }

    /// The binary the plist should run (Go `resolvedBinaryPath`): the lean sibling when it is an
    /// executable file, else the main binary. Returns (path, warning); the warning is empty only
    /// when the sibling was chosen.
    pub fn resolved_binary(&self) -> Result<(String, String), String> {
        let raw = if self.binary.is_empty() {
            std::env::current_exe()
                .map_err(|e| format!("daemon: locate current binary: {e}"))?
                .display()
                .to_string()
        } else {
            self.binary.clone()
        };
        let mut abs =
            std::path::absolute(&raw).map_err(|e| format!("daemon: binary path {raw:?}: {e}"))?;
        if let Ok(resolved) = std::fs::canonicalize(&abs) {
            abs = resolved;
        }
        let sibling = abs.with_file_name(LEAN_DAEMON_BINARY);
        if sibling == abs {
            return Ok((abs.display().to_string(), String::new()));
        }
        let shown = abs.display();
        match std::fs::metadata(&sibling) {
            Err(_) => Ok((
                shown.to_string(),
                format!(
                    "lean daemon binary {} not found next to {shown}; falling back to the main binary (less memory-efficient); install both binaries side by side, e.g. scripts/install.sh",
                    sibling.display()
                ),
            )),
            Ok(st)
                if st.is_dir()
                    || std::os::unix::fs::PermissionsExt::mode(&st.permissions()) & 0o111 == 0 =>
            {
                Ok((
                    shown.to_string(),
                    format!(
                        "lean daemon binary {} exists but is not executable; falling back to the main binary {shown} (less memory-efficient); make it executable or reinstall both binaries, e.g. scripts/install.sh",
                        sibling.display()
                    ),
                ))
            }
            Ok(_) => Ok((sibling.display().to_string(), String::new())),
        }
    }

    /// Writes the plist, then reloads it: bootout (failure tolerated), write, bootstrap.
    pub fn install(&self) -> Result<Installed, String> {
        let (binary, warning) = self.resolved_binary()?;
        let env = self.resolved_environment();
        let include = !plist::is_default_config_dir(&self.config_dir, &self.home);
        let config_dir = self.config_dir.display().to_string();
        let params = PlistParams {
            binary: binary.clone(),
            config_dir: config_dir.clone(),
            include_config_dir: include,
            environment: env.clone(),
        };
        let data = plist::generate(&params)?;
        let path = self.plist_path();
        let _ = self.launchctl(&["bootout", &self.domain_target()]);
        let dir = path.parent().unwrap_or(Path::new("."));
        std::fs::create_dir_all(dir)
            .map_err(|e| format!("daemon: create LaunchAgents dir: {e}"))?;
        write_atomic(&path, data.as_bytes()).map_err(|e| format!("daemon: write plist: {e}"))?;
        let plist_text = path.display().to_string();
        self.launchctl(&["bootstrap", &self.domain(), &plist_text])
            .map_err(|f| {
                format!(
                    "daemon: launchctl bootstrap {} {plist_text} failed: {}: {}",
                    self.domain(),
                    f.status,
                    condense(&f.output)
                )
            })?;
        Ok(Installed {
            label: plist::LABEL.into(),
            plist_path: path.display().to_string(),
            binary_path: binary.clone(),
            binary_warning: warning,
            program_arguments: plist::program_arguments(&binary, &config_dir, include),
            plist_environment_path: env.get("PATH").cloned().unwrap_or_default(),
            config_dir,
            daemon_log_path: self.config_dir.join("daemon.log").display().to_string(),
            loaded: true,
        })
    }

    /// Boots the service out (failure is reported, not fatal) and removes the plist.
    pub fn uninstall(&self) -> Result<Uninstalled, String> {
        let path = self.plist_path();
        let bootout_error = self
            .launchctl(&["bootout", &self.domain_target()])
            .err()
            .map(|f| {
                let out = f.output.trim().to_string();
                if out.is_empty() { f.status } else { out }
            });
        match std::fs::remove_file(&path) {
            Ok(()) => Ok(Uninstalled {
                plist_path: path,
                plist_removed: true,
                bootout_error,
            }),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(Uninstalled {
                plist_path: path,
                plist_removed: false,
                bootout_error,
            }),
            Err(e) => Err(format!("daemon: remove plist {}: {e}", path.display())),
        }
    }

    /// `launchctl kickstart -k`. A failure means the service is not loaded.
    pub fn restart(&self) -> Result<(), String> {
        let target = self.domain_target();
        self.launchctl(&["kickstart", "-k", &target])
            .map(|_| ())
            .map_err(|f| {
                format!(
                    "daemon not loaded: {target} (launchctl kickstart failed: {}: {}); run 'pr-manager daemon install' to install and load it",
                    f.status,
                    condense(&f.output)
                )
            })
    }

    /// Reads the plist, launchctl and the daemon's own state. Problems go into the report, not an error.
    pub fn status(&self) -> Result<Status, String> {
        let dir = &self.config_dir;
        let plist_path = self.plist_path();
        let pid_path = dir.join("daemon.pid");
        let mut out = Status {
            label: plist::LABEL.into(),
            config_dir: dir.display().to_string(),
            plist_path: plist_path.display().to_string(),
            pid_file: pid_path.display().to_string(),
            daemon_log_path: dir.join("daemon.log").display().to_string(),
            ..Status::default()
        };
        if let Ok(text) = std::fs::read_to_string(&plist_path) {
            out.installed = true;
            match plist::parse(&text) {
                Ok(info) => {
                    out.plist_environment_path =
                        info.environment.get("PATH").cloned().unwrap_or_default();
                    if let Some(first) = info.program_arguments.first() {
                        out.binary_path = first.clone();
                    }
                    out.program_arguments = info.program_arguments;
                }
                Err(e) => out.plist_error = e,
            }
        }
        if let Ok((resolved, resolve_warning)) = self.resolved_binary() {
            if out.installed && !out.binary_path.is_empty() && out.binary_path != resolved {
                out.binary_warning = format!(
                    "installed plist program {} differs from resolved daemon binary {resolved}; run 'pr-manager daemon install' to refresh",
                    out.binary_path
                );
            } else if !out.installed && !resolve_warning.is_empty() {
                out.binary_warning = resolve_warning;
            }
        }

        match self.launchctl(&["print", &self.domain_target()]) {
            Ok(_) => out.loaded = true,
            Err(f) => {
                out.loaded = false;
                let text = condense(&f.output);
                out.loaded_error = if text.is_empty() { f.status } else { text };
            }
        }

        match read_pid_file(&pid_path) {
            Err(e) => out.pid_file_error = e,
            Ok(Some(pid)) => {
                out.pid_file_pid = Some(pid);
                out.running = pid > 0 && pid_alive(pid);
            }
            Ok(None) => {}
        }

        let interval = crate::poll::clamp_interval(
            crate::config::Config::load(dir)
                .map(|c| c.poll_interval_seconds)
                .unwrap_or(0),
        );
        out.poll_interval_seconds = interval;

        let state = State::load(dir);
        let now = Utc::now();
        match &state {
            Ok(st) => {
                out.last_poll_at = st.generated_at;
                out.poll_error = st.poll_error.clone();
                out.poll_error_at = st.poll_error_at;
                out.consecutive_poll_failures = st.consecutive_poll_failures;
                out.next_poll_delay_seconds = st.next_poll_delay_seconds;
            }
            Err(e) => out.state_error = e.clone(),
        }
        out.next_schedule = soonest_schedule(dir, state.as_ref().ok(), now);

        if !out.running {
            out.next_poll_unknown = true;
            out.next_poll_unknown_reason = "daemon not running (no live pid in pidfile)".into();
        } else {
            match later_time(out.last_poll_at.as_ref(), out.poll_error_at.as_ref()) {
                None => {
                    out.next_poll_unknown = true;
                    out.next_poll_unknown_reason =
                        "no poll has run yet (no generated_at/poll_error_at in state.yaml)".into();
                }
                Some(anchor) => {
                    let delay = if out.next_poll_delay_seconds <= 0 {
                        interval
                    } else {
                        out.next_poll_delay_seconds
                    };
                    let next = anchor.0.with_timezone(&Utc) + chrono::TimeDelta::seconds(delay);
                    out.next_poll_at = Some(Time(next.fixed_offset()));
                }
            }
        }
        Ok(out)
    }

    /// Sends SIGUSR1 to the PID in daemon.pid. Missing, unparseable, stale, or dead PIDs are not signalled.
    pub fn poll(&self) -> Result<Polled, PollError> {
        Service::new(&self.config_dir)
            .poll_daemon()
            .map(|pid| Polled { pid })
            .map_err(|e| PollError {
                not_running: e.code == "daemon_not_running",
                message: e.message,
            })
    }
}

/// Reads the pidfile: `Ok(None)` when absent, the PID when it parses, a Go-style parse error otherwise.
pub fn read_pid_file(path: &Path) -> Result<Option<i32>, String> {
    let text = match std::fs::read_to_string(path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(format!("read {}: {e}", path.display())),
    };
    let Some(first) = text.split_whitespace().next() else {
        return Err(format!("parse {}: empty pidfile", path.display()));
    };
    match first.parse::<i32>() {
        Ok(pid) if pid > 0 => Ok(Some(pid)),
        _ => Err(format!(
            "parse {}: {:?} is not a PID",
            path.display(),
            text.trim()
        )),
    }
}

/// The later of two optional times (Go `laterTime`).
fn later_time<'a>(a: Option<&'a Time>, b: Option<&'a Time>) -> Option<&'a Time> {
    match (a, b) {
        (None, b) => b,
        (a, None) => a,
        (Some(a), Some(b)) => Some(if b.0 > a.0 { b } else { a }),
    }
}

/// The soonest upcoming schedule slot across tracking (Go `soonestSchedule`). Archived features
/// are skipped; a schedule whose cron does not parse is skipped; ties keep the first in order.
fn soonest_schedule(dir: &Path, state: Option<&State>, now: DateTime<Utc>) -> Option<NextSchedule> {
    let text = std::fs::read_to_string(dir.join("tracking.yaml")).ok()?;
    let root = serde_norway::from_str::<serde_norway::Value>(&text).ok()?;
    let mut best: Option<NextSchedule> = None;
    let features = root.get("features").and_then(|v| v.as_sequence())?;
    let mut consider =
        |scope: &str,
         feature: &str,
         pr_url: &str,
         name: &str,
         cfg: &serde_norway::Value,
         slots: Option<&BTreeMap<String, crate::state::ScheduleState>>| {
            let cron = cfg.get("cron").and_then(|v| v.as_str()).unwrap_or_default();
            let tz = cfg
                .get("timezone")
                .and_then(|v| v.as_str())
                .unwrap_or_default();
            let last = slots
                .and_then(|s| s.get(name))
                .and_then(|s| s.last_fired_slot.as_ref())
                .map(|t| t.0.with_timezone(&Utc));
            let Ok(next) = prm_core::cron::next_due(cron, tz, last.as_ref(), &now) else {
                return;
            };
            let next = next.with_timezone(&Utc);
            let next = DateTime::from_timestamp(next.timestamp(), 0).unwrap_or(next);
            if best
                .as_ref()
                .is_none_or(|b| next < b.next_due.0.with_timezone(&Utc))
            {
                best = Some(NextSchedule {
                    name: name.into(),
                    scope: scope.into(),
                    feature: feature.into(),
                    pr_url: pr_url.into(),
                    next_due: Time(next.fixed_offset()),
                });
            }
        };
    for feat in features {
        if feat
            .get("archived")
            .and_then(|v| v.as_bool())
            .unwrap_or(false)
        {
            continue;
        }
        let name = feat
            .get("name")
            .and_then(|v| v.as_str())
            .unwrap_or_default();
        let feat_slots = state
            .and_then(|s| s.features.get(name))
            .map(|f| &f.schedules);
        for (sched_name, cfg) in mapping_entries(feat.get("schedules")) {
            consider("feature", name, "", &sched_name, &cfg, feat_slots);
        }
        for pr in feat
            .get("prs")
            .and_then(|v| v.as_sequence())
            .into_iter()
            .flatten()
        {
            let url = pr.get("url").and_then(|v| v.as_str()).unwrap_or_default();
            let pr_slots = state.and_then(|s| s.prs.get(url)).map(|p| &p.schedules);
            for (sched_name, cfg) in mapping_entries(pr.get("schedules")) {
                consider("pr", name, url, &sched_name, &cfg, pr_slots);
            }
        }
    }
    best
}

/// `(key, value)` pairs of a YAML mapping, keys sorted (Go sorts schedule names).
fn mapping_entries(v: Option<&serde_norway::Value>) -> Vec<(String, serde_norway::Value)> {
    let Some(serde_norway::Value::Mapping(m)) = v else {
        return Vec::new();
    };
    let mut out: Vec<(String, serde_norway::Value)> = m
        .iter()
        .filter_map(|(k, v)| k.as_str().map(|k| (k.to_string(), v.clone())))
        .collect();
    out.sort_by(|a, b| a.0.cmp(&b.0));
    out
}

/// Reads the `environment:` string map from config.yaml. A missing file or other
/// value shape gives an empty map (the loader reports config errors on its own).
pub fn config_environment(config_dir: &Path) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    let Ok(text) = std::fs::read_to_string(config_dir.join("config.yaml")) else {
        return out;
    };
    let Ok(serde_norway::Value::Mapping(root)) =
        serde_norway::from_str::<serde_norway::Value>(&text)
    else {
        return out;
    };
    if let Some(serde_norway::Value::Mapping(env)) = root.get("environment") {
        for (k, v) in env {
            if let (Some(k), Some(v)) = (k.as_str(), v.as_str()) {
                out.insert(k.to_string(), v.to_string());
            }
        }
    }
    out
}

/// The real user id, for the `gui/<uid>` launchd domain.
pub fn current_uid() -> u32 {
    // SAFETY: getuid takes no arguments and cannot fail.
    unsafe { libc::getuid() }
}
