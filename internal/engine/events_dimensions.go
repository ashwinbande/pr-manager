package engine

import (
	"fmt"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"strings"
	"time"
)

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
