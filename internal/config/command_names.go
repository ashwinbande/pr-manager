package config

// KnownPlaceholders are the {{name}} tokens of SPEC section 8.2, in spec
// order.
var KnownPlaceholders = []string{
	"event", "pr_url", "pr_number", "title", "repo", "feature",
	"reviewer", "reviewers", "failing_checks", "unresolved_count",
	"waiting", "status", "stack_position", "blocked_by", "config_dir",
	// from_status / to_status (SPEC-HOOKS-V2 section 7, B6): the
	// previous / current derived status, populated only for
	// status_changed events and empty otherwise.
	"from_status", "to_status",
	// feature_pr_count / feature_open_count / feature_merged_count /
	// prs (SPEC-HOOKS-V2 section 7, C3/FIX-A unconditional): counts
	// and universe-A URLs stamped on PR and feature contexts.
	"feature_pr_count", "feature_open_count", "feature_merged_count", "prs",
	// schedule_name (SPEC-HOOKS-V2 section 7, D4): the owning
	// schedule's name on schedule_due contexts, empty elsewhere.
	"schedule_name",
}

// KnownEnvVars are the PR_MANAGER_* environment variables mirroring the
// placeholders (SPEC section 8.2).
var KnownEnvVars = []string{
	"PR_MANAGER_EVENT", "PR_MANAGER_PR_URL", "PR_MANAGER_PR_NUMBER", "PR_MANAGER_TITLE",
	"PR_MANAGER_REPO", "PR_MANAGER_FEATURE", "PR_MANAGER_REVIEWER", "PR_MANAGER_REVIEWERS",
	"PR_MANAGER_FAILING_CHECKS", "PR_MANAGER_UNRESOLVED_COUNT", "PR_MANAGER_WAITING_HOURS",
	"PR_MANAGER_STATUS", "PR_MANAGER_STACK_POSITION", "PR_MANAGER_BLOCKED_BY",
	"PR_MANAGER_CONFIG_DIR", "PR_MANAGER_FROM_STATUS", "PR_MANAGER_TO_STATUS",
	"PR_MANAGER_FEATURE_PR_COUNT", "PR_MANAGER_FEATURE_OPEN_COUNT",
	"PR_MANAGER_FEATURE_MERGED_COUNT", "PR_MANAGER_PRS",
	"PR_MANAGER_SCHEDULE_NAME",
	// PR_MANAGER_SCOPE (SPEC-HOOKS-V2 section 7, D26) is env-only: there
	// is deliberately no {{scope}} placeholder. The runner sets it per
	// run ("global"/"feature"/"pr" for hook runs, "keybinding" for TUI
	// keybindings), so commands may reference $PR_MANAGER_SCOPE.
	"PR_MANAGER_SCOPE",
}

// KnownEvents are the daemon-detected PR events, in SPEC-HOOKS-V2
// section 3 normative poll order (B7; reminder_due second-last,
// status_changed last). Kept in sync with the engine event constants
// and eventDimensions by a sync test in internal/engine.
var KnownEvents = []string{
	"pr_added", "pr_merged", "pr_closed", "draft_entered",
	"ready_for_review", "new_commits", "pr_conflicted",
	"conflict_resolved", "ci_failed", "ci_pending", "ci_passed",
	"review_approved", "review_changes_requested", "review_commented",
	"review_dismissed", "reviewer_requested", "reviewer_removed",
	"new_unresolved_comment", "threads_resolved",
	"became_stack_blocked", "stack_unblocked", "ready_to_merge",
	"title_changed", "base_retargeted", "self_reviewed", "team_asked",
	"reminder_due", "status_changed",
}

// FeatureEvents are the feature aggregate events of SPEC-HOOKS-V2
// section 5.3. Detection lands in stage (c); the names are known to
// validation now so the bindable matrix (feature events bind at
// global+feature scope only, never on PR hooks) can be checked in A6.
var FeatureEvents = []string{
	"all_ci_passed", "all_approved", "all_ready_to_merge",
	"all_self_reviewed", "all_team_asked", "feature_completed",
	"any_ci_failed", "any_changes_requested", "any_conflict",
}

// ScheduleDueEvent is the pseudo-event schedules run under
// (SPEC-HOOKS-V2 D21): it is never a hook-bindable event at any scope.
const ScheduleDueEvent = "schedule_due"

var knownPlaceholders = stringSet(KnownPlaceholders)
var knownEnvVars = stringSet(KnownEnvVars)
var knownEvents = stringSet(KnownEvents)
var featureEvents = stringSet(FeatureEvents)

func stringSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

// IsKnownEvent reports whether name is a known PR hook event.
func IsKnownEvent(name string) bool { return knownEvents[name] }

// IsFeatureEvent reports whether name is a feature aggregate event
// (SPEC-HOOKS-V2 section 5.3).
func IsFeatureEvent(name string) bool { return featureEvents[name] }

// IsKnownHookEvent reports whether name is any recognised hook event
// name: a PR event or a feature event. schedule_due is deliberately
// excluded — it is not bindable anywhere (D21).
func IsKnownHookEvent(name string) bool {
	return knownEvents[name] || featureEvents[name]
}

// CommandProblem is one problem found by ScanCommand. Offset is the byte
// offset of the offending token in the command.
type CommandProblem struct {
	Token   string
	Message string
	Offset  int
}
