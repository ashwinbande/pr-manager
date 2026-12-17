//! Write path for local state: everything that changes `tracking.yaml`,
//! `ui.yaml` or `config.yaml` without talking to GitHub. The behavior spec is
//! Go's `internal/core` + `internal/store`; error codes and messages match it.

mod actionlog;
mod actions;
mod daemon;
mod defaults;
mod feature;
mod github;
mod hooks;
mod merged;
mod pr;
pub(crate) mod scan;
mod snooze;
pub use scan::{PR_EVENTS, is_valid_var_key, var_env_name};
mod schedules;
mod stack;
use extras::Extras;
mod extras;
mod store;
pub use store::{FileLock, acquire, pid_alive, write_atomic};
mod vars;
mod yamledit;
mod yamlrender;
mod yamltree;

pub use actionlog::*;
pub use actions::*;
pub use daemon::*;
pub use defaults::*;
pub use feature::*;
pub use github::*;
pub use hooks::*;
pub use pr::*;
pub use scan::*;
pub use schedules::*;
pub use snooze::*;
pub use vars::*;

use chrono::{DateTime, SecondsFormat, Utc};
use serde::{Deserialize, Serialize};
use serde_norway::Value;
use std::path::{Path, PathBuf};
use std::time::Duration;
use yamledit::{Doc, Seg, Seg::I, Seg::K, Y, s};

/// A user-facing failure with the Go app's machine code and exit code.
/// `code` is empty for parse, I/O and lock failures.
#[derive(Debug, Clone, PartialEq)]
pub struct WriteError {
    pub code: String,
    pub message: String,
    pub hint: String,
    pub exit_code: i32,
}

impl WriteError {
    pub(crate) fn usage(
        code: &str,
        message: impl Into<String>,
        hint: impl Into<String>,
    ) -> WriteError {
        WriteError {
            code: code.into(),
            message: message.into(),
            hint: hint.into(),
            exit_code: 2,
        }
    }

    pub(crate) fn confirm(message: String, hint: &str) -> WriteError {
        WriteError {
            code: "confirmation_required".into(),
            message,
            hint: hint.into(),
            exit_code: 4,
        }
    }

    pub(crate) fn store(message: String) -> WriteError {
        WriteError::usage("", message, "")
    }
}

impl std::fmt::Display for WriteError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for WriteError {}

use WriteError as Error;
pub type Result<T, E = WriteError> = std::result::Result<T, E>;

fn random_u64() -> u64 {
    use std::hash::{BuildHasher, Hasher};
    // RandomState is seeded from the OS; enough for lock tokens and emoji picks.
    std::collections::hash_map::RandomState::new()
        .build_hasher()
        .finish()
}

/// All local-state operations on one config directory.
#[derive(Debug, Clone)]
pub struct Service {
    dir: PathBuf,
    /// How long to wait for a lockfile held by a live process.
    pub lock_timeout: Duration,
    /// Fixed clock for tests; `None` is the system clock.
    pub now: Option<DateTime<Utc>>,
    /// GitHub client. `None` (the default) never starts a process: GitHub
    /// operations fail and adds skip stack detection. Set `Some(Gh::default())`
    /// for the owner's `gh`.
    pub gh: Option<crate::Gh>,
}

/// `ui.yaml`: TUI view state.
#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Ui {
    pub collapsed: Vec<CollapsedEntry>,
    pub done_auto_collapsed: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CollapsedEntry {
    pub feature: String,
    /// `None` for a feature-level row.
    pub repo: Option<String>,
}

impl Service {
    pub fn new(dir: impl Into<PathBuf>) -> Service {
        Service {
            dir: dir.into(),
            lock_timeout: Duration::from_secs(30),
            now: None,
            gh: None,
        }
    }

    pub fn dir(&self) -> &Path {
        &self.dir
    }

    pub(crate) fn now(&self) -> DateTime<Utc> {
        let t = self.now.unwrap_or_else(Utc::now);
        DateTime::from_timestamp(t.timestamp(), 0).unwrap_or(t)
    }

