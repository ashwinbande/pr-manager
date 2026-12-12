package engine

import (
	"fmt"
	"sort"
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
//   - First-seen OPEN snapshot: there is no previous snapshot, so the
//     per-dimension previous values are the zero values (decision "",
//     CI category of an empty check list under this repo's require_ci,
//     not conflicting, zero unresolved threads, failing set empty).
//     Dimension events whose condition holds therefore fire on the
//     first poll of a never-polled open PR — SPEC section 5 only makes
//     first-seen *terminal* snapshots silent.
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

const (
	EventReviewApproved         EventName = "review_approved"
	EventReviewChangesRequested EventName = "review_changes_requested"
	EventNewUnresolvedComment   EventName = "new_unresolved_comment"
	EventCIPassed               EventName = "ci_passed"
	EventCIFailed               EventName = "ci_failed"
	EventPRConflicted           EventName = "pr_conflicted"
	EventPRMerged               EventName = "pr_merged"
	EventPRClosed               EventName = "pr_closed"
	EventReadyToMerge           EventName = "ready_to_merge"
	EventStackUnblocked         EventName = "stack_unblocked"
	EventReminderDue            EventName = "reminder_due"
)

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
	// / latest CHANGES_REQUESTED reviewer) and "" otherwise.
	Reviewer string `json:"reviewer,omitempty"`
	// Reviewers is the pending reviewer list of SPEC 8.2
	// {{reviewers}}: user logins and team slugs from the current
	// snapshot's reviewRequests, in snapshot order.
	Reviewers []string `json:"reviewers,omitempty"`

	FailingChecks   []string `json:"failing_checks,omitempty"`
	UnresolvedCount int      `json:"unresolved_count"`
	// WaitingHours is whole hours since the (updated) waiting_since,
	// 0 when the clock is not running.
	WaitingHours  int    `json:"waiting_hours"`
	Status        Status `json:"status"`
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
// Schedule is "" until stage (d): schedule runs will carry their
// schedule name here and ride in the same snapshot list shape.
type ResolvedRun struct {
	Scope          HookScope    `json:"scope"`
	Feature        string       `json:"feature,omitempty"`
	Command        string       `json:"command"`
	TimeoutSeconds int          `json:"timeout_seconds"`
	Vars           store.VarMap `json:"-"`
	Context        EventContext `json:"context"`
	Schedule       string       `json:"schedule,omitempty"`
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
// (WaitingSince, LastRemindedAt, UnresolvedEpoch, Fired,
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
	Fired                map[string]string

	BeforeSiblings []Sibling
	AfterSiblings  []Sibling

	// Baseline marks a first-ever terminal snapshot (SPEC section
	// 5): detection is silent. Detect also treats Previous == nil
	// with a terminal Current as a baseline even without the flag.
	Baseline bool

	// LastPollAt is the last *successful* poll time (prior
	// state.yaml generated_at), nil if no poll has ever fully
	// succeeded. Used only to recognise a fresh team_asked_at mark.
	LastPollAt *time.Time
}

// DetectResult is the updated lifecycle state for one PR plus the
// events this poll produced, in SPEC 7.2 table order. The caller
// persists Fired/WaitingSince/LastRemindedAt/UnresolvedEpoch/
// CRReviewers/StackBlockedBy together with the snapshot in one
// state.yaml write (see the stamping handoff note above).
type DetectResult struct {
	Events          []Event
	Fired           map[string]string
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

	fired := copyFired(in.Fired)
	epoch := in.UnresolvedEpoch
	if in.Previous != nil && curr.UnresolvedThreadCount < in.Previous.UnresolvedThreadCount {
		epoch++
	}
	res := DetectResult{
		Fired:           fired,
		UnresolvedEpoch: epoch,
		CRReviewers:     after.UpdatedCRReviewers,
		After:           after,
		Events:          []Event{},
	}

	// Silent baseline: first-ever snapshot already terminal.
	if in.Baseline || (in.Previous == nil && isTerminalGitHubState(curr.State)) {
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
	fire := func(name EventName, key string, ctx EventContext) {
		if existing, ok := fired[string(name)]; ok && existing == key {
			return
		}
		fired[string(name)] = key
		ctx.Event = name
		res.Events = append(res.Events, Event{Name: name, DedupKey: key, Context: ctx})
	}

	prevDecision, prevMergeable, prevCount := "", "", 0
	var prevFailing []string
	prevCI := CIRollup(nil, in.RequireCI)
	if in.Previous != nil {
		prevDecision = in.Previous.ReviewDecision
		prevMergeable = in.Previous.Mergeable
		prevCount = in.Previous.UnresolvedThreadCount
		prevFailing = failingCheckNames(in.Previous.Checks)
		prevCI = CIRollup(in.Previous.Checks, in.RequireCI)
	}

	// 1. review_approved: decision transitions to APPROVED.
	if prevDecision != "APPROVED" && curr.ReviewDecision == "APPROVED" {
		approvers := approvingReviewers(curr)
		reviewer, submitted := "", time.Time{}
		if rev, ok := latestReviewWithState(curr, "APPROVED"); ok {
			reviewer, submitted = rev.AuthorLogin, rev.SubmittedAt
		}
		key := strings.Join(approvers, ",") + ":" + formatKeyTime(submitted)
		fire(EventReviewApproved, key, makeContext(reviewer, after.BlockedBy, approvers, nil))
	}

	// 2. review_changes_requested: latest CR reviewer's latest
	// review became CHANGES_REQUESTED (exact review not already the
	// previous latest for that reviewer).
	if rev, ok := latestReviewWithState(curr, "CHANGES_REQUESTED"); ok {
		isNew := true
		if in.Previous != nil {
			if prevRev, exists := latestReviewsByAuthor(*in.Previous)[strings.ToLower(rev.AuthorLogin)]; exists &&
				prevRev.State == "CHANGES_REQUESTED" &&
				prevRev.SubmittedAt.Equal(rev.SubmittedAt) &&
				prevRev.CommitOid == rev.CommitOid {
				isNew = false
			}
		}
		if isNew {
			key := fmt.Sprintf("%s:%s:%s", rev.AuthorLogin, formatKeyTime(rev.SubmittedAt), rev.CommitOid)
			fire(EventReviewChangesRequested, key,
				makeContext(rev.AuthorLogin, after.BlockedBy, nil, CurrentCRReviewers(curr)))
		}
	}

	// 3. new_unresolved_comment: count increased (epoch already
	// advanced above on a decrease).
	if curr.UnresolvedThreadCount > prevCount {
		key := fmt.Sprintf("%s:%d:%d", curr.HeadRefOid, curr.UnresolvedThreadCount, epoch)
		fire(EventNewUnresolvedComment, key, makeContext("", after.BlockedBy, nil, nil))
	}

	// 4. ci_passed: transition into actual green (never from green,
	// never for CI-none, which is not CIGreen).
	if after.CI == CIGreen && prevCI != CIGreen {
		key := curr.HeadRefOid + ":" + formatKeyTime(latestCompletedAt(curr.Checks))
		fire(EventCIPassed, key, makeContext("", after.BlockedBy, nil, nil))
	}

	// 5. ci_failed: set gains a member on this head, category
	// transitions non-failed -> failed, or the head changed (fresh
	// failure episode on a new commit).
	if after.CI == CIFailed {
		freshEpisode := in.Previous == nil || in.Previous.HeadRefOid != curr.HeadRefOid || prevCI != CIFailed
		if freshEpisode || gainsMember(after.FailingChecks, prevFailing) {
			key := curr.HeadRefOid + ":" + strings.Join(after.FailingChecks, ",")
			fire(EventCIFailed, key, makeContext("", after.BlockedBy, nil, nil))
		}
	}

	// 6. pr_conflicted: mergeable becomes CONFLICTING.
	if curr.Mergeable == "CONFLICTING" && prevMergeable != "CONFLICTING" {
		key := curr.HeadRefOid + ":" + curr.BaseRefOid
		fire(EventPRConflicted, key, makeContext("", after.BlockedBy, nil, nil))
	}

	// 7/8. Terminal transitions, once ever, never for a baseline
	// (handled by the silent-baseline return above, plus the
	// Previous != nil requirement here).
	if in.Previous != nil {
		if curr.State == "MERGED" && in.Previous.State != "MERGED" {
			fire(EventPRMerged, "terminal", makeContext("", after.BlockedBy, nil, nil))
		}
		if curr.State == "CLOSED" && in.Previous.State != "CLOSED" {
			fire(EventPRClosed, "terminal", makeContext("", after.BlockedBy, nil, nil))
		}
	}

	// 9. ready_to_merge: transition into derived status row 8.
	beforeStatus := Status("")
	if before != nil {
		beforeStatus = before.Status
	}
	if beforeStatus != StatusReadyToMerge && after.Status == StatusReadyToMerge {
		fire(EventReadyToMerge, curr.HeadRefOid, makeContext("", after.BlockedBy, nil, nil))
	}

	// 10. stack_unblocked: blocked last poll, not blocked now,
	// still open. BlockedBy in the context is the removed blocker.
	if before != nil && before.StackBlocked && !after.StackBlocked && curr.State == "OPEN" {
		removed := before.LowestPositionBlocker
		if removed == 0 {
			removed = before.BlockedBy
		}
		key := fmt.Sprintf("%s:%d", curr.HeadRefOid, removed)
		fire(EventStackUnblocked, key, makeContext("", removed, nil, nil))
	}

	// 11. reminder_due: throttled by last_reminded_at (already
	// stamped = now by updateReminderLifecycle), not by a dedup key.
	if lifecycle.Due {
		ctx := makeContext("", after.BlockedBy, nil, nil)
		ctx.Event = EventReminderDue
		res.Events = append(res.Events, Event{Name: EventReminderDue, Context: ctx})
	}

	return res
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
	out := []string{}
	for login, rev := range latestReviewsByAuthor(pr) {
		if rev.State == "APPROVED" {
			out = append(out, login)
		}
	}
	sortLogins(out)
	return out
}

// latestReviewWithState returns the latest-per-author review in the
// given state with the greatest submittedAt (ties: smallest login,
// for determinism).
func latestReviewWithState(pr github.PR, state string) (github.Review, bool) {
	byAuthor := latestReviewsByAuthor(pr)
	logins := make([]string, 0, len(byAuthor))
	for login := range byAuthor {
		logins = append(logins, login)
	}
	sort.Strings(logins)
	var best github.Review
	found := false
	for _, login := range logins {
		rev := byAuthor[login]
		if rev.State != state {
			continue
		}
		if !found || rev.SubmittedAt.After(best.SubmittedAt) {
			best, found = rev, true
		}
	}
	return best, found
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

func copyFired(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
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
