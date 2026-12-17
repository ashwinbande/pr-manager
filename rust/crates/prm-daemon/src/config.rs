//! `config.yaml` and `tracking.yaml` as one poll reads them. Hook, var and
//! schedule blocks stay as JSON values (the shape `prm-core` hook resolution
//! already takes); the fields the poll decides on are typed.

use crate::tolerant::{self, Owner, Skipped};
use prm_core::{Reminder, Time};
use serde::Deserialize;
use serde_json::{Value, json};
use std::path::Path;

/// `config.yaml` (poll view).
#[derive(Debug, Default, Clone)]
pub struct Config {
    pub poll_interval_seconds: i64,
    pub repos: Vec<RepoCfg>,
    pub reminder: Reminder,
    /// The whole document, for `hooks`, `vars` and `hook_defaults`.
    pub raw: Value,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RepoCfg {
    pub name: String,
    /// `require_ci`; absent means true (Go `RequireCIValue`).
    pub require_ci: bool,
}

/// `tracking.yaml` (poll view).
#[derive(Debug, Default, Clone)]
pub struct Tracking {
    pub features: Vec<FeatureCfg>,
    /// daemon.log lines for the units the tolerant decode dropped.
    pub skipped: Vec<String>,
}

#[derive(Debug, Default, Clone)]
pub struct FeatureCfg {
    pub name: String,
    pub archived: bool,
    pub on_merged: String,
    pub reminder: Option<Reminder>,
    pub prs: Vec<PrCfg>,
    /// Feature-level `hooks`, `vars` and `schedules` blocks.
    pub hooks: Value,
    pub vars: Value,
    pub schedules: Value,
}

#[derive(Debug, Default, Clone)]
pub struct PrCfg {
    pub url: String,
    pub stack: i64,
    pub self_reviewed_at: Option<Time>,
    pub team_asked_at: Option<Time>,
    pub snoozed_until: Option<Time>,
    pub reminder: Option<Reminder>,
    pub hooks: Value,
    pub vars: Value,
    pub schedules: Value,
}

#[derive(Deserialize, Default)]
#[serde(default)]
struct RawConfig {
    poll_interval_seconds: i64,
    repos: Vec<RawRepo>,
    reminder: Reminder,
}

#[derive(Deserialize)]
struct RawRepo {
    name: String,
    require_ci: Option<bool>,
}

/// Reads a YAML file into JSON. A missing, empty or comments-only file is `null`.
fn read_value(path: &Path) -> Result<Value, String> {
    let text = match std::fs::read_to_string(path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Value::Null),
        Err(e) => return Err(format!("{}: {e}", path.display())),
    };
    let doc: Option<Value> =
        serde_norway::from_str(&text).map_err(|e| format!("{}: parse: {e}", path.display()))?;
    Ok(doc.unwrap_or(Value::Null))
}

impl Config {
    pub fn load(dir: &Path) -> Result<Config, String> {
        let raw = read_value(&dir.join("config.yaml"))?;
        let typed: RawConfig = if raw.is_null() {
            RawConfig::default()
        } else {
            serde_json::from_value(raw.clone()).map_err(|e| format!("config.yaml: decode: {e}"))?
        };
        Ok(Config {
            poll_interval_seconds: typed.poll_interval_seconds,
            repos: typed
                .repos
                .into_iter()
                .map(|r| RepoCfg {
                    name: r.name,
                    require_ci: r.require_ci.unwrap_or(true),
                })
                .collect(),
            reminder: typed.reminder,
            raw: if raw.is_null() { json!({}) } else { raw },
        })
    }

    /// Go `repoRequireCI`: unknown repos require CI.
    pub fn require_ci(&self, repo: &str) -> bool {
        self.repos
            .iter()
            .find(|r| r.name == repo)
            .is_none_or(|r| r.require_ci)
    }

    /// The config-level block `key` (`hooks`, `vars`, `hook_defaults`).
    pub fn block(&self, key: &str) -> &Value {
        self.raw.get(key).unwrap_or(&Value::Null)
    }
}

impl Tracking {
    /// Reads and decodes `tracking.yaml`. Bad `vars`/`hooks`/`schedules` units are
    /// dropped and listed in `skipped`; structural errors fail the load.
    pub fn load(dir: &Path) -> Result<Tracking, Failed> {
        let path = dir.join("tracking.yaml");
        let raw: Option<serde_norway::Value> = match std::fs::read_to_string(&path) {
            Ok(text) => serde_norway::from_str(&text).map_err(|e| {
                Failed::plain(format!(
                    "poll: decode tracking.yaml: {}: parse: {e}",
                    path.display()
                ))
            })?,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => None,
            Err(e) => {
                return Err(Failed::plain(format!(
                    "poll: load tracking.yaml: {}: {e}",
                    path.display()
                )));
            }
        };
        let mut skipped = Vec::new();
        match decode(
            &raw.unwrap_or(serde_norway::Value::Null),
            &path,
            &mut skipped,
        ) {
            Ok(mut tracking) => {
                tracking.skipped = skipped.iter().map(ToString::to_string).collect();
                Ok(tracking)
            }
            Err(message) => Err(Failed {
                message: format!("poll: decode tracking.yaml: {message}"),
                skipped: skipped.iter().map(ToString::to_string).collect(),
            }),
        }
    }
}