    fn read_doc(&self, file: &str) -> Result<Option<Doc>> {
        let path = self.dir.join(file);
        let text = match std::fs::read_to_string(&path) {
            Ok(t) => t,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(Error::store(format!("{}: {e}", path.display()))),
        };
        let doc = Doc::parse(text).map_err(|e| Error::store(format!("{}: {e}", path.display())))?;
        if !doc.value().is_mapping() {
            return Err(Error::store(format!(
                "{}: document root must be a mapping",
                path.display()
            )));
        }
        let field = file.replace(".yaml", "_version");
        let version = doc.value().get(field.as_str()).and_then(Value::as_i64);
        if let Some(v) = version.filter(|v| *v > 1) {
            return Err(Error::store(format!(
                "unsupported schema version: {field} is {v} in {}, but this build supports version 1",
                path.display()
            )));
        }
        Ok(Some(doc))
    }

    /// The decoded tracking document; a missing file reads as no features.
    pub(crate) fn tracking(&self) -> Result<Value> {
        let v = match self.read_doc("tracking.yaml")? {
            Some(d) => d.value().clone(),
            None => Value::Mapping(Default::default()),
        };
        check_tracking(&v)?;
        Ok(v)
    }

    pub(crate) fn config(&self) -> Result<Value> {
        Ok(match self.read_doc("config.yaml")? {
            Some(d) => d.value().clone(),
            None => Value::Mapping(Default::default()),
        })
    }

    /// Locks `file`, re-reads it, applies `f` and writes the result atomically.
    /// Nothing is written when `f` fails or changes nothing.
    fn update<T>(
        &self,
        file: &str,
        seed: &str,
        f: impl FnOnce(&mut Doc) -> Result<T>,
    ) -> Result<T> {
        let path = self.dir.join(file);
        let _lock = store::acquire(&path, self.lock_timeout)?;
        let loaded = self.read_doc(file)?;
        let exists = loaded.is_some();
        let mut doc = match loaded {
            Some(d) => d,
            None => Doc::parse(seed.into()).map_err(Error::store)?,
        };
        let before = doc.text().to_string();
        // Editor refusals carry a line number; name the file they belong to.
        let out = f(&mut doc).map_err(|mut e| {
            if e.code.is_empty() {
                e.message = format!("{}: {}", path.display(), e.message);
            }
            e
        })?;
        if before != doc.text() || (!exists && doc.text() != seed) {
            store::write_atomic(&path, doc.text().as_bytes())?;
        }
        Ok(out)
    }

    fn update_tracking<T>(&self, f: impl FnOnce(&mut Doc) -> Result<T>) -> Result<T> {
        self.update(
            "tracking.yaml",
            "tracking_version: 1\nfeatures: []\n",
            |doc| {
                check_tracking(doc.value())?;
                if doc.value().get("tracking_version").is_none() {
                    edit(doc.set(&[], "tracking_version", Y::Int(1), &[]))?;
                }
                if !doc.value().get("features").is_some_and(Value::is_sequence) {
                    edit(doc.set(&[], "features", Y::Seq(vec![]), &[]))?;
                }
                f(doc)
            },
        )
    }

    fn update_config<T>(&self, f: impl FnOnce(&mut Doc) -> Result<T>) -> Result<T> {
        self.update("config.yaml", "config_version: 1\n", f)
    }

    pub fn load_ui(&self) -> Result<Ui> {
        let path = self.dir.join("ui.yaml");
        let fail = |e: &dyn std::fmt::Display| Error::store(format!("{}: {e}", path.display()));
        match std::fs::read_to_string(&path) {
            Ok(t) if t.trim().is_empty() => Ok(Ui::default()),
            Ok(t) => serde_norway::from_str::<Option<Ui>>(&t)
                .map(Option::unwrap_or_default)
                .map_err(|e| fail(&e)),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(Ui::default()),
            Err(e) => Err(fail(&e)),
        }
    }

