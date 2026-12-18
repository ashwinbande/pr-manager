//! Surgical YAML editor. saphyr-parser says where things are; edits splice the
//! original text, so bytes outside the edited node never change (the Go
//! `NodeFile` re-encodes the whole file, this does not). Every edit is
//! re-parsed and compared with the same edit applied to the decoded value;
//! a mismatch is an error and nothing reaches disk. Comments are invisible to
//! that check, so `splice` also refuses any edit that loses one.

use super::yamltree::{Entry, Node, alias_error, comments_of, parse_tree};
use serde_norway::{Mapping, Value};

pub use super::yamlrender::*;

pub(super) fn indent_of(line: &str) -> usize {
    line.len() - line.trim_start_matches(' ').len()
}

fn is_trivia(line: &str) -> bool {
    let t = line.trim();
    t.is_empty() || t.starts_with('#') || t == "---" || t.starts_with("--- #")
}

#[derive(Clone, Copy, Debug)]
pub enum Seg<'a> {
    K(&'a str),
    I(usize),
}

pub type EditResult = Result<(), String>;

pub struct Doc {
    text: String,
    value: Value,
    root: Option<Node>,
    /// Byte offset of each line start.
    lines: Vec<usize>,
    /// The comment on each line, if any.
    comments: Vec<Option<String>>,
}

fn parse_value(text: &str) -> Result<Value, String> {
    if text.lines().all(is_trivia) {
        return Ok(Value::Mapping(Mapping::new()));
    }
    let v: Value = serde_norway::from_str(text).map_err(|e| e.to_string())?;
    Ok(if v.is_null() {
        Value::Mapping(Mapping::new())
    } else {
        v
    })
}

fn line_starts(text: &str) -> Vec<usize> {
    let mut v = vec![0];
    v.extend(text.match_indices('\n').map(|(i, _)| i + 1));
    if v.last() == Some(&text.len()) && v.len() > 1 {
        v.pop();
    }
    v
}

pub fn get<'a>(v: &'a Value, path: &[Seg]) -> Option<&'a Value> {
    path.iter().try_fold(v, |v, seg| match seg {
        Seg::K(k) => v.as_mapping()?.get(*k),
        Seg::I(i) => v.as_sequence()?.get(*i),
    })
}

fn get_mut<'a>(v: &'a mut Value, path: &[Seg]) -> Option<&'a mut Value> {
    path.iter().try_fold(v, |v, seg| match seg {
        Seg::K(k) => v.as_mapping_mut()?.get_mut(*k),
        Seg::I(i) => v.as_sequence_mut()?.get_mut(*i),
    })
}

fn value_of(v: &Y) -> Result<Value, String> {
    let text = render_entry("v", v, 0);
    let parsed: Value = serde_norway::from_str(&text).map_err(|e| e.to_string())?;
    Ok(parsed["v"].clone())
}

impl Doc {
    pub fn parse(mut text: String) -> Result<Doc, String> {
        if !text.is_empty() && !text.ends_with('\n') {
            text.push('\n');
        }
        Ok(Doc {
            value: parse_value(&text)?,
            root: parse_tree(&text)?,
            lines: line_starts(&text),
            comments: comments_of(&text)?,
            text,
        })
    }

    pub fn text(&self) -> &str {
        &self.text
    }

    pub fn value(&self) -> &Value {
        &self.value
    }

    fn line_count(&self) -> usize {
        if self.text.is_empty() {
            0
        } else {
            self.lines.len()
        }
    }

    fn offset(&self, line: usize) -> usize {
        self.lines.get(line).copied().unwrap_or(self.text.len())
    }

    fn line(&self, i: usize) -> &str {
        self.text[self.offset(i)..self.offset(i + 1)].trim_end_matches(['\n', '\r'])
    }

    fn is_comment_line(&self, i: usize) -> bool {
        self.comments[i].is_some() && self.line(i).trim_start().starts_with('#')
    }

    /// The `   # ...` end of line `i` including the spaces before it, or "".
    fn comment_suffix(&self, i: usize) -> String {
        let Some(c) = &self.comments[i] else {
            return String::new();
        };
        let line = self.line(i).trim_end();
        let code = line[..line.len() - c.len()].trim_end();
        line[code.len()..].to_string()
    }

