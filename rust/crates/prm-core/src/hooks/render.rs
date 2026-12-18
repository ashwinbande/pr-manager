//! Placeholder substitution with shell escaping (Go: `internal/hooks/hooks.go`
//! `PlaceholderValues`, `shellEscape`, `Render`; `internal/hooks/plain.go`).

use super::VarMap;
use super::vars::{first_missing_var, first_render_error, render_var_value};
use crate::engine::Context;
use crate::service::{is_valid_var_key, scan_command};
use std::collections::BTreeMap;
use std::fmt;

/// Why a command cannot render. Nothing may run after an error.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RenderError {
    /// A referenced var is absent. The run is skipped, not failed (Go `UnsetVarError`).
    UnsetVar { command: String, var: String },
    /// Any other render failure. The text is the full Go message.
    Failed(String),
}

impl fmt::Display for RenderError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::UnsetVar { command, var } => write!(
                f,
                "cannot render hook command {}: unset var {}",
                go_quote(command),
                go_quote(var)
            ),
            Self::Failed(msg) => f.write_str(msg),
        }
    }
}

/// Shell-escapes `value` as one token: `'value'`, with each `'` written as
/// `'\''`. The empty string becomes `''`.
pub fn shell_escape(value: &str) -> String {
    format!("'{}'", value.replace('\'', "'\\''"))
}

/// Go's `strconv.Quote` for the common cases, used in error text so messages
/// match Go's `%q`.
pub fn go_quote(s: &str) -> String {
    let mut o = String::from("\"");
    for c in s.chars() {
        match c {
            '"' => o.push_str("\\\""),
            '\\' => o.push_str("\\\\"),
            '\u{7}' => o.push_str("\\a"),
            '\u{8}' => o.push_str("\\b"),
            '\u{c}' => o.push_str("\\f"),
            '\n' => o.push_str("\\n"),
            '\r' => o.push_str("\\r"),
            '\t' => o.push_str("\\t"),
            '\u{b}' => o.push_str("\\v"),
            c if (c as u32) < 0x20 || c as u32 == 0x7f => {
                o.push_str(&format!("\\x{:02x}", c as u32))
            }
            c => o.push(c),
        }
    }
    o.push('"');
    o
}

/// Raw (unescaped) value of every fixed placeholder for one context.
pub fn placeholder_values(ctx: &Context) -> BTreeMap<&'static str, String> {
    let join = |v: &[String]| v.join(",");
    let blocked = if ctx.blocked_by != 0 {
        ctx.blocked_by.to_string()
    } else {
        String::new()
    };
    BTreeMap::from([
        ("event", ctx.event.clone()),
        ("pr_url", ctx.pr_url.clone()),
        ("pr_number", ctx.pr_number.to_string()),
        ("title", ctx.title.clone()),
        ("repo", ctx.repo.clone()),
        ("feature", ctx.feature.clone()),
        ("reviewer", ctx.reviewer.clone()),
        ("reviewers", join(&ctx.reviewers)),
        ("failing_checks", join(&ctx.failing_checks)),
        ("unresolved_count", ctx.unresolved_count.to_string()),
        ("waiting", ctx.waiting_hours.to_string()),
        ("status", ctx.status.clone()),
        ("stack_position", ctx.stack_position.to_string()),
        ("blocked_by", blocked),
        ("config_dir", ctx.config_dir.clone()),
        ("from_status", ctx.from_status.clone()),
        ("to_status", ctx.to_status.clone()),
        ("feature_pr_count", ctx.feature_pr_count.to_string()),
        ("feature_open_count", ctx.feature_open_count.to_string()),
        ("feature_merged_count", ctx.feature_merged_count.to_string()),
        ("prs", join(&ctx.prs)),
        ("schedule_name", ctx.schedule.clone()),
        ("author", ctx.author.clone()),
    ])
}

