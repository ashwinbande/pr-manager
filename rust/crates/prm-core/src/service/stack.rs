//! Stack numbering and the locked-document steps of adding a PR
//! (Go: `internal/core/pr.go`, `nodes.go`).

use super::pr::{AddOptions, pr_entry, url_error};
use super::*;
use chrono::Duration as Span;
use std::collections::HashMap;

/// Validated URLs of one add, in input order.
pub(super) struct AddSet {
    pub canonicals: Vec<String>,
    /// Repos of the new URLs, for the config auto-append.
    pub repos: Vec<String>,
    pub is_new: HashMap<String, bool>,
}

pub(super) fn classify(
    tracking: &Value,
    target: &str,
    urls: &[String],
    allow_same: bool,
) -> Result<AddSet> {
    let mut set = AddSet {
        canonicals: vec![],
        repos: vec![],
        is_new: HashMap::new(),
    };
    for raw in urls {
        let Some((repo, _, canonical)) = crate::parse_pr_url(raw) else {
            return Err(Error::usage(
                "invalid_pr_url",
                url_error(raw),
                "URLs must look like https://github.com/<owner>/<repo>/pull/<number>",
            ));
        };
        if set.is_new.contains_key(&canonical) {
            return Err(Error::usage(
                "invalid_pr_url",
                format!("PR URL {canonical} given more than once"),
                "Pass each URL once; the add is atomic so nothing was added",
            ));
        }
        match find_pr(tracking, &canonical)
            .map(|(fi, _)| str_of(&features_of(tracking)[fi], "name"))
        {
            None => {
                set.repos.push(repo);
                set.is_new.insert(canonical.clone(), true);
            }
            Some(owner) if owner == target && allow_same => {
                set.is_new.insert(canonical.clone(), false);
            }
            Some(owner) => {
                return Err(Error::usage(
                    "duplicate_pr_url",
                    format!("PR URL {canonical} is already tracked in feature {owner:?}"),
                    "A PR lives in exactly one feature; untrack it there or move it with 'pr-manager pr move-feature'",
                ));
            }
        }
        set.canonicals.push(canonical);
    }
    Ok(set)
}

pub(super) fn validate_explicit_stack(
    stack: Option<i64>,
    set: &AddSet,
    feature_name: &str,
    feature: &Value,
) -> Result<()> {
    let err = |m: String, hint: &str| Err(Error::usage("invalid_stack_position", m, hint));
    let Some(n) = stack.filter(|n| *n != 0) else {
        return Ok(());
    };
    if n < 0 {
        return err(
            format!("stack position {n} is invalid"),
            "Use --stack 0 for independent, or a positive 1-based position",
        );
    }
    let [url] = set.canonicals.as_slice() else {
        return err(
            "--stack <n> with n >= 1 requires exactly one PR URL".into(),
            "Pass a single URL with --stack, use --stack 0 for independent, or omit --stack to determine stacks from base branches",
        );
    };
    if !set.is_new[url] {
        return err(
            format!("{url} is already tracked in feature {feature_name:?}"),
            "Use 'pr-manager pr stack <PRREF> <position>' to move an already-tracked PR",
        );
    }
    let repo = crate::repo_and_number(url).0;
    let numbered = seq_of(feature, "prs")
        .iter()
        .map(|p| pr_entry("", p))
        .filter(|p| p.repo == repo && p.stack > 0)
        .count() as i64;
    if n > numbered + 1 {
        return err(
            format!(
                "stack position {n} out of range 1..{} for {repo} in feature {feature_name:?}",
                numbered + 1
            ),
            "Positions are 1-based among the numbered PRs; --stack 0 adds independent PRs",
        );
    }
    Ok(())
}

pub(super) fn resolve_snooze(
    opts: &AddOptions,
    now: DateTime<Utc>,
) -> Result<Option<DateTime<Utc>>> {
    match (opts.snooze_for, opts.snooze_until) {
        (Some(_), Some(_)) => Err(Error::usage(
            "usage_error",
            "pass exactly one of snooze duration or snooze until",
            "Use --snooze <duration> or --snooze-until <RFC3339>, not both",
        )),
        (Some(d), None) if d <= Span::zero() => Err(Error::usage(
            "invalid_duration",
            format!(
                "invalid snooze duration {}s: must be positive",
                d.num_seconds()
            ),
            "Use e.g. --snooze 24h",
        )),
        (Some(d), None) => Ok(Some(now + d)),
        (None, Some(t)) if t.timestamp() <= now.timestamp() => Err(Error::usage(
            "invalid_snooze",
            format!(
                "snooze until {} is not in the future",
                t.to_rfc3339_opts(SecondsFormat::Secs, true)
            ),
            "Pick a future time, or use --snooze <duration>",
        )),
        (None, t) => Ok(t),
    }
}

// --- locked-document helpers ------------------------------------------------

#[derive(Clone)]
pub(super) struct Member {
    pub idx: usize,
    /// `None` when the stack key is missing or invalid.
    pub stack: Option<i64>,
    url: String,
}

pub(super) fn group(doc: &Doc, fi: usize, repo: &str) -> Vec<Member> {
    seq_of(&features_of(doc.value())[fi], "prs")
        .iter()
        .enumerate()
        .filter(|(_, p)| crate::parse_pr_url(str_of(p, "url")).is_some_and(|x| x.0 == repo))
        .map(|(idx, p)| Member {
            idx,
            stack: p.get("stack").and_then(Value::as_i64).filter(|s| *s >= 0),
            url: str_of(p, "url").into(),
        })
        .collect()
}