    fn node(&self, path: &[Seg]) -> Option<&Node> {
        path.iter()
            .try_fold(self.root.as_ref()?, |n, seg| match (n, seg) {
                (Node::Map { entries, .. }, Seg::K(k)) => {
                    entries.iter().find(|e| e.key == *k).map(|e| &e.value)
                }
                (Node::Seq { items, .. }, Seg::I(i)) => items.get(*i),
                _ => None,
            })
    }

    /// The only place text changes. Replaces lines [from, to) with `with`,
    /// then checks that the result decodes to `expect` and that every comment
    /// outside the `dropped` line ranges (a deliberately removed entry) is
    /// still there.
    fn splice(
        &mut self,
        edits: &[(usize, usize, String)],
        dropped: &[(usize, usize)],
        expect: Value,
    ) -> EditResult {
        let mut text = self.text.clone();
        let mut sorted: Vec<_> = edits.to_vec();
        sorted.sort_by_key(|e| std::cmp::Reverse(e.0));
        for (from, to, with) in &sorted {
            text.replace_range(self.offset(*from)..self.offset(*to), with);
        }
        let next = Doc::parse(text).map_err(|e| format!("edit produced invalid YAML: {e}"))?;
        if next.value != expect {
            return Err("cannot edit this file safely (its layout is not one the editor understands); edit it by hand".into());
        }
        let mut kept: Vec<&String> = next.comments.iter().flatten().collect();
        for (i, comment) in self.comments.iter().enumerate() {
            if dropped.iter().any(|(from, to)| (*from..*to).contains(&i)) {
                continue;
            }
            let Some(c) = comment else {
                continue;
            };
            let Some(at) = kept.iter().position(|k| **k == *c) else {
                return Err(format!(
                    "line {}: refusing this edit: it would remove the comment `{c}`; edit the file by hand",
                    i + 1
                ));
            };
            kept.swap_remove(at);
        }
        *self = next;
        Ok(())
    }

    /// End (exclusive) of the entry whose key starts at (line, col), with the
    /// deeper comments that directly follow it. A comment at or left of `col`
    /// ends that run, whatever the indentation of the comments after it.
    fn entry_end(&self, line: usize, col: usize, bound: usize) -> usize {
        let mut end = line + 1;
        let mut blocked = false;
        for i in line + 1..bound.min(self.line_count()) {
            let l = self.line(i);
            let ind = indent_of(l);
            if l.trim().is_empty() {
                continue;
            }
            let compact_item = ind == col && (l[ind..].starts_with("- ") || &l[ind..] == "-");
            if self.is_comment_line(i) {
                blocked |= ind <= col;
                if !blocked {
                    end = i + 1;
                }
            } else if ind > col || compact_item {
                blocked = false;
                end = i + 1;
            } else {
                break;
            }
        }
        end
    }

    /// `entry_end` without the trailing comments: the lines that are the entry itself.
    fn own_end(&self, line: usize, col: usize, bound: usize) -> usize {
        let mut end = self.entry_end(line, col, bound);
        let trailing = |i: usize| self.line(i).trim().is_empty() || self.is_comment_line(i);
        while end > line + 1 && trailing(end - 1) {
            end -= 1;
        }
        end
    }

    /// Full-line comments in [from, to), to be put back where a deleted entry stood.
    fn comments_in(&self, from: usize, to: usize) -> String {
        (from..to)
            .filter(|i| self.is_comment_line(*i))
            .map(|i| format!("{}\n", self.line(i)))
            .collect()
    }

    /// An edit that turns the key line of the container at `path` into `key: <empty>`.
    fn empty_key_line(&self, path: &[Seg], empty: &str) -> Option<(usize, usize, String)> {
        let Some((Seg::K(k), _)) = path.split_last() else {
            return None;
        };
        let (line, _, col) = self.entry_of(path)?;
        let text = self.line(line);
        let at = byte_col(text, col);
        let comment = self.comment_suffix(line);
        Some((
            line,
            line + 1,
            format!(
                "{}{}: {empty}{comment}
",
                &text[..at],
                scalar(k)
            ),
        ))
    }

    /// Line of the dash that introduces `item` of a block sequence.
    fn dash_line(&self, item: &Node) -> usize {
        let (mut line, _) = item.start();
        loop {
            let l = self.line(line);
            if l.trim_start().starts_with('-') || line == 0 {
                return line;
            }
            line -= 1;
        }
    }