    /// ui.yaml is machine-owned, so it is rewritten whole (as in Go).
    pub fn save_ui(&self, ui: &Ui) -> Result<()> {
        let path = self.dir.join("ui.yaml");
        let mut entries = Vec::new();
        if !ui.collapsed.is_empty() {
            let rows = ui.collapsed.iter().map(|c| {
                let repo = c.repo.as_deref().map_or(Y::Raw("null".into()), s);
                Y::Map(vec![
                    ("feature".into(), s(&c.feature)),
                    ("repo".into(), repo),
                ])
            });
            entries.push(("collapsed".to_string(), Y::Seq(rows.collect())));
        }
        if !ui.done_auto_collapsed.is_empty() {
            let names = ui.done_auto_collapsed.iter().map(|n| s(n));
            entries.push(("done_auto_collapsed".to_string(), Y::Seq(names.collect())));
        }
        let text = if entries.is_empty() {
            "{}\n".to_string()
        } else {
            yamledit::render_block(&Y::Map(entries), 0)
        };
        let _lock = store::acquire(&path, self.lock_timeout)?;
        store::write_atomic(&path, text.as_bytes())
    }

    /// Asks a running daemon to poll now, as Go does after adds and untracks.
    pub fn signal_daemon(&self) {
        let pid = std::fs::read_to_string(self.dir.join("daemon.pid"))
            .ok()
            .and_then(|t| t.split_whitespace().next()?.parse::<i32>().ok())
            .filter(|p| *p > 0);
        if let Some(pid) = pid {
            // SAFETY: plain kill(2) with a positive pid read from the pidfile.
            unsafe { libc::kill(pid, libc::SIGUSR1) };
        }
    }
}

fn edit<T>(r: std::result::Result<T, String>) -> Result<T> {
    r.map_err(Error::store)
}

fn check_tracking(v: &Value) -> Result<()> {
    let bad = |m: String| {
        Error::usage(
            "tracking_invalid",
            m,
            "Fix the YAML in tracking.yaml; nothing was written",
        )
    };
    let features = match v.get("features") {
        None | Some(Value::Null) => return Ok(()),
        Some(Value::Sequence(f)) => f,
        Some(_) => return Err(bad("tracking.yaml: features must be a list".into())),
    };
    for (i, f) in features.iter().enumerate() {
        if !f.is_mapping() {
            return Err(bad(format!(
                "tracking.yaml: features[{i}] must be a mapping"
            )));
        }
        if str_of(f, "name").is_empty() {
            return Err(bad(format!(
                "tracking.yaml: features[{i}] is missing name (nothing was written)"
            )));
        }
        match f.get("prs") {
            None | Some(Value::Null) => {}
            Some(Value::Sequence(prs)) => {
                if let Some(j) = prs.iter().position(|p| str_of(p, "url").is_empty()) {
                    return Err(bad(format!(
                        "tracking.yaml: feature {:?} prs[{j}] is missing url (nothing was written)",
                        str_of(f, "name")
                    )));
                }
            }
            Some(_) => return Err(bad("tracking.yaml: a feature's prs must be a list".into())),
        }
    }
    Ok(())
}

fn str_of<'a>(v: &'a Value, key: &str) -> &'a str {
    v.get(key).and_then(Value::as_str).unwrap_or("")
}

pub(crate) fn seq_of<'a>(v: &'a Value, key: &str) -> &'a [Value] {
    v.get(key)
        .and_then(Value::as_sequence)
        .map_or(&[], Vec::as_slice)
}

pub(crate) fn features_of(tracking: &Value) -> &[Value] {
    seq_of(tracking, "features")
}

fn feature_index(tracking: &Value, name: &str) -> Option<usize> {
    features_of(tracking)
        .iter()
        .position(|f| str_of(f, "name") == name)
}

pub(crate) fn feature_not_found(name: &str, tracking: &Value) -> Error {
    let names: Vec<&str> = features_of(tracking)
        .iter()
        .map(|f| str_of(f, "name"))
        .collect();
    let tail = if names.is_empty() {
        "; no features are tracked yet".to_string()
    } else {
        format!("; known features: {}", names.join(", "))
    };
    Error::usage(
        "feature_not_found",
        format!("feature {name:?} not found{tail}"),
        "Create it with 'pr-manager feature create <name>' or pick a name from 'pr-manager feature list'",
    )
}

