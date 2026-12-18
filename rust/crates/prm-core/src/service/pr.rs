//! PR-entry operations (Go: `internal/core/pr.go`, `nodes.go`, `one_command.go`).

use super::stack::*;
use super::*;
use chrono::Duration as Span;
use std::collections::{BTreeMap, HashMap};

/// A PR reference: a full URL, `owner/repo#n`, or `n` with `repo` set.
#[derive(Debug, Default, Clone)]
pub struct PrRef {
    pub raw: String,
    pub repo: String,
}

impl PrRef {
    pub fn url(raw: impl Into<String>) -> PrRef {
        PrRef {
            raw: raw.into(),
            repo: String::new(),
        }
    }
}

/// One tracked PR entry, as Go's `core.PR` JSON.
#[derive(Debug, Clone, Default, Serialize)]
pub struct PrEntry {
    pub url: String,
    pub repo: String,
    pub number: i64,
    pub stack: i64,
    pub feature: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub self_reviewed_at: Option<crate::Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team_asked_at: Option<crate::Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub snoozed_until: Option<crate::Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub reminder: Option<crate::Reminder>,
}

#[derive(Debug, Default, Serialize)]
pub struct PrResult {
    pub pr: PrEntry,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

#[derive(Debug, Serialize)]
pub struct MoveResult {
    pub pr: PrEntry,
    pub from_feature: String,
    pub to_feature: String,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

#[derive(Debug, Serialize)]
pub struct StackResult {
    pub pr: PrEntry,
    pub feature: String,
    pub repo: String,
    pub stack: Vec<PrEntry>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

/// Base and head branch of a PR, fetched from GitHub by the caller.
#[derive(Debug, Clone, Default)]
pub struct Branches {
    pub base: String,
    pub head: String,
}

/// Options shared by `add_prs` and `create_feature`.
#[derive(Debug, Default, Clone)]
pub struct AddOptions {
    pub vars: Vec<VarAssignment>,
    /// `None`: decide from `branches`. `Some(0)`: independent. `Some(n)`: position n.
    pub stack: Option<i64>,
    /// Keyed by canonical URL. A PR with no entry is added as independent.
    pub branches: HashMap<String, Branches>,
    pub hooks: Vec<HookSpec>,
    pub schedules: Vec<ScheduleSpec>,
    pub self_reviewed: bool,
    pub snooze_for: Option<Span>,
    pub snooze_until: Option<DateTime<Utc>>,
    /// `--hook`/`--schedule` was passed, even as an empty array.
    pub strict_add: bool,
    /// Copy the `defaults:` template onto the PRs. Only the CLI sets this.
    pub with_defaults: bool,
}

#[derive(Debug, Default, Serialize)]
pub struct AddResult {
    pub feature: String,
    pub added: Vec<PrEntry>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub warnings: Vec<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub vars_applied: BTreeMap<String, Vec<String>>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub hooks_applied: Vec<HookApplied>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub schedules_applied: Vec<ScheduleApplied>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub defaults_applied: BTreeMap<String, DefaultsApplied>,
}

pub(super) fn pr_entry(feature: &str, v: &Value) -> PrEntry {
    let url = str_of(v, "url").to_string();
    let (repo, number) = crate::repo_and_number(&url);
    PrEntry {
        repo,
        number,
        stack: v.get("stack").and_then(Value::as_i64).unwrap_or(0),
        feature: feature.into(),
        self_reviewed_at: time_of(v, "self_reviewed_at"),
        team_asked_at: time_of(v, "team_asked_at"),
        snoozed_until: time_of(v, "snoozed_until"),
        reminder: v
            .get("reminder")
            .filter(|r| r.is_mapping())
            .and_then(|r| crate::Reminder::deserialize(r).ok()),
        url,
    }
}

fn describe(feature: &str, url: &str) -> String {
    match crate::parse_pr_url(url) {
        Some((repo, n, _)) => format!("{repo}#{n} (feature {feature:?})"),
        None => format!("{url} (feature {feature:?})"),
    }
}

/// `owner/repo` that github.com accepts (Go: `core.ValidRepoName`).
pub fn valid_repo_name(name: &str) -> bool {
    crate::parse_pr_url(&format!("https://github.com/{name}/pull/1")).is_some()
}

pub(super) fn url_error(raw: &str) -> String {
    format!(
        "invalid PR URL {raw:?}: want https://github.com/<owner>/<repo>/pull/<number> (github.com only)"
    )
}

pub(super) fn resolve_in(tracking: &Value, r: &PrRef) -> Result<PrEntry> {
    let (raw, flag) = (r.raw.trim(), r.repo.trim());
    let invalid = |m: String, hint: &str| Error::usage("invalid_prref", m, hint);
    let all: Vec<PrEntry> = features_of(tracking)
        .iter()
        .flat_map(|f| {
            seq_of(f, "prs")
                .iter()
                .map(|p| pr_entry(str_of(f, "name"), p))
        })
        .collect();
    let parsed = |p: &PrEntry| crate::parse_pr_url(&p.url);
    let matching = |want: &dyn Fn(&str, i64) -> bool| -> Vec<&PrEntry> {
        all.iter()
            .filter(|p| parsed(p).is_some_and(|(repo, n, _)| want(&repo, n)))
            .collect()
    };
    let candidates = |list: &[&PrEntry]| {
        let mut c: Vec<String> = list.iter().map(|p| describe(&p.feature, &p.url)).collect();
        c.sort();
        c.join(", ")
    };
    let finish = |matches: Vec<&PrEntry>, repo: &str| match matches.len() {
        1 => Ok(matches[0].clone()),
        0 => {
            let in_repo: Vec<String> = matching(&|r, _| r == repo)
                .iter()
                .map(|p| describe(&p.feature, &p.url))
                .collect();
            let mut msg = format!("no tracked PR matches {raw:?}");
            if !in_repo.is_empty() {
                msg += &format!("; candidates: {}", in_repo.join(", "));
            } else if !all.is_empty() {
                let every: Vec<String> = all.iter().map(|p| describe(&p.feature, &p.url)).collect();
                msg += &format!("; candidates: {}", every.join(", "));
            } else {
                msg += "; no PRs are tracked yet";
            }
            Err(Error::usage(
                "pr_not_found",
                msg,
                "Track it first with 'pr-manager pr add <url> --feature <name>' or check 'pr-manager feature list'",
            ))
        }
        _ => Err(Error::usage(
            "ambiguous_prref",
            format!(
                "PRREF {raw:?} is ambiguous; candidates: {}",
                candidates(&matches)
            ),
            "Disambiguate with a full URL or owner/repo#number",
        )),
    };
    let wrong_flag = |repo: &str| {
        invalid(
            format!("PRREF {raw:?} is for repo {repo} but --repo {flag} was given"),
            "",
        )
    };
    if raw.is_empty() {
        return Err(invalid(
            "empty PR reference".into(),
            "Use a full URL, owner/repo#number, or a number with --repo owner/repo",
        ));
    }
    if raw.contains("://") {
        let Some((repo, number, _)) = crate::parse_pr_url(raw) else {
            return Err(invalid(
                url_error(raw)
                    .trim_end_matches(" (github.com only)")
                    .to_string(),
                "URLs must look like https://github.com/<owner>/<repo>/pull/<number>",
            ));
        };
        if !flag.is_empty() && flag != repo {
            return Err(wrong_flag(&repo));
        }
        return finish(matching(&|r, n| r == repo && n == number), &repo);
    }
    if let Some((left, num)) = raw.split_once('#').filter(|(_, n)| !n.contains('#')) {
        if !valid_repo_name(left) {
            return Err(invalid(
                format!("invalid PR reference {raw:?}: want <owner>/<repo>#<number>"),
                "Example: owner/my-app#7002",
            ));
        }
        let Some(number) = num.parse::<i64>().ok().filter(|n| *n > 0) else {
            return Err(invalid(
                format!("invalid PR reference {raw:?}: {num:?} is not a positive PR number"),
                "",
            ));
        };
        if !flag.is_empty() && flag != left {
            return Err(wrong_flag(left));
        }
        return finish(matching(&|r, n| r == left && n == number), left);
    }
    if !raw.contains('#') && raw.bytes().all(|b| b.is_ascii_digit()) {
        let Some(number) = raw.parse::<i64>().ok().filter(|n| *n > 0) else {
            return Err(invalid(
                format!("invalid PR reference {raw:?}: not a positive PR number"),
                "",
            ));
        };
        if flag.is_empty() {
            let mut msg =
                format!("PRREF {raw:?} is a bare PR number and needs --repo <owner>/<repo>");
            let matches = matching(&|_, n| n == number);
            if !matches.is_empty() {
                msg += &format!("; candidates: {}", candidates(&matches));
            }
            return Err(invalid(
                msg,
                "Pass --repo <owner>/<repo> with the number, or use owner/repo#number / a full URL",
            ));
        }
        if !valid_repo_name(flag) {
            return Err(invalid(
                format!("invalid --repo {flag:?}: want <owner>/<repo>"),
                "",
            ));
        }
        return finish(matching(&|r, n| r == flag && n == number), flag);
    }
    Err(invalid(
        format!("invalid PR reference {raw:?}"),
        if raw.contains('#') {
            "Use a full URL, owner/repo#number, or a number with --repo owner/repo"
        } else {
            "Use a full URL, owner/repo#number, or a number with --repo <owner>/<repo>"
        },
    ))
}

impl Service {
    pub fn resolve(&self, r: &PrRef) -> Result<PrEntry> {
        resolve_in(&self.tracking()?, r)
    }