/// A poll that cannot run. `skipped` holds the daemon.log lines found before the failure.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Failed {
    pub message: String,
    pub skipped: Vec<String>,
}

impl Failed {
    pub fn plain(message: String) -> Failed {
        Failed {
            message,
            skipped: Vec::new(),
        }
    }
}

impl std::fmt::Display for Failed {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

static NULL: serde_norway::Value = serde_norway::Value::Null;

fn get<'a>(v: &'a serde_norway::Value, key: &str) -> &'a serde_norway::Value {
    v.get(key).unwrap_or(&NULL)
}

fn to_json(v: &serde_norway::Value) -> Value {
    serde_json::to_value(v).unwrap_or(Value::Null)
}

/// A string field: absent or null is empty; a scalar is its text; anything else is a structural error.
fn text_of(v: &serde_norway::Value, what: &str) -> Result<String, String> {
    match v {
        serde_norway::Value::Null => Ok(String::new()),
        serde_norway::Value::String(s) => Ok(s.clone()),
        serde_norway::Value::Number(n) => Ok(n.to_string()),
        serde_norway::Value::Bool(b) => Ok(b.to_string()),
        other => Err(format!(
            "{what}: cannot unmarshal {} into a string",
            kind_of(other)
        )),
    }
}

fn int_of(v: &serde_norway::Value, what: &str) -> Result<i64, String> {
    match v {
        serde_norway::Value::Null => Ok(0),
        other => other
            .as_i64()
            .ok_or_else(|| format!("{what}: cannot unmarshal {} into an int", kind_of(other))),
    }
}

/// A bool field. Go's yaml.v3 also takes the YAML 1.1 words for a typed bool (`yes`, `on`, ...).
fn bool_of(v: &serde_norway::Value, what: &str) -> Result<bool, String> {
    match v {
        serde_norway::Value::Null => Ok(false),
        serde_norway::Value::String(s)
            if matches!(
                s.as_str(),
                "y" | "Y" | "yes" | "Yes" | "YES" | "on" | "On" | "ON"
            ) =>
        {
            Ok(true)
        }
        serde_norway::Value::String(s)
            if matches!(
                s.as_str(),
                "n" | "N" | "no" | "No" | "NO" | "off" | "Off" | "OFF"
            ) =>
        {
            Ok(false)
        }
        other => other
            .as_bool()
            .ok_or_else(|| format!("{what}: cannot unmarshal {} into a bool", kind_of(other))),
    }
}

/// A timestamp key; absent or null is `None`, a value that is not a timestamp is an error.
fn time_of(v: &serde_norway::Value, key: &str) -> Result<Option<Time>, String> {
    match v {
        serde_norway::Value::Null => Ok(None),
        other => serde_json::from_value(to_json(other))
            .map(Some)
            .map_err(|_| format!("{key}: cannot unmarshal {} into a time", kind_of(other))),
    }
}

fn reminder_of(v: &serde_norway::Value, what: &str) -> Result<Option<Reminder>, String> {
    match v {
        serde_norway::Value::Null => Ok(None),
        serde_norway::Value::Mapping(_) => Ok(Some(Reminder {
            timeout_hours: int_of(get(v, "timeout_hours"), &format!("{what}.timeout_hours"))?,
            repeat_hours: int_of(get(v, "repeat_hours"), &format!("{what}.repeat_hours"))?,
        })),
        other => Err(format!(
            "{what}: cannot unmarshal {} into a reminder mapping",
            kind_of(other)
        )),
    }
}

fn kind_of(v: &serde_norway::Value) -> &'static str {
    tolerant::kind_of(v)
}

