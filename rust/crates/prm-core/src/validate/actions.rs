//! Action checks shared by every bar (Go `config/action_validate.go`,
//! `validate_actions.go`): one hook or action item, and a named action block.

use super::tree::{Node, Tag};
use super::vars::{self, go_quote};
use super::{Issue, Report};
use crate::service::scan::{scan_command, scan_plain_text};
use std::collections::HashSet;

/// Where the var-reference warnings of a bar go. A global bar (config.yaml)
/// reports an unknown var as an error when tracking vars are known, else as a
/// warning. A tracking bar always warns.
#[derive(Clone, Copy)]
pub enum Unknown {
    /// `label` is the noun in the message: `global hook`, `global action` or `defaults hook`.
    Global {
        label: &'static str,
        defaults: bool,
        aware: bool,
    },
    Entry,
}

/// One validation bar: where findings go, the var policy, and the effective var keys.
pub struct Ctx<'a> {
    pub report: &'a mut Report,
    /// Hard findings go to `tracking_issues` instead of `errors`.
    pub tracking: bool,
    pub unknown: Unknown,
    pub keys: &'a HashSet<String>,
}

impl Ctx<'_> {
    /// A hard finding at `line` (0 when unknown).
    pub fn err(&mut self, path: &str, line: usize, message: String) {
        let issue = Issue::new(path, line, message);
        if self.tracking {
            self.report.tracking_issues.push(issue);
        } else {
            self.report.errors.push(issue);
        }
    }

    /// A hard finding at a node's line.
    pub fn err_at(&mut self, path: &str, node: &Node, message: String) {
        self.err(path, node.line, message);
    }

    /// Go `checkPositiveInt` / `checkTrackingPositiveInt`.
    pub fn positive_int(&mut self, path: &str, key_line: usize, value: &Node) {
        if !value.is_scalar() || !matches!(value.kind_tag(), Some(Tag::Int)) {
            self.err_at(
                path,
                value,
                format!(
                    "must be a positive integer, got {}",
                    go_quote(value.value())
                ),
            );
            return;
        }
        let ok = value.value().parse::<i64>().is_ok_and(|n| n > 0);
        if !ok {
            let line = if value.line == 0 {
                key_line
            } else {
                value.line
            };
            self.err(
                path,
                line,
                format!(
                    "must be a positive integer, got {}",
                    go_quote(value.value())
                ),
            );
        }
    }

    fn unknown_var(&mut self, path: &str, node: &Node, key: &str) {
        match self.unknown {
            Unknown::Global {
                label,
                defaults,
                aware,
            } => {
                let k = go_quote(key);
                if aware {
                    let msg = if defaults {
                        format!(
                            "{label} references var {k} which is defined in neither global vars, defaults vars, nor any tracking entry"
                        )
                    } else {
                        format!(
                            "{label} references var {k} which is defined in neither global vars nor any tracking entry"
                        )
                    };
                    self.err_at(path, node, msg);
                } else {
                    let msg = if defaults {
                        format!(
                            "{label} references var {k} which is not in global or defaults vars (it may be defined in tracking entries)"
                        )
                    } else {
                        format!(
                            "{label} references var {k} which is not in global vars (it may be defined in tracking entries)"
                        )
                    };
                    self.report.warnings.push(Issue::new(path, node.line, msg));
                }
            }
            Unknown::Entry => {
                let noun = if path.contains(".notify.") {
                    "action"
                } else {
                    "command"
                };
                self.report.tracking_warnings.push(Issue::new(
                    path,
                    node.line,
                    format!("hook references unknown var {} for this entry (not in its effective vars; the {noun} will be skipped at runtime if unset)", go_quote(key)),
                ));
            }
        }
    }
}

