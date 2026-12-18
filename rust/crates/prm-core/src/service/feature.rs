//! Feature-entry operations (Go: `internal/core/feature.go`,
//! `internal/store/feature_decoration.go`).

use super::pr::*;
use super::stack::*;
use super::*;
use std::collections::BTreeMap;
use unicode_segmentation::UnicodeSegmentation;

pub const FEATURE_COLORS: [&str; 8] = [
    "red", "orange", "yellow", "green", "cyan", "blue", "magenta", "gray",
];

const ICON_POOL: [&str; 16] = [
    "🚀", "🐢", "🦊", "🐙", "🦄", "🔥", "⭐", "🌈", "🍀", "🎯", "💡", "🔑", "📦", "🧪", "🎈", "🏔️",
];

/// One feature, as Go's `core.Feature` JSON (without the show-only views).
#[derive(Debug, Clone, Default, Serialize)]
pub struct FeatureInfo {
    pub name: String,
    pub archived: bool,
    pub on_merged: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub icon: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub color: String,
    pub pr_count: usize,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub prs: Vec<PrEntry>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub reminder: Option<crate::Reminder>,
}

#[derive(Debug, Default, Serialize)]
pub struct FeatureResult {
    pub feature: FeatureInfo,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub warnings: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub vars_applied: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub hooks_applied: Vec<HookApplied>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub schedules_applied: Vec<ScheduleApplied>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub defaults_applied: BTreeMap<String, DefaultsApplied>,
}

#[derive(Debug, Default, Clone)]
pub struct CreateOptions {
    /// `add.vars` land on the feature; hooks and schedules default to feature scope.
    pub add: AddOptions,
    /// `""` leaves it unset (keep), else `keep` or `remove`.
    pub on_merged: String,
    /// `""` on a new feature picks a random one.
    pub icon: String,
    pub color: String,
}

fn info(f: &Value) -> FeatureInfo {
    let name = str_of(f, "name").to_string();
    let prs = seq_of(f, "prs");
    FeatureInfo {
        archived: is_archived(f),
        on_merged: match str_of(f, "on_merged") {
            "remove" => "remove".into(),
            _ => "keep".into(),
        },
        icon: str_of(f, "icon").trim().into(),
        color: str_of(f, "color").into(),
        pr_count: prs.len(),
        prs: prs.iter().map(|p| pr_entry(&name, p)).collect(),
        reminder: f
            .get("reminder")
            .filter(|r| r.is_mapping())
            .and_then(|r| crate::Reminder::deserialize(r).ok()),
        name,
    }
}

pub fn valid_icon(icon: &str) -> bool {
    let t = icon.trim();
    if t.is_empty() {
        return icon.is_empty();
    }
    let mut clusters = t.graphemes(true);
    let (Some(c), None) = (clusters.next(), clusters.next()) else {
        return false;
    };
    let regional = c
        .chars()
        .filter(|r| ('\u{1F1E6}'..='\u{1F1FF}').contains(r))
        .count();
    let emoji = |r: char| {
        !matches!(r as u32,
            0x1F3FB..=0x1F3FF | 0x1F1E6..=0x1F1FF)
            && matches!(r as u32,
                0x1F000..=0x1FAFF | 0x2600..=0x27BF | 0x2300..=0x23FF
                | 0x2194..=0x2199 | 0x21A9 | 0x21AA | 0x25AA | 0x25AB | 0x25B6 | 0x25C0
                | 0x25FB..=0x25FE | 0x2B05..=0x2B07 | 0x2B1B | 0x2B1C | 0x2B50 | 0x2B55
                | 0x203C | 0x2049 | 0x2122 | 0x2139 | 0x3030 | 0x303D | 0x3297 | 0x3299)
    };
    c.chars().any(emoji)
        || regional == 2
        || (c.contains('\u{20E3}') && c.contains(|b: char| "#*0123456789".contains(b)))
        || (c.contains('\u{FE0F}') && c.contains(['\u{A9}', '\u{AE}']))
}

/// A random preset color unused by the first two non-archived features.
fn pick_color(features: &[Value], pick: impl Fn(usize) -> usize) -> &'static str {
    let taken: Vec<&str> = features
        .iter()
        .filter(|f| !is_archived(f))
        .take(2)
        .map(|f| str_of(f, "color"))
        .collect();
    let pool: Vec<&'static str> = FEATURE_COLORS
        .into_iter()
        .filter(|c| !taken.contains(c))
        .collect();
    pool[pick(pool.len())]
}

fn random_index(n: usize) -> usize {
    (random_u64() % n as u64) as usize
}

