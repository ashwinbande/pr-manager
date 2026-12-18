//! Validation of hook command text, notify text and cron expressions
//! (Go: `internal/config/command_*.go`, `notify_plain.go`, `internal/cronparse`).

pub const PLACEHOLDERS: &[&str] = &[
    "event",
    "pr_url",
    "pr_number",
    "title",
    "repo",
    "feature",
    "reviewer",
    "reviewers",
    "failing_checks",
    "unresolved_count",
    "waiting",
    "status",
    "stack_position",
    "blocked_by",
    "config_dir",
    "from_status",
    "to_status",
    "feature_pr_count",
    "feature_open_count",
    "feature_merged_count",
    "prs",
    "schedule_name",
    "author",
];

pub const ENV_VARS: &[&str] = &[
    "PR_MANAGER_EVENT",
    "PR_MANAGER_PR_URL",
    "PR_MANAGER_PR_NUMBER",
    "PR_MANAGER_TITLE",
    "PR_MANAGER_REPO",
    "PR_MANAGER_FEATURE",
    "PR_MANAGER_REVIEWER",
    "PR_MANAGER_REVIEWERS",
    "PR_MANAGER_FAILING_CHECKS",
    "PR_MANAGER_UNRESOLVED_COUNT",
    "PR_MANAGER_WAITING_HOURS",
    "PR_MANAGER_STATUS",
    "PR_MANAGER_STACK_POSITION",
    "PR_MANAGER_BLOCKED_BY",
    "PR_MANAGER_CONFIG_DIR",
    "PR_MANAGER_FROM_STATUS",
    "PR_MANAGER_TO_STATUS",
    "PR_MANAGER_FEATURE_PR_COUNT",
    "PR_MANAGER_FEATURE_OPEN_COUNT",
    "PR_MANAGER_FEATURE_MERGED_COUNT",
    "PR_MANAGER_PRS",
    "PR_MANAGER_SCHEDULE_NAME",
    "PR_MANAGER_AUTHOR",
    "PR_MANAGER_SCOPE",
];

/// Global-only: fired by the daemon's review discovery, bound in config.yaml hooks.
pub const REVIEW_EVENT: &str = "review_requested";

pub const PR_EVENTS: &[&str] = &[
    "pr_added",
    "pr_merged",
    "pr_closed",
    "draft_entered",
    "ready_for_review",
    "new_commits",
    "pr_conflicted",
    "conflict_resolved",
    "ci_failed",
    "ci_pending",
    "ci_passed",
    "review_approved",
    "review_changes_requested",
    "review_commented",
    "review_dismissed",
    "reviewer_requested",
    "reviewer_removed",
    "new_unresolved_comment",
    "threads_resolved",
    "became_stack_blocked",
    "stack_unblocked",
    "ready_to_merge",
    "title_changed",
    "base_retargeted",
    "self_reviewed",
    "team_asked",
    "reminder_due",
    "status_changed",
    "review_requested",
];

pub const FEATURE_EVENTS: &[&str] = &[
    "all_ci_passed",
    "all_approved",
    "all_ready_to_merge",
    "all_self_reviewed",
    "all_team_asked",
    "feature_completed",
    "any_ci_failed",
    "any_changes_requested",
    "any_conflict",
];

pub fn is_valid_var_key(key: &str) -> bool {
    !key.is_empty()
        && key
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'-')
}

pub fn var_env_name(key: &str) -> String {
    format!(
        "PR_MANAGER_VAR_{}",
        key.replace('-', "_").to_ascii_uppercase()
    )
}

#[derive(Clone, Copy, PartialEq)]
enum Quote {
    None,
    Single,
    Double,
}

fn known_tokens() -> String {
    let t: Vec<String> = PLACEHOLDERS
        .iter()
        .map(|p| format!("{{{{{p}}}}}"))
        .collect();
    t.join(", ")
}

/// `$PR_MANAGER_X` or `${PR_MANAGER_X}` at the start of `s`: (name, byte length).
pub(crate) fn env_ref(s: &[u8]) -> Option<(String, usize)> {
    if s.starts_with(b"${PR_MANAGER_") {
        let end = s.iter().position(|c| *c == b'}')?;
        return Some((String::from_utf8_lossy(&s[2..end]).into(), end + 1));
    }
    if !s.starts_with(b"$PR_MANAGER_") {
        return None;
    }
    let end = 1 + s[1..]
        .iter()
        .take_while(|c| c.is_ascii_uppercase() || c.is_ascii_digit() || **c == b'_')
        .count();
    Some((String::from_utf8_lossy(&s[1..end]).into(), end))
}