/// Validates one action mapping at `item_path` (Go `validateActionItem`).
/// Exactly one of `command` or `notify`. Also checks `timeout_seconds` and var references.
pub fn item(ctx: &mut Ctx<'_>, item: &Node, item_path: &str) {
    let command = item.field("command").filter(|n| !n.is_null());
    let notify = item.field("notify").filter(|n| !n.is_null());
    match (command, notify) {
        (Some(_), Some(_)) => {
            ctx.err_at(item_path, item, "hook entry must have either command or notify, not both (found both command and notify)".into());
        }
        (None, None) => {
            ctx.err_at(
                item_path,
                item,
                "hook entry must have command or notify".into(),
            );
        }
        (Some(cmd), None) => {
            let cmd_path = format!("{item_path}.command");
            if !cmd.is_scalar() {
                ctx.err_at(&cmd_path, cmd, "hook command must be a string".into());
            } else {
                let text = cmd.value();
                if text.trim().is_empty() {
                    ctx.err_at(&cmd_path, cmd, "hook command must not be empty".into());
                }
                for problem in scan_command(text) {
                    ctx.err_at(&cmd_path, cmd, problem);
                }
                for r in vars::unknown_refs(text, ctx.keys) {
                    ctx.unknown_var(&cmd_path, cmd, &r.key);
                }
            }
            if let Some(t) = item.field("timeout_seconds") {
                let key_line = item.get("timeout_seconds").map_or(0, |(k, _)| k.line);
                ctx.positive_int(&format!("{item_path}.timeout_seconds"), key_line, t);
            }
        }
        (None, Some(notify_node)) => notify_kind(ctx, item, item_path, notify_node),
    }
}

/// The notify branch of `item`: title and body grammar, body presence, var references.
fn notify_kind(ctx: &mut Ctx<'_>, item: &Node, item_path: &str, notify: &Node) {
    if let Some(t) = item.field("timeout_seconds") {
        ctx.err_at(
            &format!("{item_path}.timeout_seconds"),
            t,
            "timeout_seconds is not allowed on notify actions".into(),
        );
    }
    if !notify.is_map() {
        ctx.err_at(
            &format!("{item_path}.notify"),
            notify,
            "notify must be a mapping with title and body".into(),
        );
        return;
    }
    let title = notify.field("title").filter(|n| !n.is_null());
    let body = notify.field("body");
    let title_path = format!("{item_path}.notify.title");
    let body_path = format!("{item_path}.notify.body");
    if let Some(t) = title {
        if !t.is_scalar() {
            ctx.err_at(&title_path, t, "notify title must be a string".into());
        } else if !t.value().trim().is_empty() {
            for problem in scan_plain_text(t.value()) {
                ctx.err_at(&title_path, t, problem);
            }
        }
    }
    match body.filter(|n| !n.is_null()) {
        None => ctx.err_at(
            &body_path,
            notify,
            "notify body is required (notify body must not be empty)".into(),
        ),
        Some(b) if !b.is_scalar() => {
            ctx.err_at(&body_path, b, "notify body must be a string".into())
        }
        Some(b) if b.value().trim().is_empty() => {
            ctx.err_at(&body_path, b, "notify body must not be empty".into());
        }
        Some(b) => {
            for problem in scan_plain_text(b.value()) {
                ctx.err_at(&body_path, b, problem);
            }
        }
    }
    // Title refs come before body refs, deduplicated across the pair.
    let mut fields: Vec<(&str, &Node)> = Vec::new();
    if let Some(t) = title {
        fields.push(("title", t));
    }
    if let Some(b) = body.filter(|n| !n.is_null() && n.is_scalar()) {
        fields.push(("body", b));
    }
    let mut seen = HashSet::new();
    for (name, field) in fields {
        if field.value().trim().is_empty() {
            continue;
        }
        for key in vars::plain_refs(field.value()) {
            if seen.contains(&key) || ctx.keys.contains(&key) {
                continue;
            }
            seen.insert(key.clone());
            ctx.unknown_var(&format!("{item_path}.notify.{name}"), field, &key);
        }
    }
}

