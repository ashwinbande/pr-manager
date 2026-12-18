//! Var values inside hook commands: which vars a command reads, how a var
//! value renders as text, and the `PR_MANAGER_VAR_*` environment entries.
//! Go: `internal/store/varrender.go`, `internal/config/command_vars.go`,
//! `internal/hooks/vars.go`.

use super::VarMap;
use crate::service::{env_ref, heredocs, is_valid_var_key, var_env_name};
use serde_json::Value;
use std::fmt;

/// Cap on one rendered var value, in bytes (Go `MaxVarRenderBytes`).
pub const MAX_VAR_RENDER_BYTES: usize = 128 << 10;
/// Cap on nesting depth of one var value (Go `maxVarRenderDepth`).
const MAX_VAR_RENDER_DEPTH: usize = 100;

/// Why a var value cannot render. Go: `ErrVarRenderTooLarge` / `ErrVarRenderTooDeep`.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum VarRenderError {
    TooLarge,
    TooDeep,
}

impl fmt::Display for VarRenderError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::TooLarge => write!(f, "var value exceeds max rendered size 128 KiB"),
            Self::TooDeep => write!(f, "var value exceeds max depth 100"),
        }
    }
}

/// One var a command reads. `env` is true for `$PR_MANAGER_VAR_<KEY>`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VarRef {
    pub key: String,
    pub env: bool,
}

#[derive(Clone, Copy, PartialEq)]
enum Quote {
    Unquoted,
    Single,
    Double,
}

/// Every var a command reads, in order (Go `config.ReferencedVars`). Heredoc
/// bodies are skipped and a `{{vars.x}}` inside quotes is not a reference.
pub fn referenced_vars(command: &str) -> Vec<VarRef> {
    let cmd = command.as_bytes();
    let docs = heredocs(cmd);
    let mut refs = Vec::new();
    let mut state = Quote::Unquoted;
    let mut i = 0;
    while i < cmd.len() {
        if docs.iter().any(|h| i >= h.start && i < h.end) {
            i += 1;
            continue;
        }
        if cmd[i..].starts_with(b"{{") {
            let Some(close) = find(&cmd[i + 2..], b"}}") else {
                break;
            };
            let end = i + 2 + close + 2;
            let inner = command[i + 2..i + 2 + close].trim();
            if state == Quote::Unquoted
                && let Some(key) = inner.strip_prefix("vars.").filter(|k| is_valid_var_key(k))
            {
                refs.push(VarRef {
                    key: key.into(),
                    env: false,
                });
            }
            i = end;
            continue;
        }
        if cmd[i] == b'$'
            && state != Quote::Single
            && let Some((name, len)) =
                env_ref(&cmd[i..]).filter(|(n, _)| n.starts_with("PR_MANAGER_"))
        {
            if let Some(suffix) = name
                .strip_prefix("PR_MANAGER_VAR_")
                .filter(|s| !s.is_empty())
            {
                refs.push(VarRef {
                    key: suffix.into(),
                    env: true,
                });
            }
            i += len;
            continue;
        }
        match (state, cmd[i]) {
            (Quote::Unquoted, b'\\') | (Quote::Double, b'\\') => {
                i += 2;
                continue;
            }
            (Quote::Unquoted, b'\'') => state = Quote::Single,
            (Quote::Unquoted, b'"') => state = Quote::Double,
            (Quote::Single, b'\'') => state = Quote::Unquoted,
            (Quote::Double, b'"') => state = Quote::Unquoted,
            _ => {}
        }
        i += 1;
    }
    refs
}

fn find(hay: &[u8], needle: &[u8]) -> Option<usize> {
    hay.windows(needle.len()).position(|w| w == needle)
}

/// The first var a command reads that is not in `vars` (Go `FirstMissingVar`).
pub fn first_missing_var(command: &str, vars: &VarMap) -> Option<String> {
    referenced_vars(command).into_iter().find_map(|r| {
        let present = if r.env {
            vars.keys().any(|k| var_env_name(k) == var_env_name(&r.key))
        } else {
            vars.contains_key(&r.key)
        };
        (!present).then_some(r.key)
    })
}

/// The first referenced var whose value cannot render, with the reason
/// (Go `FirstReferencedVarRenderError`). Vars absent from `vars` are skipped.
pub fn first_render_error(command: &str, vars: &VarMap) -> Option<(String, VarRenderError)> {
    for r in referenced_vars(command) {
        let key = if r.env {
            match vars
                .keys()
                .find(|k| var_env_name(k) == var_env_name(&r.key))
            {
                Some(k) => k.clone(),
                None => continue,
            }
        } else {
            r.key.clone()
        };
        let Some(node) = vars.get(&key) else { continue };
        if let Err(e) = render_var_value(node) {
            return Some((r.key, e));
        }
    }
    None
}

