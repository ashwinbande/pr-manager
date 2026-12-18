//! Review requests (stage B of #37): PRs by other authors that want my review.
//! Found once per poll; writes go through `prm_core::review::update`. Never fails:
//! every error becomes a daemon.log line and leaves review.yaml as it was.

use crate::config::{Config, Tracking};
use crate::poll::repo_of;
use crate::snapshot::{Builder, Fired};
use chrono::{DateTime, Duration, Utc};
use prm_core::engine::{Context, Event};
use prm_core::review::{self as store, ReviewEntry, ReviewState};
use prm_core::{Gh, SearchHit, Time};
use serde_norway::Value;
use std::collections::{BTreeMap, BTreeSet};
use std::path::Path;

/// The hook event fired for each new review request (global hooks only).
pub const EVENT: &str = "review_requested";
const TEAMS_TTL: Duration = Duration::hours(1);

/// What one discovery pass produced: the new requests to fire, and daemon.log lines.
#[derive(Debug, Default)]
pub struct Discovery {
    pub fired: Vec<Fired>,
    pub log: Vec<String>,
}

/// One discovery pass. A failure leaves review.yaml unchanged and logs one line.
pub fn discover(dir: &Path, now: DateTime<Utc>, gh: &Gh) -> Discovery {
    let mut d = Discovery::default();
    if let Err(e) = run(dir, now, gh, &mut d) {
        d.log.push(format!("review: {e}; review.yaml unchanged"));
    }
    d
}

fn run(dir: &Path, now: DateTime<Utc>, gh: &Gh, d: &mut Discovery) -> Result<(), String> {
    let prior = ReviewState::load(dir)?;
    let tracking = Tracking::load(dir).map_err(|f| f.message)?;
    let repos = tracked_repos(&tracking);

    let mut me = prior.me.clone();
    let mut teams = prior.teams.clone();
    let mut teams_at = prior.teams_at;
    let mut kept: BTreeMap<String, SearchHit> = BTreeMap::new();
    let mut snaps: BTreeMap<String, Value> = BTreeMap::new();
    // No tracked repos: nothing can be in scope, so no gh call at all.
    if !repos.is_empty() {
        if me.is_empty() {
            me = gh.viewer().map_err(|e| format!("user: {e}"))?;
        }
        let due = teams_at.is_none_or(|t| now.signed_duration_since(t.0) >= TEAMS_TTL);
        if due {
            // A failed refresh keeps the cached teams, so no team request is lost.
            match gh.my_teams() {
                Ok(list) => teams = list,
                Err(e) => d.log.push(format!(
                    "review: teams unavailable, team review requests skipped until next refresh (needs read:org): {e}"
                )),
            }
            teams_at = Some(Time(now.fixed_offset()));
        }

        let mut queries = vec![format!(
            "is:pr is:open draft:false archived:false -author:{me} review-requested:{me}"
        )];
        for team in &teams {
            queries.push(format!(
                "is:pr is:open draft:false archived:false -author:{me} team-review-requested:{team}"
            ));
        }
        let mut found: BTreeMap<String, SearchHit> = BTreeMap::new();
        for q in &queries {
            for hit in gh.search_prs(q).map_err(|e| format!("search: {e}"))? {
                found.entry(hit.url.clone()).or_insert(hit);
            }
        }
        found.retain(|_, h| in_scope(h, &repos, &me));

        let mut by_repo: BTreeMap<String, Vec<i64>> = BTreeMap::new();
        for h in found.values() {
            by_repo.entry(h.repo.clone()).or_default().push(h.number);
        }
        for (repo, numbers) in by_repo {
            match gh.fetch_prs(&repo, &numbers) {
                Ok(prs) => {
                    for pr in prs {
                        let url = format!("https://github.com/{repo}/pull/{}", pr.number);
                        if let Ok(v) = serde_norway::to_value(&pr) {
                            snaps.insert(url, v);
                        }
                    }
                }
                Err(e) => d.log.push(format!(
                    "review: {repo}: snapshot fetch failed, kept the previous snapshot: {e}"
                )),
            }
        }
        drop_answered(&mut found, &snaps, &me);
        kept = found;
    }

    let cfg = Config::load(dir)?;
    let mut added: Vec<SearchHit> = Vec::new();
    store::update(dir, |st| {
        st.me = me.clone();
        st.teams = teams.clone();
        st.teams_at = teams_at;
        added = merge(st, &kept, &snaps, now);
    })?;

    if !added.is_empty() {
        let mut builder = Builder::new(&cfg, BTreeMap::new());
        for hit in &added {
            d.fired.push(builder.resolve_review(event_for(hit)));
        }
        d.log.append(&mut builder.skipped);
    }
    Ok(())
}

