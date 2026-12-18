//! Remote-text hygiene and a small Markdown renderer for comment bodies.
//! No syntax-highlighting dependency: fenced code gets one flat style, so
//! the footprint stays bounded. Go renders with glamour; the words and
//! structure here match, the colors do not.

use super::style::*;
use ratatui::{
    style::{Modifier, Style},
    text::{Line, Span},
};
use unicode_width::UnicodeWidthStr;

/// Removes terminal escape sequences and other control characters (except
/// newline and tab) from remote text.
pub fn strip_escapes(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut it = s.chars().peekable();
    while let Some(c) = it.next() {
        match c {
            '\x1b' => {
                match it.next() {
                    // CSI (`ESC [ ... final`): swallow through the final byte.
                    Some('[') => {
                        for d in it.by_ref() {
                            if ('\x40'..='\x7e').contains(&d) {
                                break;
                            }
                        }
                    }
                    // OSC (`ESC ] ... BEL` or `ESC \`): swallow the payload.
                    Some(']') => {
                        let mut prev = '\0';
                        for d in it.by_ref() {
                            if d == '\x07' || (prev == '\x1b' && d == '\\') {
                                break;
                            }
                            prev = d;
                        }
                    }
                    // Any other sequence: `ESC` plus one byte (charset, `ESC(B`…).
                    Some(_) => {}
                    None => {}
                }
            }
            c if c.is_control() && c != '\n' && c != '\t' => {}
            c => out.push(c),
        }
    }
    out
}

/// Strips HTML tags, keeping their text; `<br>` becomes a newline.
/// Fenced code and inline code keep their `<…>` literally.
fn strip_html(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut fence = false;
    for (n, line) in s.lines().enumerate() {
        if n > 0 {
            out.push('\n');
        }
        if line.trim_start().starts_with("```") {
            fence = !fence;
            out.push_str(line);
            continue;
        }
        if fence {
            out.push_str(line);
            continue;
        }
        let mut rest = line;
        let mut code = false;
        while !rest.is_empty() {
            if let Some(r) = rest.strip_prefix('`') {
                code = !code;
                out.push('`');
                rest = r;
                continue;
            }
            if !code && rest.starts_with('<') {
                match rest.find('>') {
                    Some(end) => {
                        let tag = rest[1..end].trim().trim_end_matches('/');
                        if tag.eq_ignore_ascii_case("br") {
                            out.push('\n');
                        }
                        rest = &rest[end + 1..];
                    }
                    None => {
                        out.push_str(rest);
                        rest = "";
                    }
                }
                continue;
            }
            let at = rest.char_indices().nth(1).map_or(rest.len(), |(i, _)| i);
            out.push_str(&rest[..at]);
            rest = &rest[at..];
        }
    }
    out
}

const CODE: Style = Style::new().fg(GREEN);
const CODE_BLOCK: Style = Style::new().fg(CYAN).add_modifier(Modifier::DIM);

/// One styled run of inline text.
struct Seg {
    text: String,
    style: Style,
}

fn seg(text: &str, style: Style) -> Seg {
    Seg {
        text: text.to_string(),
        style,
    }
}

/// Parses `**bold**`, `*italic*`, `` `code` ``, `~~gone~~` and `[text](url)`
/// into styled segments. Unmatched markers stay literal.
fn inline(text: &str) -> Vec<Seg> {
    let mut segs = Vec::new();
    let mut plain = String::new();
    let flush = |plain: &mut String, segs: &mut Vec<Seg>| {
        if !plain.is_empty() {
            segs.push(seg(plain, Style::new()));
            plain.clear();
        }
    };
    let mut rest = text;
    while !rest.is_empty() {
        let (mark, style, close_len): (&str, Style, usize) = if rest.starts_with("**") {
            ("**", BOLD, 2)
        } else if rest.starts_with("__") {
            ("__", BOLD, 2)
        } else if rest.starts_with("~~") {
            ("~~", Style::new().add_modifier(Modifier::CROSSED_OUT), 2)
        } else if rest.starts_with('`') {
            ("`", CODE, 1)
        } else if rest.starts_with('*') || rest.starts_with('_') {
            (&rest[..1], Style::new().add_modifier(Modifier::ITALIC), 1)
        } else {
            plain.push_str(&rest[..rest.char_indices().nth(1).map_or(rest.len(), |(i, _)| i)]);
            rest = &rest[rest.char_indices().nth(1).map_or(rest.len(), |(i, _)| i)..];
            continue;
        };
        let after = &rest[mark.len()..];
        if mark == "`" {
            if let Some(end) = after.find('`') {
                flush(&mut plain, &mut segs);
                segs.push(seg(&after[..end], style));
                rest = &after[end + 1..];
                continue;
            }
        } else if let Some(end) = after.find(mark) {
            flush(&mut plain, &mut segs);
            segs.push(seg(&after[..end], style));
            rest = &after[end + close_len..];
            continue;
        }
        plain.push_str(mark);
        rest = after;
    }
    flush(&mut plain, &mut segs);
    segs
}

