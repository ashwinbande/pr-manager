package engine

import (
	"pr-manager/internal/store"
)

// Event constants in SPEC-HOOKS-V2 section 3 normative poll order
// (B7). reminder_due sits second-last here (between team_asked and
// status_changed) even though it is not a D17 dimension: Detect
// splices its event between team_asked and status_changed, so the
// emitted order matches this list exactly. A sync test
// (events_test.go) pins this order against config.KnownEvents
// and a hard-coded section 3 list.

const (
	EventPRAdded                EventName = "pr_added"
	EventPRMerged               EventName = "pr_merged"
	EventPRClosed               EventName = "pr_closed"
	EventDraftEntered           EventName = "draft_entered"
	EventReadyForReview         EventName = "ready_for_review"
	EventNewCommits             EventName = "new_commits"
	EventPRConflicted           EventName = "pr_conflicted"
	EventConflictResolved       EventName = "conflict_resolved"
	EventCIFailed               EventName = "ci_failed"
	EventCIPending              EventName = "ci_pending"
	EventCIPassed               EventName = "ci_passed"
	EventReviewApproved         EventName = "review_approved"
	EventReviewChangesRequested EventName = "review_changes_requested"
	EventReviewCommented        EventName = "review_commented"
	EventReviewDismissed        EventName = "review_dismissed"
	EventReviewerRequested      EventName = "reviewer_requested"
	EventReviewerRemoved        EventName = "reviewer_removed"
	EventNewUnresolvedComment   EventName = "new_unresolved_comment"
	EventThreadsResolved        EventName = "threads_resolved"
	EventBecameStackBlocked     EventName = "became_stack_blocked"
	EventStackUnblocked         EventName = "stack_unblocked"
	EventReadyToMerge           EventName = "ready_to_merge"
	EventTitleChanged           EventName = "title_changed"
	EventBaseRetargeted         EventName = "base_retargeted"
	EventSelfReviewed           EventName = "self_reviewed"
	EventTeamAsked              EventName = "team_asked"
	EventReminderDue            EventName = "reminder_due"
	EventStatusChanged          EventName = "status_changed"
)

// EventScheduleDue is the pseudo-event a schedule fires under
// (SPEC-HOOKS-V2 sections 3/6, D21/D3): schedules carry their own
// command, so this name is deliberately NOT in config.KnownEvents
// and binds to no hook at any scope. PollOnce emits it (after all
// PR and feature events) when a schedule's latest due slot fires.
const EventScheduleDue EventName = "schedule_due"

// EventAction is the pseudo-event a manual custom action runs under
// (issue #26): deliberately NOT in config.KnownEvents, like
// EventScheduleDue; {{event}}/PR_MANAGER_EVENT render "action".
const EventAction EventName = "action"

// EventContext carries everything hook rendering needs (SPEC section
// 8.2 placeholders and PR_MANAGER_* environment). It is built by Detect;
// Task 9's runner fills ConfigDir (the daemon knows the config dir,
// detection does not).
type EventContext struct {
	Event   EventName `json:"event"`
	PRURL   string    `json:"pr_url"`
	Number  int       `json:"pr_number"`
	Title   string    `json:"title"`
	Repo    string    `json:"repo"`
	Feature string    `json:"feature"`

	// Reviewer is the single actor for review events (latest approver
	// / latest CHANGES_REQUESTED reviewer, selected by
	// pickLatestReview's SPEC-HOOKS-V2 section 5.2 tie-break) and ""
	// otherwise. The value is the reviewer's login, as before B3;
	// identities (kind:login) drive ordering and B5 set values, not
	// this placeholder's format.
	Reviewer string `json:"reviewer,omitempty"`
	// Reviewers is the pending reviewer list of SPEC 8.2
	// {{reviewers}}: user logins and team slugs from the current
	// snapshot's reviewRequests, in snapshot order.
	Reviewers []string `json:"reviewers,omitempty"`

	FailingChecks   []string `json:"failing_checks,omitempty"`
	UnresolvedCount int      `json:"unresolved_count"`
	// WaitingHours is whole hours since the (updated) waiting_since,
	// 0 when the clock is not running.
	WaitingHours int    `json:"waiting_hours"`
	Status       Status `json:"status"`
	// FromStatus / ToStatus are populated ONLY for status_changed
	// (B6, SPEC-HOOKS-V2 D23): FromStatus is the previous poll's
	// stored observed derived status, ToStatus the current derived
	// status. Empty (zero) for every other event, so the
	// {{from_status}}/{{to_status}} placeholders and their env
	// mirrors render empty outside status_changed.
	FromStatus    Status `json:"from_status,omitempty"`
	ToStatus      Status `json:"to_status,omitempty"`
	StackPosition int    `json:"stack_position"`
	BlockedBy     int    `json:"blocked_by,omitempty"`
	ConfigDir     string `json:"config_dir,omitempty"`
	HeadRefOid    string `json:"head_ref_oid,omitempty"`
	BaseRefOid    string `json:"base_ref_oid,omitempty"`

	// ApprovingReviewers / ChangesRequestedReviewers are the full
	// relevant reviewer sets for review events (the single
	// Reviewer above is the latest member). Not SPEC 8.2
	// placeholders; carried for Task 9 completeness/logging.
	ApprovingReviewers        []string `json:"approving_reviewers,omitempty"`
	ChangesRequestedReviewers []string `json:"changes_requested_reviewers,omitempty"`

	// Feature aggregate fields (C2, SPEC-HOOKS-V2 sections 3/5.3;
	// FIX-A section 7 unconditional): stamped onto feature-event
	// contexts by DetectFeatures and onto PR-event contexts at
	// poll snapshot resolution / core test-context build, all via
	// FeatureCountsFor. FeaturePRCount counts every tracked PR in
	// the feature, FeatureOpenCount is universe B (open incl.
	// drafts), FeatureMergedCount counts snapshots state==MERGED,
	// and Prs lists universe-A URLs in tracking order ({{prs}}).
	// omitempty keeps context JSON unchanged when counts are zero
	// (unstamped legacy/hand-built contexts only).
	FeaturePRCount     int      `json:"feature_pr_count,omitempty"`
	FeatureOpenCount   int      `json:"feature_open_count,omitempty"`
	FeatureMergedCount int      `json:"feature_merged_count,omitempty"`
	Prs                []string `json:"prs,omitempty"`

	// Schedule is the owning schedule's name on schedule_due
	// contexts (D3, SPEC-HOOKS-V2 section 6) and "" everywhere else.
	// The {{schedule_name}} placeholder and PR_MANAGER_SCHEDULE_NAME
	// env mirror render it (D4, SPEC-HOOKS-V2 section 7).
	Schedule string `json:"schedule,omitempty"`
}