fn find(hay: &[u8], needle: &[u8]) -> Option<usize> {
    hay.windows(needle.len()).position(|w| w == needle)
}

pub(crate) struct Heredoc {
    pub(crate) start: usize,
    pub(crate) end: usize,
    pub(crate) delim: String,
}

/// Heredoc bodies of `cmd`, found with the same line scan as Go.
pub(crate) fn heredocs(cmd: &[u8]) -> Vec<Heredoc> {
    let mut out = Vec::new();
    let mut pending: std::collections::VecDeque<(Vec<u8>, bool)> = Default::default();
    let mut body_start = None;
    let mut state = Quote::None;
    let mut pos = 0;
    while pos <= cmd.len() {
        let stop = cmd[pos..]
            .iter()
            .position(|c| *c == b'\n')
            .map_or(cmd.len(), |i| pos + i);
        let next = stop + 1;
        let line = &cmd[pos..stop];
        if let Some((delim, strip_tabs)) = pending.front() {
            let mut cand = line;
            while let [rest @ .., b' ' | b'\t'] = cand {
                cand = rest;
            }
            if *strip_tabs {
                while let [b'\t', rest @ ..] = cand {
                    cand = rest;
                }
            }
            if cand == delim.as_slice() {
                out.push(Heredoc {
                    start: body_start.unwrap_or(pos),
                    end: pos,
                    delim: String::from_utf8_lossy(delim).into(),
                });
                pending.pop_front();
                body_start = (!pending.is_empty()).then_some(next);
            }
            pos = next;
            continue;
        }
        let mut i = 0;
        while i < line.len() {
            let c = line[i];
            match (state, c) {
                (Quote::Single, b'\'') | (Quote::Double, b'"') => state = Quote::None,
                (Quote::Double, b'\\') | (Quote::None, b'\\') => i += 1,
                (Quote::Single | Quote::Double, _) => {}
                (Quote::None, b'\'') => state = Quote::Single,
                (Quote::None, b'"') => state = Quote::Double,
                (Quote::None, b'$') if line[i..].starts_with(b"$((") => {
                    let mut depth = 0;
                    let mut j = i;
                    while j < line.len() {
                        match line[j] {
                            b'(' => depth += 1,
                            b')' => {
                                depth -= 1;
                                if depth == 0 {
                                    j += 1;
                                    break;
                                }
                            }
                            _ => {}
                        }
                        j += 1;
                    }
                    i = j;
                    continue;
                }
                (Quote::None, b'<') if line[i..].starts_with(b"<<") => {
                    if let Some((delim, strip, width)) = heredoc_opener(&line[i..]) {
                        pending.push_back((delim, strip));
                        i += width;
                        continue;
                    }
                }
                _ => {}
            }
            i += 1;
        }
        if !pending.is_empty() {
            body_start = Some(next);
        }
        pos = next;
    }
    if let (Some((delim, _)), Some(start)) = (pending.front(), body_start) {
        out.push(Heredoc {
            start,
            end: cmd.len(),
            delim: String::from_utf8_lossy(delim).into(),
        });
    }
    out
}

fn heredoc_opener(s: &[u8]) -> Option<(Vec<u8>, bool, usize)> {
    let mut j = 2;
    let strip = s.get(j) == Some(&b'-');
    j += usize::from(strip);
    while matches!(s.get(j), Some(b' ' | b'\t')) {
        j += 1;
    }
    if let Some(q @ (b'\'' | b'"')) = s.get(j).copied() {
        j += 1;
        let close = s[j..].iter().position(|c| *c == q).filter(|i| *i > 0)?;
        return Some((s[j..j + close].to_vec(), strip, j + close + 1));
    }
    let start = j;
    while s
        .get(j)
        .is_some_and(|c| c.is_ascii_alphanumeric() || b"_-.".contains(c))
    {
        j += 1;
    }
    (j > start).then(|| (s[start..j].to_vec(), strip, j))
}