    /// [start, end) lines of each item of a block sequence. An item owns the
    /// deeper-indented comments below it; comments at dash level belong to
    /// the next item.
    fn item_ranges(&self, items: &[Node]) -> Vec<(usize, usize)> {
        let dashes: Vec<usize> = items.iter().map(|n| self.dash_line(n)).collect();
        let mut out = Vec::new();
        for (n, &d) in dashes.iter().enumerate() {
            let col = indent_of(self.line(d));
            let bound = dashes.get(n + 1).copied().unwrap_or(self.line_count());
            let mut end = d + 1;
            let mut blocked = false;
            for i in d + 1..bound {
                let l = self.line(i);
                if l.trim().is_empty() {
                    continue;
                }
                let comment = self.is_comment_line(i);
                if indent_of(l) > col {
                    if !comment || !blocked {
                        end = i + 1;
                    }
                    blocked &= comment;
                } else if comment {
                    blocked = true;
                } else {
                    break;
                }
            }
            out.push((d, end));
        }
        out
    }

    /// The line range of the entry holding `path` (whose last segment is a key).
    fn entry_of(&self, path: &[Seg]) -> Option<(usize, usize, usize)> {
        let (last, parent) = path.split_last()?;
        let Seg::K(k) = last else { return None };
        let Node::Map {
            flow: false,
            entries,
            ..
        } = self.node(parent)?
        else {
            return None;
        };
        let i = entries.iter().position(|e| e.key == *k)?;
        let e = &entries[i];
        let bound = entries.get(i + 1).map_or(self.line_count(), |n| n.line);
        Some((e.line, self.own_end(e.line, e.col, bound), e.col))
    }

    /// Sets `key` in the mapping at `path`. An existing key is replaced in
    /// place; a new one takes the place of its `# key:` template line, else
    /// goes after the last present key that precedes it in `order`.
    pub fn set(&mut self, path: &[Seg], key: &str, v: Y, order: &[&str]) -> EditResult {
        let mut expect = self.value.clone();
        let map = get_mut(&mut expect, path)
            .and_then(Value::as_mapping_mut)
            .ok_or("expected a mapping")?;
        map.insert(Value::String(key.into()), value_of(&v)?);

        let target = self.node(path);
        match target {
            Some(Node::Map {
                flow: false,
                entries,
                ..
            }) if !entries.is_empty() => {
                let col = entries[0].col;
                if let Some(i) = entries.iter().position(|e| e.key == key) {
                    let e = &entries[i];
                    let bound = entries.get(i + 1).map_or(self.line_count(), |n| n.line);
                    if let Node::Leaf {
                        line, alias: true, ..
                    } = &e.value
                    {
                        return Err(alias_error(*line));
                    }
                    let end = self.own_end(e.line, e.col, bound);
                    let line = self.line(e.line);
                    let at = byte_col(line, e.col);
                    let prefix = line[..at].to_string();
                    let mut body = render_entry(key, &v, col);
                    body.replace_range(..col, &prefix);
                    if let Some(first) = body.find('\n') {
                        body.insert_str(first, &self.comment_suffix(e.line));
                    }
                    let edits = [(e.line, end, body)];
                    return self.splice(&edits, &[], expect);
                }
                let first = entries[0].line;
                let last = entries.last().unwrap();
                let region_end = self.map_region_end(last);
                let body = render_entry(key, &v, col);
                let tmpl = format!("{}# {key}:", " ".repeat(col));
                if let Some(t) = (first + 1..region_end).find(|i| {
                    let l = self.line(*i);
                    self.is_comment_line(*i) && l.starts_with(&tmpl) && l.contains("  # optional:")
                }) {
                    let mut end = t + 1;
                    // A block template (reminder:) carries its children's lines.
                    let child = format!("{}#   ", " ".repeat(col));
                    while end < region_end
                        && self.line(end).starts_with(&child)
                        && self.line(end).contains("  # hours ")
                    {
                        end += 1;
                    }
                    return self.splice(&[(t, end, body)], &[(t, end)], expect);
                }
                let rank = |k: &str| order.iter().position(|o| *o == k);
                let mut anchor = entries.len() - 1;
                if let Some(mine) = rank(key) {
                    anchor = entries
                        .iter()
                        .rposition(|e| rank(&e.key).is_some_and(|r| r < mine))
                        .unwrap_or(0);
                }
                let e = &entries[anchor];
                let bound = entries
                    .get(anchor + 1)
                    .map_or(self.line_count(), |n| n.line);
                let at = self.entry_end(e.line, e.col, bound);
                self.splice(&[(at, at, body)], &[], expect)
            }
            _ => self.rewrite_container(path, expect),
        }
    }

