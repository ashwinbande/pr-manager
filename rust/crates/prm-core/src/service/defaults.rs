//! The `defaults:` template and its copy onto PR entries
//! (Go: `internal/core/defaults.go`, `internal/config/validate_defaults.go`).

use super::hooks::{Action, add_hook_on, effective_title, validate_hook};
use super::pr::is_archived;
use super::*;
use chrono::Duration as Span;
use serde_norway::Mapping;
use std::collections::BTreeMap;

/// What the template copy stored on one PR, and what it skipped.
#[derive(Debug, Default, Clone, Serialize)]
pub struct DefaultsApplied {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub hooks: Vec<DefaultsHookRef>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub schedules: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub vars: Vec<String>,
    /// `self_reviewed` and/or `snooze`.
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub stamps: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub skipped: Vec<DefaultsSkipped>,
}

#[derive(Debug, Clone, Serialize)]
pub struct DefaultsHookRef {
    pub event: String,
    pub index: usize,
}

#[derive(Debug, Default, Clone, Serialize)]
pub struct DefaultsSkipped {
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub event: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub key: String,
    pub reason: String,
}

impl DefaultsApplied {
    fn is_empty(&self) -> bool {
        self.hooks.is_empty()
            && self.schedules.is_empty()
            && self.vars.is_empty()
            && self.stamps.is_empty()
    }

    fn skip(&mut self, kind: &str, event: &str, name: &str, key: &str, reason: &str) {
        self.skipped.push(DefaultsSkipped {
            kind: kind.into(),
            event: event.into(),
            name: name.into(),
            key: key.into(),
            reason: reason.into(),
        });
    }
}

