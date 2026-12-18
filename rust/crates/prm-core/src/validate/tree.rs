//! A YAML document as the validator reads it: every node keeps its 1-based
//! start line, scalars keep their decoded text and a yaml.v3-style tag, and
//! aliases hold a copy of their anchor (Go `yaml.Node`, as `config.Validate` uses it).

use saphyr_parser::{Event, Parser, ScalarStyle, Tag as SaphyrTag};
use std::collections::HashMap;
use std::rc::Rc;

/// The yaml.v3 tag of a scalar (`!!str`, `!!bool`, `!!int`, `!!float`, `!!null`).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Tag {
    Str,
    Bool,
    Int,
    Float,
    Null,
}

#[derive(Clone, Debug)]
pub enum Kind {
    Scalar {
        value: String,
        tag: Tag,
    },
    Map(Vec<(Node, Node)>),
    Seq(Vec<Node>),
    /// An alias; `None` when its anchor is not known yet (a forward or cyclic reference).
    Alias(Option<Rc<Node>>),
}

#[derive(Clone, Debug)]
pub struct Node {
    pub line: usize,
    pub kind: Kind,
}

impl Node {
    pub fn is_map(&self) -> bool {
        matches!(self.kind, Kind::Map(_))
    }

    pub fn is_seq(&self) -> bool {
        matches!(self.kind, Kind::Seq(_))
    }

    pub fn is_scalar(&self) -> bool {
        matches!(self.kind, Kind::Scalar { .. })
    }

    /// Go `isNullNode`: a scalar with the `!!null` tag.
    pub fn is_null(&self) -> bool {
        matches!(self.kind, Kind::Scalar { tag: Tag::Null, .. })
    }

    /// Go `node.Value` for scalars; empty for containers and aliases.
    pub fn value(&self) -> &str {
        match &self.kind {
            Kind::Scalar { value, .. } => value,
            _ => "",
        }
    }

    /// The `!!tag` name Go prints for scalars, e.g. `!!bool`; empty otherwise.
    pub fn tag_name(&self) -> &'static str {
        match self.kind {
            Kind::Scalar { tag, .. } => match tag {
                Tag::Str => "!!str",
                Tag::Bool => "!!bool",
                Tag::Int => "!!int",
                Tag::Float => "!!float",
                Tag::Null => "!!null",
            },
            _ => "",
        }
    }

    /// Follows aliases (Go `for n.Kind == AliasNode && n.Alias != nil`).
    pub fn resolved(&self) -> &Node {
        let mut n = self;
        while let Kind::Alias(Some(target)) = &n.kind {
            n = target;
        }
        n
    }

    /// The yaml tag of a scalar node; `None` for containers and aliases.
    pub fn kind_tag(&self) -> Option<Tag> {
        match self.kind {
            Kind::Scalar { tag, .. } => Some(tag),
            _ => None,
        }
    }

    pub fn items(&self) -> &[Node] {
        match &self.kind {
            Kind::Seq(items) => items,
            _ => &[],
        }
    }

    pub fn entries(&self) -> &[(Node, Node)] {
        match &self.kind {
            Kind::Map(entries) => entries,
            _ => &[],
        }
    }

    /// Go `mappingEntry`: the first pair whose key text equals `key`.
    pub fn get(&self, key: &str) -> Option<(&Node, &Node)> {
        self.entries()
            .iter()
            .find(|(k, _)| k.value() == key)
            .map(|(k, v)| (k, v))
    }

    /// The value node under `key`, or `None` when the key is absent.
    pub fn field(&self, key: &str) -> Option<&Node> {
        self.get(key).map(|(_, v)| v)
    }
}

/// Parses the first document of `text`. An empty document is an empty mapping,
/// as yaml.v3 loads it for config and tracking files.
pub fn parse(text: &str) -> Result<Node, String> {
    Ok(parse_optional(text)?.unwrap_or(Node {
        line: 1,
        kind: Kind::Map(Vec::new()),
    }))
}

fn parse_optional(text: &str) -> Result<Option<Node>, String> {
    let mut events = Vec::new();
    for ev in Parser::new_from_str(text) {
        events.push(ev.map_err(|e| e.to_string())?);
    }
    let mut at = match events
        .iter()
        .position(|(e, _)| matches!(e, Event::DocumentStart(_)))
    {
        Some(p) => p + 1,
        None => return Ok(None),
    };
    let mut anchors: HashMap<usize, Rc<Node>> = HashMap::new();
    let root = build(&events, &mut at, &mut anchors)?;
    Ok(Some(root))
}