    /// End of a mapping's lines including trailing comments at its key level.
    fn map_region_end(&self, last: &Entry) -> usize {
        let mut i = self.entry_end(last.line, last.col, self.line_count());
        while i < self.line_count() {
            let l = self.line(i);
            if l.trim().is_empty() || (self.is_comment_line(i) && indent_of(l) >= last.col) {
                i += 1;
            } else {
                break;
            }
        }
        i
    }

    /// For a flow, empty or null container: re-render it whole, in block style.
    fn rewrite_container(&mut self, path: &[Seg], expect: Value) -> EditResult {
        let new = get(&expect, path).ok_or("missing node")?.clone();
        let y = y_of(&new);
        if let Some(node) = self.node(path) {
            node.check_container()?;
        }
        match path.split_last() {
            None => {
                // Root: empty file, comments only, or `{}`.
                let body = render_block(&y, 0);
                let n = self.line_count();
                let flow_line = (0..n).find(|i| !is_trivia(self.line(*i)));
                match flow_line {
                    Some(i) => self.splice(&[(i, i + 1, body)], &[], expect),
                    None => self.splice(&[(n, n, body)], &[], expect),
                }
            }
            Some((Seg::K(k), _)) => {
                let (line, end, col) = self.entry_of(path).ok_or("cannot locate key")?;
                let text = self.line(line);
                let prefix = text[..byte_col(text, col)].to_string();
                let mut body = render_entry(k, &y, col);
                body.replace_range(..col, &prefix);
                // A trailing comment on the old `key: {..}  # why` line moves to the new key line.
                if let Some(at) = body.find('\n') {
                    body.insert_str(at, &self.comment_suffix(line));
                }
                self.splice(&[(line, end, body)], &[], expect)
            }
            Some((Seg::I(i), parent)) => {
                let Some(Node::Seq {
                    flow: false, items, ..
                }) = self.node(parent)
                else {
                    return Err("cannot edit an item of a flow sequence".into());
                };
                let (from, to) = self.item_ranges(items)[*i];
                let body = render_item(&y, indent_of(self.line(from)));
                self.splice(&[(from, to, body)], &[], expect)
            }
        }
    }

    /// Removes `key` from the mapping at `path`, leaving `template` (lines at
    /// indent 0) where it stood. Absent keys are a no-op.
    pub fn delete(&mut self, path: &[Seg], key: &str, template: &str) -> EditResult {
        let mut expect = self.value.clone();
        let map = get_mut(&mut expect, path)
            .and_then(Value::as_mapping_mut)
            .ok_or("expected a mapping")?;
        if map.shift_remove(key).is_none() {
            return Ok(());
        }
        let Some(Node::Map {
            flow: false,
            entries,
            ..
        }) = self.node(path)
        else {
            return self.rewrite_container(path, expect);
        };
        let i = entries
            .iter()
            .position(|e| e.key == key)
            .ok_or("cannot locate key")?;
        let e = &entries[i];
        let bound = entries.get(i + 1).map_or(self.line_count(), |n| n.line);
        let end = self.own_end(e.line, e.col, bound);
        let kept = self.comments_in(e.line + 1, end);
        let dropped = [(e.line, end)];
        let line = self.line(e.line);
        let at = byte_col(line, e.col);
        if entries.len() == 1 {
            let mut edits = vec![(e.line, end, kept)];
            if !path.is_empty() {
                let Some(parent) = self.empty_key_line(path, "{}") else {
                    return self.rewrite_container(path, expect);
                };
                edits.push(parent);
            }
            return self.splice(&edits, &dropped, expect);
        }
        if line[..at].trim().is_empty() {
            let body = if template.is_empty() {
                kept
            } else {
                reindent(template, e.col as isize) + &kept
            };
            return self.splice(&[(e.line, end, body)], &dropped, expect);
        }
        // First key of a sequence item: the next key inherits the dash.
        let next = &entries[i + 1];
        let nl = self.line(next.line);
        let moved = format!("{}{}\n", &line[..at], &nl[byte_col(nl, next.col)..]);
        let between: String = (end..next.line)
            .map(|l| format!("{}\n", self.line(l)))
            .collect();
        self.splice(
            &[(e.line, next.line + 1, moved + &kept + &between)],
            &dropped,
            expect,
        )
    }

