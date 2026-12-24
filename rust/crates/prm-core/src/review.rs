//! `review.yaml`: PRs that need my review, found by the daemon (stage A of #37).
//! The daemon rewrites it every poll and the TUI writes snoozes, so every
//! read-modify-write goes through `update` (one lock hold).

use crate::derive::Snapshot;
use crate::{
    Config, Error, Inputs, Pr, Time, TrackedPr, acquire, apply_snapshot, canonical_url,
    check_version, new_pr, read_yaml,
};
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, HashSet};
use std::path::{Path, PathBuf};
use std::time::Duration;

pub const REVIEW_FILE: &str = "review.yaml";
const LOCK_WAIT: Duration = Duration::from_secs(5);

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ReviewState {
    pub version: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub me: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub teams: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub teams_at: Option<Time>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub prs: BTreeMap<String, ReviewEntry>,
}

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ReviewEntry {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub snapshot: Option<serde_norway::Value>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub author: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub repo: String,
    /// The PR title from the search hit: shown when the snapshot is missing.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub title: String,
    /// When the daemon first saw this request.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub requested_at: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub snoozed_until: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_poll_at: Option<Time>,
}

impl ReviewEntry {
    /// Shown in Review unless snoozed past `now`.
    pub fn is_visible(&self, now: DateTime<Utc>) -> bool {
        self.snoozed_until.is_none_or(|t| t.0 <= now)
    }
}

/// The Review tab: visible PRs grouped by author.
#[derive(Debug, Serialize)]
pub struct ReviewView {
    pub groups: Vec<ReviewGroup>,
    pub hidden_snoozed: usize,
}

#[derive(Debug, Serialize)]
pub struct ReviewGroup {
    pub author: String,
    pub prs: Vec<Pr>,
}

pub fn review_path(dir: &Path) -> PathBuf {
    dir.join(REVIEW_FILE)
}

impl ReviewState {
    /// A missing or empty file is an empty state. Does not lock.
    pub fn load(dir: &Path) -> Result<ReviewState, String> {
        let path = review_path(dir);
        let text = match std::fs::read_to_string(&path) {
            Ok(t) => t,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Self::default()),
            Err(e) => return Err(format!("{}: {e}", path.display())),
        };
        if text.trim().is_empty() {
            return Ok(Self::default());
        }
        let st: ReviewState =
            serde_norway::from_str(&text).map_err(|e| format!("{}: parse: {e}", path.display()))?;
        if st.version > 1 {
            return Err(format!(
                "{}: unsupported version {}",
                path.display(),
                st.version
            ));
        }
        Ok(st)
    }

    /// Takes the store lock, then rewrites the file atomically.
    pub fn save(&self, dir: &Path) -> Result<(), String> {
        let _lock = acquire(&review_path(dir), LOCK_WAIT).map_err(|e| e.to_string())?;
        self.write_unlocked(dir)
    }

    fn write_unlocked(&self, dir: &Path) -> Result<(), String> {
        let mut out = self.clone();
        out.version = 1;
        let text = serde_norway::to_string(&out).map_err(|e| format!("encode review: {e}"))?;
        crate::write_atomic(&review_path(dir), text.as_bytes()).map_err(|e| e.to_string())
    }
}

/// Read-modify-write inside one lock hold. Only saves when `f` returns Ok.
fn modify<T>(
    dir: &Path,
    f: impl FnOnce(&mut ReviewState) -> Result<T, String>,
) -> Result<T, String> {
    let _lock = acquire(&review_path(dir), LOCK_WAIT).map_err(|e| e.to_string())?;
    let mut st = ReviewState::load(dir)?;
    let out = f(&mut st)?;
    st.write_unlocked(dir)?;
    Ok(out)
}

/// Applies `f` to the file under one lock hold, then saves it.
pub fn update(dir: &Path, f: impl FnOnce(&mut ReviewState)) -> Result<(), String> {
    modify(dir, |st| {
        f(st);
        Ok(())
    })
}

pub fn snooze(dir: &Path, url: &str, until: DateTime<Utc>) -> Result<(), String> {
    modify(dir, |st| {
        let e = st
            .prs
            .get_mut(url)
            .ok_or_else(|| format!("{url} is not in review.yaml"))?;
        e.snoozed_until = Some(Time(until.fixed_offset()));
        Ok(())
    })
}