fn validate_feature_name(name: &str) -> Result<String> {
    let name = name.trim();
    if name.is_empty() {
        return Err(Error::usage(
            "usage_error",
            "feature name must not be empty",
            "Pass a non-empty feature name, e.g. 'pr-manager feature create \"Entity resolution\"'",
        ));
    }
    if name.contains(['\r', '\n', '\t']) {
        return Err(Error::usage(
            "usage_error",
            format!("invalid feature name {name:?}: must not contain line breaks or tabs"),
            "",
        ));
    }
    Ok(name.to_string())
}

fn timestamp(t: DateTime<Utc>) -> Y {
    Y::Ts(t.to_rfc3339_opts(SecondsFormat::Secs, true))
}

fn time_of(v: &Value, key: &str) -> Option<crate::Time> {
    crate::Time::deserialize(v.get(key)?).ok()
}

/// Where a hook, schedule, var or action block lives.
#[derive(Debug, Clone)]
pub enum Scope {
    /// Top level of config.yaml (global vars and actions).
    Global,
    /// The `defaults:` template in config.yaml.
    Defaults,
    Feature(String),
    Pr(PrRef),
}

/// A resolved `Scope`. PR entries are re-located by URL under the lock.
struct Place {
    scope: &'static str,
    feature: String,
    url: String,
}

impl Place {
    fn file_kind(&self) -> &'static str {
        match self.scope {
            "feature" | "pr" => "tracking",
            _ => "config",
        }
    }

    fn path(&self, root: &Value) -> Result<Vec<Seg<'static>>> {
        Ok(match self.scope {
            "feature" => {
                let fi = feature_index(root, &self.feature)
                    .ok_or_else(|| feature_not_found(&self.feature, root))?;
                vec![K("features"), I(fi)]
            }
            "pr" => {
                let (fi, pi) = find_pr(root, &self.url).ok_or_else(|| pr_gone(&self.url))?;
                vec![K("features"), I(fi), K("prs"), I(pi)]
            }
            "defaults" => vec![K("defaults")],
            _ => vec![],
        })
    }
}

impl Service {
    fn place(&self, scope: &Scope) -> Result<Place> {
        let place = |scope, feature: &str, url: &str| Place {
            scope,
            feature: feature.into(),
            url: url.into(),
        };
        Ok(match scope {
            Scope::Global => place("global", "", ""),
            Scope::Defaults => place("defaults", "", ""),
            Scope::Feature(name) => {
                let name = validate_feature_name(name)?;
                let tr = self.tracking()?;
                if feature_index(&tr, &name).is_none() {
                    return Err(feature_not_found(&name, &tr));
                }
                place("feature", &name, "")
            }
            Scope::Pr(r) => {
                let pr = self.resolve(r)?;
                // Stored URLs may be hand-edited (case, host); lookups need the canonical form.
                place("pr", &pr.feature, &canonical_of(&pr.url))
            }
        })
    }

