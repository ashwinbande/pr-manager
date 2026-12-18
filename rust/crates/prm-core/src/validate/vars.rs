//! Var checks shared by every bar (Go `config/vars_validate.go`, `command_vars.go`,
//! and `store/varrender.go` for the value size caps).

use super::Issue;
use super::tree::{Kind, Node};
use crate::hooks::vars::go_json_string;
use crate::service::{is_valid_var_key, var_env_name};
use std::collections::{BTreeMap, HashMap, HashSet};

/// One rendered var value may not exceed this (SPEC-HOOKS-V2 section 2.2).
pub const MAX_VAR_RENDER_BYTES: usize = 128 << 10;
/// All rendered var values in one effective set may not exceed this.
pub const MAX_TOTAL_VAR_RENDER_BYTES: usize = 256 << 10;
const MAX_RENDER_DEPTH: usize = 100;

/// Key substrings that draw a secret-looking warning (SPEC-HOOKS-V2 D10).
const SECRET_LIKE: [&str; 11] = [
    "token",
    "password",
    "secret",
    "api_key",
    "apikey",
    "auth",
    "session",
    "webhook",
    "bearer",
    "credential",
    "private",
];

/// One `key: value` pair of a vars block.
#[derive(Clone)]
pub struct VarEntry {
    pub key: String,
    pub node: Node,
    pub path: String,
    pub line: usize,
}

/// The pairs of a vars mapping in file order. Duplicate and non-scalar keys
/// go to `dup` and are skipped; the first occurrence of a key wins.
pub fn entries(node: &Node, path: &str, mut dup: Option<&mut Vec<Issue>>) -> Vec<VarEntry> {
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for (key_node, value) in node.entries() {
        if !key_node.is_scalar() {
            if let Some(d) = dup.as_deref_mut() {
                d.push(Issue::new(
                    path,
                    key_node.line,
                    "vars block has a non-scalar key".into(),
                ));
            }
            continue;
        }
        let key = key_node.value().to_string();
        if !seen.insert(key.clone()) {
            if let Some(d) = dup.as_deref_mut() {
                d.push(Issue::new(
                    &format!("{path}.{key}"),
                    key_node.line,
                    format!("duplicate var key {} in vars block", go_quote(&key)),
                ));
            }
            continue;
        }
        out.push(VarEntry {
            path: format!("{path}.{key}"),
            line: key_node.line,
            key,
            node: value.clone(),
        });
    }
    out
}

/// Key charset is an error; secret-looking keys warn.
pub fn check_basics(list: &[VarEntry], errs: &mut Vec<Issue>, warns: &mut Vec<Issue>) {
    for e in list {
        if !is_valid_var_key(&e.key) {
            errs.push(Issue::new(
                &e.path,
                e.line,
                format!("invalid var key {} (want [A-Za-z0-9_-]+)", go_quote(&e.key)),
            ));
        }
        let lower = e.key.to_lowercase();
        if SECRET_LIKE.iter().any(|s| lower.contains(s)) {
            warns.push(Issue::new(
                &e.path,
                e.line,
                format!("var key {} looks secret-like: vars are not secrets and are recorded in plain text (SPEC-HOOKS-V2 D10)", go_quote(&e.key)),
            ));
        }
    }
}

/// Rendered size per key. A value that cannot render within the cap is an error.
pub fn check_sizes(list: &[VarEntry], errs: &mut Vec<Issue>) -> HashMap<String, usize> {
    let mut sizes = HashMap::new();
    for e in list {
        match render(&e.node) {
            Ok(text) => {
                sizes.insert(e.key.clone(), text.len());
            }
            Err(reason) => errs.push(Issue::new(
                &e.path,
                e.line,
                format!(
                    "var {} cannot be rendered within the size cap: {reason}",
                    go_quote(&e.key)
                ),
            )),
        }
    }
    sizes
}

/// Env-name collisions (every key of a group is reported) and the total cap.
pub fn check_collisions_and_total(
    list: &[VarEntry],
    sizes: &HashMap<String, usize>,
    base_path: &str,
    errs: &mut Vec<Issue>,
) {
    let mut by_env: BTreeMap<String, Vec<&VarEntry>> = BTreeMap::new();
    for e in list {
        by_env.entry(var_env_name(&e.key)).or_default().push(e);
    }
    for (env, group) in &by_env {
        if group.len() < 2 {
            continue;
        }
        let mut keys: Vec<&str> = group.iter().map(|e| e.key.as_str()).collect();
        keys.sort_unstable();
        for e in group {
            errs.push(Issue::new(
                &e.path,
                e.line,
                format!(
                    "var key {} collides with {}: all normalise to env name {env} (env names must be unique in an effective var set)",
                    go_quote(&e.key),
                    keys.join(", ")
                ),
            ));
        }
    }
    let total: usize = sizes.values().sum();
    if total > MAX_TOTAL_VAR_RENDER_BYTES {
        errs.push(Issue::new(
            base_path,
            0,
            format!(
                "total rendered var values {total} bytes exceed the 256 KiB cap ({MAX_TOTAL_VAR_RENDER_BYTES} bytes)"
            ),
        ));
    }
}

/// Literal keys from a vars block at `path`, skipping any that are not maps.
pub fn literal_keys(node: Option<&Node>, path: &str) -> Vec<VarEntry> {
    match node {
        Some(n) if n.is_map() => entries(n, path, None),
        _ => Vec::new(),
    }
}

/// Nearer scopes win per literal key; the result is sorted by key.
pub fn merge(scopes: &[&[VarEntry]]) -> Vec<VarEntry> {
    let mut by_key: BTreeMap<String, VarEntry> = BTreeMap::new();
    for scope in scopes {
        for e in scope.iter() {
            by_key.insert(e.key.clone(), e.clone());
        }
    }
    by_key.into_values().collect()
}