fn build(
    events: &[(Event, saphyr_parser::Span)],
    at: &mut usize,
    anchors: &mut HashMap<usize, Rc<Node>>,
) -> Result<Node, String> {
    let Some((ev, span)) = events.get(*at) else {
        return Err("unexpected end of YAML document".into());
    };
    let line = span.start.line();
    *at += 1;
    match ev {
        Event::MappingStart(anchor, _) => {
            let mut entries = Vec::new();
            while !matches!(events.get(*at), Some((Event::MappingEnd, _)) | None) {
                let key = build(events, at, anchors)?;
                let value = build(events, at, anchors)?;
                entries.push((key, value));
            }
            *at += 1;
            let node = Node {
                line,
                kind: Kind::Map(entries),
            };
            remember(anchors, *anchor, &node);
            Ok(node)
        }
        Event::SequenceStart(anchor, _) => {
            let mut items = Vec::new();
            while !matches!(events.get(*at), Some((Event::SequenceEnd, _)) | None) {
                items.push(build(events, at, anchors)?);
            }
            *at += 1;
            let node = Node {
                line,
                kind: Kind::Seq(items),
            };
            remember(anchors, *anchor, &node);
            Ok(node)
        }
        Event::Scalar(text, style, anchor, tag) => {
            // An empty value (`key:`) is reported as `~` with an empty span; yaml.v3 keeps "".
            let implicit = *style == ScalarStyle::Plain && text == "~" && span.is_empty();
            let value = if implicit { "" } else { text.as_ref() };
            let node = Node {
                line,
                kind: Kind::Scalar {
                    value: value.to_string(),
                    tag: resolve(value, *style, tag.as_deref()),
                },
            };
            remember(anchors, *anchor, &node);
            Ok(node)
        }
        Event::Alias(id) => Ok(Node {
            line,
            kind: Kind::Alias(anchors.get(id).cloned()),
        }),
        other => Err(format!("unexpected YAML event {other:?}")),
    }
}

fn remember(anchors: &mut HashMap<usize, Rc<Node>>, id: usize, node: &Node) {
    if id != 0 {
        anchors.insert(id, Rc::new(node.clone()));
    }
}

/// yaml.v3 tag resolution: quoted scalars are strings; plain scalars take the
/// first of null, bool, int, float that matches, else string.
fn resolve(text: &str, style: ScalarStyle, explicit: Option<&SaphyrTag>) -> Tag {
    if let Some(tag) = explicit {
        return match tag.suffix.as_str() {
            "null" => Tag::Null,
            "bool" => Tag::Bool,
            "int" => Tag::Int,
            "float" => Tag::Float,
            _ => Tag::Str,
        };
    }
    if style != ScalarStyle::Plain {
        return Tag::Str;
    }
    match text {
        "" | "~" | "null" | "Null" | "NULL" => Tag::Null,
        "true" | "True" | "TRUE" | "false" | "False" | "FALSE" => Tag::Bool,
        _ if is_int(text) => Tag::Int,
        _ if is_float(text) => Tag::Float,
        _ => Tag::Str,
    }
}

fn is_int(text: &str) -> bool {
    let plain: String = text.chars().filter(|c| *c != '_').collect();
    let body = plain.trim_start_matches(['+', '-']);
    let digits = |s: &str, radix: u32| !s.is_empty() && s.chars().all(|c| c.is_digit(radix));
    if let Some(hex) = body.strip_prefix("0x") {
        return digits(hex, 16);
    }
    if let Some(oct) = body.strip_prefix("0o") {
        return digits(oct, 8);
    }
    if let Some(bin) = body.strip_prefix("0b") {
        return digits(bin, 2);
    }
    // A leading zero is octal in yaml.v3 when every digit fits; `08` falls through to float.
    if body.len() > 1 && body.starts_with('0') {
        return digits(body, 8);
    }
    digits(body, 10)
}

/// yaml.v3 float shape: `[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?`, or an inf/nan word.
fn is_float(text: &str) -> bool {
    let body = text.trim_start_matches(['+', '-']);
    if matches!(body, ".inf" | ".Inf" | ".INF" | ".nan" | ".NaN" | ".NAN") {
        return true;
    }
    let (mantissa, exp) = match body.find(['e', 'E']) {
        Some(i) => (&body[..i], Some(&body[i + 1..])),
        None => (body, None),
    };
    let digits = |s: &str| s.chars().all(|c| c.is_ascii_digit());
    let mantissa_ok = match mantissa.split_once('.') {
        Some((int, frac)) => {
            (int.is_empty() && !frac.is_empty() && digits(frac))
                || (!int.is_empty() && digits(int) && digits(frac))
        }
        None => !mantissa.is_empty() && digits(mantissa),
    };
    let exp_ok = exp.is_none_or(|e| {
        let e = e.trim_start_matches(['+', '-']);
        !e.is_empty() && digits(e)
    });
    mantissa_ok && exp_ok
}
