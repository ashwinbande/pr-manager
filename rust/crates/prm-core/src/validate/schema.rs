//! Known-key schemas for config.yaml and tracking.yaml, and the walk that
//! reports every other key (Go `store/schema.go`, SPEC section 19).

use super::tree::{Kind, Node};
use std::collections::BTreeMap;

/// Known keys of one mapping level. A key absent from `fields` is unknown
/// unless `any` is set. `elem` is the schema of each sequence item, or of
/// each value under an `any` mapping.
#[derive(Default, Clone)]
pub struct Schema {
    pub fields: BTreeMap<&'static str, Schema>,
    pub any: bool,
    pub elem: Option<Box<Schema>>,
}

/// One key the schema does not know, with its dotted path and source line.
#[derive(Clone, Debug, PartialEq)]
pub struct UnknownKey {
    pub path: String,
    pub key: String,
    pub line: usize,
}

fn leaf() -> Schema {
    Schema::default()
}

fn fields(list: Vec<(&'static str, Schema)>) -> Schema {
    Schema {
        fields: list.into_iter().collect(),
        ..Schema::default()
    }
}

fn seq_of(item: Schema) -> Schema {
    Schema {
        elem: Some(Box::new(item)),
        ..Schema::default()
    }
}

fn any_keys(elem: Option<Schema>) -> Schema {
    Schema {
        any: true,
        elem: elem.map(Box::new),
        ..Schema::default()
    }
}

fn notify() -> Schema {
    fields(vec![("title", leaf()), ("body", leaf())])
}

fn hook_item(with_mode: bool) -> Vec<(&'static str, Schema)> {
    let mut list = vec![
        ("command", leaf()),
        ("notify", notify()),
        ("timeout_seconds", leaf()),
    ];
    if with_mode {
        list.push(("mode", leaf()));
    }
    list
}

fn dynamic_hooks(with_mode: bool) -> Schema {
    any_keys(Some(seq_of(fields(hook_item(with_mode)))))
}

fn action_item() -> Vec<(&'static str, Schema)> {
    let mut list = hook_item(false);
    list.extend([
        ("name", leaf()),
        ("label", leaf()),
        ("on", leaf()),
        ("confirm", leaf()),
    ]);
    list
}

fn dynamic_schedules(with_mode: bool) -> Schema {
    let mut list = vec![
        ("cron", leaf()),
        ("timezone", leaf()),
        ("expiry", leaf()),
        ("actions", seq_of(fields(hook_item(false)))),
    ];
    if with_mode {
        list.push(("mode", leaf()));
    }
    any_keys(Some(fields(list)))
}

fn dynamic_actions() -> Schema {
    seq_of(fields(action_item()))
}

/// `review_actions:` items: an `actions:` item without `on:` (and without `label:`).
fn review_action_item() -> Vec<(&'static str, Schema)> {
    let mut list = hook_item(false);
    list.extend([("name", leaf()), ("confirm", leaf())]);
    list
}

/// The config.yaml schema (Go `ConfigSchema`).
pub fn config() -> Schema {
    fields(vec![
        ("config_version", leaf()),
        ("poll_interval_seconds", leaf()),
        ("notifications_history_days", leaf()),
        (
            "repos",
            seq_of(fields(vec![("name", leaf()), ("require_ci", leaf())])),
        ),
        ("reminder", reminder()),
        (
            "merge",
            fields(vec![("method", leaf()), ("delete_branch", leaf())]),
        ),
        ("hook_defaults", fields(vec![("timeout_seconds", leaf())])),
        ("vars", any_keys(None)),
        ("hooks", any_keys(Some(seq_of(fields(hook_item(false)))))),
        (
            "defaults",
            fields(vec![
                ("hooks", dynamic_hooks(false)),
                ("schedules", dynamic_schedules(false)),
                ("vars", any_keys(None)),
                (
                    "stamps",
                    fields(vec![("self_reviewed", leaf()), ("snooze", leaf())]),
                ),
            ]),
        ),
        ("actions", seq_of(fields(action_item()))),
        ("review_actions", seq_of(fields(review_action_item()))),
        ("keybindings", any_keys(None)),
        ("environment", any_keys(None)),
    ])
}

fn reminder() -> Schema {
    fields(vec![("timeout_hours", leaf()), ("repeat_hours", leaf())])
}

/// The tracking.yaml schema (Go `TrackingSchema`, derived from the field registry).
pub fn tracking() -> Schema {
    let pr = fields(vec![
        ("url", leaf()),
        ("stack", leaf()),
        ("vars", any_keys(None)),
        ("hooks", dynamic_hooks(false)),
        ("schedules", dynamic_schedules(false)),
        ("actions", dynamic_actions()),
        ("self_reviewed_at", leaf()),
        ("team_asked_at", leaf()),
        ("snoozed_until", leaf()),
        ("reminder", reminder()),
    ]);
    let feature = fields(vec![
        ("name", leaf()),
        ("archived", leaf()),
        ("on_merged", leaf()),
        ("icon", leaf()),
        ("color", leaf()),
        ("vars", any_keys(None)),
        ("hooks", dynamic_hooks(true)),
        ("schedules", dynamic_schedules(true)),
        ("actions", dynamic_actions()),
        ("reminder", reminder()),
        ("prs", seq_of(pr)),
    ]);
    fields(vec![
        ("tracking_version", leaf()),
        ("features", seq_of(feature)),
    ])
}

/// Every key under `node` that `schema` does not declare, in document order.
pub fn unknown_keys(node: &Node, schema: &Schema) -> Vec<UnknownKey> {
    let mut out = Vec::new();
    walk(node, schema, "", &mut out);
    out
}

fn walk(node: &Node, schema: &Schema, path: &str, out: &mut Vec<UnknownKey>) {
    match &node.kind {
        Kind::Map(entries) => {
            for (key_node, value) in entries {
                let key = key_node.value();
                let child_path = if path.is_empty() {
                    key.to_string()
                } else {
                    format!("{path}.{key}")
                };
                if schema.any {
                    if let Some(elem) = &schema.elem {
                        walk(value, elem, &child_path, out);
                    }
                    continue;
                }
                match schema.fields.get(key) {
                    Some(child) => walk(value, child, &child_path, out),
                    None => out.push(UnknownKey {
                        path: child_path,
                        key: key.to_string(),
                        line: key_node.line,
                    }),
                }
            }
        }
        Kind::Seq(items) => {
            if let Some(elem) = &schema.elem {
                for (idx, item) in items.iter().enumerate() {
                    walk(item, elem, &format!("{path}[{idx}]"), out);
                }
            }
        }
        _ => {}
    }
}
