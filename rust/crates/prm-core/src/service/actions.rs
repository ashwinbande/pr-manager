//! Named custom actions at global, feature and PR level
//! (Go: `internal/core/actions*.go`).

use super::hooks::{Action, validate_kind};
use super::*;
use crate::hooks::{Body, review_actions};
use std::collections::BTreeMap;

#[derive(Debug, Default, Clone)]
pub struct ActionInput {
    pub name: String,
    /// `pr` or `feature`: which kind of row offers the action.
    pub on: String,
    pub confirm: bool,
    pub action: HookInput,
}

#[derive(Debug, Default, Clone, Serialize)]
pub struct ActionResult {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub name: String,
    pub on: String,
    pub confirm: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timeout_seconds: Option<i64>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

#[derive(Debug, Clone, Serialize)]
pub struct ActionListEntry {
    pub name: String,
    /// The level whose definition wins: `global`, `feature` or `pr`.
    pub level: String,
    /// Optional human-readable name for menus; the id stays the key.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub label: String,
    pub on: String,
    pub confirm: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timeout_seconds: Option<i64>,
}

#[derive(Debug, Serialize)]
pub struct ActionsView {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub actions: Vec<ActionListEntry>,
}

#[derive(Clone)]
struct Named {
    name: String,
    label: String,
    on: String,
    confirm: bool,
    body: Action,
    /// Exactly one of command and notify is present.
    kind_ok: bool,
}

fn read(item: &Value) -> Option<Named> {
    let map = item.as_mapping()?;
    let text = |k: &str| map.get(k).map(yamledit::key_text).unwrap_or_default();
    let notify = item.get("notify").filter(|n| n.is_mapping());
    let command = text("command");
    Some(Named {
        name: text("name"),
        label: text("label"),
        on: text("on"),
        confirm: item
            .get("confirm")
            .and_then(Value::as_bool)
            .unwrap_or(false),
        kind_ok: command.trim().is_empty() == notify.is_some(),
        body: Action {
            command: if notify.is_some() {
                String::new()
            } else {
                command
            },
            notify: notify.map(|n| (str_of(n, "title").into(), str_of(n, "body").into())),
            timeout: item.get("timeout_seconds").and_then(Value::as_i64),
            mode: String::new(),
        },
    })
}

fn valid_name(name: &str) -> bool {
    is_valid_var_key(name)
}

fn valid_on(on: &str) -> bool {
    matches!(on, "pr" | "feature")
}

fn result(place: &Place, a: &Named) -> ActionResult {
    let mut r = ActionResult {
        scope: place.scope.into(),
        feature: place.feature.clone(),
        url: place.url.clone(),
        name: a.name.clone(),
        on: a.on.clone(),
        confirm: a.confirm,
        timeout_seconds: a.body.timeout,
        ..Default::default()
    };
    match &a.body.notify {
        Some((title, body)) => {
            r.kind = "notify".into();
            r.notify_title = title.clone();
            r.notify_body = body.clone();
        }
        None => r.command = a.body.command.clone(),
    }
    r
}

fn validate(level: &str, input: &ActionInput) -> Result<Named> {
    if !valid_name(&input.name) {
        return Err(Error::usage(
            "invalid_action_name",
            format!("invalid action name {:?} (want [A-Za-z0-9_-]+)", input.name),
            "Pass --name with letters, digits, '_' or '-'",
        ));
    }
    if !valid_on(&input.on) {
        return Err(Error::usage(
            "invalid_action_on",
            format!("invalid on: {:?} (want pr or feature)", input.on),
            "Pass --on pr or --on feature",
        ));
    }
    if level == "pr" && input.on == "feature" {
        return Err(Error::usage(
            "invalid_action_on",
            "on: feature at PR-entry level is unreachable (actions there only fire on that PR's row)",
            "Define on: feature actions at feature or global level",
        ));
    }
    validate_kind(
        &input.action,
        "action",
        "invalid_hook_command",
        "Pass --command \"<shell>\"",
    )?;
    Ok(Named {
        name: input.name.clone(),
        label: String::new(),
        on: input.on.clone(),
        confirm: input.confirm,
        body: input.action.action(""),
        kind_ok: true,
    })
}

fn list_of(entry: &Value, kind: &str) -> Result<Vec<Option<Named>>> {
    match &entry["actions"] {
        Value::Null => Ok(vec![]),
        Value::Sequence(items) => Ok(items.iter().map(read).collect()),
        _ => Err(Error::usage(
            &format!("{kind}_invalid"),
            format!("{kind}.yaml: actions must be a list of named actions"),
            format!("Fix the actions block in {kind}.yaml; nothing was written"),
        )),
    }
}

impl Service {
    /// Defines a named action. The same definition again is a noop; a
    /// different one under the same name is `action_exists`.
    pub fn add_action(&self, scope: &Scope, input: &ActionInput) -> Result<ActionResult> {
        let level = match scope {
            Scope::Defaults => return Err(no_defaults()),
            Scope::Global => "global",
            Scope::Feature(_) => "feature",
            Scope::Pr(_) => "pr",
        };
        let new = validate(level, input)?;
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            let entry = yamledit::get(doc.value(), path).cloned().unwrap_or(Value::Null);
            let existing: Vec<Named> = list_of(&entry, place.file_kind())?.into_iter().flatten().collect();
            if let Some(have) = existing.iter().find(|a| a.name == new.name) {
                if have.on == new.on && have.confirm == new.confirm && have.body.same_payload(&new.body) {
                    return Ok(ActionResult { noop: true, ..result(&place, have) });
                }
                let mut known: Vec<&str> = existing.iter().map(|a| a.name.as_str()).collect();
                known.sort();
                known.dedup();
                return Err(Error::usage(
                    "action_exists",
                    format!("action {:?} already exists at {level} level with a different definition; known actions: {}", new.name, known.join(", ")),
                    format!("Remove it first ('remove-action --name {}') or pick another name; add-action does not overwrite", new.name),
                ));
            }
            let mut fields = vec![("name".to_string(), s(&new.name)), ("on".to_string(), s(&new.on))];
            if new.confirm {
                fields.push(("confirm".into(), Y::Bool(true)));
            }
            fields.extend(new.body.payload_entries());
            if let Some(t) = new.body.timeout {
                fields.push(("timeout_seconds".into(), Y::Int(t)));
            }
            if entry["actions"].is_null() {
                edit(doc.set(path, "actions", Y::Seq(vec![Y::Map(fields)]), order_of(place.scope)))?;
            } else {
                edit(doc.push(&sub(path, "actions"), Y::Map(fields), None))?;
            }
            Ok(result(&place, &new))
        })
    }

    pub fn remove_action(&self, scope: &Scope, name: &str) -> Result<ActionResult> {
        if matches!(scope, Scope::Defaults) {
            return Err(no_defaults());
        }
        let not_found = |known: &[String]| {
            let tail = if known.is_empty() {
                "; no actions configured".to_string()
            } else {
                format!("; known actions: {}", known.join(", "))
            };
            Error::usage(
                "action_not_found",
                format!("action {name:?} not found{tail}"),
                "Run list-actions to see the effective actions",
            )
        };
        if !valid_name(name) {
            return Err(not_found(&[]));
        }
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            let entry = yamledit::get(doc.value(), path)
                .cloned()
                .unwrap_or(Value::Null);
            let items = list_of(&entry, place.file_kind())?;
            let found = items
                .iter()
                .position(|a| a.as_ref().is_some_and(|a| a.name == name));
            let Some(i) = found else {
                let known: Vec<String> = items
                    .iter()
                    .map(|a| a.as_ref().map_or(String::new(), |a| a.name.clone()))
                    .collect();
                return Err(not_found(&known));
            };
            if items.len() > 1 {
                edit(doc.remove_item(&sub(path, "actions"), i))?;
            } else {
                edit(doc.delete(path, "actions", &template(order_of(place.scope), "actions")))?;
            }
            Ok(result(&place, items[i].as_ref().unwrap()))
        })
    }

    /// The actions a row offers, by name, nearest definition winning. For
    /// `Scope::Global`, `on_row` picks which row type to list.
    pub fn list_actions(&self, scope: &Scope, on_row: &str) -> Result<ActionsView> {
        if matches!(scope, Scope::Defaults) {
            return Err(no_defaults());
        }
        let place = self.place(scope)?;
        let config = self.config()?;
        let mut levels: Vec<(&str, Value)> = vec![("global", config)];
        match place.scope {
            "feature" => levels.push(("feature", self.entry(&place)?)),
            "pr" => {
                let tr = self.tracking()?;
                let (fi, pi) = find_pr(&tr, &place.url).ok_or_else(|| pr_gone(&place.url))?;
                let f = &features_of(&tr)[fi];
                levels.push(("feature", f.clone()));
                levels.push(("pr", seq_of(f, "prs")[pi].clone()));
            }
            _ => {}
        }
        let mut winners: BTreeMap<String, ActionListEntry> = BTreeMap::new();
        for (level, entry) in &levels {
            let mut seen = std::collections::HashSet::new();
            for a in seq_of(entry, "actions").iter().filter_map(read) {
                if a.name.is_empty() || !seen.insert(a.name.clone()) {
                    continue;
                }
                if a.on != on_row && valid_on(&a.on) {
                    continue;
                }
                // A broken nearer definition still hides the farther one.
                winners.remove(&a.name);
                if !valid_name(&a.name) || a.on != on_row || !a.kind_ok {
                    continue;
                }
                let (kind, title, body) = match &a.body.notify {
                    Some((t, b)) => ("notify".to_string(), t.clone(), b.clone()),
                    None => Default::default(),
                };
                winners.insert(
                    a.name.clone(),
                    ActionListEntry {
                        name: a.name,
                        level: level.to_string(),
                        label: a.label,
                        on: a.on,
                        confirm: a.confirm,
                        kind,
                        command: a.body.command,
                        notify_title: title,
                        notify_body: body,
                        timeout_seconds: a.body.timeout,
                    },
                );
            }
        }
        Ok(ActionsView {
            scope: place.scope.into(),
            feature: place.feature,
            url: place.url,
            actions: winners.into_values().collect(),
        })
    }
}