    /// Canonical URL -> head branch: `branches` first, then state.yaml snapshots.
    pub(super) fn heads(&self, opts: &AddOptions) -> HashMap<String, String> {
        let mut heads = HashMap::new();
        let state = std::fs::read_to_string(self.dir.join("state.yaml"))
            .ok()
            .and_then(|t| serde_norway::from_str::<Value>(&t).ok());
        if let Some(prs) = state.as_ref().and_then(|s| s.get("prs")?.as_mapping()) {
            for (url, entry) in prs {
                let head = entry
                    .get("snapshot")
                    .map_or("", |s| str_of(s, "headRefName"));
                if let (Some(url), false) = (url.as_str(), head.is_empty()) {
                    heads.insert(canonical_of(url), head.to_string());
                }
            }
        }
        for (url, b) in &opts.branches {
            if !b.head.is_empty() {
                heads.insert(url.clone(), b.head.clone());
            }
        }
        heads
    }

    /// Appends repos missing from config.yaml; returns one warning per repo added.
    pub(super) fn ensure_repos(&self, repos: &[String]) -> Result<Vec<String>> {
        let mut want: Vec<&String> = Vec::new();
        for r in repos {
            if !want.contains(&r) {
                want.push(r);
            }
        }
        let known = |v: &Value, r: &str| seq_of(v, "repos").iter().any(|c| str_of(c, "name") == r);
        let config = self.config()?;
        if want.iter().all(|r| known(&config, r)) {
            return Ok(vec![]);
        }
        self.update_config(|doc| {
            match doc.value().get("repos") {
                Some(v) if v.is_sequence() => {}
                None | Some(Value::Null) => edit(doc.set(&[], "repos", Y::Seq(vec![]), &[]))?,
                Some(_) => {
                    return Err(Error::usage(
                        "config_invalid",
                        "config.yaml: repos must be a list",
                        "Fix config.yaml; nothing was written",
                    ));
                }
            }
            let mut warnings = vec![];
            for r in want {
                if !known(doc.value(), r) {
                    let item = Y::Map(vec![
                        ("name".into(), s(r)),
                        ("require_ci".into(), Y::Bool(true)),
                    ]);
                    edit(doc.push(&[K("repos")], item, None))?;
                    warnings.push(format!("repo {r} added to config.yaml (require_ci: true)"));
                }
            }
            Ok(warnings)
        })
    }

