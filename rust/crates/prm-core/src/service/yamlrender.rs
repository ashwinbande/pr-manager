//! Renders new YAML nodes in the style yaml.v3 (the Go app) writes them.

use super::yamledit::indent_of;
use serde_norway::Value;

/// A value to write. `Ts` is a plain (unquoted) timestamp; `Raw` is YAML text
/// copied verbatim from another file, already in block form at indent 0.
#[derive(Clone, Debug)]
pub enum Y {
    Str(String),
    Int(i64),
    Bool(bool),
    Ts(String),
    Seq(Vec<Y>),
    Map(Vec<(String, Y)>),
    Raw(String),
}

pub fn s(v: &str) -> Y {
    Y::Str(v.to_string())
}

pub fn y_of(v: &Value) -> Y {
    match v {
        Value::Null => Y::Raw("null".into()),
        Value::Bool(b) => Y::Bool(*b),
        Value::Number(n) => match n.as_i64() {
            Some(i) => Y::Int(i),
            None => Y::Raw(n.to_string()),
        },
        Value::String(s) => Y::Str(s.clone()),
        Value::Sequence(items) => Y::Seq(items.iter().map(y_of).collect()),
        Value::Mapping(m) => Y::Map(m.iter().map(|(k, v)| (key_text(k), y_of(v))).collect()),
        Value::Tagged(t) => y_of(&t.value),
    }
}

pub fn key_text(k: &Value) -> String {
    match k {
        Value::String(s) => s.clone(),
        Value::Bool(b) => b.to_string(),
        Value::Number(n) => n.to_string(),
        _ => String::new(),
    }
}

/// yaml.v3's choice of style for a string scalar.
pub(super) fn scalar(v: &str) -> String {
    let needs_escape = v
        .chars()
        .any(|c| (c.is_control() && c != '\n') || c > '\u{FFFF}' || c == '\u{FEFF}');
    if needs_escape {
        let mut out = String::from("\"");
        for c in v.chars() {
            match c {
                '"' => out.push_str("\\\""),
                '\\' => out.push_str("\\\\"),
                '\n' => out.push_str("\\n"),
                '\t' => out.push_str("\\t"),
                '\r' => out.push_str("\\r"),
                c if c > '\u{FFFF}' => out.push_str(&format!("\\U{:08X}", c as u32)),
                c if c.is_control() || c == '\u{FEFF}' => {
                    out.push_str(&format!("\\x{:02X}", c as u32))
                }
                c => out.push(c),
            }
        }
        out.push('"');
        return out;
    }
    let lower_special = matches!(
        v,
        "" | "~"
            | "null"
            | "Null"
            | "NULL"
            | "true"
            | "True"
            | "TRUE"
            | "false"
            | "False"
            | "FALSE"
    );
    if lower_special || looks_numeric(v) || looks_timestamp(v) {
        return format!("\"{v}\"");
    }
    let first = v.chars().next().unwrap_or(' ');
    let second_blank = matches!(v.chars().nth(1), None | Some(' '));
    let unsafe_plain = "#,[]{}&*!|>'\"%@`".contains(first)
        || ("-?:".contains(first) && second_blank)
        || v.starts_with(' ')
        || v.ends_with(' ')
        || v.ends_with(':')
        || v.contains(": ")
        || v.contains(" #")
        || v.starts_with("---")
        || v.starts_with("...");
    if unsafe_plain {
        format!("'{}'", v.replace('\'', "''"))
    } else {
        v.to_string()
    }
}

fn looks_numeric(v: &str) -> bool {
    let t = v.strip_prefix(['+', '-']).unwrap_or(v);
    let t = t.replace('_', "");
    if matches!(
        t.as_str(),
        ".inf" | ".Inf" | ".INF" | ".nan" | ".NaN" | ".NAN"
    ) {
        return true;
    }
    for (p, radix) in [("0x", 16), ("0o", 8), ("0b", 2)] {
        if let Some(r) = t.strip_prefix(p) {
            return !r.is_empty() && r.chars().all(|c| c.is_digit(radix));
        }
    }
    t.starts_with(|c: char| c.is_ascii_digit() || c == '.') && t.parse::<f64>().is_ok()
        || (t.contains(':')
            && t.split(':')
                .all(|p| !p.is_empty() && p.chars().all(|c| c.is_ascii_digit() || c == '.')))
}