/// The text one var value renders to (Go `store.RenderVarValue`). Scalars and
/// sequences render as text, a null renders empty, and a mapping renders as
/// JSON with Go's string escaping.
pub fn render_var_value(value: &Value) -> Result<String, VarRenderError> {
    let mut r = Renderer::default();
    r.value(value, 0)?;
    Ok(r.out)
}

#[derive(Default)]
struct Renderer {
    out: String,
    written: usize,
}

impl Renderer {
    fn write(&mut self, s: &str) -> Result<(), VarRenderError> {
        if self.written + s.len() > MAX_VAR_RENDER_BYTES {
            return Err(VarRenderError::TooLarge);
        }
        self.written += s.len();
        self.out.push_str(s);
        Ok(())
    }

    fn value(&mut self, v: &Value, depth: usize) -> Result<(), VarRenderError> {
        if depth > MAX_VAR_RENDER_DEPTH {
            return Err(VarRenderError::TooDeep);
        }
        match v {
            Value::Object(_) => self.json(v, depth),
            Value::Array(items) => {
                for (i, item) in items.iter().enumerate() {
                    if i > 0 {
                        self.write(",")?;
                    }
                    self.value(item, depth + 1)?;
                }
                Ok(())
            }
            Value::Null => Ok(()),
            Value::String(s) => self.write(s),
            Value::Bool(b) => self.write(if *b { "true" } else { "false" }),
            Value::Number(n) => self.write(&n.to_string()),
        }
    }

    fn json(&mut self, v: &Value, depth: usize) -> Result<(), VarRenderError> {
        if depth > MAX_VAR_RENDER_DEPTH {
            return Err(VarRenderError::TooDeep);
        }
        match v {
            Value::Object(map) => {
                self.write("{")?;
                for (i, (k, val)) in map.iter().enumerate() {
                    if i > 0 {
                        self.write(",")?;
                    }
                    self.write(&go_json_string(k))?;
                    self.write(":")?;
                    self.json(val, depth + 1)?;
                }
                self.write("}")
            }
            Value::Array(items) => {
                self.write("[")?;
                for (i, item) in items.iter().enumerate() {
                    if i > 0 {
                        self.write(",")?;
                    }
                    self.json(item, depth + 1)?;
                }
                self.write("]")
            }
            Value::Null => self.write("null"),
            Value::String(s) => self.write(&go_json_string(s)),
            Value::Bool(b) => self.write(&go_json_string(if *b { "true" } else { "false" })),
            Value::Number(n) => self.write(&go_json_string(&n.to_string())),
        }
    }
}

/// A string as Go's `json.Marshal` writes it: HTML characters and the two
/// line separators are escaped, and `\b` and `\f` use their short form.
pub fn go_json_string(s: &str) -> String {
    let mut o = String::with_capacity(s.len() + 2);
    o.push('"');
    for c in s.chars() {
        match c {
            '"' => o.push_str("\\\""),
            '\\' => o.push_str("\\\\"),
            '\n' => o.push_str("\\n"),
            '\r' => o.push_str("\\r"),
            '\t' => o.push_str("\\t"),
            '\u{8}' => o.push_str("\\b"),
            '\u{c}' => o.push_str("\\f"),
            '<' => o.push_str("\\u003c"),
            '>' => o.push_str("\\u003e"),
            '&' => o.push_str("\\u0026"),
            '\u{2028}' => o.push_str("\\u2028"),
            '\u{2029}' => o.push_str("\\u2029"),
            c if (c as u32) < 0x20 => o.push_str(&format!("\\u{:04x}", c as u32)),
            c => o.push(c),
        }
    }
    o.push('"');
    o
}

/// `NAME=value` entries for every var that renders, sorted by env name then
/// key (Go `varEnvEntries`). A var that fails to render gets no entry.
pub fn env_entries(vars: &VarMap) -> Vec<String> {
    let mut pairs: Vec<(String, &String, String)> = vars
        .iter()
        .filter_map(|(key, node)| {
            let text = render_var_value(node).ok()?;
            Some((
                var_env_name(key),
                key,
                format!("{}={text}", var_env_name(key)),
            ))
        })
        .collect();
    pairs.sort_by(|a, b| (&a.0, a.1).cmp(&(&b.0, b.1)));
    pairs.into_iter().map(|p| p.2).collect()
}

/// Later scopes override earlier ones (Go `config.MergeVars`).
pub fn merge_vars(scopes: &[&VarMap]) -> VarMap {
    let mut out = VarMap::new();
    for scope in scopes {
        for (k, v) in scope.iter() {
            out.insert(k.clone(), v.clone());
        }
    }
    out
}
