//! Where each node of a YAML document starts, from saphyr-parser's events.

use super::yamlrender::{render_entry, y_of};
use saphyr_parser::{Event, Parser, ScalarStyle};
use serde_norway::Value;

type EditResult = Result<(), String>;

#[derive(Debug)]
pub(super) enum Node {
    Leaf {
        line: usize,
        col: usize,
        /// Source text of a plain scalar; `None` for quoted, block and alias.
        plain: Option<String>,
        alias: bool,
    },
    Map {
        flow: bool,
        line: usize,
        col: usize,
        entries: Vec<Entry>,
    },
    Seq {
        flow: bool,
        line: usize,
        col: usize,
        items: Vec<Node>,
    },
}

#[derive(Debug)]
pub(super) struct Entry {
    pub key: String,
    pub key_node: Node,
    pub line: usize,
    pub col: usize,
    pub value: Node,
}

impl Node {
    pub(super) fn start(&self) -> (usize, usize) {
        match self {
            Node::Leaf { line, col, .. }
            | Node::Map { line, col, .. }
            | Node::Seq { line, col, .. } => (*line, *col),
        }
    }

    /// `check_rerender` for a node about to be refilled; a null has nothing to lose.
    pub(super) fn check_container(&self) -> EditResult {
        match self {
            Node::Leaf { alias: false, .. } => Ok(()),
            other => other.check_rerender(),
        }
    }

    /// Fails when writing this node back from its decoded value would change
    /// it: an alias would be expanded, or `1.10` would be saved as `1.1`.
    pub(super) fn check_rerender(&self) -> EditResult {
        match self {
            Node::Leaf {
                line, alias: true, ..
            } => Err(alias_error(*line)),
            Node::Leaf {
                line,
                plain: Some(raw),
                ..
            } => {
                let same = serde_norway::from_str::<Value>(raw).is_ok_and(|v| {
                    render_entry("k", &y_of(&v), 0).trim_end() == format!("k: {raw}")
                });
                if same {
                    return Ok(());
                }
                Err(format!(
                    "line {}: refusing this edit: it rewrites a flow collection and `{raw}` would not be saved as written; put quotes around it or edit the file by hand",
                    line + 1
                ))
            }
            Node::Leaf { .. } => Ok(()),
            Node::Map { entries, .. } => entries.iter().try_for_each(|e| {
                e.key_node.check_rerender()?;
                e.value.check_rerender()
            }),
            Node::Seq { items, .. } => items.iter().try_for_each(Node::check_rerender),
        }
    }
}

pub(super) fn alias_error(line: usize) -> String {
    format!(
        "line {}: refusing this edit: the value is a YAML alias (*name); edit the file by hand",
        line + 1
    )
}

/// The comment of each line of `text`, from its `#`. saphyr says which
/// characters belong to scalars; a `#` after whitespace anywhere else starts a
/// comment. The editor and its lost-comment guard both read this.
pub(super) fn comments_of(text: &str) -> Result<Vec<Option<String>>, String> {
    let chars: Vec<char> = text.chars().collect();
    let mut scalar = vec![false; chars.len()];
    for ev in Parser::new_from_str(text) {
        let (ev, span) = ev.map_err(|e| e.to_string())?;
        let Event::Scalar(value, style, ..) = ev else {
            continue;
        };
        // An empty block scalar has nothing to mask, and its span covers a header comment.
        if matches!(style, ScalarStyle::Literal | ScalarStyle::Folded) && value.trim().is_empty() {
            continue;
        }
        let start = span.start.index();
        let mut end = span.end.index().min(chars.len());
        // A quoted span runs on into a trailing comment: end it at the closing quote.
        if let ScalarStyle::SingleQuoted | ScalarStyle::DoubleQuoted = style {
            let quote = if style == ScalarStyle::SingleQuoted {
                '\''
            } else {
                '"'
            };
            let span_end = end;
            let open = (start..span_end).find(|i| chars[*i] == quote);
            end = open.map_or(span_end, |i| i + 1);
            while end < span_end {
                match chars[end] {
                    '\\' if quote == '"' => end += 2,
                    '\'' if quote == '\'' && chars.get(end + 1) == Some(&'\'') => end += 2,
                    c if c == quote => break,
                    _ => end += 1,
                }
            }
            // Masking past an unfound quote would hide real comments from the guard.
            if open.is_none() || end >= span_end {
                return Err("cannot tell where a quoted value ends; edit the file by hand".into());
            }
            end += 1;
        }
        scalar[start.min(end)..end].fill(true);
    }
    let mut out = Vec::new();
    let mut from = 0;
    for line in text.split_inclusive('\n') {
        let mut comment = None;
        let mut prev = ' ';
        for (n, (byte, c)) in line.char_indices().enumerate() {
            if c == '#' && prev.is_whitespace() && !scalar[from + n] {
                comment = Some(line[byte..].trim_end().to_string());
                break;
            }
            prev = c;
        }
        out.push(comment);
        from += line.chars().count();
    }
    Ok(out)
}

pub(super) fn parse_tree(text: &str) -> Result<Option<Node>, String> {
    let mut events = Vec::new();
    for ev in Parser::new_from_str(text) {
        events.push(ev.map_err(|e| e.to_string())?);
    }
    let docs = events
        .iter()
        .filter(|(e, _)| matches!(e, Event::DocumentStart(_)))
        .count();
    if docs > 1 {
        return Err("multiple YAML documents in one file".into());
    }
    let Some(mut at) = events
        .iter()
        .position(|(e, _)| matches!(e, Event::DocumentStart(_)))
    else {
        return Ok(None);
    };
    at += 1;
    fn node(events: &[(Event, saphyr_parser::Span)], at: &mut usize, text: &str) -> Node {
        let (ev, span) = &events[*at];
        let (line, col) = (span.start.line().saturating_sub(1), span.start.col());
        *at += 1;
        let opens = |c: char| {
            text.lines()
                .nth(line)
                .and_then(|l| l.chars().nth(col))
                .is_some_and(|x| x == c)
        };
        match ev {
            Event::MappingStart(..) => {
                let flow = opens('{');
                let mut entries = Vec::new();
                while !matches!(events[*at].0, Event::MappingEnd) {
                    let (k, kspan) = &events[*at];
                    let key = match k {
                        Event::Scalar(t, ..) => Some(t.to_string()),
                        _ => None,
                    };
                    let (kl, kc) = (kspan.start.line().saturating_sub(1), kspan.start.col());
                    let key_node = node(events, at, text);
                    let value = node(events, at, text);
                    entries.push(Entry {
                        key: key.unwrap_or_default(),
                        key_node,
                        line: kl,
                        col: kc,
                        value,
                    });
                }
                *at += 1;
                Node::Map {
                    flow,
                    line,
                    col,
                    entries,
                }
            }
            Event::SequenceStart(..) => {
                let flow = opens('[');
                let mut items = Vec::new();
                while !matches!(events[*at].0, Event::SequenceEnd) {
                    items.push(node(events, at, text));
                }
                *at += 1;
                Node::Seq {
                    flow,
                    line,
                    col,
                    items,
                }
            }
            _ => Node::Leaf {
                line,
                col,
                plain: match ev {
                    Event::Scalar(t, ScalarStyle::Plain, ..) => Some(t.to_string()),
                    _ => None,
                },
                alias: matches!(ev, Event::Alias(_)),
            },
        }
    }
    Ok(Some(node(&events, &mut at, text)))
}