/// Index of the nearest neighbour in `delta` direction with the same archived flag.
fn move_target(features: &[Value], idx: usize, delta: isize) -> Option<usize> {
    let mut i = idx as isize + delta;
    while i >= 0 && (i as usize) < features.len() {
        if is_archived(&features[i as usize]) == is_archived(&features[idx]) {
            return Some(i as usize);
        }
        i += delta;
    }
    None
}

impl Service {
    fn feature(&self, name: &str) -> Result<(String, Value)> {
        let name = validate_feature_name(name)?;
        let tr = self.tracking()?;
        let fi = feature_index(&tr, &name).ok_or_else(|| feature_not_found(&name, &tr))?;
        Ok((name, features_of(&tr)[fi].clone()))
    }

    /// All features in file order; `archived` selects which half. PR lists are omitted.
    pub fn list_features(&self, archived: bool) -> Result<Vec<FeatureInfo>> {
        Ok(features_of(&self.tracking()?)
            .iter()
            .filter(|f| is_archived(f) == archived)
            .map(|f| FeatureInfo {
                prs: vec![],
                ..info(f)
            })
            .collect())
    }

    pub fn show_feature(&self, name: &str) -> Result<FeatureInfo> {
        Ok(info(&self.feature(name)?.1))
    }

    /// Creates a feature, or merges into an existing one (upsert), optionally
    /// with PR URLs. All or none.
    pub fn create_feature(
        &self,
        name: &str,
        urls: &[String],
        opts: CreateOptions,
    ) -> Result<FeatureResult> {
        let name = validate_feature_name(name)?;
        let name = name.as_str();
        let tr = self.tracking()?;
        let existing = feature_index(&tr, name).map(|i| features_of(&tr)[i].clone());
        let archived_error = |hint: String| {
            Error::usage(
                "feature_exists",
                format!("feature {name:?} already exists and is archived"),
                hint,
            )
        };
        if existing.as_ref().is_some_and(is_archived) {
            return Err(archived_error(format!(
                "Unarchive it with 'pr-manager feature unarchive \"{name}\"' instead of creating a new one"
            )));
        }
        let add = &opts.add;
        validate_assignments(&add.vars)?;
        if !matches!(opts.on_merged.as_str(), "" | "keep" | "remove") {
            return Err(Error::usage(
                "usage_error",
                format!(
                    "invalid on_merged {:?} (want keep or remove)",
                    opts.on_merged
                ),
                "Pass --on-merged keep or --on-merged remove",
            ));
        }
        if !valid_icon(&opts.icon) {
            return Err(Error::usage(
                "usage_error",
                format!(
                    "invalid icon {:?}: want a single emoji grapheme (e.g. \"🚀\")",
                    opts.icon
                ),
                "Pass one emoji, e.g. --icon \"🚀\" (no preset list; edit tracking.yaml to remove it)",
            ));
        }
        if !opts.color.is_empty() && !FEATURE_COLORS.contains(&opts.color.as_str()) {
            return Err(Error::usage(
                "usage_error",
                format!(
                    "invalid color {:?} (want one of: {}; no hex)",
                    opts.color,
                    FEATURE_COLORS.join(", ")
                ),
                "Pass --color with a preset name",
            ));
        }
        let check_decoration = |f: &Value| -> Result<()> {
            let icon = str_of(f, "icon").trim();
            if !opts.icon.is_empty() && opts.icon.trim() != icon {
                return Err(Error::usage(
                    "usage_error",
                    format!(
                        "feature {name:?} already exists with a different icon (want {icon:?} or a hand edit)"
                    ),
                    "Edit the icon: line in tracking.yaml to change it",
                ));
            }
            let color = str_of(f, "color");
            if !opts.color.is_empty() && opts.color != color {
                return Err(Error::usage(
                    "usage_error",
                    format!(
                        "feature {name:?} already exists with a different color (want {color:?} or a hand edit)"
                    ),
                    "Edit the color: line in tracking.yaml to change it",
                ));
            }
            Ok(())
        };
        if let Some(f) = &existing {
            check_decoration(f)?;
        }
        let extras = Extras::prepare(add, "feature")?;
        let now = self.now();
        let snooze = resolve_snooze(add, now)?;
        let set = classify(&tr, name, urls, false)?;
        let template = if add.with_defaults && !urls.is_empty() {
            self.defaults_template()?
        } else {
            None
        };
        if urls.is_empty() {
            let need = |what: &str, hint: &str| {
                Err(Error::usage(
                    "usage_error",
                    format!("{what} on feature create need --add PRs"),
                    hint,
                ))
            };
            let scoped = "Pass --add <url>... or use \"scope\":\"feature\"";
            if extras.has_hooks("pr") {
                return need("pr-scope hooks", scoped);
            }
            if extras.has_schedules("pr") {
                return need("pr-scope schedules", scoped);
            }
            if add.self_reviewed || snooze.is_some() {
                return need(
                    "--self-reviewed/--snooze",
                    "Pass --add <url>... to stamp the marks on",
                );
            }
        }
        validate_explicit_stack(
            add.stack,
            &set,
            name,
            existing.as_ref().unwrap_or(&Value::Null),
        )?;
        let mut fetched = add.clone();
        self.fetch_branches(&mut fetched, &set.canonicals);
        let heads = self.heads(&fetched);
        let config = self.config()?;
        let check_existing = |f: &Value| -> Result<()> {
            for a in &add.vars {
                if f["vars"].get(a.key.as_str()).is_some() {
                    return Err(Error::usage(
                        "duplicate_var",
                        format!("var {:?} already exists on this feature", a.key),
                        "Use 'feature set-var' to change it, or pick a new key",
                    ));
                }
            }
            check_var_collisions(&add.vars, &[&config["vars"], &f["vars"]])?;
            extras.check_duplicates("feature", f)
        };
        check_var_collisions(&add.vars, &[&config["vars"]])?;
        if let Some(f) = &existing {
            check_existing(f)?;
        }
        let warnings = self.ensure_repos(&set.repos)?;

        let defaults_applied = self.update_tracking(|doc| {
            let fresh = doc.value().clone();
            let found = feature_index(&fresh, name);
            let old = found.map_or(Value::Null, |i| features_of(&fresh)[i].clone());
            if is_archived(&old) {
                return Err(archived_error(format!(
                    "Unarchive it with 'pr-manager feature unarchive \"{name}\"'"
                )));
            }
            classify(&fresh, name, urls, false)?;
            let fi = match found {
                Some(fi) => {
                    check_decoration(&old)?;
                    check_existing(&old)?;
                    fi
                }
                None => {
                    let icon = match opts.icon.trim() {
                        "" => ICON_POOL[random_index(ICON_POOL.len())],
                        i => i,
                    };
                    let color = match opts.color.as_str() {
                        "" => pick_color(features_of(&fresh), random_index),
                        c => c,
                    };
                    let active = [
                        ("name", s(name)),
                        ("archived", Y::Bool(false)),
                        ("icon", s(icon)),
                        ("color", s(color)),
                        ("prs", Y::Seq(vec![])),
                    ];
                    let y = Y::Map(
                        active
                            .iter()
                            .map(|(k, v)| (k.to_string(), v.clone()))
                            .collect(),
                    );
                    edit(doc.push(
                        &[K("features")],
                        y,
                        Some(&new_entry_text(FEATURE_ORDER, &active)),
                    ))?;
                    features_of(doc.value()).len() - 1
                }
            };
            let path = [K("features"), I(fi)];
            if !opts.on_merged.is_empty() {
                edit(doc.set(&path, "on_merged", s(&opts.on_merged), FEATURE_ORDER))?;
            }
            for a in &add.vars {
                set_var_on(doc, &path, "feature", "tracking", a)?;
            }
            extras.apply(doc, &path, "feature")?;
            let mut applied = BTreeMap::new();
            let explicit = y_vars(&add.vars);
            for url in &set.canonicals {
                let pi = insert_new_pr(doc, fi, url, &fetched, &heads)?;
                let pr_path = [K("features"), I(fi), K("prs"), I(pi)];
                extras.apply(doc, &pr_path, "pr")?;
                apply_marks(doc, &pr_path, add, snooze, now)?;
                if let Some(t) = &template {
                    let report = t.apply(
                        doc,
                        &pr_path,
                        add,
                        &[&config["vars"], &old["vars"], &explicit],
                        now,
                    )?;
                    applied.insert(url.clone(), report);
                }
            }
            Ok(applied)
        })?;
        if !urls.is_empty() {
            self.signal_daemon();
        }

        let tr = self.tracking()?;
        let fi = feature_index(&tr, name).ok_or_else(|| feature_not_found(name, &tr))?;
        let (hooks_applied, schedules_applied) = extras.applied(&tr, name, &set.canonicals);
        let on_merged_changed = !opts.on_merged.is_empty()
            && existing.as_ref().is_none_or(|f| {
                let old = str_of(f, "on_merged");
                old != opts.on_merged && !(opts.on_merged == "keep" && old.is_empty())
            });
        Ok(FeatureResult {
            feature: info(&features_of(&tr)[fi]),
            noop: existing.is_some()
                && urls.is_empty()
                && add.vars.is_empty()
                && extras.is_empty()
                && !add.self_reviewed
                && snooze.is_none()
                && !on_merged_changed,
            warnings,
            vars_applied: add.vars.iter().map(|a| a.key.clone()).collect(),
            hooks_applied,
            schedules_applied,
            defaults_applied,
        })
    }

