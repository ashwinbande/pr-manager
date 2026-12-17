//! Notify text rendering: plain substitution with no shell escaping (Go:
//! `internal/hooks/plain.go`). Only `{{vars.*}}` and fixed placeholders apply.

use super::VarMap;
use super::render::{RenderError, placeholder_values};
use super::vars::render_var_value;
use crate::engine::Context;
use crate::service::{is_valid_var_key, scan_plain_text};

/// Title used when the rendered title is blank (Go `DefaultNotifyTitle`).
pub const DEFAULT_NOTIFY_TITLE: &str = "pr-manager";

/// The title a notification shows: the rendered title, or the default when blank.
pub fn effective_notify_title(rendered: &str) -> String {
    if rendered.trim().is_empty() {
        DEFAULT_NOTIFY_TITLE.into()
    } else {
        rendered.into()
    }
}

/// Renders a title and body together. An unset var in either fails first,
/// so the caller can skip the run.
pub fn render_plain_pair(
    title: &str,
    body: &str,
    ctx: &Context,
    vars: &VarMap,
) -> Result<(String, String), RenderError> {
    for text in [title, body] {
        for key in plain_var_keys(text) {
            if !vars.contains_key(&key) {
                return Err(RenderError::UnsetVar {
                    command: text.into(),
                    var: key,
                });
            }
        }
    }
    Ok((
        render_text(title, ctx, vars)?,
        render_text(body, ctx, vars)?,
    ))
}

/// Keys of every well-formed `{{vars.<key>}}` token in `text`.
fn plain_var_keys(text: &str) -> Vec<String> {
    let mut keys = Vec::new();
    let mut rest = text;
    while let Some(open) = rest.find("{{") {
        let after = &rest[open + 2..];
        let Some(close) = after.find("}}") else { break };
        if let Some(key) = after[..close]
            .trim()
            .strip_prefix("vars.")
            .filter(|k| is_valid_var_key(k))
        {
            keys.push(key.to_string());
        }
        rest = &after[close + 2..];
    }
    keys
}

fn render_text(text: &str, ctx: &Context, vars: &VarMap) -> Result<String, RenderError> {
    let problems = scan_plain_text(text);
    if !problems.is_empty() {
        return Err(RenderError::Failed(format!(
            "cannot render notify text {}: {}",
            super::render::go_quote(text),
            problems.join("; ")
        )));
    }
    let fixed = placeholder_values(ctx);
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(open) = rest.find("{{") {
        out.push_str(&rest[..open]);
        let after = &rest[open + 2..];
        let Some(close) = after.find("}}") else {
            return Err(RenderError::Failed(format!(
                "cannot render notify text {}: unterminated placeholder at offset {}",
                super::render::go_quote(text),
                text.len() - rest.len() + open
            )));
        };
        let inner = after[..close].trim();
        if let Some(key) = inner.strip_prefix("vars.").filter(|k| is_valid_var_key(k)) {
            let node = vars.get(key).ok_or_else(|| RenderError::UnsetVar {
                command: text.into(),
                var: key.into(),
            })?;
            let value = render_var_value(node).map_err(|e| {
                RenderError::Failed(format!(
                    "cannot render notify text {}: var {}: {e}",
                    super::render::go_quote(text),
                    super::render::go_quote(key)
                ))
            })?;
            out.push_str(&value);
        } else if let Some(v) = fixed.get(inner) {
            out.push_str(v);
        } else {
            return Err(RenderError::Failed(format!(
                "cannot render notify text {}: unknown placeholder {}",
                super::render::go_quote(text),
                &rest[open..open + 2 + close + 2]
            )));
        }
        rest = &after[close + 2..];
    }
    out.push_str(rest);
    Ok(out)
}
