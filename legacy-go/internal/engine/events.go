package engine

import (
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"time"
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