    /// Appends to the sequence at `path`. `text` overrides the rendering
    /// (lines at indent 0, starting with `- `) for items carrying templates.
    pub fn push(&mut self, path: &[Seg], v: Y, text: Option<&str>) -> EditResult {
        let mut expect = self.value.clone();
        let item = value_of(&v)?;
        get_mut(&mut expect, path)
            .and_then(Value::as_sequence_mut)
            .ok_or("expected a list")?
            .push(item);
        let render = |indent: usize| match text {
            Some(t) => reindent(t, indent as isize),
            None => render_item(&v, indent),
        };
        match self.node(path) {
            Some(Node::Seq {
                flow: false, items, ..
            }) if !items.is_empty() => {
                let ranges = self.item_ranges(items);
                let (first, _) = ranges[0];
                let end = ranges.last().unwrap().1;
                let body = render(indent_of(self.line(first)));
                self.splice(&[(end, end, body)], &[], expect)
            }
            node => {
                if let Some(node) = node {
                    node.check_container()?;
                }
                let Some((Seg::K(k), _)) = path.split_last() else {
                    return Err("cannot append here".into());
                };
                let (line, end, col) = self.entry_of(path).ok_or("cannot locate list")?;
                let lt = self.line(line);
                let prefix = lt[..byte_col(lt, col)].to_string();
                let existing = get(&self.value, path)
                    .and_then(Value::as_sequence)
                    .cloned()
                    .unwrap_or_default();
                let comment = self.comment_suffix(line);
                let mut body = format!("{prefix}{}:{comment}\n", scalar(k));
                for old in &existing {
                    body.push_str(&render_item(&y_of(old), col + 2));
                }
                body.push_str(&render(col + 2));
                self.splice(&[(line, end, body)], &[], expect)
            }
        }
    }

    pub fn remove_item(&mut self, path: &[Seg], idx: usize) -> EditResult {
        let mut expect = self.value.clone();
        get_mut(&mut expect, path)
            .and_then(Value::as_sequence_mut)
            .filter(|q| idx < q.len())
            .ok_or("expected a list item")?
            .remove(idx);
        match self.node(path) {
            Some(Node::Seq {
                flow: false, items, ..
            }) if !items.is_empty() => {
                let (from, to) = self.item_ranges(items)[idx];
                let mut edits = vec![(from, to, String::new())];
                if items.len() == 1 {
                    let Some(parent) = self.empty_key_line(path, "[]") else {
                        return self.rewrite_container(path, expect);
                    };
                    edits.push(parent);
                }
                self.splice(&edits, &[(from, to)], expect)
            }
            _ => self.rewrite_container(path, expect),
        }
    }

    /// Item `i` of the result is item `perm[i]` of the current sequence; each
    /// item keeps its text and the comments directly above it.
    pub fn reorder(&mut self, path: &[Seg], perm: &[usize]) -> EditResult {
        if perm.iter().enumerate().all(|(i, p)| i == *p) {
            return Ok(());
        }
        let mut expect = self.value.clone();
        let q = get_mut(&mut expect, path)
            .and_then(Value::as_sequence_mut)
            .ok_or("expected a list")?;
        let old = q.clone();
        *q = perm.iter().map(|p| old[*p].clone()).collect();
        let Some(Node::Seq {
            flow: false, items, ..
        }) = self.node(path)
        else {
            return self.rewrite_container(path, expect);
        };
        let ranges = self.item_ranges(items);
        let owned: Vec<(usize, usize)> = ranges
            .iter()
            .map(|&(from, to)| (self.head_of(from), to))
            .collect();
        let mut edits = Vec::new();
        for (slot, p) in perm.iter().enumerate() {
            if slot == *p {
                continue;
            }
            let (a, b) = owned[*p];
            let chunk = self.text[self.offset(a)..self.offset(b)].to_string();
            edits.push((owned[slot].0, owned[slot].1, chunk));
        }
        self.splice(&edits, &[], expect)
    }

    /// First line of the comment block directly above an item's dash line.
    fn head_of(&self, dash: usize) -> usize {
        let col = indent_of(self.line(dash));
        let mut start = dash;
        while start > 0 {
            let l = self.line(start - 1);
            if self.is_comment_line(start - 1) && indent_of(l) <= col {
                start -= 1;
            } else {
                break;
            }
        }
        start
    }