/// Problems in a shell command template; empty means it may be stored.
pub fn scan_command(command: &str) -> Vec<String> {
    let cmd = command.as_bytes();
    let text = |r: std::ops::Range<usize>| String::from_utf8_lossy(&cmd[r]).into_owned();
    let docs = heredocs(cmd);
    let mut problems = Vec::new();
    let mut state = Quote::None;
    let mut i = 0;
    while i < cmd.len() {
        if let Some(hd) = docs.iter().find(|h| i >= h.start && i < h.end) {
            if cmd[i..].starts_with(b"{{") {
                let end = find(&cmd[i + 2..hd.end.max(i + 2)], b"}}").map_or(hd.end, |c| i + 4 + c);
                problems.push(format!("placeholder {} inside heredoc body (delimiter {:?}) in command {command:?} is rejected: placeholders must not appear in heredoc bodies", text(i..end), hd.delim));
                i = end.max(i + 1);
                continue;
            }
            if let Some((name, len)) = env_ref(&cmd[i..]).filter(|(_, len)| i + len <= hd.end) {
                problems.push(format!("environment variable ${name} inside heredoc body (delimiter {:?}) in command {command:?} is rejected: PR_MANAGER_* references must not appear in heredoc bodies", hd.delim));
                i += len;
                continue;
            }
            i += 1;
            continue;
        }
        if cmd[i..].starts_with(b"{{") {
            let Some(close) = find(&cmd[i + 2..], b"}}") else {
                problems.push(format!(
                    "unterminated placeholder {:?} in command {command:?}",
                    text(i..cmd.len())
                ));
                break;
            };
            let end = i + close + 4;
            let token = text(i..end);
            let inner = text(i + 2..i + 2 + close);
            let inner = inner.trim();
            if state != Quote::None {
                let name = if state == Quote::Single {
                    "single"
                } else {
                    "double"
                };
                problems.push(format!("placeholder {token} must not be quoted (in {name} quotes) in command {command:?}; use it bare or use the matching $PR_MANAGER_* environment variable inside quotes"));
            } else if inner.is_empty() {
                problems.push(format!("empty placeholder {token} in command {command:?}"));
            } else if let Some(key) = inner.strip_prefix("vars.") {
                if !is_valid_var_key(key) {
                    problems.push(format!("invalid vars placeholder {token} in command {command:?} (want {{{{vars.<key>}}}} with key characters [A-Za-z0-9_-])"));
                }
            } else if !PLACEHOLDERS.contains(&inner) {
                problems.push(format!(
                    "unknown placeholder {token} in command {command:?} (known placeholders: {})",
                    known_tokens()
                ));
            }
            i = end;
            continue;
        }
        if cmd[i] == b'$'
            && state != Quote::Single
            && let Some((name, len)) = env_ref(&cmd[i..])
        {
            let var_suffix = name.strip_prefix("PR_MANAGER_VAR_");
            match var_suffix {
                    Some(k) if !k.is_empty() && k.bytes().all(|c| c.is_ascii_uppercase() || c.is_ascii_digit() || c == b'_') => {}
                    Some(_) => problems.push(format!("invalid environment variable ${name} in command {command:?} (want $PR_MANAGER_VAR_<KEY> with KEY upper-case letters, digits and underscores)")),
                    None if !ENV_VARS.contains(&name.as_str()) => problems.push(format!("unknown environment variable ${name} in command {command:?} (known variables: {})", ENV_VARS.join(", "))),
                    None => {}
                }
            i += len;
            continue;
        }
        match (state, cmd[i]) {
            (Quote::None | Quote::Double, b'\\') => {
                i += 2;
                continue;
            }
            (Quote::None, b'\'') => state = Quote::Single,
            (Quote::None, b'"') => state = Quote::Double,
            (Quote::Single, b'\'') | (Quote::Double, b'"') => state = Quote::None,
            _ => {}
        }
        i += 1;
    }
    match state {
        Quote::None => {}
        Quote::Single => problems.push(format!("unterminated single quote in command {command:?}")),
        Quote::Double => problems.push(format!("unterminated double quote in command {command:?}")),
    }
    problems
}