/// A hit is mine to show when its repo is tracked and it is not my own PR.
fn in_scope(hit: &SearchHit, repos: &BTreeSet<String>, me: &str) -> bool {
    repos.contains(&hit.repo.to_lowercase()) && !hit.author.eq_ignore_ascii_case(me)
}

/// True when `me` has reviewed the PR and no review request for `me` is open,
/// so the PR is answered. A team-only request does not count as open for `me`.
fn answered_by(snap: &Value, me: &str) -> bool {
    let is_me = |v: &Value, key: &str| v[key].as_str().is_some_and(|l| l.eq_ignore_ascii_case(me));
    let reviewed = snap["latestReviews"]
        .as_sequence()
        .into_iter()
        .flatten()
        .any(|r| is_me(r, "authorLogin"));
    let requested = snap["reviewRequests"]
        .as_sequence()
        .into_iter()
        .flatten()
        .any(|r| is_me(r, "login"));
    reviewed && !requested
}

/// Drops answered hits. A hit with no snapshot this poll is kept as before.
fn drop_answered(
    found: &mut BTreeMap<String, SearchHit>,
    snaps: &BTreeMap<String, Value>,
    me: &str,
) {
    found.retain(|url, _| !snaps.get(url).is_some_and(|s| answered_by(s, me)));
}

/// Lowercased `owner/repo` of every PR in a non-archived feature.
fn tracked_repos(tracking: &Tracking) -> BTreeSet<String> {
    tracking
        .features
        .iter()
        .filter(|f| !f.archived)
        .flat_map(|f| f.prs.iter())
        .filter_map(|p| repo_of(&p.url))
        .map(|r| r.to_lowercase())
        .collect()
}

fn event_for(hit: &SearchHit) -> Event {
    Event {
        event: EVENT.into(),
        dedup_key: String::new(),
        context: Context {
            event: EVENT.into(),
            pr_url: hit.url.clone(),
            pr_number: hit.number,
            title: hit.title.clone(),
            repo: hit.repo.clone(),
            ..Context::default()
        },
    }
}

/// Makes `st.prs` exactly the `kept` requests. Returns the ones that are new.
/// A kept entry keeps `requested_at` and `snoozed_until`; a new one starts fresh.
/// An absent entry is dropped, so a later re-request counts as new again.
fn merge(
    st: &mut ReviewState,
    kept: &BTreeMap<String, SearchHit>,
    snaps: &BTreeMap<String, Value>,
    now: DateTime<Utc>,
) -> Vec<SearchHit> {
    st.prs.retain(|url, _| kept.contains_key(url));
    let stamp = Some(Time(now.fixed_offset()));
    let mut added = Vec::new();
    for (url, hit) in kept {
        let snapshot = snaps.get(url).cloned();
        match st.prs.get_mut(url) {
            Some(e) => {
                e.author = hit.author.clone();
                e.repo = hit.repo.clone();
                e.title = hit.title.clone();
                e.last_poll_at = stamp;
                if snapshot.is_some() {
                    e.snapshot = snapshot;
                }
            }
            None => {
                st.prs.insert(
                    url.clone(),
                    ReviewEntry {
                        snapshot,
                        author: hit.author.clone(),
                        repo: hit.repo.clone(),
                        title: hit.title.clone(),
                        requested_at: stamp,
                        snoozed_until: None,
                        last_poll_at: stamp,
                    },
                );
                added.push(hit.clone());
            }
        }
    }
    added
}

#[cfg(test)]
mod tests {
    use super::*;

    fn at(s: &str) -> DateTime<Utc> {
        s.parse().unwrap()
    }

    fn hit(n: i64, author: &str) -> SearchHit {
        SearchHit {
            url: format!("https://github.com/acme/api/pull/{n}"),
            repo: "acme/api".into(),
            number: n,
            author: author.into(),
            title: format!("PR {n}"),
        }
    }

    fn snap(title: &str) -> Value {
        serde_norway::to_value(serde_json::json!({ "title": title })).unwrap()
    }

    fn kept(hits: &[SearchHit]) -> BTreeMap<String, SearchHit> {
        hits.iter().map(|h| (h.url.clone(), h.clone())).collect()
    }