    /// Adds PR URLs to a feature, all or none. With `gh` set and no explicit
    /// stack, new PRs' branches are fetched first to decide their position.
    pub fn add_prs(
        &self,
        feature: &str,
        urls: &[String],
        mut opts: AddOptions,
    ) -> Result<AddResult> {
        let feature = feature.trim();
        if feature.is_empty() {
            return Err(Error::usage(
                "usage_error",
                "pr add requires --feature <name>",
                "Pass --feature <name>; non-interactive runs have no feature picker",
            ));
        }
        let tr = self.tracking()?;
        let fi = feature_index(&tr, feature).ok_or_else(|| feature_not_found(feature, &tr))?;
        let target = &features_of(&tr)[fi];
        if is_archived(target) {
            return Err(Error::usage(
                "feature_archived",
                format!("feature {feature:?} is archived"),
                format!(
                    "Unarchive it with 'pr-manager feature unarchive \"{feature}\"' before adding PRs"
                ),
            ));
        }
        validate_assignments(&opts.vars)?;
        let extras = Extras::prepare(&opts, "pr")?;
        let strict = opts.strict_add
            || !extras.is_empty()
            || opts.self_reviewed
            || opts.snooze_for.is_some()
            || opts.snooze_until.is_some();
        let now = self.now();
        let snooze = resolve_snooze(&opts, now)?;
        let template = if opts.with_defaults {
            self.defaults_template()?
        } else {
            None
        };
        if urls.is_empty() {
            return Err(Error::usage(
                "usage_error",
                "no PR URLs given",
                "Pass at least one PR URL",
            ));
        }
        let allow_same = (!opts.vars.is_empty() || template.is_some()) && !strict;
        let set = classify(&tr, feature, urls, allow_same)?;
        validate_explicit_stack(opts.stack, &set, feature, target)?;
        let new: Vec<String> = set
            .canonicals
            .iter()
            .filter(|u| set.is_new[*u])
            .cloned()
            .collect();
        self.fetch_branches(&mut opts, &new);
        let heads = self.heads(&opts);
        let config = self.config()?;
        let check_collisions = |tracking: &Value, f: &Value| -> Result<()> {
            for url in &set.canonicals {
                let existing = find_pr(tracking, url)
                    .map(|(fi, pi)| &seq_of(&features_of(tracking)[fi], "prs")[pi]);
                let pr_vars = existing.map_or(&Value::Null, |p| &p["vars"]);
                check_var_collisions(&opts.vars, &[&config["vars"], &f["vars"], pr_vars])?;
            }
            Ok(())
        };
        check_collisions(&tr, target)?;
        extras.check_duplicates("feature", target)?;
        let warnings = self.ensure_repos(&set.repos)?;

        let (set, defaults_applied) = self.update_tracking(|doc| {
            let fresh = doc.value().clone();
            let fi =
                feature_index(&fresh, feature).ok_or_else(|| feature_not_found(feature, &fresh))?;
            let f = &features_of(&fresh)[fi];
            if is_archived(f) {
                return Err(Error::usage(
                    "feature_archived",
                    format!("feature {feature:?} is archived"),
                    format!("Unarchive it with 'pr-manager feature unarchive \"{feature}\"'"),
                ));
            }
            let set = classify(&fresh, feature, urls, allow_same)?;
            check_collisions(&fresh, f)?;
            extras.check_duplicates("feature", f)?;
            let mut applied = BTreeMap::new();
            for url in &set.canonicals {
                let pi = if set.is_new[url] {
                    insert_new_pr(doc, fi, url, &opts, &heads)?
                } else {
                    find_pr(doc.value(), url).ok_or_else(|| pr_gone(url))?.1
                };
                let path = [K("features"), I(fi), K("prs"), I(pi)];
                for a in &opts.vars {
                    set_var_on(doc, &path, "pr", "tracking", a)?;
                }
                extras.apply(doc, &path, "pr")?;
                apply_marks(doc, &path, &opts, snooze, now)?;
                if let Some(t) = &template {
                    let report = t.apply(doc, &path, &opts, &[&config["vars"], &f["vars"]], now)?;
                    applied.insert(url.clone(), report);
                }
            }
            extras.apply(doc, &[K("features"), I(fi)], "feature")?;
            Ok((set, applied))
        })?;
        self.signal_daemon();

        let tr = self.tracking()?;
        let added: Vec<PrEntry> = feature_index(&tr, feature)
            .map(|fi| seq_of(&features_of(&tr)[fi], "prs"))
            .unwrap_or_default()
            .iter()
            .map(|p| pr_entry(feature, p))
            .filter(|p| set.is_new.get(&canonical_of(&p.url)) == Some(&true))
            .collect();
        let mut vars_applied = BTreeMap::new();
        if !opts.vars.is_empty() {
            let keys: Vec<String> = opts.vars.iter().map(|a| a.key.clone()).collect();
            for url in &set.canonicals {
                vars_applied.insert(url.clone(), keys.clone());
            }
        }
        let (hooks_applied, schedules_applied) = extras.applied(&tr, feature, &set.canonicals);
        Ok(AddResult {
            feature: feature.into(),
            noop: added.is_empty() && (!vars_applied.is_empty() || !defaults_applied.is_empty()),
            added,
            warnings,
            vars_applied,
            hooks_applied,
            schedules_applied,
            defaults_applied,
        })
    }

