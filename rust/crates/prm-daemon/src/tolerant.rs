//! Per-unit tolerant decode of the `vars`, `hooks` and `schedules` blocks in
//! `tracking.yaml` (Go `store.DecodeTrackingTolerant`, `tracking_tolerant.go`).
//! A wrong-shaped unit is dropped and reported; its siblings stay. Structural
//! errors are not handled here (they abort the load, see `config.rs`).
//!
//! Deviation: reasons carry no `line N:` prefix, because the YAML is read into
//! `serde_norway::Value` in document order (positions are not kept). Everything else follows Go's
//! wording and skip decisions.

use serde_norway::{Mapping, Value};
use std::fmt;

/// Owner of one dropped unit (Go `SkippedUnit`).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Skipped {
    pub feature: String,
    pub pr_url: String,
    /// `vars`, `hooks`, `schedules`, `on_merged`, `icon` or `color`.
    pub block: &'static str,
    /// The var key, hook event or schedule name; empty for a whole block.
    pub item: String,
    pub reason: String,
}

impl fmt::Display for Skipped {
    /// The daemon.log line (Go `SkippedUnit.String`).
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let entry = match (self.feature.is_empty(), self.pr_url.is_empty()) {
            (false, false) => format!("feature {:?} pr {}", self.feature, self.pr_url),
            (false, true) => format!("feature {:?}", self.feature),
            (true, false) => format!("pr {}", self.pr_url),
            (true, true) => "feature (unnamed)".to_string(),
        };
        let reason = self.reason.split_whitespace().collect::<Vec<_>>().join(" ");
        if self.item.is_empty() {
            write!(f, "skipped {} entry {entry}: {reason}", self.block)
        } else {
            write!(
                f,
                "skipped {} entry {entry} item {:?}: {reason}",
                self.block, self.item
            )
        }
    }
}

/// Where a block sits: the feature, and the PR when the block is on a PR entry.
#[derive(Clone, Copy)]
pub struct Owner<'a> {
    pub feature: &'a str,
    pub pr_url: &'a str,
}

impl Owner<'_> {
    pub fn unit(&self, block: &'static str, item: &str, reason: String) -> Skipped {
        Skipped {
            feature: self.feature.to_string(),
            pr_url: self.pr_url.to_string(),
            block,
            item: item.to_string(),
            reason,
        }
    }
}

/// Go `describeKind`, for the reason text.
pub fn kind_of(v: &Value) -> &'static str {
    match v {
        Value::Mapping(_) => "mapping",
        Value::Sequence(_) => "sequence",
        _ => "scalar",
    }
}

/// A scalar's text (Go decodes a scalar into a string field as its text).
fn scalar_text(v: &Value) -> Option<String> {
    match v {
        Value::String(s) => Some(s.clone()),
        Value::Number(n) => Some(n.to_string()),
        Value::Bool(b) => Some(b.to_string()),
        _ => None,
    }
}

/// Checks a string-typed key. `Err` is the reason text when the value is the wrong shape.
fn text_field(obj: &Mapping, key: &str) -> Result<(), String> {
    match obj.get(key) {
        None | Some(Value::Null) => Ok(()),
        Some(v) if scalar_text(v).is_some() => Ok(()),
        Some(v) => Err(format!(
            "{key}: cannot unmarshal {} into a string",
            kind_of(v)
        )),
    }
}

/// The block as a mapping. Null is absent; any other non-mapping is one skipped unit.
fn block_map<'a>(
    block: &'a Value,
    what: &str,
    owner: Owner,
    name: &'static str,
    out: &mut Vec<Skipped>,
) -> Option<&'a Mapping> {
    match block {
        Value::Null => None,
        Value::Mapping(m) => Some(m),
        other => {
            out.push(owner.unit(
                name,
                "",
                format!("cannot unmarshal {} into {what}", kind_of(other)),
            ));
            None
        }
    }
}