pub fn unsnooze(dir: &Path, url: &str) -> Result<(), String> {
    modify(dir, |st| {
        let e = st
            .prs
            .get_mut(url)
            .ok_or_else(|| format!("{url} is not in review.yaml"))?;
        e.snoozed_until = None;
        Ok(())
    })
}

/// Canonical URLs of PRs visible in Review now. An unreadable file means none.
pub(crate) fn visible_urls(dir: &Path, now: DateTime<Utc>) -> HashSet<String> {
    ReviewState::load(dir)
        .unwrap_or_default()
        .prs
        .iter()
        .filter(|(_, e)| e.is_visible(now))
        .map(|(url, _)| canonical_url(url))
        .collect()
}

/// The entry's snapshot, when it decodes and has a state.
pub(crate) fn entry_snapshot(e: &ReviewEntry) -> Option<Snapshot> {
    e.snapshot
        .as_ref()
        .and_then(|v| Snapshot::deserialize(v).ok())
        .filter(|s| !s.state.is_empty())
}

/// The Pr row of one review entry. Review rows have no feature, stack or reminder of their own.
pub(crate) fn review_row(
    inputs: &Inputs,
    url: &str,
    e: &ReviewEntry,
    snap: Option<&Snapshot>,
    now: DateTime<Utc>,
) -> Pr {
    let tracked = TrackedPr {
        url: url.to_string(),
        snoozed_until: e.snoozed_until,
        ..Default::default()
    };
    let mut pr = new_pr(&tracked, "", 0, 0, None, now);
    match snap {
        Some(snap) => {
            let require_ci = inputs.require_ci(&pr.repo);
            apply_snapshot(&mut pr, snap, &tracked, require_ci, &[], &[], now);
        }
        None => pr.title = e.title.clone(),
    }
    pr
}