/// Links: `[text](url)` becomes the text (underlined), plus the URL in dim
/// when it adds information.
fn links(text: &str) -> Vec<Seg> {
    let mut segs = Vec::new();
    let mut rest = text;
    while let Some(open) = rest.find('[') {
        let Some(mid) = rest[open..].find("](") else {
            break;
        };
        let mid = open + mid;
        let Some(end) = rest[mid..].find(')') else {
            break;
        };
        let end = mid + end;
        segs.extend(inline(&rest[..open]));
        let label = &rest[open + 1..mid];
        let url = &rest[mid + 2..end];
        let style = Style::new().add_modifier(Modifier::UNDERLINED);
        let mut label_segs = inline(label);
        for s in &mut label_segs {
            s.style = style;
        }
        segs.extend(label_segs);
        if !url.is_empty() && url != label {
            segs.push(seg(&format!(" <{url}>"), DIM));
        }
        rest = &rest[end + 1..];
    }
    segs.extend(inline(rest));
    segs
}

/// Word-wraps styled segments at `width`, keeping styles. A word longer
/// than a line is cut.
fn wrap_segs(segs: Vec<Seg>, width: usize, indent: &str) -> Vec<Line<'static>> {
    let room = width.saturating_sub(indent.width()).max(8);
    let mut words: Vec<Seg> = Vec::new();
    for s in segs {
        for (i, word) in s.text.split(' ').enumerate() {
            if i > 0 {
                words.push(seg(" ", Style::new()));
            }
            if !word.is_empty() {
                words.push(Seg {
                    text: word.to_string(),
                    style: s.style,
                });
            }
        }
    }
    let mut lines: Vec<Line<'static>> = Vec::new();
    let mut cur: Vec<Span<'static>> = Vec::new();
    let mut used = 0usize;
    let push_line = |cur: &mut Vec<Span<'static>>, lines: &mut Vec<Line<'static>>| {
        let mut spans = Vec::new();
        if !indent.is_empty() {
            spans.push(Span::raw(indent.to_string()));
        }
        spans.append(cur);
        lines.push(Line::from(spans));
        cur.clear();
    };
    let mut pending_space = false;
    for w in words {
        let is_space = w.text == " ";
        if is_space {
            pending_space = !cur.is_empty();
            continue;
        }
        let word = truncate(&w.text, room);
        let need = word.width() + usize::from(pending_space && used > 0);
        if used > 0 && used + need > room {
            push_line(&mut cur, &mut lines);
            used = 0;
        }
        if used > 0 && pending_space {
            cur.push(Span::raw(" "));
            used += 1;
        }
        pending_space = false;
        used += word.width();
        cur.push(Span::styled(word, w.style));
    }
    if !cur.is_empty() || lines.is_empty() {
        push_line(&mut cur, &mut lines);
    }
    lines
}

fn table_row(line: &str) -> Vec<String> {
    line.trim()
        .trim_matches('|')
        .split('|')
        .map(|c| c.trim().to_string())
        .collect()
}

fn is_separator(cells: &[String]) -> bool {
    !cells.is_empty()
        && cells
            .iter()
            .all(|c| !c.is_empty() && c.chars().all(|ch| matches!(ch, '-' | ':' | ' ')))
}