fn looks_timestamp(v: &str) -> bool {
    let b = v.as_bytes();
    b.len() >= 8
        && b[..4].iter().all(u8::is_ascii_digit)
        && b[4] == b'-'
        && (chrono::DateTime::parse_from_rfc3339(v).is_ok()
            || chrono::NaiveDate::parse_from_str(v, "%Y-%m-%d").is_ok()
            || chrono::NaiveDateTime::parse_from_str(v, "%Y-%m-%d %H:%M:%S%.f").is_ok())
}

/// `key: value` (or `key:` + nested block) as lines at `indent`.
pub fn render_entry(key: &str, v: &Y, indent: usize) -> String {
    let pad = " ".repeat(indent);
    let k = scalar(key);
    match v {
        Y::Map(m) if m.is_empty() => format!("{pad}{k}: {{}}\n"),
        Y::Seq(q) if q.is_empty() => format!("{pad}{k}: []\n"),
        Y::Map(_) | Y::Seq(_) => format!("{pad}{k}:\n{}", render_block(v, indent + 2)),
        Y::Raw(raw) if raw.contains('\n') => {
            format!("{pad}{k}:\n{}", reindent(raw, indent as isize + 2))
        }
        _ => format!("{pad}{k}: {}", inline(v, indent)),
    }
}

fn inline(v: &Y, indent: usize) -> String {
    match v {
        Y::Str(t) if t.contains('\n') && literal_ok(t) => {
            let body = t.trim_end_matches('\n');
            let chomp = match t.len() - body.len() {
                0 => "-",
                1 => "",
                _ => "+",
            };
            let pad = " ".repeat(indent + 2);
            let mut out = format!("|{chomp}\n");
            for line in t.strip_suffix('\n').unwrap_or(t).split('\n') {
                if line.is_empty() {
                    out.push('\n');
                } else {
                    out.push_str(&format!("{pad}{line}\n"));
                }
            }
            out
        }
        Y::Str(t) if t.contains('\n') => {
            let esc = serde_json_string(t);
            format!("{esc}\n")
        }
        Y::Str(t) => format!("{}\n", scalar(t)),
        Y::Int(i) => format!("{i}\n"),
        Y::Bool(b) => format!("{b}\n"),
        Y::Ts(t) | Y::Raw(t) => format!("{}\n", t.trim_end_matches('\n')),
        Y::Map(_) => "{}\n".into(),
        Y::Seq(_) => "[]\n".into(),
    }
}

fn literal_ok(t: &str) -> bool {
    !t.starts_with([' ', '\n'])
        && !t
            .chars()
            .any(|c| (c.is_control() && c != '\n') || c > '\u{FFFF}')
        && t.split('\n').all(|l| !l.ends_with(' '))
}

fn serde_json_string(t: &str) -> String {
    let mut out = String::from("\"");
    for c in t.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\t' => out.push_str("\\t"),
            '\r' => out.push_str("\\r"),
            c if c > '\u{FFFF}' => out.push_str(&format!("\\U{:08X}", c as u32)),
            c if c.is_control() => out.push_str(&format!("\\x{:02X}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

/// A map or sequence as block lines at `indent`.
pub fn render_block(v: &Y, indent: usize) -> String {
    match v {
        Y::Map(m) => m.iter().map(|(k, v)| render_entry(k, v, indent)).collect(),
        Y::Seq(q) => q.iter().map(|i| render_item(i, indent)).collect(),
        Y::Raw(raw) => reindent(raw, indent as isize),
        other => format!("{}{}", " ".repeat(indent), inline(other, indent)),
    }
}

pub fn render_item(v: &Y, indent: usize) -> String {
    let pad = " ".repeat(indent);
    match v {
        Y::Map(m) if !m.is_empty() => {
            let block = render_block(v, indent + 2);
            format!("{pad}- {}", &block[indent + 2..])
        }
        Y::Seq(q) if !q.is_empty() => {
            let block = render_block(v, indent + 2);
            format!("{pad}- {}", &block[indent + 2..])
        }
        other => format!("{pad}- {}", inline(other, indent)),
    }
}

pub(super) fn reindent(text: &str, by: isize) -> String {
    let mut out = String::new();
    for line in text.split_inclusive('\n') {
        let body = line.trim_end_matches(['\n', '\r']);
        if !body.is_empty() {
            if by >= 0 {
                out.push_str(&" ".repeat(by as usize));
                out.push_str(body);
            } else {
                let cut = indent_of(body).min((-by) as usize);
                out.push_str(&body[cut..]);
            }
        }
        out.push('\n');
    }
    out
}
