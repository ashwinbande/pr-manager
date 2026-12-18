//! Hook event names (Go `config/command_names.go`).

use crate::service::scan::{FEATURE_EVENTS, PR_EVENTS, REVIEW_EVENT};

/// The one event that never binds a hook: schedules carry their own actions.
pub const SCHEDULE_DUE: &str = "schedule_due";

pub fn is_known_event(name: &str) -> bool {
    PR_EVENTS.contains(&name)
}

/// True for `review_requested`, which binds at global scope only.
pub fn is_review_event(name: &str) -> bool {
    name == REVIEW_EVENT
}

pub fn is_feature_event(name: &str) -> bool {
    FEATURE_EVENTS.contains(&name)
}

pub fn is_known_hook_event(name: &str) -> bool {
    is_known_event(name) || is_feature_event(name)
}

/// Go `strings.Join(append(KnownEvents, FeatureEvents...), ", ")`.
pub fn known_list() -> String {
    PR_EVENTS
        .iter()
        .chain(FEATURE_EVENTS.iter())
        .copied()
        .collect::<Vec<_>>()
        .join(", ")
}