    /// Moves item `idx` of `from` to the end of `to`, text and all.
    pub fn move_item(&mut self, from: &[Seg], idx: usize, to: &[Seg]) -> EditResult {
        let Some(Node::Seq {
            flow: false, items, ..
        }) = self.node(from)
        else {
            let v = get(&self.value, from)
                .and_then(|q| q.get(idx))
                .map(y_of)
                .ok_or("expected a list item")?;
            self.push(to, v, None)?;
            return self.remove_item(from, idx);
        };
        let (a, b) = self.item_ranges(items)[idx];
        let chunk = reindent(
            &self.text[self.offset(a)..self.offset(b)],
            -(indent_of(self.line(a)) as isize),
        );
        let v = get(&self.value, from)
            .and_then(|q| q.get(idx))
            .map(y_of)
            .ok_or("expected a list item")?;
        self.push(to, v, Some(&chunk))?;
        self.remove_item(from, idx)
    }
}

fn byte_col(line: &str, col: usize) -> usize {
    line.char_indices().nth(col).map_or(line.len(), |(i, _)| i)
}

#[cfg(test)]
mod tests {
    use super::Seg::{I, K};
    use super::*;

    const HAND: &str = "# my PRs\n\ntracking_version: 1\nfeatures:\n\n  # first one\n  - name: Café 🚀   # inline\n    icon: \"🔥\"  # keep me\n    mine: {a: 1}\n    prs:\n      - url: u1\n        stack: 1 # bottom\n      # about u2\n      - url: u2\n        note: |\n          hello\n          # not a comment\n  - name: Beta\n    prs: []\n";

    fn edit(f: impl FnOnce(&mut Doc) -> EditResult) -> String {
        let mut d = Doc::parse(HAND.into()).unwrap();
        f(&mut d).unwrap();
        d.text().to_string()
    }

    #[test]
    fn replace_keeps_trailing_comment() {
        let out = edit(|d| {
            d.set(
                &[K("features"), I(0), K("prs"), I(0)],
                "stack",
                Y::Int(2),
                &[],
            )
        });
        assert_eq!(out, HAND.replace("stack: 1 # bottom", "stack: 2 # bottom"));
        let out = edit(|d| d.set(&[K("features"), I(0)], "icon", s("x"), &[]));
        assert_eq!(out, HAND.replace("icon: \"🔥\"  #", "icon: x  #"));
    }

    #[test]
    fn insert_follows_order() {
        let out = edit(|d| {
            d.set(
                &[K("features"), I(0), K("prs"), I(0)],
                "snoozed_until",
                Y::Ts("2030-01-01T00:00:00Z".into()),
                &["url", "stack", "snoozed_until"],
            )
        });
        assert_eq!(
            out,
            HAND.replace(
                "# bottom\n",
                "# bottom\n        snoozed_until: 2030-01-01T00:00:00Z\n"
            )
        );
    }

    #[test]
    fn append_to_empty_flow_list() {
        let out = edit(|d| {
            d.push(
                &[K("features"), I(1), K("prs")],
                Y::Map(vec![("url".into(), s("u3"))]),
                None,
            )
        });
        assert_eq!(
            out,
            HAND.replace("    prs: []\n", "    prs:\n      - url: u3\n")
        );
    }

    #[test]
    fn remove_keeps_neighbours_comments() {
        let out = edit(|d| d.remove_item(&[K("features"), I(0), K("prs")], 0));
        assert_eq!(
            out,
            HAND.replace("      - url: u1\n        stack: 1 # bottom\n", "")
        );
    }

    #[test]
    fn reorder_moves_head_comments() {
        let out = edit(|d| d.reorder(&[K("features"), I(0), K("prs")], &[1, 0]));
        assert!(out.contains("    prs:\n      # about u2\n      - url: u2\n        note: |\n          hello\n          # not a comment\n      - url: u1\n        stack: 1 # bottom\n  - name: Beta"), "{out}");
    }

    #[test]
    fn move_between_lists() {
        let out = edit(|d| {
            d.move_item(
                &[K("features"), I(0), K("prs")],
                1,
                &[K("features"), I(1), K("prs")],
            )
        });
        assert!(out.ends_with("  - name: Beta\n    prs:\n      - url: u2\n        note: |\n          hello\n          # not a comment\n"), "{out}");
        assert!(out.contains("# about u2"));
    }

    #[test]
    fn delete_first_key_of_item() {
        let out = edit(|d| d.delete(&[K("features"), I(0), K("prs"), I(1)], "url", ""));
        assert!(out.contains("      # about u2\n      - note: |\n"), "{out}");
    }