#[derive(Debug, Default, Serialize)]
pub struct ApplyDefaultsResult {
    pub feature: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub defaults_applied: BTreeMap<String, DefaultsApplied>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

/// A loaded and validated, non-empty template.
pub(super) struct Template {
    block: Value,
    default_timeout: i64,
    snooze: Option<Span>,
}

fn invalid(m: String) -> Error {
    Error::usage(
        "config_invalid",
        format!("config.yaml: invalid defaults template: {m}"),
        "Fix the defaults block in config.yaml (run 'pr-manager config validate'); nothing was written",
    )
}

fn sorted_keys(v: &Value) -> Vec<String> {
    let mut keys: Vec<String> = v
        .as_mapping()
        .map(|m| m.keys().map(yamledit::key_text).collect())
        .unwrap_or_default();
    keys.sort();
    keys
}

/// Hook events in Go's order: known events first, then the rest by name.
fn event_order(v: &Value) -> Vec<String> {
    let mut keys = sorted_keys(v);
    let rank = |e: &str| {
        PR_EVENTS
            .iter()
            .chain(FEATURE_EVENTS)
            .position(|k| *k == e)
            .unwrap_or(usize::MAX)
    };
    keys.sort_by_key(|e| rank(e));
    keys
}

fn input_of(a: &Action) -> HookInput {
    match &a.notify {
        Some((title, body)) => HookInput {
            notify_title: (!title.is_empty()).then(|| title.clone()),
            notify_body: Some(body.clone()),
            timeout: a.timeout,
            ..Default::default()
        },
        None => HookInput {
            command: Some(a.command.clone()),
            timeout: a.timeout,
            ..Default::default()
        },
    }
}

fn validate_template(t: &Value) -> Result<Option<Span>> {
    for key in ["hooks", "schedules", "vars", "stamps"] {
        let v = &t[key];
        if !v.is_null() && !v.is_mapping() {
            return Err(invalid(format!("defaults.{key} must be a mapping")));
        }
    }
    let item = |raw: &Value, at: String| -> Result<Action> {
        if raw.get("mode").is_some() {
            return Err(invalid(format!(
                "{at}.mode: mode is not allowed in defaults (defaults use PR shape)"
            )));
        }
        Action::read(raw).map_err(|m| invalid(format!("{at}: {m}")))
    };
    for event in event_order(&t["hooks"]) {
        let list = &t["hooks"][event.as_str()];
        if !list.is_null() && !list.is_sequence() {
            return Err(invalid(format!(
                "defaults hooks for event {event:?} must be a list of actions"
            )));
        }
        for (i, raw) in list.as_sequence().into_iter().flatten().enumerate() {
            let a = item(raw, format!("defaults.hooks.{event}[{i}]"))?;
            validate_hook("pr", &event, &input_of(&a)).map_err(|e| invalid(e.message))?;
        }
    }
    for name in sorted_keys(&t["schedules"]) {
        let node = &t["schedules"][name.as_str()];
        let at = format!("defaults.schedules.{name}");
        if name.trim().is_empty() {
            return Err(invalid("defaults schedule name must not be empty".into()));
        }
        if node.get("mode").is_some() {
            return Err(invalid(format!(
                "{at}.mode: mode is not allowed on defaults schedules"
            )));
        }
        validate_cron(str_of(node, "cron"), str_of(node, "timezone")).map_err(|e| {
            invalid(format!(
                "{at}.cron: invalid defaults schedule cron/timezone: {e}"
            ))
        })?;
        if str_of(node, "cron").trim().is_empty() {
            return Err(invalid(format!(
                "defaults schedule {name:?} needs a cron expression"
            )));
        }
        if let Some(e) = node.get("expiry").filter(|e| !e.is_null())
            && super::scan::parse_expiry(&yamledit::key_text(e)).is_none()
        {
            return Err(invalid(format!(
                "{at}.expiry: invalid defaults schedule expiry"
            )));
        }
        let actions = seq_of(node, "actions");
        if actions.is_empty() {
            return Err(invalid(format!(
                "defaults schedule {name:?} needs an actions list (>= 1 action)"
            )));
        }
        let mut seen: Vec<Action> = vec![];
        for (i, raw) in actions.iter().enumerate() {
            let a = item(raw, format!("{at}.actions[{i}]"))?;
            hooks::validate_kind(&input_of(&a), "schedule", "invalid_schedule_command", "")
                .map_err(|e| invalid(e.message))?;
            if seen.iter().any(|p| p.same_payload(&a)) {
                return Err(invalid(format!(
                    "duplicate action in defaults schedule {name:?} actions list (identical kind/payload/timeout)"
                )));
            }
            seen.push(a);
        }
    }
    let mut envs: BTreeMap<String, String> = BTreeMap::new();
    let mut total = 0;
    for key in sorted_keys(&t["vars"]) {
        if !is_valid_var_key(&key) {
            return Err(invalid(format!(
                "invalid var key {key:?} (want [A-Za-z0-9_-]+)"
            )));
        }
        let size =
            serde_norway::to_string(&t["vars"][key.as_str()]).map_or(0, |x| x.trim_end().len());
        if size > 128 << 10 {
            return Err(invalid(format!(
                "var {key:?} rendered value is over the 128 KiB cap"
            )));
        }
        total += size;
        let env = var_env_name(&key);
        if let Some(prev) = envs.insert(env.clone(), key.clone()) {
            return Err(invalid(format!(
                "var keys {prev:?} and {key:?} collide inside defaults vars: both normalise to env name {env}"
            )));
        }
    }
    if total > 256 << 10 {
        return Err(invalid(format!(
            "total rendered defaults var values {total} bytes exceed the 256 KiB cap"
        )));
    }
    let stamps = &t["stamps"];
    if stamps
        .get("self_reviewed")
        .is_some_and(|v| !v.is_null() && !v.is_bool())
    {
        return Err(invalid(
            "defaults.stamps.self_reviewed must be true or false".into(),
        ));
    }
    let Some(raw) = stamps.get("snooze").filter(|v| !v.is_null()) else {
        return Ok(None);
    };
    let text = raw.as_str().unwrap_or_default().trim();
    if DateTime::parse_from_rfc3339(text).is_ok() {
        return Err(invalid("defaults.stamps.snooze must be a relative duration (like 24h), not an absolute timestamp".into()));
    }
    // shortcut: accepts the w/d/h/m grammar plus `<n>s`, not every Go duration (1.5h), widen if someone hits it.
    let seconds = text
        .strip_suffix('s')
        .and_then(|n| n.parse::<i64>().ok())
        .filter(|n| *n > 0);
    match parse_snooze_duration(text)
        .ok()
        .or(seconds.and_then(Span::try_seconds))
    {
        Some(d) => Ok(Some(d)),
        None => Err(invalid(format!(
            "invalid defaults.stamps.snooze {text:?}: want a positive relative duration like 24h or 1h30m"
        ))),
    }
}

/// Explicit-wins key for a hook: event, kind and payload, ignoring timeout.
fn coarse(event: &str, a: &Action) -> String {
    match &a.notify {
        Some((title, body)) => format!("{event}\0notify\0{}\0{body}", effective_title(title)),
        None => format!("{event}\0command\0{}", a.command),
    }
}

impl Template {
    fn materialize(&self, raw: &Value) -> Action {
        let mut a = Action::read(raw).unwrap_or_default();
        if a.notify.is_none() {
            let t = a.timeout.filter(|t| *t > 0).unwrap_or(self.default_timeout);
            a.timeout = Some(t);
        }
        a.mode.clear();
        a
    }