/// Keeps every var whose key is a plain key. Values are never shape-checked here.
pub fn clean_vars(block: &Value, owner: Owner, out: &mut Vec<Skipped>) -> Value {
    let Some(map) = block_map(block, "a vars mapping", owner, "vars", out) else {
        return Value::Null;
    };
    let mut clean = Mapping::new();
    for (key, value) in map {
        let key = scalar_text(key).unwrap_or_default();
        if key == "<<" {
            out.push(owner.unit("vars", &key, "merge key \"<<\" is not supported".into()));
            continue;
        }
        clean.insert(Value::String(key), value.clone());
    }
    Value::Mapping(clean)
}

/// The YAML tag Go prints for a value in an error (`!!seq`, `!!map`, ...).
fn yaml_tag(v: &Value) -> &'static str {
    match v {
        Value::Mapping(_) => "!!map",
        Value::Sequence(_) => "!!seq",
        Value::Bool(_) => "!!bool",
        Value::Number(_) => "!!int",
        _ => "!!str",
    }
}

/// A hook command is decoded as one typed struct in Go, so its errors come from the YAML decoder.
fn hook_text(obj: &Mapping, key: &str) -> Result<(), String> {
    match obj.get(key) {
        None | Some(Value::Null) => Ok(()),
        Some(v) if scalar_text(v).is_some() => Ok(()),
        Some(v) => Err(format!(
            "yaml: unmarshal errors: cannot unmarshal {} into string",
            yaml_tag(v)
        )),
    }
}

/// The wrong-shaped parts of one hook command (Go `HookConfig` decode).
fn check_hook_command(elem: &Value) -> Result<(), String> {
    let obj = elem.as_mapping().ok_or_else(|| {
        format!(
            "cannot unmarshal {} into a hook command mapping",
            kind_of(elem)
        )
    })?;
    hook_text(obj, "command")?;
    hook_text(obj, "mode")?;
    match obj.get("notify") {
        None | Some(Value::Null) => {}
        Some(Value::Mapping(n)) => {
            hook_text(n, "title")?;
            hook_text(n, "body")?;
        }
        Some(other) => {
            return Err(format!(
                "yaml: unmarshal errors: cannot unmarshal {} into tolerant.NotifyConfig",
                yaml_tag(other)
            ));
        }
    }
    match obj.get("timeout_seconds") {
        None | Some(Value::Null) => Ok(()),
        Some(v) if v.as_i64().is_some() => Ok(()),
        Some(v) => Err(format!(
            "yaml: unmarshal errors: cannot unmarshal {} into int",
            yaml_tag(v)
        )),
    }
}

/// Keeps each event's good command entries. An event whose commands were all bad is dropped.
pub fn clean_hooks(block: &Value, owner: Owner, out: &mut Vec<Skipped>) -> Value {
    let Some(map) = block_map(block, "a hooks mapping", owner, "hooks", out) else {
        return Value::Null;
    };
    let mut clean = Mapping::new();
    for (event, list) in map {
        let event = scalar_text(event).unwrap_or_default();
        if event == "<<" {
            out.push(owner.unit("hooks", &event, "merge key \"<<\" is not supported".into()));
            continue;
        }
        if list.is_null() {
            continue;
        }
        let Some(items) = list.as_sequence() else {
            out.push(owner.unit(
                "hooks",
                &event,
                format!(
                    "cannot unmarshal {} into a hook command list for event {event:?}",
                    kind_of(list)
                ),
            ));
            continue;
        };
        let mut kept = Vec::new();
        let mut dropped = false;
        for (ordinal, elem) in items.iter().enumerate() {
            if elem.is_null() {
                continue;
            }
            match check_hook_command(elem) {
                Ok(()) => kept.push(elem.clone()),
                Err(why) => {
                    dropped = true;
                    out.push(owner.unit(
                        "hooks",
                        &event,
                        format!("hooks[{event:?}][{ordinal}]: {why}"),
                    ));
                }
            }
        }
        if !kept.is_empty() || !dropped {
            clean.insert(Value::String(event), Value::Sequence(kept));
        }
    }
    Value::Mapping(clean)
}