// HookScope is the scope a resolved hook run came from
// (SPEC-HOOKS-V2 section 3). The zero value is never a resolved run's
// scope; hooks.Runner records "global" for legacy config-resolved runs
// and "none" for the synthesised no-hooks record.
type HookScope string

const (
	ScopeGlobal  HookScope = "global"
	ScopeFeature HookScope = "feature"
	ScopePR      HookScope = "pr"
	// ScopeKeybinding is the scope recorded (and exported as
	// PR_MANAGER_SCOPE) for owner TUI keybinding runs (SPEC-HOOKS-V2
	// D26, ticket A7). It is not a ResolvedRun scope: keybindings
	// resolve vars at execution time in core, not at poll time.
	ScopeKeybinding HookScope = "keybinding"
)

// ResolvedRun is one hook command resolved at poll time into a poll
// snapshot (SPEC-HOOKS-V2 section 4): the immutable (scope, command,
// timeout) triple plus the merged vars and the rendering context for
// that run. PollOnce builds these from the config/tracking decode of
// the same poll that detected the event; the runner executes exactly
// this list and never re-reads files for it. Vars are resolved per
// context kind, not per scope (D4): a PR-context run carries G+F+P
// (nearer wins), a feature-context run G+F. Command is the raw
// template — fixed-placeholder and {{vars.*}} rendering happen in
// the runner at execution time from Context and Vars (A5); a
// referenced var absent from Vars skips that run in the runner.
// Schedule carries the schedule name on schedule_due runs (D3, in
// the same snapshot list shape as hook runs) and is ""
// on ordinary hook runs.
type ResolvedRun struct {
	Scope          HookScope    `json:"scope"`
	Feature        string       `json:"feature,omitempty"`
	Command        string       `json:"command"`
	TimeoutSeconds int          `json:"timeout_seconds"`
	Vars           store.VarMap `json:"-"`
	Context        EventContext `json:"context"`
	Schedule       string       `json:"schedule,omitempty"`
	// Kind is the action kind (SPEC-ACTIONS section 4): "command"
	// or "notify". "" reads as "command" (keybindings and legacy
	// internal constructors). Notify runs carry the raw title/body
	// templates here; Command stays "" for them.
	Kind        string `json:"kind,omitempty"`
	NotifyTitle string `json:"notify_title,omitempty"`
	NotifyBody  string `json:"notify_body,omitempty"`
}

// Event is one detected event with its dedup key ("" for
// reminder_due, which is throttled by last_reminded_at instead).
//
// Runs is the poll-time snapshot of resolved hook runs for this
// event, in run order (global, feature, PR; SPEC-HOOKS-V2 section 4).
// PollOnce always sets it non-nil (possibly empty) on every event it
// returns; a nil Runs marks a legacy event with no snapshot (built
// by hand for `hooks test` or keybindings), which the runner resolves
// from its Config exactly as before. The runner synthesises the
// no-hooks record when a snapshot event's Runs is empty.
type Event struct {
	Name     EventName     `json:"event"`
	DedupKey string        `json:"dedup_key,omitempty"`
	Context  EventContext  `json:"context"`
	Runs     []ResolvedRun `json:"-"`
}