/// Every literal var key defined at any `vars:` block in the tracking tree.
pub fn tracking_var_keys(root: &Node) -> HashSet<String> {
    let mut out = HashSet::new();
    collect_keys(root, &mut out);
    out
}

fn collect_keys(node: &Node, out: &mut HashSet<String>) {
    match &node.kind {
        Kind::Map(pairs) => {
            for (k, v) in pairs {
                if k.value() == "vars" && v.is_map() {
                    for (vk, _) in v.entries() {
                        if vk.is_scalar() {
                            out.insert(vk.value().to_string());
                        }
                    }
                }
                collect_keys(v, out);
            }
        }
        Kind::Seq(items) => items.iter().for_each(|i| collect_keys(i, out)),
        Kind::Alias(Some(target)) => collect_keys(target, out),
        Kind::Alias(None) | Kind::Scalar { .. } => {}
    }
}

/// Literal keys of the global vars plus, in tracking-aware mode, every tracking key.
pub fn global_effective_keys(root: &Node, tracking: Option<&HashSet<String>>) -> HashSet<String> {
    let mut keys: HashSet<String> = literal_keys(root.field("vars"), "vars")
        .into_iter()
        .map(|e| e.key)
        .collect();
    if let Some(t) = tracking {
        keys.extend(t.iter().cloned());
    }
    keys
}

/// One `{{vars.x}}` or `$PR_MANAGER_VAR_X` reference in a command that no defined key covers.
/// Each (kind, key) pair is reported once, in command order.
pub fn unknown_refs(command: &str, keys: &HashSet<String>) -> Vec<crate::hooks::vars::VarRef> {
    let env_names: HashSet<String> = keys.iter().map(|k| var_env_name(k)).collect();
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    for r in crate::hooks::vars::referenced_vars(command) {
        let missing = if r.env {
            !env_names.contains(&var_env_name(&r.key))
        } else {
            !keys.contains(&r.key)
        };
        if missing && seen.insert((r.env, r.key.clone())) {
            out.push(r);
        }
    }
    out
}

/// Keys of the `{{vars.x}}` placeholders in notify text (Go `PlainReferencedVars`).
pub fn plain_refs(text: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut rest = text;
    while let Some(open) = rest.find("{{") {
        let after = &rest[open + 2..];
        let Some(close) = after.find("}}") else { break };
        let inner = after[..close].trim();
        if let Some(key) = inner.strip_prefix("vars.").filter(|k| is_valid_var_key(k)) {
            out.push(key.to_string());
        }
        rest = &after[close + 2..];
    }
    out
}

/// Go `store.RenderVarValue`: the verbatim text of a value node. Sequences join
/// with commas, maps render as compact JSON in file order, null is empty.
pub fn render(node: &Node) -> Result<String, &'static str> {
    let mut out = String::new();
    render_into(node, &mut out, 0)?;
    Ok(out)
}

fn push(out: &mut String, text: &str) -> Result<(), &'static str> {
    if out.len() + text.len() > MAX_VAR_RENDER_BYTES {
        return Err("var value exceeds max rendered size 128 KiB");
    }
    out.push_str(text);
    Ok(())
}

fn render_into(node: &Node, out: &mut String, depth: usize) -> Result<(), &'static str> {
    if depth > MAX_RENDER_DEPTH {
        return Err("var value exceeds max depth 100");
    }
    match &node.kind {
        Kind::Alias(Some(target)) => render_into(target, out, depth + 1),
        Kind::Seq(items) => {
            for (i, item) in items.iter().enumerate() {
                if i > 0 {
                    push(out, ",")?;
                }
                render_into(item, out, depth + 1)?;
            }
            Ok(())
        }
        Kind::Map(_) => render_json(node, out, depth),
        Kind::Scalar { .. } | Kind::Alias(None) if node.is_null() => Ok(()),
        Kind::Scalar { .. } | Kind::Alias(None) => push(out, node.value()),
    }
}

fn render_json(node: &Node, out: &mut String, depth: usize) -> Result<(), &'static str> {
    if depth > MAX_RENDER_DEPTH {
        return Err("var value exceeds max depth 100");
    }
    match &node.kind {
        Kind::Map(pairs) => {
            push(out, "{")?;
            for (i, (k, v)) in pairs.iter().enumerate() {
                if i > 0 {
                    push(out, ",")?;
                }
                let key_text = if k.is_scalar() || matches!(k.kind, Kind::Alias(None)) {
                    k.value().to_string()
                } else {
                    render(k)?
                };
                push(out, &go_json_string(&key_text))?;
                push(out, ":")?;
                render_json(v, out, depth + 1)?;
            }
            push(out, "}")
        }
        Kind::Seq(items) => {
            push(out, "[")?;
            for (i, item) in items.iter().enumerate() {
                if i > 0 {
                    push(out, ",")?;
                }
                render_json(item, out, depth + 1)?;
            }
            push(out, "]")
        }
        Kind::Alias(Some(target)) => render_json(target, out, depth + 1),
        Kind::Scalar { .. } | Kind::Alias(None) if node.is_null() => push(out, "null"),
        Kind::Scalar { .. } | Kind::Alias(None) => {
            if node.value().len() > MAX_VAR_RENDER_BYTES {
                return Err("var value exceeds max rendered size 128 KiB");
            }
            push(out, &go_json_string(node.value()))
        }
    }
}

/// Go `strconv.Quote`-style quoting, as the `%q` verb prints it.
pub fn go_quote(s: &str) -> String {
    crate::hooks::render::go_quote(s)
}