/// Visible PRs grouped by author (case-insensitive), oldest request first.
pub fn load_view(dir: &Path, now: DateTime<Utc>) -> Result<ReviewView, Error> {
    let state = ReviewState::load(dir).map_err(Error)?;
    let cfg: Config = read_yaml(&dir.join("config.yaml"))?;
    check_version(dir, "config.yaml", cfg.config_version)?;
    let inputs = Inputs {
        tracking: Default::default(),
        state: Default::default(),
        cfg,
    };

    let mut hidden_snoozed = 0;
    let mut rows: Vec<(&String, &ReviewEntry)> = Vec::new();
    for (url, e) in &state.prs {
        if e.is_visible(now) {
            rows.push((url, e));
        } else {
            hidden_snoozed += 1;
        }
    }
    rows.sort_by_key(|(url, e)| {
        (
            e.author.to_lowercase(),
            e.requested_at.map(|t| t.0),
            url.to_string(),
        )
    });

    let mut groups: Vec<ReviewGroup> = Vec::new();
    for (url, e) in rows {
        let pr = review_row(&inputs, url, e, entry_snapshot(e).as_ref(), now);
        match groups
            .last_mut()
            .filter(|g| g.author.to_lowercase() == e.author.to_lowercase())
        {
            Some(g) => g.prs.push(pr),
            None => groups.push(ReviewGroup {
                author: e.author.clone(),
                prs: vec![pr],
            }),
        }
    }

    Ok(ReviewView {
        groups,
        hidden_snoozed,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    struct Dir(PathBuf);
    impl Drop for Dir {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.0);
        }
    }

    fn dir(tag: &str) -> Dir {
        let p = std::env::temp_dir().join(format!("prm-review-{}-{tag}", std::process::id()));
        let _ = std::fs::remove_dir_all(&p);
        std::fs::create_dir_all(&p).unwrap();
        Dir(p)
    }

    fn at(s: &str) -> DateTime<Utc> {
        s.parse().unwrap()
    }

    fn url(n: i64) -> String {
        format!("https://github.com/acme/api/pull/{n}")
    }

    fn entry(author: &str, requested: &str) -> ReviewEntry {
        ReviewEntry {
            author: author.into(),
            repo: "acme/api".into(),
            requested_at: Some(Time(at(requested).fixed_offset())),
            ..Default::default()
        }
    }

    #[test]
    fn missing_file_is_empty() {
        let d = dir("missing");
        let st = ReviewState::load(&d.0).unwrap();
        assert_eq!(st, ReviewState::default());
        let v = load_view(&d.0, at("2026-06-01T12:00:00Z")).unwrap();
        assert!(v.groups.is_empty());
        assert_eq!(v.hidden_snoozed, 0);
    }

    #[test]
    fn roundtrip_saves_version_one() {
        let d = dir("roundtrip");
        let mut st = ReviewState {
            me: "ashwin".into(),
            teams: vec!["acme/core".into()],
            ..Default::default()
        };
        st.prs.insert(url(1), entry("bob", "2026-06-01T10:00:00Z"));
        st.save(&d.0).unwrap();
        let back = ReviewState::load(&d.0).unwrap();
        assert_eq!(back.version, 1);
        assert_eq!(back.me, "ashwin");
        assert_eq!(back.teams, vec!["acme/core"]);
        assert_eq!(back.prs, st.prs);
    }

    #[test]
    fn update_keeps_other_entries() {
        let d = dir("update");
        let mut st = ReviewState::default();
        st.prs.insert(url(1), entry("bob", "2026-06-01T10:00:00Z"));
        st.prs
            .insert(url(2), entry("carol", "2026-06-01T11:00:00Z"));
        st.save(&d.0).unwrap();
        update(&d.0, |s| {
            s.me = "ashwin".into();
            s.prs.remove(&url(1));
        })
        .unwrap();
        let back = ReviewState::load(&d.0).unwrap();
        assert_eq!(back.me, "ashwin");
        assert_eq!(back.prs.keys().collect::<Vec<_>>(), vec![&url(2)]);
    }

    #[test]
    fn snooze_hides_until_expiry_and_groups_sorted() {
        let d = dir("snooze");
        let mut st = ReviewState::default();
        st.prs.insert(url(1), entry("Zed", "2026-06-01T09:00:00Z"));
        st.prs.insert(url(2), entry("bob", "2026-06-01T12:00:00Z"));
        st.prs.insert(url(3), entry("bob", "2026-06-01T10:00:00Z"));
        st.prs
            .insert(url(4), entry("Alice", "2026-06-01T08:00:00Z"));
        st.save(&d.0).unwrap();
        snooze(&d.0, &url(3), at("2026-06-02T00:00:00Z")).unwrap();

        let now = at("2026-06-01T12:00:00Z");
        let v = load_view(&d.0, now).unwrap();
        assert_eq!(v.hidden_snoozed, 1);
        let authors: Vec<_> = v.groups.iter().map(|g| g.author.as_str()).collect();
        assert_eq!(authors, vec!["Alice", "bob", "Zed"]);
        let bob: Vec<_> = v.groups[1].prs.iter().map(|p| p.url.as_str()).collect();
        assert_eq!(bob, vec![url(2)]);
        assert!(v.groups.iter().all(|g| g.prs.iter().all(|p| !p.snoozed)));

        // Snooze expires at its time: visible again.
        let later = load_view(&d.0, at("2026-06-02T00:00:00Z")).unwrap();
        assert_eq!(later.hidden_snoozed, 0);
        assert_eq!(later.groups[1].prs.len(), 2);
        assert_eq!(later.groups[1].prs[0].url, url(3), "oldest request first");
    }

    #[test]
    fn snooze_and_unsnooze_need_known_url() {
        let d = dir("unknown");
        ReviewState::default().save(&d.0).unwrap();
        let now = at("2026-06-01T12:00:00Z");
        assert!(snooze(&d.0, &url(9), now).is_err());
        assert!(unsnooze(&d.0, &url(9)).is_err());
    }

    #[test]
    fn unsnooze_clears_hiding() {
        let d = dir("unsnooze");
        let mut st = ReviewState::default();
        st.prs.insert(url(1), entry("bob", "2026-06-01T10:00:00Z"));
        st.save(&d.0).unwrap();
        snooze(&d.0, &url(1), at("2026-07-01T00:00:00Z")).unwrap();
        unsnooze(&d.0, &url(1)).unwrap();
        let v = load_view(&d.0, at("2026-06-01T12:00:00Z")).unwrap();
        assert_eq!(v.hidden_snoozed, 0);
        assert_eq!(v.groups[0].prs.len(), 1);
    }

    #[test]
    fn title_shows_when_the_snapshot_is_missing() {
        let d = dir("title");
        let mut st = ReviewState::default();
        let mut e = entry("bob", "2026-06-01T10:00:00Z");
        e.title = "Dark mode toggle".into();
        st.prs.insert(url(1), e);
        st.save(&d.0).unwrap();
        let v = load_view(&d.0, at("2026-06-01T12:00:00Z")).unwrap();
        assert_eq!(v.groups[0].prs[0].title, "Dark mode toggle");
    }
}