    /// Copies the template onto the PR entry at `path`: fill-missing, explicit wins.
    pub fn apply(
        &self,
        doc: &mut Doc,
        path: &[Seg],
        opts: &AddOptions,
        env_scopes: &[&Value],
        now: DateTime<Utc>,
    ) -> Result<DefaultsApplied> {
        let mut out = DefaultsApplied::default();
        let entry = |doc: &Doc| {
            yamledit::get(doc.value(), path)
                .cloned()
                .unwrap_or(Value::Null)
        };
        let before = entry(doc);

        let explicit: Vec<String> = hooks::prepare_hooks(&opts.hooks, "pr")?
            .iter()
            .filter(|h| h.scope == "pr")
            .map(|h| coarse(&h.event, &h.action))
            .collect();
        let mut present: Vec<String> = vec![];
        for event in sorted_keys(&before["hooks"]) {
            for raw in seq_of(&before["hooks"], &event) {
                if let Ok(a) = Action::read(raw) {
                    present.push(coarse(&event, &a));
                }
            }
        }
        for event in event_order(&self.block["hooks"]) {
            for raw in seq_of(&self.block["hooks"], &event) {
                let key = coarse(&event, &Action::read(raw).unwrap_or_default());
                if explicit.contains(&key) {
                    out.skip("hook", &event, "", "", "explicit_wins");
                } else if present.contains(&key) {
                    out.skip("hook", &event, "", "", "already_present");
                } else {
                    let (index, noop) =
                        add_hook_on(doc, path, "pr", "tracking", &event, &self.materialize(raw))?;
                    present.push(key);
                    if noop {
                        out.skip("hook", &event, "", "", "already_present");
                    } else {
                        out.hooks.push(DefaultsHookRef {
                            event: event.clone(),
                            index,
                        });
                    }
                }
            }
        }

        for name in sorted_keys(&self.block["schedules"]) {
            if opts
                .schedules
                .iter()
                .any(|x| matches!(x.scope.trim(), "" | "pr") && x.name.trim() == name)
            {
                out.skip("schedule", "", &name, "", "explicit_wins");
            } else if before["schedules"].get(name.as_str()).is_some() {
                out.skip("schedule", "", &name, "", "already_present");
            } else {
                let node = &self.block["schedules"][name.as_str()];
                let mut fields = vec![("cron".to_string(), s(str_of(node, "cron")))];
                for k in ["timezone", "expiry"] {
                    if !str_of(node, k).is_empty() {
                        fields.push((k.into(), s(str_of(node, k))));
                    }
                }
                let actions = seq_of(node, "actions")
                    .iter()
                    .map(|a| self.materialize(a).y())
                    .collect();
                fields.push(("actions".into(), Y::Seq(actions)));
                if entry(doc)["schedules"].is_mapping() {
                    edit(doc.set(&sub(path, "schedules"), &name, Y::Map(fields), &[]))?;
                } else {
                    edit(doc.set(
                        path,
                        "schedules",
                        Y::Map(vec![(name.clone(), Y::Map(fields))]),
                        PR_ORDER,
                    ))?;
                }
                out.schedules.push(name);
            }
        }

        let mut taken: BTreeMap<String, String> = BTreeMap::new();
        for scope in env_scopes.iter().copied().chain([&before["vars"]]) {
            for key in sorted_keys(scope) {
                taken.insert(var_env_name(&key), key);
            }
        }
        for key in sorted_keys(&self.block["vars"]) {
            let env = var_env_name(&key);
            if opts.vars.iter().any(|a| a.key == key) {
                out.skip("var", "", "", &key, "explicit_wins");
            } else if before["vars"].get(key.as_str()).is_some() {
                out.skip("var", "", "", &key, "already_present");
            } else if taken.get(&env).is_some_and(|owner| *owner != key) {
                out.skip("var", "", "", &key, "env_collision");
            } else {
                // shortcut: the value is re-rendered from its decoded form, so an unquoted `007` copies as 7.
                let value = yamledit::y_of(&self.block["vars"][key.as_str()]);
                vars::set_var_y(doc, path, "pr", "tracking", &key, value)?;
                taken.insert(env, key.clone());
                out.vars.push(key);
            }
        }

        if self.block["stamps"]
            .get("self_reviewed")
            .and_then(Value::as_bool)
            == Some(true)
        {
            if opts.self_reviewed {
                out.skip("stamp", "", "", "self_reviewed", "explicit_wins");
            } else if before.get("self_reviewed_at").is_some_and(|v| !v.is_null()) {
                out.skip("stamp", "", "", "self_reviewed", "already_present");
            } else {
                edit(doc.set(path, "self_reviewed_at", timestamp(now), PR_ORDER))?;
                out.stamps.push("self_reviewed".into());
            }
        }
        if let Some(d) = self.snooze {
            if opts.snooze_for.is_some() || opts.snooze_until.is_some() {
                out.skip("stamp", "", "", "snooze", "explicit_wins");
            } else if time_of(&before, "snoozed_until").is_some_and(|t| t.0 > now) {
                out.skip("stamp", "", "", "snooze", "already_present");
            } else {
                edit(doc.set(path, "snoozed_until", timestamp(now + d), PR_ORDER))?;
                out.stamps.push("snooze".into());
            }
        }
        Ok(out)
    }
}

impl Service {
    /// The `defaults:` template, or `None` when there is nothing to copy.
    /// Go `core.defaultsTemplate`: the config.yaml bar for the defaults paths. A copy
    /// fails atomically on any defaults-path error, as `config validate` does.
    fn check_defaults_bar(&self) -> Result<()> {
        let path = self.dir.join("config.yaml");
        let Ok(text) = std::fs::read_to_string(&path) else {
            return Ok(());
        };
        let path_text = path.display().to_string();
        let Ok(report) = crate::validate::validate(
            crate::validate::Doc {
                path: &path_text,
                text: &text,
            },
            false,
        ) else {
            return Ok(());
        };
        let msgs: Vec<String> = report
            .errors
            .iter()
            .filter(|i| {
                i.path == "defaults"
                    || i.path.starts_with("defaults.")
                    || i.path.starts_with("defaults[")
            })
            .map(crate::validate::Issue::render)
            .collect();
        if msgs.is_empty() {
            return Ok(());
        }
        Err(invalid(msgs.join("; ")))
    }

