//! Feature aggregates (Go `engine/features.go`, SPEC-HOOKS-V2 5.3). Pure: the
//! poll builds the inputs, this module returns the new bools and the events.

use prm_core::PullRequest;
use prm_core::engine::{Context, DerivedView, Event};
use std::collections::BTreeMap;

/// The nine aggregate event names, in table order (Go `FeatureEvents`).
pub const FEATURE_EVENTS: [&str; 9] = [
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

/// One tracked PR's input to `detect_features`.
#[derive(Debug, Clone, Default)]
pub struct FeaturePr {
    pub url: String,
    pub self_reviewed: bool,
    pub team_asked: bool,
    /// Snapshot after this poll (fresh or carried).
    pub current: Option<PullRequest>,
    /// Snapshot stored before this poll.
    pub prior: Option<PullRequest>,
    pub derived: DerivedView,
    pub fetched: bool,
}

pub struct FeatureDetection {
    /// The bools to store; `None` when suppressed (stored bools stay untouched).
    pub aggregates: Option<BTreeMap<String, bool>>,
    pub events: Vec<Event>,
}

/// Count fields for one feature (Go `FeatureCounts`).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Counts {
    pub pr_count: i64,
    pub open_count: i64,
    pub merged_count: i64,
    pub prs: Vec<String>,
}

/// Go `FeatureCountsFor`. `states` are (url, state, is_draft) in tracking order.
pub fn counts<'a>(states: impl IntoIterator<Item = (&'a str, &'a str, bool)>) -> Counts {
    let mut out = Counts::default();
    for (url, state, draft) in states {
        out.pr_count += 1;
        match state {
            "MERGED" => out.merged_count += 1,
            "OPEN" => {
                out.open_count += 1;
                if !draft {
                    out.prs.push(url.to_string());
                }
            }
            _ => {}
        }
    }
    out
}

/// Stamps the counts onto a context (Go `FeatureCounts.Stamp`).
pub fn stamp(c: &Counts, mut ctx: Context) -> Context {
    ctx.feature_pr_count = c.pr_count;
    ctx.feature_open_count = c.open_count;
    ctx.feature_merged_count = c.merged_count;
    ctx.prs = c.prs.clone();
    ctx
}

fn cur(pr: &FeaturePr) -> Option<&PullRequest> {
    pr.current.as_ref()
}

fn is_terminal(state: &str) -> bool {
    state == "MERGED" || state == "CLOSED"
}

/// Go `DetectFeatures`. `prior` is the stored map (absent key = seed silently).
pub fn detect(
    name: &str,
    archived: bool,
    prs: &[FeaturePr],
    prior: &BTreeMap<String, bool>,
) -> FeatureDetection {
    let suppressed = FeatureDetection {
        aggregates: None,
        events: Vec::new(),
    };
    if archived {
        return suppressed;
    }
    for pr in prs {
        if pr.fetched {
            continue;
        }
        match &pr.prior {
            Some(p) if is_terminal(&p.state) => {}
            _ => return suppressed,
        }
    }

    let open_state = |pr: &FeaturePr| pr.current.as_ref().is_some_and(|c| c.state == "OPEN");
    let universe_a: Vec<&FeaturePr> = prs
        .iter()
        .filter(|pr| open_state(pr) && !pr.current.as_ref().is_some_and(|c| c.is_draft))
        .collect();
    let universe_b: Vec<&FeaturePr> = prs.iter().filter(|pr| open_state(pr)).collect();
    let all_a = |ok: &dyn Fn(&FeaturePr) -> bool| {
        !universe_a.is_empty() && universe_a.iter().all(|p| ok(p))
    };
    let all_b = |ok: &dyn Fn(&FeaturePr) -> bool| {
        !universe_b.is_empty() && universe_b.iter().all(|p| ok(p))
    };
    let any_b = |ok: &dyn Fn(&FeaturePr) -> bool| universe_b.iter().any(|p| ok(p));

    let completed = !prs.is_empty()
        && prs
            .iter()
            .all(|pr| cur(pr).is_some_and(|c| c.state == "MERGED"));
    let values: [bool; 9] = [
        all_a(&|pr| pr.derived.ci == "green"),
        all_a(&|pr| cur(pr).is_some_and(|c| c.review_decision == "APPROVED")),
        all_a(&|pr| pr.derived.ready),
        all_b(&|pr| pr.self_reviewed),
        all_b(&|pr| pr.team_asked),
        completed,
        any_b(&|pr| pr.derived.ci == "failed"),
        any_b(&|pr| pr.derived.changes_requested),
        any_b(&|pr| cur(pr).is_some_and(|c| c.mergeable == "CONFLICTING")),
    ];

    let mut out = prior.clone();
    let mut events = Vec::new();
    let counts = counts(prs.iter().map(|pr| {
        let c = cur(pr);
        (
            pr.url.as_str(),
            c.map_or("", |c| c.state.as_str()),
            c.is_some_and(|c| c.is_draft),
        )
    }));
    for (event, value) in FEATURE_EVENTS.iter().zip(values) {
        let before = prior.get(*event).copied();
        out.insert((*event).to_string(), value);
        if before == Some(false) && value {
            let ctx = Context {
                event: (*event).to_string(),
                feature: name.to_string(),
                ..Context::default()
            };
            events.push(Event {
                event: (*event).to_string(),
                dedup_key: String::new(),
                context: stamp(&counts, ctx),
            });
        }
    }
    FeatureDetection {
        aggregates: Some(out),
        events,
    }
}