/// One named action block, `actions:` (Go `validateActionBlock`). `level` is
/// `global`, `feature` or `pr`; `on: feature` is unreachable at PR level.
pub fn block(ctx: &mut Ctx<'_>, seq: Option<&Node>, seq_path: &str, level: &str) {
    check_block(ctx, seq, seq_path, Some(level));
}

/// `review_actions:` (global only). Same item checks as `actions:`, but no `on:` is required.
pub fn review_block(ctx: &mut Ctx<'_>, seq: Option<&Node>, seq_path: &str) {
    check_block(ctx, seq, seq_path, None);
}

fn check_block(ctx: &mut Ctx<'_>, seq: Option<&Node>, seq_path: &str, level: Option<&str>) {
    let Some(seq) = seq.filter(|n| !n.is_null()) else {
        return;
    };
    if !seq.is_seq() {
        ctx.err_at(
            seq_path,
            seq,
            "actions must be a list of named actions".into(),
        );
        return;
    }
    let mut seen = HashSet::new();
    for (idx, entry) in seq.items().iter().enumerate() {
        let entry_path = format!("{seq_path}[{idx}]");
        if entry.is_null() {
            continue;
        }
        if !entry.is_map() {
            ctx.err_at(
                &entry_path,
                entry,
                "action entry must be a mapping with name, on, and command or notify".into(),
            );
            continue;
        }
        check_name(ctx, entry, &entry_path, &mut seen);
        if let Some(level) = level {
            check_on(ctx, entry, &entry_path, level);
        }
        if let Some(confirm) = entry.field("confirm").filter(|n| !n.is_null())
            && (!confirm.is_scalar() || confirm.kind_tag() != Some(Tag::Bool))
        {
            ctx.err_at(
                &format!("{entry_path}.confirm"),
                confirm,
                format!(
                    "confirm must be true or false, got {}",
                    go_quote(confirm.value())
                ),
            );
        }
        item(ctx, entry, &entry_path);
    }
}

fn check_name(ctx: &mut Ctx<'_>, entry: &Node, entry_path: &str, seen: &mut HashSet<String>) {
    let path = format!("{entry_path}.name");
    match entry.field("name").filter(|n| !n.is_null()) {
        None => ctx.err_at(&path, entry, "action name is required".into()),
        Some(n) if !n.is_scalar() => ctx.err_at(&path, n, "action name must be a string".into()),
        Some(n) => {
            let name = n.value();
            if !valid_action_name(name) {
                ctx.err_at(
                    &path,
                    n,
                    format!(
                        "invalid action name {} (want [A-Za-z0-9_-]+)",
                        go_quote(name)
                    ),
                );
            } else if !seen.insert(name.to_string()) {
                ctx.err_at(
                    &path,
                    n,
                    format!(
                        "duplicate action name {} in this block (first wins)",
                        go_quote(name)
                    ),
                );
            }
        }
    }
}

fn check_on(ctx: &mut Ctx<'_>, entry: &Node, entry_path: &str, level: &str) {
    let path = format!("{entry_path}.on");
    match entry.field("on").filter(|n| !n.is_null()) {
        None => ctx.err_at(&path, entry, "action on: is required (pr or feature)".into()),
        Some(n) if !n.is_scalar() => ctx.err_at(&path, n, "action on: must be a string (pr or feature)".into()),
        Some(n) if !matches!(n.value(), "pr" | "feature") => ctx.err_at(
            &path,
            n,
            format!("invalid action on: {} (want pr or feature)", go_quote(n.value())),
        ),
        Some(n) if level == "pr" && n.value() == "feature" => ctx.err_at(
            &path,
            n,
            "on: feature at PR-entry level is unreachable (actions there only fire on that PR's row)".into(),
        ),
        Some(_) => {}
    }
}

/// Go `store.ValidActionName`: one or more of `[A-Za-z0-9_-]`.
pub fn valid_action_name(name: &str) -> bool {
    !name.is_empty()
        && name
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'-')
}
