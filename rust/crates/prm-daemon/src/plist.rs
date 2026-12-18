//! The launchd property list: generation and the reader `status` uses (Go
//! `daemon/plist.go`: `GeneratePlist`, `ProgramArguments`, `BuildPATH`,
//! `IsDefaultConfigDir`, `ParsePlist`). Generation is byte-for-byte Go's output
//! for the same inputs (tests compare against a Go helper).

use std::collections::BTreeMap;
use std::path::{Component, Path, PathBuf};

/// The launchd label (Go `daemon.Label`).
pub const LABEL: &str = "com.pr-manager.daemon";
/// The plist file name (Go `PlistFileName`).
pub const PLIST_FILE: &str = "com.pr-manager.daemon.plist";
/// PATH entries appended at install when no override applies (Go `FallbackPATHEntries`).
pub const FALLBACK_PATH: [&str; 2] = ["/opt/homebrew/bin", "/usr/local/bin"];

/// `<home>/Library/LaunchAgents/com.pr-manager.daemon.plist`.
pub fn plist_path_for_home(home: &Path) -> PathBuf {
    home.join("Library").join("LaunchAgents").join(PLIST_FILE)
}

/// The plist's `EnvironmentVariables` PATH. An override is used verbatim. Otherwise the captured
/// PATH is followed by the fallbacks, with empty and repeated entries dropped.
pub fn build_path(captured: &str, override_path: &str) -> String {
    if !override_path.is_empty() {
        return override_path.to_string();
    }
    let mut seen = std::collections::BTreeSet::new();
    let mut out: Vec<&str> = Vec::new();
    for entry in captured.split(':').chain(FALLBACK_PATH) {
        if !entry.is_empty() && seen.insert(entry) {
            out.push(entry);
        }
    }
    out.join(":")
}

/// Go `filepath.Clean` equality: `a/b/` and `a/./b` compare equal.
fn same_path(a: &Path, b: &Path) -> bool {
    let norm = |p: &Path| {
        p.components()
            .filter(|c| !matches!(c, Component::CurDir))
            .map(|c| c.as_os_str().to_owned())
            .collect::<Vec<_>>()
    };
    norm(a) == norm(b)
}

/// True when `config_dir` is the default `~/.config/pr-manager` under `home`.
pub fn is_default_config_dir(config_dir: &Path, home: &Path) -> bool {
    same_path(config_dir, &home.join(".config").join("pr-manager"))
}

/// `ProgramArguments`: the binary, `daemon run`, and `--config-dir` when it is not the default.
pub fn program_arguments(binary: &str, config_dir: &str, include_config_dir: bool) -> Vec<String> {
    let mut args = vec![binary.to_string(), "daemon".into(), "run".into()];
    if include_config_dir {
        args.extend(["--config-dir".to_string(), config_dir.to_string()]);
    }
    args
}

/// Inputs to `generate`. `environment` is the full `EnvironmentVariables` map (PATH resolved).
#[derive(Debug, Clone, Default)]
pub struct PlistParams {
    pub binary: String,
    pub config_dir: String,
    pub include_config_dir: bool,
    pub environment: BTreeMap<String, String>,
}

/// Go `xml.EscapeText`: the five markup characters, plus tab, newline and carriage return as numeric references.
pub fn xml_escape(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for c in text.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&#34;"),
            '\'' => out.push_str("&#39;"),
            '\t' => out.push_str("&#x9;"),
            '\n' => out.push_str("&#xA;"),
            '\r' => out.push_str("&#xD;"),
            c => out.push(c),
        }
    }
    out
}