    #[test]
    fn new_requests_fire_and_existing_keep_their_snooze() {
        let t0 = at("2026-06-01T10:00:00Z");
        let mut st = ReviewState::default();
        let first = merge(&mut st, &kept(&[hit(1, "bob")]), &BTreeMap::new(), t0);
        assert_eq!(first.len(), 1, "a new request fires");
        let until = Time(at("2026-07-01T00:00:00Z").fixed_offset());
        st.prs.get_mut(&hit(1, "bob").url).unwrap().snoozed_until = Some(until);

        let later = at("2026-06-01T11:00:00Z");
        let again = merge(&mut st, &kept(&[hit(1, "bob")]), &BTreeMap::new(), later);
        assert!(again.is_empty(), "an existing request does not fire again");
        let e = &st.prs[&hit(1, "bob").url];
        assert_eq!(e.snoozed_until, Some(until), "snooze survives a poll");
        assert_eq!(e.requested_at, Some(Time(t0.fixed_offset())));
        assert_eq!(e.last_poll_at, Some(Time(later.fixed_offset())));
    }

    #[test]
    fn absent_requests_are_removed_and_a_re_request_fires_again() {
        let t0 = at("2026-06-01T10:00:00Z");
        let mut st = ReviewState::default();
        merge(&mut st, &kept(&[hit(1, "bob")]), &BTreeMap::new(), t0);
        st.prs.get_mut(&hit(1, "bob").url).unwrap().snoozed_until = Some(Time(t0.fixed_offset()));

        merge(&mut st, &BTreeMap::new(), &BTreeMap::new(), t0);
        assert!(st.prs.is_empty(), "an absent request is removed");

        let fired = merge(&mut st, &kept(&[hit(1, "bob")]), &BTreeMap::new(), t0);
        assert_eq!(fired.len(), 1, "a re-request fires again");
        assert_eq!(
            st.prs[&hit(1, "bob").url].snoozed_until,
            None,
            "and its snooze is cleared"
        );
    }

    #[test]
    fn snapshot_refreshes_only_when_fetched() {
        let t0 = at("2026-06-01T10:00:00Z");
        let mut st = ReviewState::default();
        let url = hit(1, "bob").url;
        let old = snap("old");
        merge(
            &mut st,
            &kept(&[hit(1, "bob")]),
            &BTreeMap::from([(url.clone(), old.clone())]),
            t0,
        );
        assert_eq!(st.prs[&url].snapshot, Some(old.clone()));
        // Fetch failed this time: the old snapshot stays.
        let new = snap("new");
        merge(
            &mut st,
            &kept(&[hit(1, "bob")]),
            &BTreeMap::from([(url.clone(), new.clone())]),
            t0,
        );
        assert_eq!(st.prs[&url].snapshot, Some(new.clone()));
        merge(&mut st, &kept(&[hit(1, "bob")]), &BTreeMap::new(), t0);
        assert_eq!(st.prs[&url].snapshot, Some(new));
    }

    #[test]
    fn own_and_untracked_hits_are_out_of_scope() {
        let repos: BTreeSet<String> = ["acme/api".to_string()].into();
        assert!(in_scope(&hit(3, "bob"), &repos, "ashwin"));
        assert!(
            !in_scope(&hit(1, "Ashwin"), &repos, "ashwin"),
            "own PR, any case"
        );
        let other = SearchHit {
            repo: "Other/Repo".into(),
            ..hit(2, "bob")
        };
        assert!(!in_scope(&other, &repos, "ashwin"), "repo not tracked");
        let case = SearchHit {
            repo: "ACME/API".into(),
            ..hit(4, "bob")
        };
        assert!(
            in_scope(&case, &repos, "ashwin"),
            "repo match is case-insensitive"
        );
    }