    /// Runs `f` on the entry `place` names, re-located in the locked document.
    fn update_place<T>(
        &self,
        place: &Place,
        f: impl FnOnce(&mut Doc, &[Seg<'static>]) -> Result<T>,
    ) -> Result<T> {
        let run = |doc: &mut Doc| {
            let path = place.path(doc.value())?;
            f(doc, &path)
        };
        match place.scope {
            "feature" | "pr" => self.update_tracking(run),
            "defaults" => self.update_config(|doc| {
                match doc.value().get("defaults") {
                    Some(v) if v.is_mapping() => {}
                    None | Some(Value::Null) => {
                        edit(doc.set(&[], "defaults", Y::Map(vec![]), &[]))?
                    }
                    Some(_) => {
                        return Err(Error::usage(
                            "config_invalid",
                            "config.yaml: defaults must be a mapping",
                            "Fix the defaults block in config.yaml; nothing was written",
                        ));
                    }
                }
                let out = run(doc)?;
                if doc.value()["defaults"]
                    .as_mapping()
                    .is_some_and(|m| m.is_empty())
                {
                    edit(doc.delete(&[], "defaults", ""))?;
                }
                Ok(out)
            }),
            _ => self.update_config(run),
        }
    }

    /// The decoded entry at `place` (null when absent).
    fn entry(&self, place: &Place) -> Result<Value> {
        let root = match place.scope {
            "feature" | "pr" => self.tracking()?,
            _ => self.config()?,
        };
        let path = place.path(&root)?;
        Ok(yamledit::get(&root, &path).cloned().unwrap_or(Value::Null))
    }
}

fn pr_gone(url: &str) -> Error {
    Error::usage(
        "pr_not_found",
        format!("no tracked PR matches {url:?} (it may have been removed by a hand edit)"),
        "",
    )
}

/// Feature and PR index of the entry tracking `canonical`.
pub(crate) fn find_pr(tracking: &Value, canonical: &str) -> Option<(usize, usize)> {
    features_of(tracking)
        .iter()
        .enumerate()
        .find_map(|(fi, f)| {
            let pi = seq_of(f, "prs")
                .iter()
                .position(|p| canonical_of(str_of(p, "url")) == canonical)?;
            Some((fi, pi))
        })
}

fn canonical_of(raw: &str) -> String {
    crate::parse_pr_url(raw).map_or_else(|| raw.to_string(), |(_, _, c)| c)
}

/// The path `base` + one more key.
fn sub<'a>(base: &[Seg<'a>], key: &'a str) -> Vec<Seg<'a>> {
    let mut p = base.to_vec();
    p.push(K(key));
    p
}

// Key order and the commented template line of each optional key, from Go's
// field registry (`internal/store/schema.go`).
const FEATURE_ORDER: &[&str] = &[
    "name",
    "archived",
    "on_merged",
    "icon",
    "color",
    "vars",
    "hooks",
    "schedules",
    "actions",
    "reminder",
    "prs",
];
const PR_ORDER: &[&str] = &[
    "url",
    "stack",
    "vars",
    "hooks",
    "schedules",
    "actions",
    "self_reviewed_at",
    "team_asked_at",
    "snoozed_until",
    "reminder",
];

fn template(order: &[&str], key: &str) -> String {
    let feature = order == FEATURE_ORDER;
    if !feature && order != PR_ORDER {
        return String::new();
    }
    let line = match key {
        "on_merged" => {
            "on_merged: keep  # optional: keep (default) or remove; remove deletes the PR entry after its pr_merged hooks run"
        }
        "icon" => "icon: 🚀  # optional: single emoji shown before the feature name in the TUI",
        "color" => {
            "color: red  # optional: preset TUI row background (red, orange, yellow, green, cyan, blue, magenta, gray)"
        }
        "vars" => {
            "vars:  # optional: custom variables passed to hook actions (PR > feature > global)"
        }
        "hooks" => {
            "hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)"
        }
        "schedules" => {
            "schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)"
        }
        "actions" => {
            "actions:  # optional: named custom actions fired by hand from the TUI/CLI (on: pr|feature; see SPEC section 8.8)"
        }
        "self_reviewed_at" => {
            "self_reviewed_at: 2026-01-01T00:00:00Z  # optional: when you finished self-review"
        }
        "team_asked_at" => {
            "team_asked_at: 2026-01-01T00:00:00Z  # optional: when you asked/re-asked reviewers"
        }
        "snoozed_until" => {
            "snoozed_until: 2026-01-01T00:00:00Z  # optional: suppress reminder_due until this time"
        }
        "reminder" => {
            let what = if feature { "feature" } else { "PR" };
            return format!(
                "# reminder:  # optional: reminder override for this {what}\n#   timeout_hours: 48  # hours waiting before reminder_due\n#   repeat_hours: 24  # hours between reminder_due repeats\n"
            );
        }
        _ => return String::new(),
    };
    format!("# {line}\n")
}

fn order_of(scope: &str) -> &'static [&'static str] {
    match scope {
        "feature" => FEATURE_ORDER,
        "pr" => PR_ORDER,
        _ => &[],
    }
}

/// Text of a new feature or PR entry: active keys plus every template line,
/// as a sequence item at indent 0.
fn new_entry_text(order: &[&str], active: &[(&str, Y)]) -> String {
    let mut body = String::new();
    for key in order {
        match active.iter().find(|(k, _)| k == key) {
            Some((k, v)) => body.push_str(&yamledit::render_entry(k, v, 2)),
            None => {
                for line in template(order, key).split_inclusive('\n') {
                    body.push_str("  ");
                    body.push_str(line);
                }
            }
        }
    }
    format!("- {}", &body[2..])
}