/// Renders the plist (Go `GeneratePlist`): Label, ProgramArguments, RunAtLoad,
/// KeepAlive, logs to `<config-dir>/daemon.log`, then the environment with sorted keys.
pub fn generate(p: &PlistParams) -> Result<String, String> {
    if p.binary.trim().is_empty() {
        return Err("daemon: plist binary path is empty".into());
    }
    if p.config_dir.trim().is_empty() {
        return Err("daemon: plist config dir is empty".into());
    }
    let log_path = Path::new(&p.config_dir)
        .join("daemon.log")
        .display()
        .to_string();
    let args = program_arguments(&p.binary, &p.config_dir, p.include_config_dir);
    let mut b = String::new();
    b.push_str("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n");
    b.push_str("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n");
    b.push_str("<plist version=\"1.0\">\n<dict>\n");
    let key_string = |b: &mut String, key: &str, value: &str| {
        b.push_str(&format!(
            "<key>{}</key>\n<string>{}</string>\n",
            xml_escape(key),
            xml_escape(value)
        ));
    };
    key_string(&mut b, "Label", LABEL);
    b.push_str("<key>ProgramArguments</key>\n<array>\n");
    for arg in &args {
        b.push_str(&format!("<string>{}</string>\n", xml_escape(arg)));
    }
    b.push_str("</array>\n");
    b.push_str("<key>RunAtLoad</key>\n<true/>\n<key>KeepAlive</key>\n<true/>\n");
    key_string(&mut b, "StandardOutPath", &log_path);
    key_string(&mut b, "StandardErrorPath", &log_path);
    if !p.environment.is_empty() {
        b.push_str("<key>EnvironmentVariables</key>\n<dict>\n");
        for (k, v) in &p.environment {
            key_string(&mut b, k, v);
        }
        b.push_str("</dict>\n");
    }
    b.push_str("</dict>\n</plist>\n");
    Ok(b)
}

/// The parts of an installed plist that `status` reads.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PlistInfo {
    pub program_arguments: Vec<String>,
    pub environment: BTreeMap<String, String>,
}

/// Reads the plist text this module writes (and the same subset Go reads). Unknown keys are skipped.
pub fn parse(text: &str) -> Result<PlistInfo, String> {
    let tokens = tokenize(text)?;
    let mut at = 0;
    let root = value(&tokens, &mut at)?;
    let Value::Dict(dict) = root else {
        return Err("plist root is not a dict".into());
    };
    let mut info = PlistInfo::default();
    for (key, v) in dict {
        match (key.as_str(), v) {
            ("ProgramArguments", Value::Array(items)) => {
                info.program_arguments = items
                    .into_iter()
                    .filter_map(|i| match i {
                        Value::Str(s) => Some(s),
                        _ => None,
                    })
                    .collect();
            }
            ("EnvironmentVariables", Value::Dict(env)) => {
                for (k, ev) in env {
                    if let Value::Str(s) = ev {
                        info.environment.insert(k, s);
                    }
                }
            }
            _ => {}
        }
    }
    Ok(info)
}

#[derive(Debug, Clone, PartialEq)]
enum Token {
    Open(String),
    Close(String),
    Text(String),
}

#[derive(Debug, Clone, PartialEq)]
enum Value {
    Str(String),
    Array(Vec<Value>),
    Dict(Vec<(String, Value)>),
    Other,
}

fn unescape(s: &str) -> String {
    s.replace("&lt;", "<")
        .replace("&gt;", ">")
        .replace("&quot;", "\"")
        .replace("&#34;", "\"")
        .replace("&#39;", "'")
        .replace("&apos;", "'")
        .replace("&#x9;", "\t")
        .replace("&#xA;", "\n")
        .replace("&#xD;", "\r")
        .replace("&amp;", "&")
}

/// Splits the document into open, close and text tokens. The XML declaration and DOCTYPE are dropped.
fn tokenize(text: &str) -> Result<Vec<Token>, String> {
    let mut out = Vec::new();
    let mut rest = text;
    while !rest.is_empty() {
        if let Some(stripped) = rest.strip_prefix('<') {
            let end = stripped.find('>').ok_or("plist: unclosed tag")?;
            let tag = &stripped[..end];
            rest = &stripped[end + 1..];
            // The XML declaration, DOCTYPE and the outer <plist> wrapper carry no data here.
            if tag.starts_with('?')
                || tag.starts_with('!')
                || tag.starts_with("plist")
                || tag.starts_with("/plist")
            {
                continue;
            }
            if let Some(name) = tag.strip_prefix('/') {
                out.push(Token::Close(name.trim().to_string()));
            } else if let Some(name) = tag.strip_suffix('/') {
                out.push(Token::Open(name.trim().to_string()));
                out.push(Token::Close(name.trim().to_string()));
            } else {
                out.push(Token::Open(tag.trim().to_string()));
            }
        } else {
            let end = rest.find('<').unwrap_or(rest.len());
            let raw = &rest[..end];
            if !raw.trim().is_empty() {
                out.push(Token::Text(unescape(raw)));
            }
            rest = &rest[end..];
        }
    }
    Ok(out)
}