fn no_defaults() -> Error {
    Error::usage(
        "usage_error",
        "the defaults template has no actions",
        "Define actions at config, feature or PR level",
    )
}

impl Service {
    /// The `review_actions:` list for Review-tab rows (global level only).
    pub fn list_review_actions(&self) -> Result<ActionsView> {
        let config = self.config()?;
        let mut labels: BTreeMap<String, String> = BTreeMap::new();
        for n in seq_of(&config, "review_actions").iter().filter_map(read) {
            labels.entry(n.name).or_insert(n.label);
        }
        let actions = review_actions(&config)
            .into_iter()
            .map(|a| {
                let (kind, command, notify_title, notify_body) = match a.body {
                    Body::Command(c) => ("command", c, String::new(), String::new()),
                    Body::Notify { title, body } => ("notify", String::new(), title, body),
                };
                ActionListEntry {
                    label: labels.get(&a.name).cloned().unwrap_or_default(),
                    name: a.name,
                    level: a.level.into(),
                    on: a.on,
                    confirm: a.confirm,
                    kind: kind.into(),
                    command,
                    notify_title,
                    notify_body,
                    timeout_seconds: a.timeout_seconds,
                }
            })
            .collect();
        Ok(ActionsView {
            scope: "global".into(),
            feature: String::new(),
            url: String::new(),
            actions,
        })
    }
}