    pub(super) fn defaults_template(&self) -> Result<Option<Template>> {
        let config = self.config()?;
        let block = config.get("defaults").cloned().unwrap_or(Value::Null);
        match &block {
            Value::Null => return Ok(None),
            Value::Mapping(_) => {}
            _ => {
                return Err(invalid(
                    "defaults must be a mapping with hooks/schedules/vars/stamps".into(),
                ));
            }
        }
        if block.as_mapping().is_some_and(|m| !m.is_empty()) {
            self.check_defaults_bar()?;
        }
        let snooze = validate_template(&block)?;
        let has = |k: &str| {
            block
                .get(k)
                .and_then(Value::as_mapping)
                .is_some_and(|m: &Mapping| !m.is_empty())
        };
        let stamps = block["stamps"]
            .get("self_reviewed")
            .and_then(Value::as_bool)
            == Some(true);
        if !has("hooks") && !has("schedules") && !has("vars") && !stamps && snooze.is_none() {
            return Ok(None);
        }
        let default_timeout = config["hook_defaults"]["timeout_seconds"]
            .as_i64()
            .filter(|t| *t > 0)
            .unwrap_or(30);
        Ok(Some(Template {
            block,
            default_timeout,
            snooze,
        }))
    }

    /// Backfills the defaults template onto one PR (`Scope::Pr`) or every PR of
    /// a feature (`Scope::Feature`). Fill-missing only, so it is idempotent.
    pub fn apply_defaults(&self, scope: &Scope) -> Result<ApplyDefaultsResult> {
        let place = self.place(scope)?;
        if !matches!(place.scope, "feature" | "pr") {
            return Err(Error::usage(
                "usage_error",
                "apply-defaults needs a feature or a PR",
                "",
            ));
        }
        let feature = place.feature.clone();
        let check = |tr: &Value| -> Result<usize> {
            let fi = feature_index(tr, &feature).ok_or_else(|| feature_not_found(&feature, tr))?;
            if is_archived(&features_of(tr)[fi]) {
                return Err(feature::archived_feature(&feature));
            }
            Ok(fi)
        };
        check(&self.tracking()?)?;
        let Some(template) = self.defaults_template()? else {
            return Ok(ApplyDefaultsResult {
                feature,
                noop: true,
                ..Default::default()
            });
        };
        let config = self.config()?;
        let now = self.now();
        let applied = self.update_tracking(|doc| {
            let fresh = doc.value().clone();
            let urls: Vec<String> = if place.scope == "pr" {
                vec![place.url.clone()]
            } else {
                let fi = check(&fresh)?;
                seq_of(&features_of(&fresh)[fi], "prs")
                    .iter()
                    .map(|p| str_of(p, "url").to_string())
                    .collect()
            };
            let fi = check(&fresh)?;
            let f = &features_of(&fresh)[fi];
            let mut applied = BTreeMap::new();
            for url in urls {
                let (fi, pi) =
                    find_pr(doc.value(), &canonical_of(&url)).ok_or_else(|| pr_gone(&url))?;
                let path = [K("features"), I(fi), K("prs"), I(pi)];
                let report = template.apply(
                    doc,
                    &path,
                    &AddOptions::default(),
                    &[&config["vars"], &f["vars"]],
                    now,
                )?;
                applied.insert(url, report);
            }
            Ok(applied)
        })?;
        let noop = applied.values().all(DefaultsApplied::is_empty);
        if !noop {
            self.signal_daemon();
        }
        Ok(ApplyDefaultsResult {
            feature,
            defaults_applied: applied,
            noop,
        })
    }
}