    fn set_feature_field(&self, name: &str, key: &str, value: Y) -> Result<FeatureResult> {
        self.update_tracking(|doc| {
            let fi = feature_index(doc.value(), name)
                .ok_or_else(|| feature_not_found(name, doc.value()))?;
            edit(doc.set(&[K("features"), I(fi)], key, value, FEATURE_ORDER))
        })?;
        Ok(FeatureResult {
            feature: self.show_feature(name)?,
            ..Default::default()
        })
    }

    /// Archives a feature. `confirmed` is `--yes` or the TUI dialog's yes.
    pub fn archive_feature(&self, name: &str, confirmed: bool) -> Result<FeatureResult> {
        let (name, f) = self.feature(name)?;
        if is_archived(&f) {
            return Ok(FeatureResult {
                feature: info(&f),
                noop: true,
                ..Default::default()
            });
        }
        if !confirmed {
            return Err(Error::confirm(
                format!("archiving feature {name:?} requires confirmation"),
                "Pass --yes to archive it (non-interactive runs never prompt)",
            ));
        }
        self.set_feature_field(&name, "archived", Y::Bool(true))
    }

    pub fn unarchive_feature(&self, name: &str) -> Result<FeatureResult> {
        let (name, f) = self.feature(name)?;
        if !is_archived(&f) {
            return Ok(FeatureResult {
                feature: info(&f),
                noop: true,
                ..Default::default()
            });
        }
        self.set_feature_field(&name, "archived", Y::Bool(false))
    }