    /// Stops tracking a PR. `confirmed` is `--yes` or the TUI dialog's yes.
    pub fn untrack(&self, r: &PrRef, confirmed: bool) -> Result<PrResult> {
        let pr = self.resolve(r)?;
        if !confirmed {
            return Err(Error::confirm(
                format!("untracking {} requires confirmation", pr.url),
                "Pass --yes to untrack it (non-interactive runs never prompt). GitHub is not touched either way",
            ));
        }
        self.update_tracking(|doc| {
            let (fi, pi) = find_pr(doc.value(), &pr.url).ok_or_else(|| pr_gone(&r.raw))?;
            edit(doc.remove_item(&[K("features"), I(fi), K("prs")], pi))?;
            renumber(doc, fi, &pr.repo)
        })?;
        self.signal_daemon();
        Ok(PrResult { pr, noop: false })
    }

    pub fn move_pr(&self, r: &PrRef, to: &str) -> Result<MoveResult> {
        let to = to.trim();
        if to.is_empty() {
            return Err(Error::usage(
                "usage_error",
                "pr move-feature requires --feature <name>",
                "Pass --feature <name> for the destination feature",
            ));
        }
        let pr = self.resolve(r)?;
        let tr = self.tracking()?;
        let di = feature_index(&tr, to).ok_or_else(|| feature_not_found(to, &tr))?;
        if is_archived(&features_of(&tr)[di]) {
            return Err(Error::usage(
                "feature_archived",
                format!("destination feature {to:?} is archived"),
                format!("Unarchive it with 'pr-manager feature unarchive \"{to}\"' first"),
            ));
        }
        let from = pr.feature.clone();
        if to == from {
            return Ok(MoveResult {
                pr,
                from_feature: from.clone(),
                to_feature: from,
                noop: true,
            });
        }
        self.update_tracking(|doc| {
            let gone = || {
                Error::usage(
                    "feature_not_found",
                    "source or destination feature no longer exists (hand edit?)",
                    "Nothing was written; re-check 'pr-manager feature list'",
                )
            };
            let di = feature_index(doc.value(), to).ok_or_else(gone)?;
            let (fi, pi) = find_pr(doc.value(), &pr.url).ok_or_else(|| pr_gone(&r.raw))?;
            let independent = group(doc, fi, &pr.repo)
                .iter()
                .any(|m| m.idx == pi && m.stack == Some(0));
            let max = group(doc, di, &pr.repo)
                .iter()
                .filter_map(|m| m.stack)
                .max()
                .unwrap_or(0);
            let dest = [K("features"), I(di), K("prs")];
            if !yamledit::get(doc.value(), &dest).is_some_and(Value::is_sequence) {
                edit(doc.set(&dest[..2], "prs", Y::Seq(vec![]), FEATURE_ORDER))?;
            }
            edit(doc.move_item(&[K("features"), I(fi), K("prs")], pi, &dest))?;
            let moved = seq_of(&features_of(doc.value())[di], "prs").len() - 1;
            set_stack_value(doc, di, moved, if independent { 0 } else { max + 1 })?;
            renumber(doc, fi, &pr.repo)
        })?;
        Ok(MoveResult {
            pr: self.resolve(&PrRef::url(&pr.url))?,
            from_feature: from,
            to_feature: to.into(),
            noop: false,
        })
    }

