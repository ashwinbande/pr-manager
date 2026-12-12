package engine

import (
	"fmt"
	"strings"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Event detection (SPEC section 7.2) and the reminder lifecycle
// (SPEC section 7.3). Detect is a pure function: previous snapshot +
// lifecycle state in, events + updated lifecycle state out. The poll
// (internal/poll) supplies decoded snapshots and stack siblings,
// persists the returned lifecycle state together with the fresh
// snapshots in its single state.yaml write, and returns the events
// to the daemon (Task 10), which runs hooks only after that write.
//
// Semantics decided here where the SPEC allows more than one reading
// (all covered by tests):
//
//   - First observation seeds silently (SPEC-HOOKS-V2 D15/D17, B2):
//     when a D17 event has no stored EventValue, detection seeds
//     observed=fired=current and fires nothing for that event — for
//     all D17 events except pr_added (B4), the sole first-poll
//     exception (seedExempt in applyD17). This replaces the v1
//     zero-previous firing on first-seen OPEN snapshots; the
//     owner-confirmed change means a newly tracked already-failing
//     PR does not fire ci_failed until a later transition into
//     failed. Trigger is absent stored value, not Previous == nil:
//     an upgrade-day poll with a prior snapshot but no EventValues
//     seeds the same way (accepted loss, D15). Conditions are
//     still evaluated against the Previous snapshot with
//     zero-value previous dimensions when Previous == nil, as they
//     were in v1; only the dedup mechanism changed (below).
//   - D17 two-value dedup (all events except reminder_due): per
//     event, fire iff condition holds AND cur != stored fired.
//     Post-poll update, in order: (1) if fired, fired = cur;
//     (2) if the condition does not hold this poll, fired = cur
//     silently (exit reset — this is what makes oscillation
//     refire, e.g. ready->blocked->ready on the same head);
//     (3) observed = cur every poll. cur is the event's dimension
//     value; for events whose qualifying state is a condition on
//     the current snapshot (approved, CR present, CI green/failed,
//     conflicting, ready status, terminal state) the non-qualifying
//     cur is "" so the exit reset stores a value that differs from
//     any qualifying cur. new_unresolved_comment's cur is always
//     head:count:epoch (the count itself is the dimension, so an
//     exit poll naturally stores a different value), title_changed
//     and base_retargeted likewise always carry the current
//     title/baseRefName (the dimension itself, so fired always
//     holds the previous title/base and any change differs), and
//     stack_unblocked's cur is head:removedBlocker on the unblock
//     poll and "" otherwise (blocked or already unblocked). The
//     per-event table is in Detect next to the cur computations.
//     reminder_due is excluded from D17 entirely: no EventValue is
//     stored for it; it keeps the last_reminded_at throttle and
//     the waiting lifecycle exactly as before.
//   - First-seen terminal snapshot (Baseline, or Previous == nil with
//     a MERGED/CLOSED current snapshot): wholly silent. No events at
//     all (not just pr_merged/pr_closed) and the reminder clock is
//     clear — the owner pasted a finished PR, nothing "happened".
//   - review_changes_requested fires for a single reviewer: the
//     latest (by submittedAt) reviewer whose latest review is
//     CHANGES_REQUESTED, when that exact review (reviewer +
//     submittedAt + commitOid) was not the same reviewer's latest
//     review in the previous snapshot. state.yaml stores one dedup
//     key per event, so a poll can only carry one such event; the
//     full current CR set rides along in the event context.
//   - ci_failed with a new headOid always counts as a fresh failure
//     episode (the old head's failing set is not comparable); on the
//     same head it needs a gained failing check name or a
//     non-failed -> failed category transition.
//   - ready_to_merge is a transition into the derived *status*
//     ready_to_merge (SPEC 7.1 row 8), which is the Ready condition
//     on an open PR, so a just-merged snapshot cannot fire it.
//   - stack_unblocked context BlockedBy carries the blocker that was
//     just removed (the dedup-key blocker), not the new value 0, so a
//     hook message can name what unblocked the PR.
//   - Reminder clock clearing also clears last_reminded_at. SPEC 7.3
//     names waiting_since for the clear set and last_reminded_at only
//     for the team_asked reset, but preserving last_reminded_at
//     across a clear would let a stale repeat throttle suppress the
//     first reminder of a fresh clock (possible whenever
//     repeat > timeout); a clear therefore ends the whole clock.
//   - Reminder due also requires the clock-start conditions to hold
//     against the current snapshot ("evaluates against the current
//     snapshot", SPEC 7.3): a preserved clock does not fire while,
//     e.g., nobody is requested any more. Preservation itself is
//     unaffected (see below).
//
// Reminder clock lifecycle (SPEC 7.3), in precedence order per poll:
//
//  1. Clear: approved (reviewDecision == APPROVED), effective
//     changes-requested, draft, MERGED or CLOSED -> waiting_since and
//     last_reminded_at both unset, never due. This beats a fresh
//     team-asked mark in the same poll.
//  2. Preserve: conditions below do not hold and no clear condition
//     applies (e.g. transient ci_pending/ci_failed statuses whose
//     review requests still stand are *not* in this branch — they
//     satisfy the conditions) -> waiting_since/last_reminded_at
//     untouched, never due this poll.
//  3. Reset: owner freshly set team_asked_at -> waiting_since =
//     team_asked_at (the moment the owner asked, so a daemon that was
//     down does not donate the downtime to the timeout) and
//     last_reminded_at cleared. "Fresh" is defined precisely in
//     freshTeamAsked below via LastPollAt.
//  4. Start: waiting_since unset -> waiting_since = now (poll time).
//  5. Otherwise waiting_since is preserved — across ci_pending /
//     ci_failed primary statuses and across snooze (snooze suppresses
//     the due check only, the clock keeps running).
//
// Reminder stamping handoff (SPEC 7.3 "update last_reminded_at = now
// *before* running commands"): Detect stamps last_reminded_at = now
// in the lifecycle state it returns for a due reminder, and the poll
// persists that stamp (plus every other dedup key) in the same single
// atomic state.yaml write that stores the snapshots — before the
// daemon runs any hook for the returned events. Task 10 must
// therefore treat every returned event as at-most-once: run its hooks
// after PollOnce returns and never roll dedup keys or
// last_reminded_at back on hook failure (a failed hook is logged,
// not retried — SPEC 7.2). Crash semantics: a crash after the poll
// write but before hooks run loses that hook execution, but for
// reminders the next due is exactly one repeat interval later (never
// silently longer); a crash mid-hooks cannot double-fire within the
// repeat window because the stamp is already persisted.

// EventName is a SPEC section 7.2 event name.
type EventName string

// Event constants in SPEC-HOOKS-V2 section 3 normative poll order
// (B7). reminder_due sits second-last here (between team_asked and
// status_changed) even though it is not a D17 dimension: Detect
// splices its event between team_asked and status_changed, so the
// emitted order matches this list exactly. A sync test
// (events_b7_test.go) pins this order against config.KnownEvents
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

// DetectInput is everything detection needs for one PR. Previous is
// nil when the PR has no usable prior snapshot. The lifecycle fields
// (WaitingSince, LastRemindedAt, UnresolvedEpoch, EventValues,
// PersistedCRReviewers) are the prior state.yaml values;
// BeforeSiblings / AfterSiblings are the stack sibling lists before
// this poll (prior snapshot states) and after it (fresh snapshot
// states), already recomputed by the caller for the whole poll.
type DetectInput struct {
	URL     string // tracked URL (state.yaml key)
	Feature string
	Repo    string // "<owner>/<repo>" from the tracked URL

	Previous *github.PR // nil = no prior snapshot
	Current  github.PR  // freshly fetched snapshot

	Tracked   store.TrackedPR
	RequireCI bool

	// Reminder overrides, precedence PR (Tracked.Reminder) >
	// FeatureReminder > ConfigReminder, resolved per field. Zero
	// values fall through; a fully absent chain defaults to
	// 48h timeout / 24h repeat (SPEC 4.1 example values).
	FeatureReminder *store.ReminderConfig
	ConfigReminder  store.ReminderConfig

	PersistedCRReviewers []string
	WaitingSince         *time.Time
	LastRemindedAt       *time.Time
	UnresolvedEpoch      int
	// EventValues is the prior D17 two-value dedup state
	// (StatePR.EventValues). An absent entry for an event seeds
	// observed=fired=current and fires nothing for it (D15). Nil
	// means no event has ever been seeded (new PR or upgrade day).
	EventValues map[string]store.EventValue

	BeforeSiblings []Sibling
	AfterSiblings  []Sibling

	// Baseline marks a first-ever terminal snapshot (SPEC section
	// 5): detection is silent. Detect also treats Previous == nil
	// with a terminal Current as a baseline even without the flag.
	Baseline bool

	// Unarchiving marks the first poll after a feature is
	// unarchived (C4, D19; poll sets it from the prior poll's
	// archived stamp). Detection runs as a first observation
	// (Previous/EventValues cleared by the caller), except
	// pr_added: the archive/unarchive cycle is silent, so
	// pr_added does not refire — its dimension seeds normally
	// like every other absent value.
	Unarchiving bool

	// LastPollAt is this PR's last successful fetch time
	// (StatePR.LastPollAt, B1), nil if this PR has never been
	// fetched successfully. Used to recognise a fresh
	// team_asked_at mark and, since B5, to suppress
	// reviewer_removed when the removed login reviewed after it.
	LastPollAt *time.Time
}

// DetectResult is the updated lifecycle state for one PR plus the
// events this poll produced, in SPEC-HOOKS-V2 section 3 poll order
// (B7: dimension order with reminder_due spliced between team_asked
// and status_changed). The caller
// persists EventValues/WaitingSince/LastRemindedAt/UnresolvedEpoch/
// CRReviewers/StackBlockedBy together with the snapshot in one
// state.yaml write (see the stamping handoff note above).
type DetectResult struct {
	Events          []Event
	EventValues     map[string]store.EventValue
	WaitingSince    *time.Time
	LastRemindedAt  *time.Time
	UnresolvedEpoch int
	CRReviewers     []string // persisted set after SPEC 5 maintenance
	StackBlockedBy  int      // after-poll lowest-position blocker, 0 if none/not open
	After           Derived  // derivation of Current (after stack recompute)
}

// Detect runs SPEC 7.2 event detection and the SPEC 7.3 reminder
// lifecycle for one PR. It is pure and deterministic given `now`.
func Detect(in DetectInput, now time.Time) DetectResult {
	curr := in.Current
	after := Derive(Input{
		PR:                   curr,
		Tracked:              in.Tracked,
		RequireCI:            in.RequireCI,
		PersistedCRReviewers: in.PersistedCRReviewers,
		WaitingSince:         in.WaitingSince,
		Siblings:             in.AfterSiblings,
	}, now)
	var before *Derived
	if in.Previous != nil {
		d := Derive(Input{
			PR:                   *in.Previous,
			Tracked:              in.Tracked,
			RequireCI:            in.RequireCI,
			PersistedCRReviewers: in.PersistedCRReviewers,
			WaitingSince:         in.WaitingSince,
			Siblings:             in.BeforeSiblings,
		}, now)
		before = &d
	}

	// D17 state works on a copy of the prior EventValues map,
	// always non-nil so the store helpers seed/update in place.
	// The StatePR wrapper is only the helper surface: absent
	// entries are seeded first (SeedEventValue), after which the
	// Observed/Fired setters apply (they no-op on absent entries
	// by contract — see store.SetEventObserved).
	values := copyEventValues(in.EventValues)
	d17 := store.StatePR{EventValues: values}
	epoch := in.UnresolvedEpoch
	if in.Previous != nil && curr.UnresolvedThreadCount < in.Previous.UnresolvedThreadCount {
		epoch++
	}
	res := DetectResult{
		EventValues:     values,
		UnresolvedEpoch: epoch,
		CRReviewers:     after.UpdatedCRReviewers,
		After:           after,
		Events:          []Event{},
	}

	// Silent baseline: first-ever snapshot already terminal. The
	// dimensions still seed (absent entries take both = current),
	// so the stored state is complete; nothing fires.
	if in.Baseline || (in.Previous == nil && isTerminalGitHubState(curr.State)) {
		for _, dim := range eventDimensions(in, curr, after, before, epoch, values) {
			d17.SeedEventValue(string(dim.name), dim.cur)
		}
		return res
	}

	lifecycle := updateReminderLifecycle(in, after, now)
	res.WaitingSince = lifecycle.WaitingSince
	res.LastRemindedAt = lifecycle.LastRemindedAt
	if curr.State == "OPEN" && after.StackBlocked {
		res.StackBlockedBy = after.LowestPositionBlocker
	}

	waitingHours := 0
	if lifecycle.WaitingSince != nil && now.After(*lifecycle.WaitingSince) {
		waitingHours = int(now.Sub(*lifecycle.WaitingSince) / time.Hour)
	}
	makeContext := func(reviewer string, blockedBy int, approvers, crReviewers []string) EventContext {
		return EventContext{
			PRURL:                     firstNonEmpty(in.URL, curr.URL),
			Number:                    curr.Number,
			Title:                     curr.Title,
			Repo:                      in.Repo,
			Feature:                   in.Feature,
			Reviewer:                  reviewer,
			Reviewers:                 pendingReviewerNames(curr.ReviewRequests),
			FailingChecks:             append([]string{}, after.FailingChecks...),
			UnresolvedCount:           curr.UnresolvedThreadCount,
			WaitingHours:              waitingHours,
			Status:                    after.Status,
			StackPosition:             in.Tracked.Stack,
			BlockedBy:                 blockedBy,
			HeadRefOid:                curr.HeadRefOid,
			BaseRefOid:                curr.BaseRefOid,
			ApprovingReviewers:        approvers,
			ChangesRequestedReviewers: crReviewers,
		}
	}
	// D17 events in SPEC-HOOKS-V2 section 3 poll order (see
	// eventDimensions), each through the D17 two-value rule (see
	// eventDimensions for the per-event condition sources and cur
	// encodings). DedupKey is the cur value, exactly the v1 dedup
	// key material for qualifying polls.
	//
	// Order safety (B7): eventDimensions is evaluated once, before
	// this loop, as a pure read of (before, after, priorValues) —
	// the epoch increment and the reminder lifecycle update above
	// also happen before the loop. applyD17 mutates only each
	// dimension's own EventValues entry, so reordering the
	// dimension slice cannot change any condition or cur.
	//
	// status_changed emission is deferred past the reminder_due
	// append below: section 3 order is ... team_asked,
	// reminder_due, status_changed, and reminder_due is not a
	// dimension. Final order is therefore dimension events
	// (without status_changed, in dimension order) + [reminder_due
	// if due] + [status_changed if fired].
	var deferredStatus *Event
	for _, dim := range eventDimensions(in, curr, after, before, epoch, values) {
		if !applyD17(&d17, dim) {
			continue
		}
		ctx := makeContext(dim.reviewer, dim.blockedBy, dim.approvers, dim.crReviewers)
		ctx.Event = dim.name
		if dim.name == EventStatusChanged {
			ctx.FromStatus = dim.fromStatus
			ctx.ToStatus = dim.toStatus
			ev := Event{Name: dim.name, DedupKey: dim.cur, Context: ctx}
			deferredStatus = &ev
			continue
		}
		res.Events = append(res.Events, Event{Name: dim.name, DedupKey: dim.cur, Context: ctx})
	}

	// reminder_due: throttled by last_reminded_at (already
	// stamped = now by updateReminderLifecycle), not by a dedup key.
	if lifecycle.Due {
		ctx := makeContext("", after.BlockedBy, nil, nil)
		ctx.Event = EventReminderDue
		res.Events = append(res.Events, Event{Name: EventReminderDue, Context: ctx})
	}
	if deferredStatus != nil {
		res.Events = append(res.Events, *deferredStatus)
	}

	return res
}

// SchedulePRContextInput carries everything a schedule_due PR
// context needs beyond Detect's per-event payload (D3): the poll
// builds it from this poll's fresh snapshot, the PR's derived
// result (Detect's After for a fetched PR), and the post-detection
// waiting clock.
type SchedulePRContextInput struct {
	URL          string
	Feature      string
	Repo         string
	Schedule     string
	Current      github.PR
	Tracked      store.TrackedPR
	Derived      Derived
	WaitingSince *time.Time
	Now          time.Time
}

// PRContextForSchedule builds the PR context for one schedule_due
// event (SPEC-HOOKS-V2 section 6, D3), mirroring the base context
// Detect's makeContext builds for PR events: same URL/title/repo/
// reviewer-list/failing-checks/unresolved/status/stack/blocked-by/
// head/base fields, plus the schedule name. Reviewer stays empty
// (a schedule has no single review actor) while the full pending
// reviewer list, approving set and current CR set ride along.
// Feature counts/prs are NOT stamped here: the poll snapshot
// builder stamps them at resolve time, exactly as for PR events.
func PRContextForSchedule(in SchedulePRContextInput) EventContext {
	curr := in.Current
	waitingHours := 0
	if in.WaitingSince != nil && in.Now.After(*in.WaitingSince) {
		waitingHours = int(in.Now.Sub(*in.WaitingSince) / time.Hour)
	}
	return EventContext{
		Event:                     EventScheduleDue,
		PRURL:                     firstNonEmpty(in.URL, curr.URL),
		Number:                    curr.Number,
		Title:                     curr.Title,
		Repo:                      in.Repo,
		Feature:                   in.Feature,
		Reviewers:                 pendingReviewerNames(curr.ReviewRequests),
		FailingChecks:             append([]string{}, in.Derived.FailingChecks...),
		UnresolvedCount:           curr.UnresolvedThreadCount,
		WaitingHours:              waitingHours,
		Status:                    in.Derived.Status,
		StackPosition:             in.Tracked.Stack,
		BlockedBy:                 in.Derived.BlockedBy,
		HeadRefOid:                curr.HeadRefOid,
		BaseRefOid:                curr.BaseRefOid,
		ApprovingReviewers:        approvingReviewers(curr),
		ChangesRequestedReviewers: CurrentCRReviewers(curr),
		Schedule:                  in.Schedule,
	}
}

// eventDimension is one D17 event's poll computation: whether its
// (v1-unchanged) condition holds against the Previous snapshot /
// derived before-after pair, and its current dimension value cur.
// reviewer/blockedBy/approvers/crReviewers are the event-context
// payload, meaningful only when the dimension fires.
type eventDimension struct {
	name EventName
	cond bool
	cur  string
	// seedExempt (pr_added only, B4/D15): an absent stored value
	// fires instead of seeding silently when cond holds — this
	// event IS the seed event, keyed on Previous == nil.
	seedExempt  bool
	reviewer    string
	blockedBy   int
	approvers   []string
	crReviewers []string
	// fromStatus / toStatus are status_changed-only (B6): the
	// previous poll's stored observed derived status and the
	// current derived status, copied into EventContext only when
	// that dimension fires.
	fromStatus Status
	toStatus   Status
}

// eventDimensions computes the twenty-seven D17 dimensions in
// SPEC-HOOKS-V2 section 3 normative poll order (B7; the return
// slice below is that order minus reminder_due, which is excluded
// from D17 and handled separately in Detect). The ten original
// conditions are exactly the v1 conditions, evaluated against the
// Previous snapshot (zero-value previous dimensions when
// Previous == nil) and the derived before/after pair; only the
// dedup mechanism changed in B2. The eight B4 conditions (section
// 5.2) require Previous != nil (a derived before only exists
// then), so zero-value previous dimensions never fire them;
// absent-value seeding (D15) is the second guard. Per-event cur
// encodings (the qualifying value is the v1 dedup-key material, so
// Event.DedupKey is unchanged on qualifying polls; the
// non-qualifying cur is the "" exit sentinel that the D17 silent
// reset stores, except where noted):
//
//		review_approved          cond: prev decision != APPROVED &&
//		                           curr decision == APPROVED (Previous)
//		                           cur: curr APPROVED ? sorted approvers
//		                           joined "," + ":" + latest approval
//		                           submittedAt : ""
//		review_changes_requested cond: latest CR review exists and is
//		                           not the same reviewer's exact latest
//		                           review in Previous (reviewer+ts+
//		                           commitOid). cur: latest CR review
//		                           reviewer:ts:commitOid, or "" when no
//		                           latest CR review. Single latest
//		                           reviewer only (v1 limit kept; the
//		                           full CR set rides in the context).
//		new_unresolved_comment   cond: curr count > prev count
//		                           (Previous; epoch already advanced
//		                           on a decrease). cur: always
//		                           headOid:count:epoch — the count is
//		                           the dimension, so a decrease poll
//		                           stores a different cur and the next
//		                           rise to a previously fired count
//		                           still differs from fired.
//		ci_passed                cond: after CI green && prev CI not
//		                           green. cur: green ? headOid:latest
//		                           completedAt : "".
//		ci_failed                cond: after CI failed && (fresh
//		                           episode: Previous nil, head changed,
//		                           or prev CI not failed — OR failing
//		                           set gains a member vs Previous).
//		                           cur: failed ? headOid:sorted failing
//		                           set joined "," : "". Head prefix is
//		                           kept from the v1 key so a new head
//		                           failing the same set is a distinct
//		                           value (the condition's fresh-episode
//		                           arm). Losing a member: cond false,
//		                           cur = smaller set, silent reset
//		                           stores it, so regaining refires.
//		pr_conflicted            cond: curr CONFLICTING && prev not.
//		                           cur: conflicting ? headOid:baseRefOid
//		                           : "". The "" exit on the clear poll
//		                           is what fixes the v1 flaw where
//		                           conflict->clear->conflict on the same
//		                           head+base was suppressed forever.
//		pr_merged / pr_closed    cond: Previous non-nil and state
//		                           transitions into MERGED / CLOSED.
//		                           cur: that terminal state ? "terminal"
//		                           : "".
//		ready_to_merge           cond: derived before status !=
//		                           ready_to_merge && after status ==
//		                           ready_to_merge (row 8). cur: ready ?
//		                           headOid : "". The "" exit while
//		                           blocked/not-ready refires a later
//		                           ready poll on the same head (v1
//		                           flaw fix).
//		stack_unblocked          cond: before blocked && !after
//		                           blocked && curr OPEN. cur:
//		                           headOid:removedBlocker on the
//		                           unblock poll, "" otherwise (blocked
//		                           or already unblocked), so a
//		                           re-block -> unblock cycle refires.
//		pr_added (B4)            cond: Previous == nil && !Baseline
//		                           && !Unarchiving && curr OPEN. cur:
//		                           tracked URL when OPEN, "" otherwise.
//		                           seedExempt: an absent value fires
//		                           (and seeds fired=URL) instead of
//		                           seeding silently — D15's sole
//		                           exemption, so the first OPEN poll
//		                           fires it while every other dimension
//		                           seeds; on upgrade Previous exists and
//		                           cond can never hold again. Unarchiving
//		                           (C4/D19) also excludes it: the
//		                           archive/unarchive cycle is silent, so
//		                           the dimension just seeds.
//		conflict_resolved (B4)   cond: curr MERGEABLE && (prev
//		                           CONFLICTING || stored observed ==
//		                           "conflicting"). cur: headOid:
//		                           baseRefOid when MERGEABLE,
//		                           "conflicting" when CONFLICTING,
//		                           stored observed preserved for
//		                           UNKNOWN/other — stored-memory
//		                           across UNKNOWN gaps (MED-3), so
//		                           CONFLICTING->UNKNOWN->MERGEABLE
//		                           still resolves; a conflicting
//		                           poll's "conflicting" fired value
//		                           also refires a later resolve on
//		                           the same head+base.
//		draft_entered (B4)       cond: Previous && prev !isDraft &&
//		                           curr isDraft. cur: "true" when
//		                           isDraft, "" otherwise (the spec
//		                           bool value when qualifying; the
//		                           "" exit on the ready poll refires
//		                           a later draft entry).
//		ready_for_review (B4)    cond: Previous && prev isDraft &&
//		                           curr !isDraft && OPEN. cur: "true"
//		                           when OPEN && !isDraft, "" otherwise
//		                           (mirror of draft_entered).
//		new_commits (B4)         cond: Previous && curr OPEN &&
//		                           headOid changed && curr headOid
//		                           != "". cur: headOid when OPEN &&
//		                           headOid != "", "" otherwise. A
//		                           terminal poll therefore exits to
//		                           "" and cannot fire (OPEN required).
//		became_stack_blocked(B4) cond: before blockedBy == 0 &&
//		                           after blockedBy != 0 && OPEN.
//		                           cur: headOid:blocker when OPEN &&
//		                           blocked, "" otherwise — inverse
//		                           mirror of stack_unblocked, so an
//		                           unblock poll's "" exit refires a
//		                           later block on the same head.
//		title_changed (B4)       cond: Previous && prev title !=
//		                           curr title. cur: always curr
//		                           title. Always-value (like
//	                          new_unresolved_comment's count):
//		                           fired always holds the previous
//		                           title, so any change differs and
//		                           oscillations refire; there is no
//		                           non-qualifying state to sentinel.
//		base_retargeted (B4)     cond: Previous && prev baseRefName
//		                           != curr baseRefName. cur: always
//		                           curr baseRefName (same always-value
//		                           argument as title_changed).
//		review_commented (B5)    cond: Previous && current COMMENTED
//		                           set gains a member (identity+
//		                           submittedAt of the per-author
//		                           latest review) vs Previous's set.
//		                           cur: always the current sorted
//		                           COMMENTED set joined ",". Gain A
//		                           fires; A leaving (cond false,
//		                           cur = set without A) silently
//		                           resets fired, so A returning with
//		                           a new submittedAt gains again and
//		                           differs from fired. Reviewer =
//		                           pickLatestReview(gained reviews)
//		                           login. Coalescing (D16): several
//		                           reviewers gaining in one poll are
//		                           one event whose value is the full
//		                           current set.
//		review_dismissed (B5)    curr dismissed set = identities
//		                           whose Previous latest review was
//		                           APPROVED/CHANGES_REQUESTED and who
//		                           are now absent from curr latest
//		                           reviews or latest DISMISSED;
//		                           member = identity + ":" + the
//		                           PREVIOUS review's submittedAt.
//		                           cond: Previous && curr dismissed
//		                           set gains a member vs the previous
//		                           dismissed set stored in Observed
//		                           (priorValues). cur: always the
//		                           current dismissed set joined ",".
//		                           A re-review makes curr dismissed
//		                           shrink (cond false, fired = cur
//		                           silently), so a later dismissal
//		                           gains again and refires — with the
//		                           re-review's submittedAt in the
//		                           value. Reviewer = pickLatestReview
//		                           over gained members' previous
//		                           reviews, login.
//		reviewer_requested (B5)  cond: Previous && curr review
//		                           request identity set gains a
//		                           member vs Previous's set. cur:
//		                           always the current sorted
//		                           identity set joined "," (same
//		                           always-value argument as
//		                           review_commented). Reviewer =
//		                           the first gained identity's
//		                           login/slug part (kind prefix
//		                           stripped).
//		reviewer_removed (B5)    removed-this-poll = identities in
//		                           Previous's request set, absent
//		                           curr, with NO review in curr by
//		                           that login (lowercased, identity
//		                           name part) submitted after
//		                           in.LastPollAt (this PR's per-PR
//		                           last_poll_at; zero time when nil,
//	                          so any submitted review suppresses).
//		                           cond: removed set non-empty.
//		                           cur: always the removed set
//		                           joined "," ("" when none — the
//		                           silent exit reset). Reviewer =
//		                           first removed identity's name
//		                           part. Invisibility windows
//		                           (documented, SPEC 5.2):
//		                           request+remove inside one poll
//		                           interval is invisible (identity in
//		                           neither snapshot); request->
//		                           review->remove between polls is
//		                           indistinguishable from a plain
//		                           removal, so the review-after-
//		                           last_poll_at check suppresses it
//		                           (no false reviewer_removed; the
//		                           review itself may coalesce into
//		                           review_commented/approved/etc).
//		                           Team-request limitation: for a
//		                           team identity the suppression
//		                           compares the team slug to review
//		                           author logins, so it never
//		                           suppresses (the snapshot carries
//		                           no team membership).
//		threads_resolved (B5)    cond: Previous && prev count > 0
//		                           && curr count == 0. cur: always
//		                           headOid:count:epoch (mirror of
//		                           new_unresolved_comment; epoch was
//		                           already incremented in Detect on
//		                           the decrease, so the qualifying
//		                           cur is headOid:0:epoch and a later
//		                           resolve->new-thread->resolve cycle
//		                           refires via the new epoch).
//		self_reviewed /
//		team_asked (B6)          cond: stored (priorValues)
//		                           Observed differs from the
//		                           current tracked flag timestamp.
//		                           cur: always the current tracked
//		                           flag timestamp (RFC3339Nano via
//		                           formatKeyTime, "" when unset) — an
//		                           always-value dimension like
//		                           title_changed. The stored Observed
//		                           IS the persisted last-seen flag
//		                           value (SPEC section 8): every poll
//		                           rewrites it to cur, so no separate
//		                           StatePR last-seen fields exist (a
//		                           second pair would be a dual source
//		                           of truth for the same fact). Any
//		                           change fires, including unset
//		                           (mark --unset clears the tracking
//		                           timestamp, so cur="" differs from a
//		                           set Observed and from Fired) and a
//		                           re-mark at a new timestamp; the
//		                           fired value on an unset fire is ""
//		                           (the DedupKey is ""). No snapshot
//		                           comparison is involved: flags are
//		                           tracking-side, and the before
//		                           derivation reuses the CURRENT
//		                           tracked entry, so a Previous-based
//		                           condition could never see the change.
//		status_changed (B6)      cond: stored Observed (priorValues)
//		                           differs from after.Status. cur:
//		                           always after.Status (SPEC 7.1
//		                           derived status string). The stored
//		                           Observed is the previous poll's
//		                           ACTUAL derived status (computed
//		                           with that poll's flags/stack), so
//		                           from/to are honest for flag-caused
//		                           and stack-caused transitions too —
//		                           the before-derivation (which
//		                           reuses current tracked flags/stack)
//		                           must NOT be used here, or flag/stack
//		                           transitions would be invisible in
//		                           "before". FromStatus = stored
//		                           Observed, ToStatus = after.Status,
//		                           populated only on this event. No
//		                           suppression vs specific events
//		                           (D23): configuring both ci_passed
//		                           and status_changed fires both.
//		ci_pending (B5)          cond: Previous && after CI
//		                           pending && prev CI not pending
//		                           (MED-1 owner ruling: entering
//		                           pending only; pending->pending
//		                           on a new head or with restarted
//		                           checks does not fire —
//		                           new_commits covers pushes).
//		                           cur: pending ?
//		                           headOid + ":" + max StartedAt
//		                           among pending checks (RFC3339;
//	                          latest completedAt fallback when no
//		                           pending check carries a startedAt)
//		                           : "" (sentinel). Any
//		                           pending->pending poll: cond
//		                           false, no fire.
//
// priorValues is the pre-poll stored EventValues; conflict_resolved
// reads it (stored-memory across UNKNOWN gaps, MED-3),
// review_dismissed reads its own stored set, and the B6 flag/status
// dimensions read their stored Observed (last-seen flag / previous
// derived status) — the remaining dimensions are snapshot-pure.
func eventDimensions(in DetectInput, curr github.PR, after Derived, before *Derived, epoch int, priorValues map[string]store.EventValue) []eventDimension {
	prevDecision, prevMergeable, prevTitle, prevBaseRefName, prevHead := "", "", "", "", ""
	prevCount := 0
	prevIsDraft := false
	var prevFailing []string
	prevCI := CIRollup(nil, in.RequireCI)
	if in.Previous != nil {
		prevDecision = in.Previous.ReviewDecision
		prevMergeable = in.Previous.Mergeable
		prevTitle = in.Previous.Title
		prevBaseRefName = in.Previous.BaseRefName
		prevHead = in.Previous.HeadRefOid
		prevIsDraft = in.Previous.IsDraft
		prevCount = in.Previous.UnresolvedThreadCount
		prevFailing = failingCheckNames(in.Previous.Checks)
		prevCI = CIRollup(in.Previous.Checks, in.RequireCI)
	}

	// review_approved inputs.
	approvers := approvingReviewers(curr)
	approvedReviewer, approvedSubmitted := "", time.Time{}
	if rev, ok := latestReviewWithState(curr, "APPROVED"); ok {
		approvedReviewer, approvedSubmitted = rev.AuthorLogin, rev.SubmittedAt
	}
	approvedCur := ""
	if curr.ReviewDecision == "APPROVED" {
		approvedCur = strings.Join(approvers, ",") + ":" + formatKeyTime(approvedSubmitted)
	}

	// review_changes_requested inputs.
	crCur := ""
	crCond := false
	crReviewer := ""
	var crReviewers []string
	if rev, ok := latestReviewWithState(curr, "CHANGES_REQUESTED"); ok {
		crCur = fmt.Sprintf("%s:%s:%s", rev.AuthorLogin, formatKeyTime(rev.SubmittedAt), rev.CommitOid)
		crReviewer = rev.AuthorLogin
		isNew := true
		if in.Previous != nil {
			if prevRev, exists := latestReviewsByAuthor(*in.Previous)[reviewIdentity(rev)]; exists &&
				prevRev.State == "CHANGES_REQUESTED" &&
				prevRev.SubmittedAt.Equal(rev.SubmittedAt) &&
				prevRev.CommitOid == rev.CommitOid {
				isNew = false
			}
		}
		crCond = isNew
		if isNew {
			crReviewers = CurrentCRReviewers(curr)
		}
	}

	// pr_merged / pr_closed inputs.
	mergedCond := in.Previous != nil && curr.State == "MERGED" && in.Previous.State != "MERGED"
	mergedCur := ""
	if curr.State == "MERGED" {
		mergedCur = "terminal"
	}
	closedCond := in.Previous != nil && curr.State == "CLOSED" && in.Previous.State != "CLOSED"
	closedCur := ""
	if curr.State == "CLOSED" {
		closedCur = "terminal"
	}

	// ready_to_merge inputs.
	beforeStatus := Status("")
	if before != nil {
		beforeStatus = before.Status
	}
	readyCur := ""
	if after.Status == StatusReadyToMerge {
		readyCur = curr.HeadRefOid
	}

	// stack_unblocked inputs.
	stackCond := before != nil && before.StackBlocked && !after.StackBlocked && curr.State == "OPEN"
	stackCur := ""
	stackBlockedBy := after.BlockedBy
	if stackCond {
		removed := before.LowestPositionBlocker
		if removed == 0 {
			removed = before.BlockedBy
		}
		stackCur = fmt.Sprintf("%s:%d", curr.HeadRefOid, removed)
		stackBlockedBy = removed
	}

	ciPassedCur := ""
	if after.CI == CIGreen {
		ciPassedCur = curr.HeadRefOid + ":" + formatKeyTime(latestCompletedAt(curr.Checks))
	}
	ciFailedCur := ""
	ciFailedCond := false
	if after.CI == CIFailed {
		ciFailedCur = curr.HeadRefOid + ":" + strings.Join(after.FailingChecks, ",")
		freshEpisode := in.Previous == nil || in.Previous.HeadRefOid != curr.HeadRefOid || prevCI != CIFailed
		ciFailedCond = freshEpisode || gainsMember(after.FailingChecks, prevFailing)
	}
	conflictCur := ""
	if curr.Mergeable == "CONFLICTING" {
		conflictCur = curr.HeadRefOid + ":" + curr.BaseRefOid
	}

	// B4 dimensions (title/base always-value curs and the other
	// encodings are justified in the table comment above).
	prAddedCur := ""
	if curr.State == "OPEN" {
		prAddedCur = firstNonEmpty(in.URL, curr.URL)
	}
	// conflict_resolved stored-memory (MED-3): UNKNOWN/other polls
	// preserve the stored Observed, so a CONFLICTING episode is
	// remembered across UNKNOWN gaps of any length until a
	// MERGEABLE poll resolves it.
	conflictResolvedObserved := ""
	if stored, ok := priorValues[string(EventConflictResolved)]; ok {
		conflictResolvedObserved = stored.Observed
	}
	conflictResolvedCur := conflictResolvedObserved
	switch curr.Mergeable {
	case "MERGEABLE":
		conflictResolvedCur = curr.HeadRefOid + ":" + curr.BaseRefOid
	case "CONFLICTING":
		conflictResolvedCur = "conflicting"
	}
	conflictResolvedCond := in.Previous != nil && curr.Mergeable == "MERGEABLE" &&
		(prevMergeable == "CONFLICTING" || conflictResolvedObserved == "conflicting")
	draftCur := ""
	if curr.IsDraft {
		draftCur = "true"
	}
	readyForReviewCur := ""
	if !curr.IsDraft && curr.State == "OPEN" {
		readyForReviewCur = "true"
	}
	newCommitsCur := ""
	if curr.State == "OPEN" && curr.HeadRefOid != "" {
		newCommitsCur = curr.HeadRefOid
	}
	becameBlocker := after.LowestPositionBlocker
	if becameBlocker == 0 {
		becameBlocker = after.BlockedBy
	}
	becameCond := before != nil && before.BlockedBy == 0 && after.BlockedBy != 0 && curr.State == "OPEN"
	becameCur := ""
	if curr.State == "OPEN" && after.BlockedBy != 0 {
		becameCur = fmt.Sprintf("%s:%d", curr.HeadRefOid, becameBlocker)
	}
	becameBlockedBy := after.BlockedBy
	if becameCond {
		becameBlockedBy = becameBlocker
	}

	// B5 dimensions (review activity; see the table comment above).
	commentedCurrMembers, commentedCurrByMember := commentedSet(curr)
	commentedCond := false
	commentedReviewer := ""
	if in.Previous != nil {
		commentedPrevMembers, _ := commentedSet(*in.Previous)
		if gainsMember(commentedCurrMembers, commentedPrevMembers) {
			commentedCond = true
			prevSet := make(map[string]bool, len(commentedPrevMembers))
			for _, m := range commentedPrevMembers {
				prevSet[m] = true
			}
			gained := []github.Review{}
			for _, m := range commentedCurrMembers {
				if !prevSet[m] {
					gained = append(gained, commentedCurrByMember[m])
				}
			}
			if rev, ok := pickLatestReview(gained); ok {
				commentedReviewer = rev.AuthorLogin
			}
		}
	}
	dismissedMembers, dismissedByMember := dismissedSet(curr, in.Previous)
	prevDismissedMembers := []string{}
	if stored, ok := priorValues[string(EventReviewDismissed)]; ok {
		for _, m := range strings.Split(stored.Observed, ",") {
			if m = strings.TrimSpace(m); m != "" {
				prevDismissedMembers = append(prevDismissedMembers, m)
			}
		}
	}
	dismissedCond := in.Previous != nil && gainsMember(dismissedMembers, prevDismissedMembers)
	dismissedReviewer := ""
	if dismissedCond {
		// LOW-2: pick from gained members only, mirroring
		// review_commented above.
		prevSet := make(map[string]bool, len(prevDismissedMembers))
		for _, m := range prevDismissedMembers {
			prevSet[m] = true
		}
		gained := []github.Review{}
		for _, m := range dismissedMembers {
			if !prevSet[m] {
				gained = append(gained, dismissedByMember[m])
			}
		}
		if rev, ok := pickLatestReview(gained); ok {
			dismissedReviewer = rev.AuthorLogin
		}
	}
	requestedCurr := reviewRequestIdentities(curr.ReviewRequests)
	requestedCond := false
	requestedReviewer := ""
	if in.Previous != nil {
		gained := identityDiff(requestedCurr, reviewRequestIdentities(in.Previous.ReviewRequests))
		if len(gained) > 0 {
			requestedCond = true
			requestedReviewer = identityNamePart(gained[0])
		}
	}
	removedCurr := []string{}
	removedReviewer := ""
	if in.Previous != nil {
		removedCurr = removedRequestIdentities(in.Previous.ReviewRequests, curr, in.LastPollAt)
		if len(removedCurr) > 0 {
			removedReviewer = identityNamePart(removedCurr[0])
		}
	}
	threadsResolvedCond := in.Previous != nil && prevCount > 0 && curr.UnresolvedThreadCount == 0
	ciPendingCur := ""
	if after.CI == CIPending {
		ciPendingCur = pendingCIValue(curr)
	}
	// MED-1 (owner ruling): ci_pending fires only on entering
	// pending; pending->pending (new head, restarted checks) does
	// not fire — new_commits covers pushes.
	ciPendingCond := in.Previous != nil && after.CI == CIPending && prevCI != CIPending

	// B6 dimensions (manual flags + status; see the table comment
	// above). Conditions compare against the stored Observed in
	// priorValues, never against a Previous-derived value: the
	// before derivation reuses the current tracked flags, so it
	// cannot see a flag change, and the stored Observed is the
	// previous poll's last-seen flag / actual derived status.
	// An absent stored entry makes cond false here, and applyD17's
	// seeding (absent -> observed=fired=cur, no fire) is the second
	// guard — either way a first poll with flags already set, or
	// on upgrade day, seeds silently (D15).
	flagCur := func(ts *time.Time) string {
		if ts == nil {
			return ""
		}
		return formatKeyTime(*ts)
	}
	selfReviewedCur := flagCur(in.Tracked.SelfReviewedAt)
	teamAskedCur := flagCur(in.Tracked.TeamAskedAt)
	selfPrevObserved, selfHasStored := priorValues[string(EventSelfReviewed)]
	teamPrevObserved, teamHasStored := priorValues[string(EventTeamAsked)]
	selfReviewedCond := selfHasStored && selfReviewedCur != selfPrevObserved.Observed
	teamAskedCond := teamHasStored && teamAskedCur != teamPrevObserved.Observed

	statusCur := string(after.Status)
	statusPrevStored, statusHasStored := priorValues[string(EventStatusChanged)]
	statusPrevObserved := ""
	if statusHasStored {
		statusPrevObserved = statusPrevStored.Observed
	}
	statusChangedCond := statusHasStored && statusCur != statusPrevObserved

	// Section 3 poll order (B7): this slice is the normative order
	// with reminder_due removed (Detect splices it between
	// team_asked and status_changed; status_changed's emission is
	// deferred past that splice there).
	return []eventDimension{
		{name: EventPRAdded, cond: in.Previous == nil && !in.Baseline && !in.Unarchiving && curr.State == "OPEN", cur: prAddedCur, seedExempt: true, blockedBy: after.BlockedBy},
		{name: EventPRMerged, cond: mergedCond, cur: mergedCur, blockedBy: after.BlockedBy},
		{name: EventPRClosed, cond: closedCond, cur: closedCur, blockedBy: after.BlockedBy},
		{name: EventDraftEntered, cond: in.Previous != nil && !prevIsDraft && curr.IsDraft, cur: draftCur, blockedBy: after.BlockedBy},
		{name: EventReadyForReview, cond: in.Previous != nil && prevIsDraft && !curr.IsDraft && curr.State == "OPEN", cur: readyForReviewCur, blockedBy: after.BlockedBy},
		{name: EventNewCommits, cond: in.Previous != nil && curr.State == "OPEN" && curr.HeadRefOid != "" && curr.HeadRefOid != prevHead, cur: newCommitsCur, blockedBy: after.BlockedBy},
		{name: EventPRConflicted, cond: curr.Mergeable == "CONFLICTING" && prevMergeable != "CONFLICTING", cur: conflictCur, blockedBy: after.BlockedBy},
		{name: EventConflictResolved, cond: conflictResolvedCond, cur: conflictResolvedCur, blockedBy: after.BlockedBy},
		{name: EventCIFailed, cond: ciFailedCond, cur: ciFailedCur, blockedBy: after.BlockedBy},
		{name: EventCIPending, cond: ciPendingCond, cur: ciPendingCur, blockedBy: after.BlockedBy},
		{name: EventCIPassed, cond: after.CI == CIGreen && prevCI != CIGreen, cur: ciPassedCur, blockedBy: after.BlockedBy},
		{name: EventReviewApproved, cond: prevDecision != "APPROVED" && curr.ReviewDecision == "APPROVED", cur: approvedCur, reviewer: approvedReviewer, blockedBy: after.BlockedBy, approvers: approvers},
		{name: EventReviewChangesRequested, cond: crCond, cur: crCur, reviewer: crReviewer, blockedBy: after.BlockedBy, crReviewers: crReviewers},
		{name: EventReviewCommented, cond: commentedCond, cur: strings.Join(commentedCurrMembers, ","), reviewer: commentedReviewer, blockedBy: after.BlockedBy},
		{name: EventReviewDismissed, cond: dismissedCond, cur: strings.Join(dismissedMembers, ","), reviewer: dismissedReviewer, blockedBy: after.BlockedBy},
		{name: EventReviewerRequested, cond: requestedCond, cur: strings.Join(requestedCurr, ","), reviewer: requestedReviewer, blockedBy: after.BlockedBy},
		{name: EventReviewerRemoved, cond: len(removedCurr) > 0, cur: strings.Join(removedCurr, ","), reviewer: removedReviewer, blockedBy: after.BlockedBy},
		{name: EventNewUnresolvedComment, cond: curr.UnresolvedThreadCount > prevCount, cur: fmt.Sprintf("%s:%d:%d", curr.HeadRefOid, curr.UnresolvedThreadCount, epoch), blockedBy: after.BlockedBy},
		{name: EventThreadsResolved, cond: threadsResolvedCond, cur: fmt.Sprintf("%s:%d:%d", curr.HeadRefOid, curr.UnresolvedThreadCount, epoch), blockedBy: after.BlockedBy},
		{name: EventBecameStackBlocked, cond: becameCond, cur: becameCur, blockedBy: becameBlockedBy},
		{name: EventStackUnblocked, cond: stackCond, cur: stackCur, blockedBy: stackBlockedBy},
		{name: EventReadyToMerge, cond: beforeStatus != StatusReadyToMerge && after.Status == StatusReadyToMerge, cur: readyCur, blockedBy: after.BlockedBy},
		{name: EventTitleChanged, cond: in.Previous != nil && prevTitle != curr.Title, cur: curr.Title, blockedBy: after.BlockedBy},
		{name: EventBaseRetargeted, cond: in.Previous != nil && prevBaseRefName != curr.BaseRefName, cur: curr.BaseRefName, blockedBy: after.BlockedBy},
		{name: EventSelfReviewed, cond: selfReviewedCond, cur: selfReviewedCur, blockedBy: after.BlockedBy},
		{name: EventTeamAsked, cond: teamAskedCond, cur: teamAskedCur, blockedBy: after.BlockedBy},
		// status_changed is last among the dimensions; Detect
		// defers its emission past reminder_due (see the loop
		// there) so reminder_due lands between team_asked and
		// status_changed per section 3.
		{name: EventStatusChanged, cond: statusChangedCond, cur: statusCur, blockedBy: after.BlockedBy, fromStatus: Status(statusPrevObserved), toStatus: after.Status},
	}
}

// applyD17 runs one dimension through the D17 two-value rule
// (SPEC-HOOKS-V2 D17) against d17's stored EventValues and reports
// whether the event fires this poll:
//
//   - absent stored value: seed observed=fired=cur, fire nothing
//     (D15 seed-silently) — except a seedExempt dimension whose
//     condition holds (pr_added): seed the same way and fire, so
//     the first OPEN poll is not swallowed by its own seeding;
//   - otherwise fire iff cond && cur != stored fired;
//   - update: fired = cur if fired this poll, else fired = cur
//     silently when cond does not hold (exit reset); observed =
//     cur every poll.
//
// The setters are only called after the entry exists (seeded or
// previously stored), per the store helper contract.
func applyD17(d17 *store.StatePR, dim eventDimension) bool {
	name := string(dim.name)
	stored, ok := d17.GetEventValue(name)
	if !ok {
		d17.SeedEventValue(name, dim.cur)
		return dim.seedExempt && dim.cond
	}
	fire := dim.cond && dim.cur != stored.Fired
	if fire || !dim.cond {
		d17.SetEventFired(name, dim.cur)
	}
	d17.SetEventObserved(name, dim.cur)
	return fire
}

type reminderLifecycle struct {
	WaitingSince   *time.Time
	LastRemindedAt *time.Time
	Due            bool
}

// updateReminderLifecycle applies SPEC 7.3. See the package-level
// lifecycle notes on Detect for the precedence rules.
func updateReminderLifecycle(in DetectInput, after Derived, now time.Time) reminderLifecycle {
	curr := in.Current
	clearClock := after.Approved || after.EffectiveChangesRequested ||
		curr.IsDraft || curr.State == "MERGED" || curr.State == "CLOSED"
	if clearClock {
		return reminderLifecycle{}
	}

	// Clock-start conditions (SPEC 7.3 first bullet): open, not
	// draft, not approved, not effective-CR (both covered by the
	// clear branch above, restated here so the predicate reads
	// whole), review requested from someone or team_asked_at set,
	// and owner entered the ask-team phase (self_reviewed_at or
	// team_asked_at set). CODEOWNERS auto-requests alone therefore
	// never start the clock.
	canRun := curr.State == "OPEN" && !curr.IsDraft && !after.Approved &&
		!after.EffectiveChangesRequested &&
		(len(curr.ReviewRequests) > 0 || in.Tracked.TeamAskedAt != nil) &&
		(in.Tracked.SelfReviewedAt != nil || in.Tracked.TeamAskedAt != nil)
	if !canRun {
		return reminderLifecycle{
			WaitingSince:   cloneTimePtr(in.WaitingSince),
			LastRemindedAt: cloneTimePtr(in.LastRemindedAt),
		}
	}

	waiting := cloneTimePtr(in.WaitingSince)
	lastReminded := cloneTimePtr(in.LastRemindedAt)
	if freshTeamAsked(in, waiting) {
		waiting = cloneTimePtr(in.Tracked.TeamAskedAt)
		lastReminded = nil
	} else if waiting == nil {
		started := now
		waiting = &started
	}

	timeout, repeat := resolveReminderDurations(in)
	if waiting != nil && !after.Snoozed &&
		!now.Before(waiting.Add(timeout)) &&
		(lastReminded == nil || !now.Before(lastReminded.Add(repeat))) {
		stamped := now
		return reminderLifecycle{WaitingSince: waiting, LastRemindedAt: &stamped, Due: true}
	}
	return reminderLifecycle{WaitingSince: waiting, LastRemindedAt: lastReminded}
}

// freshTeamAsked reports whether team_asked_at was set (or reset)
// after the last successful poll and after the current clock origin
// — i.e. a mark this poll is the first to observe. Precisely:
//
//	team_asked_at != nil
//	&& (LastPollAt == nil || team_asked_at.After(*LastPollAt))
//	&& (waitingSince == nil || team_asked_at.After(*waitingSince))
//
// The LastPollAt clause is what makes the reset fire exactly once:
// the poll that first observes the mark becomes the last successful
// poll, so later polls see team_asked_at <= LastPollAt. The
// waitingSince clause is the belt-and-braces guard for polls that
// did not advance generated_at (per-repo partial failures): after a
// reset waiting_since == team_asked_at, so the strict After fails
// and the clock is not reset a second time. A mark backdated to or
// before waiting_since / the last poll is not fresh.
func freshTeamAsked(in DetectInput, waitingSince *time.Time) bool {
	if in.Tracked.TeamAskedAt == nil {
		return false
	}
	ta := *in.Tracked.TeamAskedAt
	if in.LastPollAt != nil && !ta.After(*in.LastPollAt) {
		return false
	}
	if waitingSince != nil && !ta.After(*waitingSince) {
		return false
	}
	return true
}

// resolveReminderDurations resolves timeout/repeat with precedence
// PR > feature > config per field, falling back to the SPEC 4.1
// example defaults (48h / 24h) when the whole chain is absent.
func resolveReminderDurations(in DetectInput) (timeout, repeat time.Duration) {
	timeoutHours := pickReminderHours(
		reminderField(in.Tracked.Reminder, func(c *store.ReminderConfig) int { return c.TimeoutHours }),
		reminderField(in.FeatureReminder, func(c *store.ReminderConfig) int { return c.TimeoutHours }),
		in.ConfigReminder.TimeoutHours)
	repeatHours := pickReminderHours(
		reminderField(in.Tracked.Reminder, func(c *store.ReminderConfig) int { return c.RepeatHours }),
		reminderField(in.FeatureReminder, func(c *store.ReminderConfig) int { return c.RepeatHours }),
		in.ConfigReminder.RepeatHours)
	if timeoutHours == 0 {
		timeoutHours = 48
	}
	if repeatHours == 0 {
		repeatHours = 24
	}
	return time.Duration(timeoutHours) * time.Hour, time.Duration(repeatHours) * time.Hour
}

func reminderField(c *store.ReminderConfig, get func(*store.ReminderConfig) int) int {
	if c == nil {
		return 0
	}
	return get(c)
}

func pickReminderHours(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

// --- helpers ---------------------------------------------------------------

func isTerminalGitHubState(state string) bool {
	return state == "MERGED" || state == "CLOSED"
}

func approvingReviewers(pr github.PR) []string {
	// Lowercased logins, as before B3 (the review_approved dedup
	// key and the ApprovingReviewers context field are login
	// lists, not identity strings). sortedIdentities dedupes the
	// rare case of two identity kinds sharing one login and
	// sorts ascending, matching the old sortLogins order on
	// already-lowercased entries.
	out := []string{}
	for _, rev := range latestReviewsByAuthor(pr) {
		if rev.State == "APPROVED" {
			out = append(out, strings.ToLower(rev.AuthorLogin))
		}
	}
	return sortedIdentities(out)
}

// latestReviewWithState returns the winning review in the given
// state under the SPEC-HOOKS-V2 section 5.2 order (pickLatestReview
// over the per-author latest reviews): latest submittedAt wins,
// ties break by identity ascending with zero submittedAt last.
// This selection is also the {{reviewer}} derivation for review
// events; EventContext.Reviewer carries the winner's login.
func latestReviewWithState(pr github.PR, state string) (github.Review, bool) {
	candidates := []github.Review{}
	for _, rev := range latestReviewsByAuthor(pr) {
		if rev.State == state {
			candidates = append(candidates, rev)
		}
	}
	return pickLatestReview(candidates)
}

func latestCompletedAt(checks []github.Check) time.Time {
	var latest time.Time
	for _, check := range checks {
		if check.CompletedAt.After(latest) {
			latest = check.CompletedAt
		}
	}
	return latest
}

// commentedSet returns the sorted (identity,submittedAt) members
// of pr's per-author latest reviews in state COMMENTED, plus the
// member -> winning review map. Member encoding is
// identity + ":" + submittedAt (RFC3339Nano, "" when zero).
func commentedSet(pr github.PR) ([]string, map[string]github.Review) {
	byMember := map[string]github.Review{}
	members := []string{}
	latest := latestReviewsByAuthor(pr)
	for _, id := range sortedReviewIdentities(latest) {
		rev := latest[id]
		if rev.State != "COMMENTED" {
			continue
		}
		member := id + ":" + formatKeyTime(rev.SubmittedAt)
		byMember[member] = rev
		members = append(members, member)
	}
	return sortedIdentities(members), byMember
}

// dismissedSet returns the sorted (identity,submittedAt) members
// for reviewers whose Previous latest review was APPROVED or
// CHANGES_REQUESTED and who are now absent from curr's latest
// reviews or latest DISMISSED, plus the member -> previous review
// map (for Reviewer selection over gained members). The
// submittedAt in each member is the PREVIOUS review's. A nil
// previous yields no members.
func dismissedSet(curr github.PR, previous *github.PR) ([]string, map[string]github.Review) {
	if previous == nil {
		return []string{}, nil
	}
	currLatest := latestReviewsByAuthor(curr)
	prevLatest := latestReviewsByAuthor(*previous)
	members := []string{}
	byMember := map[string]github.Review{}
	for _, id := range sortedReviewIdentities(prevLatest) {
		prevRev := prevLatest[id]
		if prevRev.State != "APPROVED" && prevRev.State != "CHANGES_REQUESTED" {
			continue
		}
		currRev, ok := currLatest[id]
		if ok && currRev.State != "DISMISSED" {
			continue
		}
		member := id + ":" + formatKeyTime(prevRev.SubmittedAt)
		byMember[member] = prevRev
		members = append(members, member)
	}
	return sortedIdentities(members), byMember
}

// identityNamePart returns the login-or-slug part of an identity
// (everything after the kind prefix's first colon), or the whole
// string when it carries no colon.
func identityNamePart(identity string) string {
	if i := strings.Index(identity, ":"); i >= 0 {
		return identity[i+1:]
	}
	return identity
}

// identityDiff returns the sorted members of current absent from
// previous.
func identityDiff(current, previous []string) []string {
	prev := make(map[string]bool, len(previous))
	for _, id := range previous {
		prev[id] = true
	}
	out := []string{}
	for _, id := range current {
		if !prev[id] {
			out = append(out, id)
		}
	}
	return sortedIdentities(out)
}

// removedRequestIdentities returns the sorted request identities
// present in previousRequests, absent from curr's requests, and
// with no review in curr by that login (lowercased name part)
// submitted after lastPollAt (zero time compares as "any submitted
// review suppresses"). Invisibility windows are documented on the
// reviewer_removed row in eventDimensions.
func removedRequestIdentities(previousRequests []github.ReviewRequest, curr github.PR, lastPollAt *time.Time) []string {
	threshold := time.Time{}
	if lastPollAt != nil {
		threshold = *lastPollAt
	}
	currIDs := reviewRequestIdentities(curr.ReviewRequests)
	removed := identityDiff(reviewRequestIdentities(previousRequests), currIDs)
	out := []string{}
	for _, id := range removed {
		login := strings.ToLower(identityNamePart(id))
		suppressed := false
		for _, rev := range curr.LatestReviews {
			if strings.ToLower(strings.TrimSpace(rev.AuthorLogin)) == login && rev.SubmittedAt.After(threshold) {
				suppressed = true
				break
			}
		}
		if !suppressed {
			out = append(out, id)
		}
	}
	return sortedIdentities(out)
}

// pendingCIValue is the ci_pending cur value for one snapshot:
// headOid + ":" + the latest StartedAt among pending checks,
// falling back to the latest completedAt when no pending check
// carries a startedAt (StatusContexts and pre-B3 snapshots).
func pendingCIValue(pr github.PR) string {
	var latestStarted time.Time
	for _, check := range pr.Checks {
		if CategorizeCheck(check) == CheckPending && check.StartedAt.After(latestStarted) {
			latestStarted = check.StartedAt
		}
	}
	ts := latestStarted
	if ts.IsZero() {
		ts = latestCompletedAt(pr.Checks)
	}
	return pr.HeadRefOid + ":" + formatKeyTime(ts)
}

func gainsMember(current, previous []string) bool {
	prev := make(map[string]bool, len(previous))
	for _, name := range previous {
		prev[name] = true
	}
	for _, name := range current {
		if !prev[name] {
			return true
		}
	}
	return false
}

func pendingReviewerNames(requests []github.ReviewRequest) []string {
	out := []string{}
	for _, req := range requests {
		name := strings.TrimSpace(req.Login)
		if name == "" {
			name = strings.TrimSpace(req.Slug)
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

func formatKeyTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func copyEventValues(in map[string]store.EventValue) map[string]store.EventValue {
	out := make(map[string]store.EventValue, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