/// Problems in notify title/body text, where quotes and `$` are literal.
pub fn scan_plain_text(input: &str) -> Vec<String> {
    let mut problems = Vec::new();
    let mut rest = input;
    while let Some(open) = rest.find("{{") {
        rest = &rest[open..];
        let Some(close) = rest[2..].find("}}") else {
            problems.push(format!(
                "unterminated placeholder {rest:?} in notify text {input:?}"
            ));
            break;
        };
        let token = &rest[..close + 4];
        let inner = rest[2..2 + close].trim();
        if inner.is_empty() {
            problems.push(format!(
                "empty placeholder {token} in notify text {input:?}"
            ));
        } else if let Some(key) = inner.strip_prefix("vars.") {
            if !is_valid_var_key(key) {
                problems.push(format!("invalid vars placeholder {token} in notify text {input:?} (want {{{{vars.<key>}}}} with key characters [A-Za-z0-9_-])"));
            }
        } else if !PLACEHOLDERS.contains(&inner) {
            problems.push(format!(
                "unknown placeholder {token} in notify text {input:?} (known placeholders: {})",
                known_tokens()
            ));
        }
        rest = &rest[close + 4..];
    }
    problems
}

/// Checks a schedule cron expression and its optional zone. Same rules as
/// `cron::parse`, so the editor and the daemon agree.
pub fn validate_cron(expr: &str, tz: &str) -> Result<(), String> {
    crate::cron::parse(expr, tz).map(|_| ())
}

/// Go's `time.ParseDuration` acceptance, for schedule `expiry` values.
/// Returns whether the duration is zero.
pub(crate) fn parse_expiry(input: &str) -> Option<bool> {
    if input == "0" {
        return Some(true);
    }
    let mut rest = input.strip_prefix('+').unwrap_or(input);
    if rest.is_empty() || rest.starts_with('-') {
        return None;
    }
    let mut zero = true;
    while !rest.is_empty() {
        let n = rest.find(|c: char| !c.is_ascii_digit() && c != '.')?;
        let amount: f64 = rest[..n].parse().ok()?;
        zero &= amount == 0.0;
        rest = &rest[n..];
        let unit = ["ns", "us", "µs", "μs", "ms", "s", "m", "h"]
            .into_iter()
            .find(|u| rest.starts_with(u))?;
        rest = &rest[unit.len()..];
    }
    Some(zero)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn commands() {
        for ok in [
            "echo {{pr_url}}",
            "echo \"$PR_MANAGER_TITLE\" {{vars.a-b}}",
            "echo '$PR_MANAGER_NOPE'",
            "echo $((1<<2)) {{repo}}",
            "cat <<EOF\nplain\nEOF\necho {{repo}}",
        ] {
            assert_eq!(scan_command(ok), Vec::<String>::new(), "{ok}");
        }
        for bad in [
            "echo '{{title}}'",
            "echo \"{{title}}\"",
            "echo {{nope}}",
            "echo $PR_MANAGER_NOPE",
            "echo {{repo",
            "echo 'open",
            "cat <<EOF\n{{title}}\nEOF",
            "cat <<-'E'\n\t$PR_MANAGER_TITLE\n\tE",
        ] {
            assert!(!scan_command(bad).is_empty(), "{bad}");
        }
    }

    #[test]
    fn cron() {
        for ok in [
            "0 9 * * 1-5",
            "*/15 * * * *",
            "@daily",
            "0 0 1 jan mon",
            "5,10 1-3/2 * * ?",
        ] {
            assert!(validate_cron(ok, "").is_ok(), "{ok}");
        }
        for bad in [
            "",
            "* * * *",
            "61 * * * *",
            "@every 1h",
            "TZ=UTC * * * * *",
            "* * * * * *",
            "*/0 * * * *",
        ] {
            assert!(validate_cron(bad, "").is_err(), "{bad}");
        }
        assert!(validate_cron("0 9 * * *", "Asia/Kolkata").is_ok());
        assert!(validate_cron("0 9 * * *", "Mars/Base").is_err());
        assert_eq!(parse_expiry("1h30m"), Some(false));
        assert_eq!(parse_expiry("0s"), Some(true));
        assert_eq!(parse_expiry("-1h"), None);
        assert_eq!(parse_expiry("soon"), None);
    }
}