    /// Moves a PR to a 1-based position in its feature+repo stack; 0 unstacks it.
    pub fn set_stack(&self, r: &PrRef, position: i64) -> Result<StackResult> {
        let pr = self.resolve(r)?;
        let view = |tr: &Value| -> Vec<PrEntry> {
            let mut g: Vec<PrEntry> = feature_index(tr, &pr.feature)
                .map(|fi| seq_of(&features_of(tr)[fi], "prs"))
                .unwrap_or_default()
                .iter()
                .map(|p| pr_entry(&pr.feature, p))
                .filter(|p| p.repo == pr.repo)
                .collect();
            g.sort_by_key(|p| p.stack);
            g
        };
        let before = view(&self.tracking()?);
        let numbered_now: Vec<&PrEntry> = before.iter().filter(|p| p.stack > 0).collect();
        let max = numbered_now.len() as i64 + i64::from(pr.stack == 0);
        if position < 0 || position > max {
            return Err(Error::usage(
                "invalid_stack_position",
                format!(
                    "stack position {position} out of range for {} in feature {:?} (positions 0..{max}; 0 = independent)",
                    pr.repo, pr.feature
                ),
                "Positions are 1-based within the numbered feature+repo group; 0 unstacks the PR",
            ));
        }
        let noop = if position == 0 {
            pr.stack == 0
        } else {
            pr.stack > 0
                && numbered_now
                    .get(position as usize - 1)
                    .is_some_and(|p| p.url == pr.url)
                && numbered_now
                    .iter()
                    .enumerate()
                    .all(|(i, p)| p.stack == i as i64 + 1)
        };
        if noop {
            return Ok(StackResult {
                feature: pr.feature.clone(),
                repo: pr.repo.clone(),
                stack: before,
                pr,
                noop,
            });
        }
        self.update_tracking(|doc| {
            let (fi, pi) = find_pr(doc.value(), &pr.url).ok_or_else(|| pr_gone(&r.raw))?;
            let members = group(doc, fi, &pr.repo);
            let mut order: Vec<usize> = numbered(&members).iter().map(|m| m.idx).collect();
            let was_numbered = order.contains(&pi);
            order.retain(|i| *i != pi);
            if position == 0 {
                set_stack_value(doc, fi, pi, 0)?;
                for (n, idx) in order.iter().enumerate() {
                    set_stack_value(doc, fi, *idx, n as i64 + 1)?;
                }
                return Ok(());
            }
            if position as usize > order.len() + 1 {
                return Err(Error::usage(
                    "invalid_stack_position",
                    format!(
                        "stack position {position} out of range 1..{}",
                        order.len() + usize::from(was_numbered).max(1)
                    ),
                    "",
                ));
            }
            order.insert(position as usize - 1, pi);
            lay_out(doc, fi, &order).map(|_| ())
        })?;
        let after = view(&self.tracking()?);
        let moved = after
            .iter()
            .find(|p| p.url == pr.url)
            .cloned()
            .unwrap_or_default();
        Ok(StackResult {
            pr: moved,
            feature: pr.feature.clone(),
            repo: pr.repo.clone(),
            stack: after,
            noop: false,
        })
    }