/// Renders one comment body as chat lines at `width`, every line prefixed
/// with `indent`. Handles headings, emphasis, lists, quotes, links,
/// tables and fenced code (one flat color, no syntax highlighting).
pub fn md_lines(body: &str, width: usize, indent: &str) -> Vec<Line<'static>> {
    let clean = strip_html(&strip_escapes(body));
    let raw: Vec<&str> = clean.lines().collect();
    let mut out: Vec<Line<'static>> = Vec::new();
    let mut i = 0;
    let mut fence = false;
    while i < raw.len() {
        let line = raw[i];
        let trimmed = line.trim();
        if trimmed.starts_with("```") {
            fence = !fence;
            i += 1;
            continue;
        }
        if fence {
            out.push(Line::styled(
                format!(
                    "{indent}{}",
                    truncate(line, width.saturating_sub(indent.width()))
                ),
                CODE_BLOCK,
            ));
            i += 1;
            continue;
        }
        if trimmed.is_empty() {
            out.push(Line::raw(""));
            i += 1;
            continue;
        }
        if trimmed.starts_with('|') && trimmed.matches('|').count() >= 2 {
            // A table block: column widths from every row.
            let mut rows: Vec<Vec<String>> = Vec::new();
            let mut j = i;
            while j < raw.len() && raw[j].trim().starts_with('|') {
                let cells = table_row(raw[j]);
                if !is_separator(&cells) {
                    rows.push(cells);
                }
                j += 1;
            }
            let cols = rows.iter().map(Vec::len).max().unwrap_or(0);
            let mut widths = vec![0usize; cols];
            for r in &rows {
                for (c, txt) in r.iter().enumerate() {
                    widths[c] = widths[c].max(txt.width());
                }
            }
            for r in rows {
                let mut text = String::new();
                for (c, txt) in r.iter().enumerate() {
                    if c > 0 {
                        text.push_str("  ");
                    }
                    text.push_str(&cell(txt, widths[c]));
                }
                out.extend(wrap_segs(links(&text), width, indent));
            }
            i = j;
            continue;
        }
        let hashes = trimmed.chars().take_while(|c| *c == '#').count();
        if (1..=6).contains(&hashes) && trimmed[hashes..].starts_with(' ') {
            let text = trimmed[hashes..].trim();
            let style = BOLD.patch(fg(ACCENT));
            let mut segs = links(text);
            for s in &mut segs {
                s.style = style;
            }
            out.extend(wrap_segs(segs, width, indent));
            i += 1;
            continue;
        }
        if let Some(rest) = trimmed.strip_prefix('>') {
            let mut segs = links(rest.trim());
            for s in &mut segs {
                s.style = DIM;
            }
            out.extend(wrap_segs(segs, width, &format!("{indent}> ")));
            i += 1;
            continue;
        }
        let list_prefix = ["- ", "* ", "+ "]
            .iter()
            .find_map(|p| trimmed.strip_prefix(p).map(|_| ("• ".to_string(), p.len())));
        let numbered = {
            let digits: usize = trimmed.chars().take_while(char::is_ascii_digit).count();
            (digits > 0 && trimmed[digits..].starts_with(". "))
                .then(|| format!("{}. ", &trimmed[..digits]))
        };
        if let Some((bullet, n)) = list_prefix {
            let text = &trimmed[n..];
            out.extend(wrap_segs(links(text), width, &format!("{indent}{bullet}")));
            i += 1;
            continue;
        }
        if let Some(num) = numbered {
            let text = &trimmed[num.len()..];
            out.extend(wrap_segs(links(text), width, &format!("{indent}{num}")));
            i += 1;
            continue;
        }
        out.extend(wrap_segs(links(trimmed), width, indent));
        i += 1;
    }
    while out
        .last()
        .is_some_and(|l| l.spans.iter().all(|s| s.content.trim().is_empty()))
    {
        out.pop();
    }
    if out.is_empty() {
        out.push(Line::styled(format!("{indent}(empty)"), DIM));
    }
    out
}

#[cfg(test)]
mod unit {
    use super::*;

    #[test]
    fn plain_body_survives() {
        let lines = md_lines("POISONBODY text", 80, "  ");
        let joined: Vec<String> = lines
            .iter()
            .map(|l| l.spans.iter().map(|s| s.content.as_ref()).collect())
            .collect();
        assert_eq!(joined, ["  POISONBODY text"]);
    }
}