/// Non-independent members: positive stacks ascending, then missing ones in file order.
pub(super) fn numbered(members: &[Member]) -> Vec<Member> {
    let mut out: Vec<Member> = members
        .iter()
        .filter(|m| m.stack != Some(0))
        .cloned()
        .collect();
    out.sort_by_key(|m| (m.stack.is_none(), m.stack));
    out
}

pub(super) fn set_stack_value(doc: &mut Doc, fi: usize, pi: usize, n: i64) -> Result<()> {
    let path = [K("features"), I(fi), K("prs"), I(pi)];
    if yamledit::get(doc.value(), &path)
        .and_then(|p| p.get("stack"))
        .and_then(Value::as_i64)
        == Some(n)
    {
        return Ok(());
    }
    edit(doc.set(&path, "stack", Y::Int(n), PR_ORDER))
}

pub(super) fn renumber(doc: &mut Doc, fi: usize, repo: &str) -> Result<()> {
    for (i, m) in numbered(&group(doc, fi, repo)).iter().enumerate() {
        set_stack_value(doc, fi, m.idx, i as i64 + 1)?;
    }
    Ok(())
}

fn append_pr(doc: &mut Doc, fi: usize, url: &str, stack: i64) -> Result<usize> {
    let path = [K("features"), I(fi), K("prs")];
    if !yamledit::get(doc.value(), &path).is_some_and(Value::is_sequence) {
        edit(doc.set(&path[..2], "prs", Y::Seq(vec![]), FEATURE_ORDER))?;
    }
    let active = [("url", s(url)), ("stack", Y::Int(stack))];
    let y = Y::Map(
        active
            .iter()
            .map(|(k, v)| (k.to_string(), v.clone()))
            .collect(),
    );
    edit(doc.push(&path, y, Some(&new_entry_text(PR_ORDER, &active))))?;
    Ok(seq_of(&features_of(doc.value())[fi], "prs").len() - 1)
}

/// Lays `ordered` over the file slots it already occupies and numbers it 1..N.
pub(super) fn lay_out(doc: &mut Doc, fi: usize, ordered: &[usize]) -> Result<Vec<usize>> {
    let mut slots = ordered.to_vec();
    slots.sort();
    let len = seq_of(&features_of(doc.value())[fi], "prs").len();
    let mut perm: Vec<usize> = (0..len).collect();
    for (slot, idx) in slots.iter().zip(ordered) {
        perm[*slot] = *idx;
    }
    edit(doc.reorder(&[K("features"), I(fi), K("prs")], &perm))?;
    for (i, slot) in slots.iter().enumerate() {
        set_stack_value(doc, fi, *slot, i as i64 + 1)?;
    }
    Ok(slots)
}

/// Appends `url` and numbers it at `at` within `base`. Returns its final index.
fn insert_in_order(
    doc: &mut Doc,
    fi: usize,
    url: &str,
    base: &[Member],
    at: usize,
) -> Result<usize> {
    let new = append_pr(doc, fi, url, 0)?;
    let mut ordered: Vec<usize> = base.iter().map(|m| m.idx).collect();
    ordered.insert(at, new);
    Ok(lay_out(doc, fi, &ordered)?[at])
}

pub(super) fn insert_new_pr(
    doc: &mut Doc,
    fi: usize,
    url: &str,
    opts: &AddOptions,
    heads: &HashMap<String, String>,
) -> Result<usize> {
    let repo = crate::repo_and_number(url).0;
    let members = group(doc, fi, &repo);
    let order = numbered(&members);
    match opts.stack {
        Some(0) => append_pr(doc, fi, url, 0),
        Some(n) => {
            if n < 1 || n as usize > order.len() + 1 {
                return Err(Error::usage(
                    "invalid_stack_position",
                    format!(
                        "stack position {n} out of range 1..{} for {repo}",
                        order.len() + 1
                    ),
                    "Positions are 1-based among the numbered PRs in the feature+repo group",
                ));
            }
            insert_in_order(doc, fi, url, &order, n as usize - 1)
        }
        None => {
            let base = opts
                .branches
                .get(url)
                .map(|b| b.base.as_str())
                .unwrap_or("");
            let sibling = members.iter().find(|m| {
                !base.is_empty() && heads.get(&canonical_of(&m.url)).is_some_and(|h| h == base)
            });
            let Some(sibling) = sibling else {
                return append_pr(doc, fi, url, 0);
            };
            match order.iter().position(|m| m.idx == sibling.idx) {
                Some(i) => insert_in_order(doc, fi, url, &order, i + 1),
                // An independent sibling is promoted directly below the new PR.
                None => {
                    let mut with = order.clone();
                    with.push(sibling.clone());
                    let n = with.len();
                    insert_in_order(doc, fi, url, &with, n)
                }
            }
        }
    }
}

pub(super) fn apply_marks(
    doc: &mut Doc,
    path: &[Seg],
    opts: &AddOptions,
    snooze: Option<DateTime<Utc>>,
    now: DateTime<Utc>,
) -> Result<()> {
    if opts.self_reviewed {
        edit(doc.set(path, "self_reviewed_at", timestamp(now), PR_ORDER))?;
    }
    if let Some(until) = snooze {
        edit(doc.set(path, "snoozed_until", timestamp(until), PR_ORDER))?;
    }
    Ok(())
}