    #[test]
    fn failed_discovery_leaves_review_yaml_alone() {
        let dir = std::env::temp_dir().join(format!("prm-review-daemon-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(
            dir.join("tracking.yaml"),
            "features:\n- name: f\n  prs:\n  - url: https://github.com/acme/api/pull/9\n",
        )
        .unwrap();
        let mut st = ReviewState::default();
        merge(
            &mut st,
            &kept(&[hit(1, "bob")]),
            &BTreeMap::new(),
            at("2026-06-01T10:00:00Z"),
        );
        st.save(&dir).unwrap();
        let before = std::fs::read_to_string(store::review_path(&dir)).unwrap();

        // `false` exits 1 for every call: the viewer lookup fails before any write.
        let gh = Gh {
            program: "/usr/bin/false".into(),
            ..Gh::default()
        };
        let d = discover(&dir, at("2026-06-01T11:00:00Z"), &gh);
        assert!(d.fired.is_empty());
        assert_eq!(d.log.len(), 1);
        assert_eq!(
            std::fs::read_to_string(store::review_path(&dir)).unwrap(),
            before
        );
        let _ = std::fs::remove_dir_all(&dir);
    }

    fn review_snap(reviewed_by: &[&str], requested: &[&str]) -> Value {
        let reviews: Vec<serde_json::Value> = reviewed_by
            .iter()
            .map(|l| serde_json::json!({"authorLogin": l, "state": "APPROVED"}))
            .collect();
        let asks: Vec<serde_json::Value> = requested
            .iter()
            .map(|l| serde_json::json!({"kind": "User", "login": l}))
            .collect();
        serde_norway::to_value(
            serde_json::json!({"latestReviews": reviews, "reviewRequests": asks}),
        )
        .unwrap()
    }

    #[test]
    fn answered_means_reviewed_by_me_with_no_open_request_for_me() {
        assert!(answered_by(&review_snap(&["ashwin"], &[]), "ashwin"));
        assert!(
            answered_by(&review_snap(&["Ashwin"], &["bob"]), "ashwin"),
            "case-insensitive; other requests do not matter"
        );
        assert!(
            !answered_by(&review_snap(&["ashwin"], &["ashwin"]), "ashwin"),
            "asked again: still open"
        );
        assert!(
            !answered_by(&review_snap(&["bob"], &[]), "ashwin"),
            "not my review"
        );
        assert!(
            !answered_by(&review_snap(&[], &[]), "ashwin"),
            "no review yet"
        );
        let team_only = serde_norway::to_value(serde_json::json!({
            "latestReviews": [{"authorLogin": "ashwin", "state": "APPROVED"}],
            "reviewRequests": [{"kind": "Team", "slug": "core"}]
        }))
        .unwrap();
        assert!(
            answered_by(&team_only, "ashwin"),
            "a team request is not open for me"
        );
    }

    #[test]
    fn drop_answered_keeps_hits_with_no_snapshot() {
        let mut found: BTreeMap<String, SearchHit> = [hit(1, "bob"), hit(2, "bob")]
            .into_iter()
            .map(|h| (h.url.clone(), h))
            .collect();
        let snaps = BTreeMap::from([(hit(1, "bob").url, review_snap(&["ashwin"], &[]))]);
        drop_answered(&mut found, &snaps, "ashwin");
        let left: Vec<&str> = found.keys().map(String::as_str).collect();
        assert_eq!(
            left,
            [hit(2, "bob").url.as_str()],
            "answered #1 dropped, #2 (no snapshot) kept"
        );
    }

    #[test]
    fn merge_stores_the_title_and_refreshes_it() {
        let t0 = at("2026-06-01T10:00:00Z");
        let mut st = ReviewState::default();
        merge(&mut st, &kept(&[hit(1, "bob")]), &BTreeMap::new(), t0);
        assert_eq!(st.prs[&hit(1, "bob").url].title, "PR 1");
        let mut renamed = hit(1, "bob");
        renamed.title = "Renamed".into();
        merge(&mut st, &kept(&[renamed]), &BTreeMap::new(), t0);
        assert_eq!(st.prs[&hit(1, "bob").url].title, "Renamed");
    }

    /// A fake `gh` that answers identity, teams and one search hit; snapshots fail.
    fn fake_gh(dir: &Path) -> Gh {
        const SCRIPT: &str = r#"#!/bin/sh
case "$*" in
  "api user") echo '{"login":"me"}' ;;
  "api user/teams --paginate") echo '[]' ;;
  *search/issues*) echo '{"total_count":1,"incomplete_results":false,"items":[{"number":5,"title":"Fix the thing","repository_url":"https://api.github.com/repos/acme/api","user":{"login":"bob"}}]}' ;;
  *) exit 1 ;;
esac
"#;
        let program = dir.join("gh");
        std::fs::write(&program, SCRIPT).unwrap();
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&program, std::fs::Permissions::from_mode(0o755)).unwrap();
        Gh {
            program,
            ..Gh::default()
        }
    }

    #[test]
    fn a_bad_config_saves_nothing_so_the_event_is_not_lost() {
        let dir = std::env::temp_dir().join(format!("prm-review-config-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(
            dir.join("tracking.yaml"),
            "features:\n- name: f\n  prs:\n  - url: https://github.com/acme/api/pull/9\n",
        )
        .unwrap();
        let gh = fake_gh(&dir);
        let now = at("2026-06-01T10:00:00Z");

        std::fs::write(dir.join("config.yaml"), "config_version: [\n").unwrap();
        let bad = discover(&dir, now, &gh);
        assert!(bad.fired.is_empty());
        assert!(
            bad.log.iter().any(|l| l.starts_with("review: ")),
            "{:?}",
            bad.log
        );
        assert!(
            ReviewState::load(&dir).unwrap().prs.is_empty(),
            "nothing saved"
        );

        std::fs::write(dir.join("config.yaml"), "config_version: 1\n").unwrap();
        let good = discover(&dir, now, &gh);
        assert_eq!(
            good.fired.len(),
            1,
            "still new, so it fires once the config is fixed"
        );
        assert_eq!(good.fired[0].event.event, EVENT);
        let _ = std::fs::remove_dir_all(&dir);
    }
}