/// Checks one schedule's own fields and actions. `Err` drops the whole schedule.
fn check_schedule(
    name: &str,
    obj: &Mapping,
    owner: Owner,
    out: &mut Vec<Skipped>,
) -> Option<Value> {
    for key in ["cron", "timezone", "mode", "expiry"] {
        if let Err(why) = text_field(obj, key) {
            let reason = format!("schedules[{name:?}].{why}");
            out.push(owner.unit("schedules", name, reason));
            return None;
        }
    }
    let actions = match obj.get("actions") {
        None | Some(Value::Null) => None,
        Some(Value::Sequence(a)) if a.is_empty() => None,
        Some(v) => Some(v),
    };
    let Some(actions) = actions else {
        let reason = format!("schedules[{name:?}]: missing or empty actions (schedule dropped)");
        out.push(owner.unit("schedules", name, reason));
        return None;
    };
    let Some(items) = actions.as_sequence() else {
        let reason = format!(
            "schedules[{name:?}].actions: cannot unmarshal {} into an action list",
            kind_of(actions)
        );
        out.push(owner.unit("schedules", name, reason));
        return None;
    };
    let mut kept = Vec::new();
    for (ordinal, elem) in items.iter().enumerate() {
        match check_action(elem) {
            Ok(()) => kept.push(elem.clone()),
            Err(why) => out.push(owner.unit(
                "schedules",
                name,
                format!("schedules[{name:?}].actions[{ordinal}]: {why}"),
            )),
        }
    }
    if kept.is_empty() {
        return None;
    }
    let mut clean = obj.clone();
    clean.insert(Value::from("actions"), Value::Sequence(kept));
    Some(Value::Mapping(clean))
}

/// One schedule action, checked field by field (Go `decodeScheduleActionItem`).
fn check_action(elem: &Value) -> Result<(), String> {
    let obj = elem
        .as_mapping()
        .ok_or_else(|| format!("cannot unmarshal {} into an action mapping", kind_of(elem)))?;
    text_field(obj, "command")?;
    match obj.get("notify") {
        None | Some(Value::Null) => {}
        Some(Value::Mapping(n)) => {
            text_field(n, "title").map_err(|e| format!("notify.{e}"))?;
            text_field(n, "body").map_err(|e| format!("notify.{e}"))?;
        }
        Some(other) => {
            return Err(format!(
                "notify: cannot unmarshal {} into a mapping",
                kind_of(other)
            ));
        }
    }
    match obj.get("timeout_seconds") {
        None | Some(Value::Null) => Ok(()),
        Some(v) if v.as_i64().is_some() => Ok(()),
        Some(v) => Err(format!(
            "timeout_seconds: cannot unmarshal {} into an int",
            kind_of(v)
        )),
    }
}

/// Keeps each schedule that decodes. A null entry is absent, with no skip line.
pub fn clean_schedules(block: &Value, owner: Owner, out: &mut Vec<Skipped>) -> Value {
    let Some(map) = block_map(block, "a schedules mapping", owner, "schedules", out) else {
        return Value::Null;
    };
    let mut clean = Mapping::new();
    for (name, sched) in map {
        let name = scalar_text(name).unwrap_or_default();
        if name == "<<" {
            out.push(owner.unit(
                "schedules",
                &name,
                "merge key \"<<\" is not supported".into(),
            ));
            continue;
        }
        match sched {
            Value::Null => {}
            Value::Mapping(obj) => {
                if let Some(ok) = check_schedule(&name, obj, owner, out) {
                    clean.insert(Value::String(name), ok);
                }
            }
            other => out.push(owner.unit(
                "schedules",
                &name,
                format!(
                    "schedules[{name:?}]: cannot unmarshal {} into a schedule mapping",
                    kind_of(other)
                ),
            )),
        }
    }
    Value::Mapping(clean)
}