    #[test]
    fn flow_map_becomes_block_only_where_edited() {
        let out = edit(|d| d.set(&[K("features"), I(0), K("mine")], "b", Y::Int(2), &[]));
        assert_eq!(
            out,
            HAND.replace("mine: {a: 1}", "mine:\n      a: 1\n      b: 2")
        );
    }

    #[test]
    fn root_of_empty_and_comment_only_files() {
        for (before, after) in [
            ("", "a: 1\n"),
            ("# hi\n", "# hi\na: 1\n"),
            ("{}\n", "a: 1\n"),
        ] {
            let mut d = Doc::parse(before.into()).unwrap();
            d.set(&[], "a", Y::Int(1), &[]).unwrap();
            assert_eq!(d.text(), after);
        }
    }

    #[test]
    fn an_edit_that_would_change_an_alias_target_is_refused() {
        let text = "a: &x\n  k: 1\nb: *x\n";
        let mut d = Doc::parse(text.into()).unwrap();
        assert!(d.set(&[K("a")], "k", Y::Int(2), &[]).is_err());
        assert_eq!(d.text(), text);
    }

    #[test]
    fn an_edit_that_loses_a_comment_is_refused() {
        let text = "a: 1\n# owner note\nb: \"x # no\"  # why\n";
        let mut d = Doc::parse(text.into()).unwrap();
        let same = d.value().clone();
        let err = d
            .splice(&[(1, 2, String::new())], &[], same.clone())
            .unwrap_err();
        assert!(
            err.contains("line 2") && err.contains("# owner note"),
            "{err}"
        );
        let err = d
            .splice(&[(2, 3, "b: \"x # no\"\n".into())], &[], same)
            .unwrap_err();
        assert!(err.contains("# why"), "{err}");
        assert_eq!(d.text(), text);
    }

    #[test]
    fn comments_behind_quoted_and_block_scalars() {
        for (line, want) in [
            (r#"k: "a \" #b"   # real"#, Some("# real")),
            ("k: 'it''s #x' # c", Some("# c")),
            (r#"k: "a #b""#, None),
            ("k: [a, 'b #x']  # f", Some("# f")),
            ("k: |  # header", Some("# header")),
        ] {
            let text = format!("{line}\n");
            assert_eq!(
                comments_of(&text).unwrap(),
                [want.map(String::from)],
                "{line}"
            );
        }
        for (text, want) in [
            (
                "k: &a \"x # y\"  # real\nz: 1  # two\n",
                vec!["# real", "# two"],
            ),
            (
                "k: !!str 'it''s # no'  # real\nz: 1  # two\n",
                vec!["# real", "# two"],
            ),
            (
                "k: ! \"x # y\"  # real\nz: 1  # two\n",
                vec!["# real", "# two"],
            ),
            ("k: [&a 'b #x', c]  # f\n", vec!["# f"]),
        ] {
            let found: Vec<String> = comments_of(text).unwrap().into_iter().flatten().collect();
            assert_eq!(found, want, "{text}");
        }
        let block = "k: |\n  a # x\n  # y\nz: \"m\n  # n\"\n# real\n";
        let found = comments_of(block).unwrap();
        assert_eq!(found[..5], [None, None, None, None, None]);
        assert_eq!(found[5].as_deref(), Some("# real"));
    }

    #[test]
    fn comments_next_to_plain_scalars_that_look_like_syntax() {
        for v in [
            "rock 'n roll",
            "it's",
            "say \"hi",
            "6\" nail",
            "a \"b",
            "Ship ->",
            "a | b |",
            "x >",
            "a#b",
            "https://example.com/p#frag",
        ] {
            let text = format!(
                "items:\n  - {v}   # one\n  - name: {v}\n    prs:\n      # parked\nk: {v}   # two\n"
            );
            let found = comments_of(&text).unwrap();
            let want = [
                None,
                Some("# one"),
                None,
                None,
                Some("# parked"),
                Some("# two"),
            ];
            assert_eq!(found, want.map(|c| c.map(String::from)), "{text}");
        }
    }

    #[test]
    fn malformed_input_is_an_error() {
        assert!(Doc::parse("a: [1\n".into()).is_err());
        assert!(Doc::parse("a: 1\na: 2\n".into()).is_err());
        assert!(Doc::parse("a: 1\n---\nb: 2\n".into()).is_err());
    }
}