/// `(PR_MANAGER_* name, placeholder)` pairs, in spec order (Go `placeholderEnvPairs`).
pub const PLACEHOLDER_ENV: &[(&str, &str)] = &[
    ("event", "PR_MANAGER_EVENT"),
    ("pr_url", "PR_MANAGER_PR_URL"),
    ("pr_number", "PR_MANAGER_PR_NUMBER"),
    ("title", "PR_MANAGER_TITLE"),
    ("repo", "PR_MANAGER_REPO"),
    ("feature", "PR_MANAGER_FEATURE"),
    ("reviewer", "PR_MANAGER_REVIEWER"),
    ("reviewers", "PR_MANAGER_REVIEWERS"),
    ("failing_checks", "PR_MANAGER_FAILING_CHECKS"),
    ("unresolved_count", "PR_MANAGER_UNRESOLVED_COUNT"),
    ("waiting", "PR_MANAGER_WAITING_HOURS"),
    ("status", "PR_MANAGER_STATUS"),
    ("stack_position", "PR_MANAGER_STACK_POSITION"),
    ("blocked_by", "PR_MANAGER_BLOCKED_BY"),
    ("config_dir", "PR_MANAGER_CONFIG_DIR"),
    ("from_status", "PR_MANAGER_FROM_STATUS"),
    ("to_status", "PR_MANAGER_TO_STATUS"),
    ("feature_pr_count", "PR_MANAGER_FEATURE_PR_COUNT"),
    ("feature_open_count", "PR_MANAGER_FEATURE_OPEN_COUNT"),
    ("feature_merged_count", "PR_MANAGER_FEATURE_MERGED_COUNT"),
    ("prs", "PR_MANAGER_PRS"),
    ("schedule_name", "PR_MANAGER_SCHEDULE_NAME"),
    ("author", "PR_MANAGER_AUTHOR"),
];

/// Substitutes every bare `{{token}}` with its shell-escaped value. Fails
/// safe on anything the scanner rejects, on unset vars and on unknown tokens.
/// A backslash copies itself and the next byte, so `\{{x}}` stays literal.
pub fn render(command: &str, ctx: &Context, vars: &VarMap) -> Result<String, RenderError> {
    let problems = scan_command(command);
    if !problems.is_empty() {
        return Err(RenderError::Failed(format!(
            "cannot render hook command {}: {}",
            go_quote(command),
            problems.join("; ")
        )));
    }
    if let Some(var) = first_missing_var(command, vars) {
        return Err(RenderError::UnsetVar {
            command: command.into(),
            var,
        });
    }
    if let Some((key, err)) = first_render_error(command, vars) {
        return Err(RenderError::Failed(format!(
            "cannot render hook command {}: var {}: {err}",
            go_quote(command),
            go_quote(&key)
        )));
    }
    let fixed = placeholder_values(ctx);
    let bytes = command.as_bytes();
    let mut out = String::with_capacity(command.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'\\' && i + 1 < bytes.len() {
            let next = i + 1 + utf8_len(bytes[i + 1]);
            out.push_str(&command[i..next]);
            i = next;
            continue;
        }
        if bytes[i..].starts_with(b"{{") {
            let Some(close) = find(&bytes[i + 2..], b"}}") else {
                return Err(RenderError::Failed(format!(
                    "cannot render hook command {}: unterminated placeholder at offset {i}",
                    go_quote(command)
                )));
            };
            let end = i + 2 + close + 2;
            let inner = command[i + 2..i + 2 + close].trim();
            let value =
                if let Some(key) = inner.strip_prefix("vars.").filter(|k| is_valid_var_key(k)) {
                    match vars.get(key) {
                        Some(node) => render_var_value(node).map_err(|e| {
                            RenderError::Failed(format!(
                                "cannot render hook command {}: var {}: {e}",
                                go_quote(command),
                                go_quote(key)
                            ))
                        })?,
                        None => {
                            return Err(RenderError::UnsetVar {
                                command: command.into(),
                                var: key.into(),
                            });
                        }
                    }
                } else if let Some(v) = fixed.get(inner) {
                    v.clone()
                } else {
                    return Err(RenderError::Failed(format!(
                        "cannot render hook command {}: unknown placeholder {}",
                        go_quote(command),
                        &command[i..end]
                    )));
                };
            out.push_str(&shell_escape(&value));
            i = end;
            continue;
        }
        let next = i + utf8_len(bytes[i]);
        out.push_str(&command[i..next]);
        i = next;
    }
    Ok(out)
}

/// Byte length of the UTF-8 sequence that starts with `b` (1 for ASCII).
fn utf8_len(b: u8) -> usize {
    match b {
        0xC0..=0xDF => 2,
        0xE0..=0xEF => 3,
        0xF0..=0xF7 => 4,
        _ => 1,
    }
}

#[cfg(test)]
mod tests;

fn find(hay: &[u8], needle: &[u8]) -> Option<usize> {
    hay.windows(needle.len()).position(|w| w == needle)
}