fn expect_close(tokens: &[Token], at: &mut usize, name: &str) -> Result<(), String> {
    match tokens.get(*at) {
        Some(Token::Close(n)) if n == name => {
            *at += 1;
            Ok(())
        }
        other => Err(format!("plist: want </{name}>, got {other:?}")),
    }
}

/// The text inside `<string>`, `<key>` and so on. An empty element has no text.
fn text_of(tokens: &[Token], at: &mut usize, name: &str) -> Result<String, String> {
    let mut text = String::new();
    if let Some(Token::Text(t)) = tokens.get(*at) {
        text = t.clone();
        *at += 1;
    }
    expect_close(tokens, at, name)?;
    Ok(text)
}

fn value(tokens: &[Token], at: &mut usize) -> Result<Value, String> {
    let Some(Token::Open(name)) = tokens.get(*at).cloned() else {
        return Err(format!(
            "plist: expected a value, got {:?}",
            tokens.get(*at)
        ));
    };
    *at += 1;
    match name.as_str() {
        "string" => Ok(Value::Str(text_of(tokens, at, "string")?)),
        "true" | "false" | "integer" | "real" | "date" | "data" => {
            if name != "true" && name != "false" {
                text_of(tokens, at, &name)?;
            } else {
                expect_close(tokens, at, &name)?;
            }
            Ok(Value::Other)
        }
        "array" => {
            let mut items = Vec::new();
            while !matches!(tokens.get(*at), Some(Token::Close(n)) if n == "array") {
                items.push(value(tokens, at)?);
            }
            expect_close(tokens, at, "array")?;
            Ok(Value::Array(items))
        }
        "dict" => {
            let mut pairs = Vec::new();
            while !matches!(tokens.get(*at), Some(Token::Close(n)) if n == "dict") {
                let Some(Token::Open(k)) = tokens.get(*at).cloned() else {
                    return Err("plist: dict key expected".into());
                };
                if k != "key" {
                    return Err(format!("plist: dict key expected, got <{k}>"));
                }
                *at += 1;
                let key = text_of(tokens, at, "key")?;
                pairs.push((key, value(tokens, at)?));
            }
            expect_close(tokens, at, "dict")?;
            Ok(Value::Dict(pairs))
        }
        other => Err(format!("plist: unsupported element <{other}>")),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn path_keeps_the_override_and_dedupes_the_rest() {
        assert_eq!(build_path("/a:/b", "/only"), "/only");
        assert_eq!(
            build_path("/a::/b:/a", ""),
            "/a:/b:/opt/homebrew/bin:/usr/local/bin"
        );
        assert_eq!(build_path("", ""), "/opt/homebrew/bin:/usr/local/bin");
    }

    #[test]
    fn default_dir_is_recognised_with_clean_paths() {
        let home = Path::new("/fixture-home");
        assert!(is_default_config_dir(
            Path::new("/fixture-home/.config/pr-manager/"),
            home
        ));
        assert!(!is_default_config_dir(Path::new("/fixture-home/cfg"), home));
    }

    #[test]
    fn escaping_matches_go_for_markup_and_whitespace() {
        assert_eq!(
            xml_escape("a&b<c>\"'\t\n\r"),
            "a&amp;b&lt;c&gt;&#34;&#39;&#x9;&#xA;&#xD;"
        );
    }

    #[test]
    fn a_generated_plist_parses_back() {
        let mut env = BTreeMap::new();
        env.insert("PATH".to_string(), "/x:/y".to_string());
        env.insert("LANG".to_string(), "en_US.UTF-8".to_string());
        let text = generate(&PlistParams {
            binary: "/opt/a&b/prm-daemon".into(),
            config_dir: "/tmp/cfg dir".into(),
            include_config_dir: true,
            environment: env.clone(),
        })
        .expect("generate");
        let info = parse(&text).expect("parse");
        assert_eq!(
            info.program_arguments,
            [
                "/opt/a&b/prm-daemon",
                "daemon",
                "run",
                "--config-dir",
                "/tmp/cfg dir"
            ]
        );
        assert_eq!(info.environment, env);
    }
}