    pub fn set_on_merged(&self, name: &str, value: &str) -> Result<FeatureResult> {
        if !matches!(value, "keep" | "remove") {
            return Err(Error::usage(
                "usage_error",
                format!("invalid on_merged {value:?} (want keep or remove)"),
                "Pass keep or remove, e.g. 'pr-manager feature set-on-merged \"X\" remove'",
            ));
        }
        let (name, f) = self.feature(name)?;
        if is_archived(&f) {
            return Err(archived_feature(&name));
        }
        let old = str_of(&f, "on_merged");
        if old == value || (value == "keep" && old.is_empty()) {
            return Ok(FeatureResult {
                feature: info(&f),
                noop: true,
                ..Default::default()
            });
        }
        self.set_feature_field(&name, "on_merged", s(value))
    }

    /// Swaps a feature with its nearest visible neighbour: `delta` is -1 (up) or 1 (down).
    pub fn move_feature(&self, name: &str, delta: isize) -> Result<FeatureResult> {
        if delta != -1 && delta != 1 {
            return Err(Error::usage(
                "usage_error",
                format!("invalid move delta {delta} (want -1 or 1)"),
                "",
            ));
        }
        let (name, _) = self.feature(name)?;
        let moved = self.update_tracking(|doc| {
            let features = features_of(doc.value());
            let fi = feature_index(doc.value(), &name)
                .ok_or_else(|| feature_not_found(&name, doc.value()))?;
            let Some(to) = move_target(features, fi, delta) else {
                return Ok(false);
            };
            let mut perm: Vec<usize> = (0..features.len()).collect();
            perm.swap(fi, to);
            edit(doc.reorder(&[K("features")], &perm))?;
            Ok(true)
        })?;
        Ok(FeatureResult {
            feature: self.show_feature(&name)?,
            noop: !moved,
            ..Default::default()
        })
    }
}

pub(super) fn archived_feature(name: &str) -> Error {
    Error::usage(
        "feature_archived",
        format!("feature {name:?} is archived"),
        format!("Unarchive it with 'pr-manager feature unarchive \"{name}\"' first"),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn color_avoids_the_top_two_visible_features() {
        let v: Value = serde_norway::from_str(
            "[{name: a, color: red}, {name: z, archived: true, color: cyan}, {name: b, color: orange}, {name: c, color: yellow}]",
        )
        .unwrap();
        let features = v.as_sequence().unwrap();
        let pool: Vec<_> = (0..6).map(|i| pick_color(features, |_| i)).collect();
        assert_eq!(pool, ["yellow", "green", "cyan", "blue", "magenta", "gray"]);
    }

    #[test]
    fn icons() {
        for ok in ["", "🚀", "🏔️", "👍🏽", "🇮🇳", "1\u{20E3}", "©\u{FE0F}", " 🔥 "]
        {
            assert!(valid_icon(ok), "{ok}");
        }
        for bad in [" ", "a", "🚀🚀", "1", "©", "🏽"] {
            assert!(!valid_icon(bad), "{bad}");
        }
    }
}