#[cfg(test)]
mod tests {
    use super::*;

    const OWNER: Owner = Owner {
        feature: "alpha",
        pr_url: "",
    };

    fn yaml(text: &str) -> Value {
        serde_norway::from_str(text).expect("yaml")
    }

    fn lines(out: &[Skipped]) -> Vec<String> {
        out.iter().map(ToString::to_string).collect()
    }

    #[test]
    fn a_wrong_block_shape_is_one_skip_and_the_block_is_absent() {
        let mut out = Vec::new();
        assert_eq!(clean_hooks(&yaml("x"), OWNER, &mut out), Value::Null);
        assert_eq!(
            lines(&out),
            ["skipped hooks entry feature \"alpha\": cannot unmarshal scalar into a hooks mapping"]
        );
    }

    #[test]
    fn a_bad_command_drops_only_itself_and_an_all_bad_event_is_dropped() {
        let hooks = yaml(
            "ci_failed:\n  - command: echo ok\n  - command: [x]\npr_merged:\n  - command: [x]\npr_added: []\npr_closed:\n",
        );
        let mut out = Vec::new();
        let clean = clean_hooks(&hooks, OWNER, &mut out);
        assert_eq!(clean["ci_failed"], yaml("[{command: echo ok}]"));
        assert!(clean.get("pr_merged").is_none(), "all-bad event is dropped");
        assert_eq!(clean["pr_added"], yaml("[]"), "an empty list is kept");
        assert!(clean.get("pr_closed").is_none(), "null is absent");
        assert_eq!(
            lines(&out),
            [
                "skipped hooks entry feature \"alpha\" item \"ci_failed\": hooks[\"ci_failed\"][1]: yaml: unmarshal errors: cannot unmarshal !!seq into string",
                "skipped hooks entry feature \"alpha\" item \"pr_merged\": hooks[\"pr_merged\"][0]: yaml: unmarshal errors: cannot unmarshal !!seq into string"
            ]
        );
    }

    #[test]
    fn a_schedule_with_bad_actions_keeps_the_good_ones_in_document_order() {
        let block = yaml(
            "digest:\n  cron: \"*/30 * * * *\"\n  actions:\n    - notify: {title: t, body: b}\n    - 7\nempty:\n  cron: \"* * * * *\"\n  actions: []\nstringy:\n  cron: [x]\n  actions:\n    - command: \"true\"\n",
        );
        let mut out = Vec::new();
        let clean = clean_schedules(&block, OWNER, &mut out);
        assert_eq!(
            clean["digest"]["actions"].as_sequence().map(Vec::len),
            Some(1)
        );
        assert!(clean.get("empty").is_none() && clean.get("stringy").is_none());
        assert_eq!(
            lines(&out),
            [
                "skipped schedules entry feature \"alpha\" item \"digest\": schedules[\"digest\"].actions[1]: cannot unmarshal scalar into an action mapping",
                "skipped schedules entry feature \"alpha\" item \"empty\": schedules[\"empty\"]: missing or empty actions (schedule dropped)",
                "skipped schedules entry feature \"alpha\" item \"stringy\": schedules[\"stringy\"].cron: cannot unmarshal sequence into a string",
            ]
        );
    }

    #[test]
    fn a_pr_owner_names_the_pr_in_the_line() {
        let owner = Owner {
            feature: "alpha",
            pr_url: "https://github.com/acme/widgets/pull/101",
        };
        let mut out = Vec::new();
        clean_vars(&yaml("[1]"), owner, &mut out);
        assert_eq!(
            lines(&out),
            [
                "skipped vars entry feature \"alpha\" pr https://github.com/acme/widgets/pull/101: cannot unmarshal sequence into a vars mapping"
            ]
        );
    }
}
