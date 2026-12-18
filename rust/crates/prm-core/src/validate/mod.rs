//! `config validate` and the daemon's startup check (Go `internal/config/validate*.go`,
//! `internal/daemon.ValidateConfig`). Reads only; it never changes a file.
//!
//! Two bars: config.yaml findings are `errors` / `warnings`. tracking.yaml findings
//! are `tracking_issues` / `tracking_warnings` and never refuse the daemon (SPEC-HOOKS-V2 D24).

mod actions;
mod defaults;
mod keys;
mod names;
mod schema;
mod sections;
mod tracking;
pub mod tree;
mod vars;

use serde::Serialize;
use std::path::Path;
use tree::{Kind, Node};

pub use schema::UnknownKey;

/// One finding: a dotted path, a 1-based source line (0 when unknown) and a message.
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct Issue {
    pub path: String,
    #[serde(skip_serializing_if = "is_zero")]
    pub line: usize,
    pub message: String,
}

fn is_zero(n: &usize) -> bool {
    *n == 0
}

impl Issue {
    pub fn new(path: &str, line: usize, message: String) -> Issue {
        Issue {
            path: path.into(),
            line,
            message,
        }
    }

    /// Go `Issue.String`: `path:line: message` with the location parts that are set.
    pub fn render(&self) -> String {
        let loc = if self.line > 0 {
            format!("{}:{}", self.path, self.line)
        } else {
            self.path.clone()
        };
        if loc.is_empty() {
            return self.message.clone();
        }
        format!("{loc}: {}", self.message)
    }
}

/// Go `cli.formatFileIssue`: the file name first, then the issue location.
pub fn format_file_issue(file: &str, issue: &Issue) -> String {
    format_at(file, &issue.path, &issue.message, issue.line)
}

/// Go `cli.formatFileIssue` with the parts given separately.
pub fn format_at(file: &str, path: &str, message: &str, line: usize) -> String {
    if line > 0 {
        return format!("{file}:{line}: {path}: {message}");
    }
    if !path.is_empty() {
        return format!("{file}: {path}: {message}");
    }
    format!("{file}: {message}")
}

/// The outcome of one validation run (Go `config.Result`).
#[derive(Default, Debug)]
pub struct Report {
    pub path: String,
    pub unknown_keys: Vec<UnknownKey>,
    pub unknown_tracking_keys: Vec<UnknownKey>,
    pub warnings: Vec<Issue>,
    pub errors: Vec<Issue>,
    pub tracking_issues: Vec<Issue>,
    pub tracking_warnings: Vec<Issue>,
}

impl Report {
    pub fn has_errors(&self) -> bool {
        !self.errors.is_empty()
    }
}

/// One document to check: its file path and text.
#[derive(Clone, Copy)]
pub struct Doc<'a> {
    pub path: &'a str,
    pub text: &'a str,
}

/// Go `config.Validate`: config.yaml only, with no tracking knowledge.
/// `Err` only when the YAML does not parse.
pub fn validate(config: Doc<'_>, strict: bool) -> Result<Report, String> {
    let root = parse_config(config)?;
    let mut report = new_report(config.path);
    sections::check_config(&mut report, &root, config.path, strict, None);
    Ok(report)
}

/// Go `config.ValidateAll`: config.yaml plus tracking.yaml when present.
/// Global hook vars may come from any tracking entry, so the tracking
/// var keys are always known here. A tracking.yaml that does not parse
/// becomes one tracking issue, not an error.
pub fn validate_all(
    config: Doc<'_>,
    tracking: Option<Doc<'_>>,
    strict: bool,
) -> Result<Report, String> {
    let root = parse_config(config)?;
    let mut report = new_report(config.path);
    let parsed = tracking.map(|doc| (doc.path, tree::parse(doc.text)));
    let keys = match &parsed {
        Some((_, Ok(t))) => vars::tracking_var_keys(t),
        _ => Default::default(),
    };
    sections::check_config(&mut report, &root, config.path, strict, Some(&keys));
    match parsed {
        None => {}
        Some((path, Err(e))) => {
            report
                .tracking_issues
                .push(Issue::new(path, 0, format!("{path}: {e}")))
        }
        Some((path, Ok(tree_root))) => tracking::check_file(&mut report, &root, &tree_root, path),
    }
    Ok(report)
}

fn new_report(path: &str) -> Report {
    Report {
        path: path.into(),
        ..Report::default()
    }
}

/// Parses config.yaml. A YAML syntax error is an `Err` with the file path.
fn parse_config(config: Doc<'_>) -> Result<Node, String> {
    tree::parse(config.text).map_err(|e| format!("{}: {e}", config.path))
}

/// Go `store.DocumentRootMapping` error for a non-mapping root.
pub(crate) fn root_mapping_error(path: &str, root: &Node) -> Option<String> {
    (!root.is_map()).then(|| {
        format!(
            "{path}: line {}: expected a mapping at the document root, got {}",
            root.line,
            describe_kind(root)
        )
    })
}

fn describe_kind(node: &Node) -> &'static str {
    match node.kind {
        Kind::Seq(_) => "sequence",
        Kind::Map(_) => "mapping",
        Kind::Alias(_) => "alias",
        Kind::Scalar { .. } => "scalar",
    }
}

/// Go `daemon.ValidateConfig`: the startup refusal. Errors are the
/// config-only findings (`Validate(f, false)`), joined with "; ".
pub fn daemon_check(dir: &Path) -> Result<(), String> {
    let path = dir.join("config.yaml");
    let path_text = path.display().to_string();
    let text = match std::fs::read_to_string(&path) {
        Ok(t) => t,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return Err(format!(
                "invalid config: config.yaml not found at {path_text} (run 'pr-manager config init')"
            ));
        }
        Err(e) => return Err(format!("invalid config: read {path_text}: {e}")),
    };
    let report = validate(
        Doc {
            path: &path_text,
            text: &text,
        },
        false,
    )
    .map_err(|e| format!("invalid config: {e}"))?;
    if report.has_errors() {
        let msgs: Vec<String> = report
            .errors
            .iter()
            .map(|e| format_file_issue(&path_text, e))
            .collect();
        return Err(format!("invalid config: {}", msgs.join("; ")));
    }
    Ok(())
}