    pub(super) fn set_pr_field(
        &self,
        pr: &PrEntry,
        key: &str,
        value: Option<Y>,
    ) -> Result<PrResult> {
        self.update_tracking(|doc| {
            let (fi, pi) = find_pr(doc.value(), &pr.url).ok_or_else(|| pr_gone(&pr.url))?;
            let path = [K("features"), I(fi), K("prs"), I(pi)];
            match value {
                Some(v) => edit(doc.set(&path, key, v, PR_ORDER)),
                None => edit(doc.delete(&path, key, &template(PR_ORDER, key))),
            }
        })?;
        Ok(PrResult {
            pr: self.resolve(&PrRef::url(&pr.url))?,
            noop: false,
        })
    }

    pub fn mark_self_reviewed(&self, r: &PrRef) -> Result<PrResult> {
        let pr = self.resolve(r)?;
        if pr.self_reviewed_at.is_some() {
            return Ok(PrResult { pr, noop: true });
        }
        self.set_pr_field(&pr, "self_reviewed_at", Some(timestamp(self.now())))
    }

    pub fn unmark_self_reviewed(&self, r: &PrRef) -> Result<PrResult> {
        let pr = self.resolve(r)?;
        if pr.self_reviewed_at.is_none() {
            return Ok(PrResult { pr, noop: true });
        }
        self.set_pr_field(&pr, "self_reviewed_at", None)
    }

    /// Re-marking within a minute keeps the first timestamp.
    pub fn mark_team_asked(&self, r: &PrRef) -> Result<PrResult> {
        let pr = self.resolve(r)?;
        let now = self.now();
        if let Some(t) = pr.team_asked_at
            && (now.timestamp() - t.0.timestamp()).abs() < 60
        {
            return Ok(PrResult { pr, noop: true });
        }
        self.set_pr_field(&pr, "team_asked_at", Some(timestamp(now)))
    }
}

pub(super) fn is_archived(feature: &Value) -> bool {
    feature
        .get("archived")
        .and_then(Value::as_bool)
        .unwrap_or(false)
}