/// Go's strict decode of `tracking.yaml`, with the per-unit tolerant blocks.
fn decode(
    root: &serde_norway::Value,
    path: &Path,
    skipped: &mut Vec<Skipped>,
) -> Result<Tracking, String> {
    let mut out = Tracking::default();
    if root.is_null() {
        return Ok(out);
    }
    if !root.is_mapping() {
        return Err(format!("{}: root is not a mapping", path.display()));
    }
    if let Some(v) = root.get("tracking_version").filter(|v| !v.is_null()) {
        let n = int_of(v, "tracking_version")?;
        if n > 1 {
            return Err(format!(
                "tracking_version is {n} in {}, but this build supports version 1",
                path.display()
            ));
        }
    }
    let features = match get(root, "features") {
        serde_norway::Value::Null => return Ok(out),
        serde_norway::Value::Sequence(list) => list,
        other => {
            return Err(format!(
                "features: cannot unmarshal {} into a list",
                kind_of(other)
            ));
        }
    };
    for (i, item) in features.iter().enumerate() {
        out.features.push(decode_feature(i, item, skipped)?);
    }
    Ok(out)
}

fn decode_feature(
    i: usize,
    item: &serde_norway::Value,
    skipped: &mut Vec<Skipped>,
) -> Result<FeatureCfg, String> {
    if !item.is_mapping() {
        return Err(format!(
            "features[{i}]: cannot unmarshal {} into a feature mapping",
            kind_of(item)
        ));
    }
    let name = text_of(get(item, "name"), &format!("features[{i}]: name"))?;
    let archived = bool_of(get(item, "archived"), &format!("features[{i}]: archived"))?;
    let reminder = reminder_of(get(item, "reminder"), &format!("features[{i}]: reminder"))?;
    let owner = Owner {
        feature: &name,
        pr_url: "",
    };
    let on_merged = match get(item, "on_merged") {
        serde_norway::Value::Mapping(_) | serde_norway::Value::Sequence(_) => {
            let reason = "on_merged must be a scalar (keep|remove); treated as keep";
            skipped.push(owner.unit("on_merged", "", reason.into()));
            String::new()
        }
        v => text_of(v, "on_merged")?,
    };
    for key in ["icon", "color"] {
        if matches!(
            get(item, key),
            serde_norway::Value::Mapping(_) | serde_norway::Value::Sequence(_)
        ) {
            let block = if key == "icon" { "icon" } else { "color" };
            skipped.push(owner.unit(
                block,
                "",
                format!("{key} must be a scalar; treated as unset"),
            ));
        }
    }
    let vars = tolerant::clean_vars(get(item, "vars"), owner, skipped);
    let hooks = tolerant::clean_hooks(get(item, "hooks"), owner, skipped);
    let schedules = tolerant::clean_schedules(get(item, "schedules"), owner, skipped);
    let prs = decode_prs(i, &name, get(item, "prs"), skipped)?;
    Ok(FeatureCfg {
        name,
        archived,
        on_merged,
        reminder,
        prs,
        hooks: to_json(&hooks),
        vars: to_json(&vars),
        schedules: to_json(&schedules),
    })
}

fn decode_prs(
    i: usize,
    feature: &str,
    node: &serde_norway::Value,
    skipped: &mut Vec<Skipped>,
) -> Result<Vec<PrCfg>, String> {
    let list = match node {
        serde_norway::Value::Null => return Ok(Vec::new()),
        serde_norway::Value::Sequence(list) => list,
        other => {
            return Err(format!(
                "features[{i}] prs: cannot unmarshal {} into a list",
                kind_of(other)
            ));
        }
    };
    let mut prs = Vec::new();
    for (j, p) in list.iter().enumerate() {
        let at = format!("features[{i}].prs[{j}] (feature {feature:?})");
        if !p.is_mapping() {
            return Err(format!(
                "{at}: cannot unmarshal {} into a PR mapping",
                kind_of(p)
            ));
        }
        let url = text_of(get(p, "url"), &format!("{at}: url"))?;
        if url.is_empty() {
            return Err(format!("{at}: PR entry is missing url"));
        }
        let owner = Owner {
            feature,
            pr_url: &url,
        };
        prs.push(PrCfg {
            stack: int_of(get(p, "stack"), &format!("{at}: stack"))?,
            self_reviewed_at: time_of(get(p, "self_reviewed_at"), "self_reviewed_at")?,
            team_asked_at: time_of(get(p, "team_asked_at"), "team_asked_at")?,
            snoozed_until: time_of(get(p, "snoozed_until"), "snoozed_until")?,
            reminder: reminder_of(get(p, "reminder"), &format!("{at}: reminder"))?,
            hooks: to_json(&tolerant::clean_hooks(get(p, "hooks"), owner, skipped)),
            vars: to_json(&tolerant::clean_vars(get(p, "vars"), owner, skipped)),
            schedules: to_json(&tolerant::clean_schedules(
                get(p, "schedules"),
                owner,
                skipped,
            )),
            url,
        });
    }
    Ok(prs)
}

/// Go `EffectiveOnMerged`: only `remove` is non-default.
pub fn on_merged_remove(v: &str) -> bool {
    v == "remove"
}
