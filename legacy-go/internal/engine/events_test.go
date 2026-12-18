package engine

import (
	"pr-manager/internal/config"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"reflect"
	"slices"
	"testing"
	"time"
)

var evNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

const evURL = "https://github.com/owner/repo/pull/7002"

func mustTime(s string) time.Time {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return ts
}

func timePtr(ts time.Time) *time.Time { return &ts }

func greenAt(name, completed string) github.Check {
	return github.Check{Name: name, Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS", CompletedAt: mustTime(completed)}
}

func failedAt(name, completed string) github.Check {
	return github.Check{Name: name, Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE", CompletedAt: mustTime(completed)}
}

func pendingCheck(name string) github.Check {
	return github.Check{Name: name, Kind: "CheckRun", Status: "IN_PROGRESS"}
}

func evPR() github.PR {
	return github.PR{
		Number:         7002,
		Title:          "work",
		URL:            evURL,
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		HeadRefOid:     "head1",
		BaseRefOid:     "base1",
		Checks:         []github.Check{greenAt("ci", "2026-12-11T10:00:00Z")},
		LatestReviews:  []github.Review{},
		ReviewRequests: []github.ReviewRequest{},
	}
}

func baseTracked() store.TrackedPR {
	return store.TrackedPR{URL: evURL, Stack: 1}
}

type evStepOpts struct {
	requireCI      *bool
	featureRemind  *store.ReminderConfig
	configRemind   store.ReminderConfig
	baseline       bool
	beforeSiblings []Sibling
	afterSiblings  []Sibling
}

// evHarness replays polls the way internal/poll threads state: each
// step's result lifecycle becomes the next step's prior lifecycle,
// the current snapshot becomes the next previous snapshot, and
// now becomes the next step's LastPollAt.
type evHarness struct {
	prev        *github.PR
	waiting     *time.Time
	last        *time.Time
	epoch       int
	eventValues map[string]store.EventValue
	// primed marks that the harness has already established (or
	// deliberately skipped) the seeded EventValues for prev. Tests
	// exercising upgrade-day seeding set primed=true with nil
	// eventValues before the first run.
	primed      bool
	crReviewers []string
	lastPoll    *time.Time
	requireCI   bool
}

func newEvHarness(prev *github.PR) *evHarness {
	return &evHarness{prev: prev, requireCI: true}
}

func (h *evHarness) run(now time.Time, curr github.PR, tracked store.TrackedPR, opts evStepOpts) DetectResult {
	requireCI := h.requireCI
	if opts.requireCI != nil {
		requireCI = *opts.requireCI
	}
	// B2: a harness built with a previous snapshot represents a PR
	// already polled at least once, so its EventValues are the ones
	// that poll seeded from prev. Establish them by priming with an
	// identical-snapshot Detect (absent values seed both = prev's
	// cur values) on the first run only; the priming result's
	// reminder/lifecycle outputs are discarded. Tests that want
	// genuine first-observation seeding set h.primed = true (or
	// construct the harness with prev == nil).
	if !h.primed {
		h.primed = true
		if h.prev != nil && h.eventValues == nil {
			primer := Detect(DetectInput{
				URL:                  h.prev.URL,
				Feature:              "Feature",
				Repo:                 "owner/repo",
				Previous:             h.prev,
				Current:              *h.prev,
				Tracked:              tracked,
				RequireCI:            requireCI,
				PersistedCRReviewers: h.crReviewers,
				WaitingSince:         h.waiting,
				LastRemindedAt:       h.last,
				UnresolvedEpoch:      h.epoch,
				BeforeSiblings:       opts.beforeSiblings,
				AfterSiblings:        opts.beforeSiblings,
				LastPollAt:           h.lastPoll,
			}, now)
			h.eventValues = primer.EventValues
		}
	}
	res := Detect(DetectInput{
		URL:                  curr.URL,
		Feature:              "Feature",
		Repo:                 "owner/repo",
		Previous:             h.prev,
		Current:              curr,
		Tracked:              tracked,
		RequireCI:            requireCI,
		FeatureReminder:      opts.featureRemind,
		ConfigReminder:       opts.configRemind,
		PersistedCRReviewers: h.crReviewers,
		WaitingSince:         h.waiting,
		LastRemindedAt:       h.last,
		UnresolvedEpoch:      h.epoch,
		EventValues:          h.eventValues,
		BeforeSiblings:       opts.beforeSiblings,
		AfterSiblings:        opts.afterSiblings,
		Baseline:             opts.baseline,
		LastPollAt:           h.lastPoll,
	}, now)
	copied := curr
	h.prev = &copied
	h.waiting = res.WaitingSince
	h.last = res.LastRemindedAt
	h.epoch = res.UnresolvedEpoch
	h.eventValues = res.EventValues
	h.crReviewers = res.CRReviewers
	h.lastPoll = timePtr(now)
	return res
}

func eventNames(res DetectResult) []string {
	names := make([]string, 0, len(res.Events))
	for _, e := range res.Events {
		names = append(names, string(e.Name))
	}
	return names
}

func wantEvents(t *testing.T, res DetectResult, want ...string) {
	t.Helper()
	got := eventNames(res)
	if len(want) == 0 {
		if len(got) != 0 {
			t.Fatalf("events = %v, want none (full %+v)", got, res.Events)
		}
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v (full %+v)", got, want, res.Events)
	}
}

func wantTimePtr(t *testing.T, label string, got, want *time.Time) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s = %v, want nil", label, *got)
		}
		return
	}
	if got == nil || !got.Equal(*want) {
		t.Fatalf("%s = %v, want %v", label, got, *want)
	}
}

// detectOnce builds a one-shot input with Previous == Current == pr
// (so no dimension transitions fire) and lets the caller mutate it.
func detectOnce(pr github.PR, now time.Time, mutate func(*DetectInput)) DetectResult {
	prev := pr
	in := DetectInput{
		URL:                  pr.URL,
		Feature:              "Feature",
		Repo:                 "owner/repo",
		Previous:             &prev,
		Current:              pr,
		Tracked:              baseTracked(),
		RequireCI:            true,
		PersistedCRReviewers: nil,
	}
	if mutate != nil {
		mutate(&in)
	}
	return Detect(in, now)
}

// seededValuesFor returns the EventValues a poll of prev against
// itself seeds (both fields = prev's cur values) — the stored
// state a transition test's Previous snapshot implies under B2.
func seededValuesFor(prev github.PR) map[string]store.EventValue {
	return Detect(DetectInput{
		URL: prev.URL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: prev, Tracked: baseTracked(), RequireCI: true,
	}, evNow).EventValues
}

func TestDetectUnresolvedEpochRefires(t *testing.T) {
	// 1 -> 2 -> 1 -> 2 on one head refires because the epoch
	// advanced on the decrease (SPEC 7.2/4.3).
	prev := evPR()
	prev.UnresolvedThreadCount = 1
	h := newEvHarness(&prev)

	curr := evPR()
	curr.UnresolvedThreadCount = 1
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	if res.UnresolvedEpoch != 0 {
		t.Fatalf("epoch after unchanged 1 = %d, want 0", res.UnresolvedEpoch)
	}

	curr.UnresolvedThreadCount = 2
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_unresolved_comment")
	if got := res.Events[0].DedupKey; got != "head1:2:0" {
		t.Fatalf("first 2 key = %q, want head1:2:0", got)
	}
	if res.Events[0].Context.UnresolvedCount != 2 {
		t.Fatalf("context unresolved = %d, want 2", res.Events[0].Context.UnresolvedCount)
	}

	curr.UnresolvedThreadCount = 1
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	if res.UnresolvedEpoch != 1 {
		t.Fatalf("epoch after decrease to 1 = %d, want 1", res.UnresolvedEpoch)
	}

	curr.UnresolvedThreadCount = 2
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_unresolved_comment")
	if got := res.Events[0].DedupKey; got != "head1:2:1" {
		t.Fatalf("second 2 key = %q, want head1:2:1 (epoch separates it)", got)
	}

	// Unchanged re-poll fires nothing; a further decrease advances
	// the epoch again, so the next rise refires under epoch 2.
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr.UnresolvedThreadCount = 0
	res = h.run(evNow.Add(5*time.Hour), curr, baseTracked(), evStepOpts{})
	// B5: 2 -> 0 resolves all threads, so threads_resolved fires.
	wantEvents(t, res, "threads_resolved")
	if res.UnresolvedEpoch != 2 {
		t.Fatalf("epoch after decrease to 0 = %d, want 2", res.UnresolvedEpoch)
	}
	curr.UnresolvedThreadCount = 2
	res = h.run(evNow.Add(6*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_unresolved_comment")
	if got := res.Events[0].DedupKey; got != "head1:2:2" {
		t.Fatalf("third 2 key = %q, want head1:2:2", got)
	}
}

func TestDetectCIFailedGainFiresEachTime(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:A" {
		t.Fatalf("A-only key = %q, want head1:A", got)
	}
	if !reflect.DeepEqual(res.Events[0].Context.FailingChecks, []string{"A"}) {
		t.Fatalf("context failing = %v, want [A]", res.Events[0].Context.FailingChecks)
	}

	// A+B (listed B,A): the set gained B, so it fires again with the
	// sorted failing set in the key.
	curr.Checks = []github.Check{
		failedAt("B", "2026-12-11T10:05:00Z"),
		failedAt("A", "2026-12-11T10:00:00Z"),
	}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed")
	if got := res.Events[0].DedupKey; got != "head1:A,B" {
		t.Fatalf("A+B key = %q, want head1:A,B", got)
	}
	if !reflect.DeepEqual(res.Events[0].Context.FailingChecks, []string{"A", "B"}) {
		t.Fatalf("context failing = %v, want sorted [A B]", res.Events[0].Context.FailingChecks)
	}

	// Unchanged A+B re-poll: no gain, no fire. Shrinking to B only: no gain.
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	curr.Checks = []github.Check{failedAt("B", "2026-12-11T10:05:00Z")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// A failure on a NEW head is a fresh episode even with the same
	// failing check name. The head change also fires new_commits
	// (B4), before ci_failed in section 3 poll order.
	curr.HeadRefOid = "head2"
	res = h.run(evNow.Add(4*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "new_commits", "ci_failed")
	if got := res.Events[1].DedupKey; got != "head2:B" {
		t.Fatalf("new-head key = %q, want head2:B", got)
	}
}

func TestDetectCIPassedRerunSameHead(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T10:00:00Z")}
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:2026-12-11T10:00:00Z" {
		t.Fatalf("first green key = %q, want head1 + first completedAt", got)
	}

	// Green -> green rerun (new completion) is not a transition.
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T11:00:00Z")}
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Failed -> green rerun on the same head fires again: the rerun's
	// new completion time makes a fresh dedup key.
	curr.Checks = []github.Check{failedAt("ci", "2026-12-11T12:00:00Z")}
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T13:00:00Z")}
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:2026-12-11T13:00:00Z" {
		t.Fatalf("rerun green key = %q, want head1 + rerun completedAt", got)
	}
}

func TestDetectCIPassedStatusContextAndCINone(t *testing.T) {
	// StatusContext createdAt is mapped into completedAt by the
	// client, so it is the ci_passed key material.
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	h := newEvHarness(&prev)
	curr := evPR()
	curr.Checks = []github.Check{{
		Name: "legacy", Kind: "StatusContext", State: "SUCCESS",
		CompletedAt: mustTime("2026-12-11T09:30:00Z"),
	}}
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:2026-12-11T09:30:00Z" {
		t.Fatalf("statuscontext green key = %q, want head1 + createdAt", got)
	}

	// CI-none itself never fires ci_passed, but none -> actual green does.
	prevNone := evPR()
	prevNone.Checks = nil
	h2 := newEvHarness(&prevNone)
	h2.requireCI = false
	currNone := evPR()
	currNone.Checks = nil
	res = h2.run(evNow, currNone, baseTracked(), evStepOpts{})
	wantEvents(t, res)
	if res.After.CI != CINone {
		t.Fatalf("CI = %q, want none", res.After.CI)
	}
	currGreen := evPR()
	res = h2.run(evNow.Add(time.Hour), currGreen, baseTracked(), evStepOpts{})
	wantEvents(t, res, "ci_passed")
}

func TestDetectConflictClearConflictRefires(t *testing.T) {
	prev := evPR()
	h := newEvHarness(&prev)

	curr := evPR()
	curr.Mergeable = "CONFLICTING"
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_conflicted", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:base1" {
		t.Fatalf("conflict key = %q, want head1:base1", got)
	}

	// Still conflicting on the same base/head: no refire.
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// Base advanced and conflict cleared (conflict_resolved fires,
	// B4), then conflict returns on the new base: refires (key
	// carries the new baseRefOid).
	curr.Mergeable = "MERGEABLE"
	curr.BaseRefOid = "base2"
	res = h.run(evNow.Add(2*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "conflict_resolved", "status_changed")
	curr.Mergeable = "CONFLICTING"
	res = h.run(evNow.Add(3*time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_conflicted", "status_changed")
	if got := res.Events[0].DedupKey; got != "head1:base2" {
		t.Fatalf("second conflict key = %q, want head1:base2", got)
	}
}

func TestDetectSnoozeSuppressesReminderOnly(t *testing.T) {
	waitingSince := evNow.Add(-72 * time.Hour)
	snoozeUntil := evNow.Add(24 * time.Hour)
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))
	tracked.SnoozedUntil = &snoozeUntil

	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&prev)
	h.waiting = timePtr(waitingSince)

	curr := evPR()
	curr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
	curr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}

	// Past the 48h timeout but snoozed: no reminder_due, clock keeps
	// running untouched — and ci_failed still fires during snooze.
	res := h.run(evNow, curr, tracked, evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")
	wantTimePtr(t, "waiting_since while snoozed", res.WaitingSince, &waitingSince)
	wantTimePtr(t, "last_reminded_at while snoozed", res.LastRemindedAt, nil)

	// First poll after snooze expiry: the long-elapsed clock fires.
	now2 := evNow.Add(25 * time.Hour)
	res = h.run(now2, curr, tracked, evStepOpts{})
	wantEvents(t, res, "reminder_due")
	wantTimePtr(t, "waiting_since after expiry", res.WaitingSince, &waitingSince)
	wantTimePtr(t, "last_reminded_at stamped at poll", res.LastRemindedAt, &now2)
	if got := res.Events[0].Context.WaitingHours; got != 97 {
		t.Fatalf("reminder waiting_hours = %d, want 97", got)
	}
}

func TestDetectCIPendingBlipDoesNotRestartClock(t *testing.T) {
	waitingSince := evNow.Add(-46 * time.Hour)
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-50 * time.Hour))

	prev := evPR() // green, requests outstanding
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&prev)
	h.waiting = timePtr(waitingSince)

	// ci_pending blip (e.g. trivial rebase): clock origin unchanged.
	// B5: entering pending fires ci_pending.
	curr := evPR()
	curr.Checks = []github.Check{pendingCheck("ci")}
	curr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	res := h.run(evNow, curr, tracked, evStepOpts{})
	wantEvents(t, res, "ci_pending", "status_changed")
	wantTimePtr(t, "waiting_since after ci_pending blip", res.WaitingSince, &waitingSince)

	// ci_failed primary status also preserves the clock.
	curr.Checks = []github.Check{failedAt("ci", "2026-12-11T11:00:00Z")}
	res = h.run(evNow.Add(time.Hour), curr, tracked, evStepOpts{})
	wantEvents(t, res, "ci_failed", "status_changed")
	wantTimePtr(t, "waiting_since after ci_failed", res.WaitingSince, &waitingSince)

	// At 48h elapsed the original clock is due — the blips never
	// restarted it (waiting_since is still the seeded origin).
	curr.Checks = []github.Check{greenAt("ci", "2026-12-11T13:00:00Z")}
	now3 := evNow.Add(2 * time.Hour)
	res = h.run(now3, curr, tracked, evStepOpts{})
	// B6: the failed -> awaiting_review flip also fires
	// status_changed, after reminder_due (section 3 last).
	wantEvents(t, res, "ci_passed", "reminder_due", "status_changed")
	wantTimePtr(t, "waiting_since at due", res.WaitingSince, &waitingSince)
}

func TestDetectClockStartGates(t *testing.T) {
	selfAt := evNow.Add(-48 * time.Hour)
	teamAt := evNow.Add(-2 * time.Hour)

	withRequests := func() github.PR {
		pr := evPR()
		pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
		return pr
	}

	cases := []struct {
		name       string
		pr         github.PR
		mutate     func(*DetectInput)
		wantExists bool
		wantAt     *time.Time // checked when wantExists
	}{
		{
			name: "CODEOWNERS auto-request alone starts no clock",
			pr:   withRequests(),
		},
		{
			name: "self-reviewed + requested starts clock at poll now",
			pr:   withRequests(),
			mutate: func(in *DetectInput) {
				in.Tracked.SelfReviewedAt = timePtr(selfAt)
			},
			wantExists: true, wantAt: &evNow,
		},
		{
			name: "self-reviewed but nobody requested starts no clock",
			pr:   evPR(),
			mutate: func(in *DetectInput) {
				in.Tracked.SelfReviewedAt = timePtr(selfAt)
			},
		},
		{
			name: "team_asked alone starts clock at the ask moment",
			pr:   evPR(),
			mutate: func(in *DetectInput) {
				in.Tracked.TeamAskedAt = timePtr(teamAt)
			},
			wantExists: true, wantAt: &teamAt,
		},
		{
			name: "draft never starts a clock",
			pr: func() github.PR {
				pr := withRequests()
				pr.IsDraft = true
				return pr
			}(),
			mutate: func(in *DetectInput) {
				in.Tracked.SelfReviewedAt = timePtr(selfAt)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := detectOnce(tc.pr, evNow, tc.mutate)
			if tc.wantExists {
				wantTimePtr(t, "waiting_since", res.WaitingSince, tc.wantAt)
			} else {
				wantTimePtr(t, "waiting_since", res.WaitingSince, nil)
			}
			for _, e := range res.Events {
				if e.Name == EventReminderDue {
					t.Fatalf("unexpected reminder_due in %v", res.Events)
				}
			}
		})
	}
}

func TestDetectSelfReviewStartsClockAfterCodeowners(t *testing.T) {
	pr := evPR()
	pr.Checks = []github.Check{pendingCheck("ci")}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&pr)

	// CODEOWNERS auto-request, owner has not looked yet: no clock.
	res := h.run(evNow, pr, baseTracked(), evStepOpts{})
	wantTimePtr(t, "waiting_since before self-review", res.WaitingSince, nil)

	// Owner self-reviews between polls: clock starts at this poll.
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(30 * time.Minute))
	now2 := evNow.Add(time.Hour)
	res = h.run(now2, pr, tracked, evStepOpts{})
	// B6: setting self_reviewed_at between polls is poll-detected
	// as a self_reviewed event (status stays ci_pending here).
	wantEvents(t, res, "self_reviewed")
	wantTimePtr(t, "waiting_since after self-review", res.WaitingSince, &now2)
}

func TestDetectTeamAskedResetsClockOnce(t *testing.T) {
	waitingSince := evNow.Add(-30 * time.Hour)
	lastReminded := evNow.Add(-6 * time.Hour)
	teamAt := evNow.Add(-time.Hour)
	lastPoll := evNow.Add(-2 * time.Hour)

	pr := evPR()
	pr.Checks = []github.Check{pendingCheck("ci")}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&pr)
	h.waiting = timePtr(waitingSince)
	h.last = timePtr(lastReminded)
	h.lastPoll = timePtr(lastPoll)

	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-40 * time.Hour))
	tracked.TeamAskedAt = timePtr(teamAt)

	// Fresh team-asked (after last poll and after waiting_since):
	// clock resets to the ask moment, last_reminded clears.
	res := h.run(evNow, pr, tracked, evStepOpts{})
	wantEvents(t, res)
	wantTimePtr(t, "waiting_since after team-asked reset", res.WaitingSince, &teamAt)
	wantTimePtr(t, "last_reminded_at after reset", res.LastRemindedAt, nil)

	// Next poll: the same mark is no longer fresh (it is not after
	// the new LastPollAt), so the clock is not reset again.
	res = h.run(evNow.Add(time.Hour), pr, tracked, evStepOpts{})
	wantTimePtr(t, "waiting_since one poll later", res.WaitingSince, &teamAt)

	// Owner asks again between polls: resets again, to the new mark.
	teamAt2 := evNow.Add(90 * time.Minute)
	tracked.TeamAskedAt = timePtr(teamAt2)
	res = h.run(evNow.Add(2*time.Hour), pr, tracked, evStepOpts{})
	wantTimePtr(t, "waiting_since after re-ask", res.WaitingSince, &teamAt2)
	wantTimePtr(t, "last_reminded_at after re-ask", res.LastRemindedAt, nil)
}

func TestDetectReminderResolutionPrecedence(t *testing.T) {
	pr := evPR()
	pr.Checks = []github.Check{pendingCheck("ci")}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}

	run := func(waitingAge, lastAge time.Duration, prRemind, featRemind *store.ReminderConfig, cfgRemind store.ReminderConfig) DetectResult {
		tracked := baseTracked()
		tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))
		tracked.Reminder = prRemind
		return detectOnce(pr, evNow, func(in *DetectInput) {
			in.Tracked = tracked
			in.FeatureReminder = featRemind
			in.ConfigReminder = cfgRemind
			in.WaitingSince = timePtr(evNow.Add(-waitingAge))
			in.LastRemindedAt = timePtr(evNow.Add(-lastAge))
			in.LastPollAt = timePtr(evNow.Add(-time.Hour))
		})
	}
	hasDue := func(res DetectResult) bool {
		for _, e := range res.Events {
			if e.Name == EventReminderDue {
				return true
			}
		}
		return false
	}

	// Timeout 50h: config 48h would fire, feature 72h overrides.
	res := run(50*time.Hour, 100*time.Hour, nil,
		&store.ReminderConfig{TimeoutHours: 72},
		store.ReminderConfig{TimeoutHours: 48, RepeatHours: 24})
	if hasDue(res) {
		t.Fatalf("feature timeout override ignored: events %v", eventNames(res))
	}
	// PR 1h beats feature 72h.
	res = run(50*time.Hour, 100*time.Hour,
		&store.ReminderConfig{TimeoutHours: 1},
		&store.ReminderConfig{TimeoutHours: 72},
		store.ReminderConfig{TimeoutHours: 48, RepeatHours: 24})
	if !hasDue(res) {
		t.Fatalf("PR timeout override ignored: events %v", eventNames(res))
	}
	wantTimePtr(t, "last_reminded_at stamped on due", res.LastRemindedAt, &evNow)

	// Repeat: last reminded 10h ago; config repeat 1h would fire,
	// feature repeat 100h overrides and suppresses.
	res = run(100*time.Hour, 10*time.Hour, nil,
		&store.ReminderConfig{RepeatHours: 100},
		store.ReminderConfig{TimeoutHours: 48, RepeatHours: 1})
	if hasDue(res) {
		t.Fatalf("feature repeat override ignored: events %v", eventNames(res))
	}
	// PR repeat 5h beats feature 100h.
	res = run(100*time.Hour, 10*time.Hour,
		&store.ReminderConfig{RepeatHours: 5},
		&store.ReminderConfig{RepeatHours: 100},
		store.ReminderConfig{TimeoutHours: 48, RepeatHours: 1})
	if !hasDue(res) {
		t.Fatalf("PR repeat override ignored: events %v", eventNames(res))
	}
}

func TestDetectReminderRepeatWindow(t *testing.T) {
	waitingSince := evNow.Add(-72 * time.Hour)
	lastReminded := evNow.Add(-time.Hour)
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))

	pr := evPR()
	pr.Checks = []github.Check{pendingCheck("ci")}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&pr)
	h.waiting = timePtr(waitingSince)
	h.last = timePtr(lastReminded)

	// Reminded 1h ago: inside the 24h repeat window, no refire.
	res := h.run(evNow, pr, tracked, evStepOpts{})
	wantEvents(t, res)
	wantTimePtr(t, "last_reminded_at inside repeat window", res.LastRemindedAt, &lastReminded)

	// Exactly at the repeat boundary (>=) it fires again and the
	// stamp moves to this poll's now.
	now2 := lastReminded.Add(24 * time.Hour)
	res = h.run(now2, pr, tracked, evStepOpts{})
	wantEvents(t, res, "reminder_due")
	wantTimePtr(t, "waiting_since preserved across repeats", res.WaitingSince, &waitingSince)
	wantTimePtr(t, "last_reminded_at restamped", res.LastRemindedAt, &now2)

	// Immediately after: throttled again by the new stamp.
	res = h.run(now2.Add(time.Hour), pr, tracked, evStepOpts{})
	wantEvents(t, res)
}

func TestDetectApprovedClearsClock(t *testing.T) {
	tracked := baseTracked()
	tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))

	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&prev)
	h.waiting = timePtr(evNow.Add(-72 * time.Hour))
	h.last = timePtr(evNow.Add(-30 * time.Hour))

	curr := prev
	curr.ReviewDecision = "APPROVED"
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "APPROVED",
		SubmittedAt: evNow.Add(-time.Hour), CommitOid: "head1",
	}}
	res := h.run(evNow, curr, tracked, evStepOpts{})
	wantEvents(t, res, "review_approved")
	wantTimePtr(t, "waiting_since after approval", res.WaitingSince, nil)
	wantTimePtr(t, "last_reminded_at after approval", res.LastRemindedAt, nil)
}

func TestDetectEffectiveCRClearsAndBypassStartsClock(t *testing.T) {
	selfAt := evNow.Add(-100 * time.Hour)
	tracked := baseTracked()
	tracked.SelfReviewedAt = &selfAt

	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	h := newEvHarness(&prev)
	h.waiting = timePtr(evNow.Add(-72 * time.Hour))
	h.last = timePtr(evNow.Add(-30 * time.Hour))

	// Effective CR: clock cleared, CR event fires for alice.
	curr := prev
	curr.ReviewDecision = "CHANGES_REQUESTED"
	curr.ReviewRequests = nil
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "CHANGES_REQUESTED",
		SubmittedAt: evNow.Add(-time.Hour), CommitOid: "head1",
	}}
	res := h.run(evNow, curr, tracked, evStepOpts{})
	wantEvents(t, res, "review_changes_requested", "status_changed")
	if !res.After.EffectiveChangesRequested {
		t.Fatalf("after = %+v, want effective CR", res.After)
	}
	wantTimePtr(t, "waiting_since after effective CR", res.WaitingSince, nil)
	wantTimePtr(t, "last_reminded_at after effective CR", res.LastRemindedAt, nil)
	if !reflect.DeepEqual(res.CRReviewers, []string{"alice"}) {
		t.Fatalf("cr_reviewers = %v, want [alice]", res.CRReviewers)
	}

	// Owner fixes feedback and re-requests alice: the bypass applies
	// (persisted CR set {alice}, alice requested again), status falls
	// through to awaiting re-review, and a fresh clock starts now.
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "COMMENTED",
		SubmittedAt: evNow, CommitOid: "head1",
	}}
	curr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	now2 := evNow.Add(time.Hour)
	res = h.run(now2, curr, tracked, evStepOpts{})
	// B5: alice's new COMMENTED latest review gains a commented
	// member and her re-request gains a request identity.
	wantEvents(t, res, "review_commented", "reviewer_requested", "status_changed")
	if res.After.EffectiveChangesRequested || !res.After.ChangesRequestedBypassed {
		t.Fatalf("after = %+v, want bypassed (not effective) CR", res.After)
	}
	if res.After.Status != StatusAwaitingReview && res.After.Status != StatusCIPending {
		t.Fatalf("status after bypass = %q, want awaiting_review/ci_pending fall-through", res.After.Status)
	}
	wantTimePtr(t, "waiting_since restarted after bypass", res.WaitingSince, &now2)
}

func TestDetectEffectiveCRVariantsClearClock(t *testing.T) {
	selfAt := evNow.Add(-100 * time.Hour)
	waiting := evNow.Add(-72 * time.Hour)

	commentedAlice := func(requests []github.ReviewRequest, persisted []string) DetectResult {
		pr := evPR()
		pr.Checks = []github.Check{pendingCheck("ci")}
		pr.ReviewDecision = "CHANGES_REQUESTED"
		pr.LatestReviews = []github.Review{{
			AuthorLogin: "alice", State: "COMMENTED",
			SubmittedAt: evNow.Add(-time.Hour), CommitOid: "head1",
		}}
		pr.ReviewRequests = requests
		return detectOnce(pr, evNow, func(in *DetectInput) {
			in.Tracked.SelfReviewedAt = &selfAt
			in.PersistedCRReviewers = persisted
			in.WaitingSince = &waiting
		})
	}

	// CR then COMMENTED, not re-requested: persisted set keeps alice,
	// she is not requested -> effective CR, clock cleared.
	res := commentedAlice(nil, []string{"alice"})
	if !res.After.EffectiveChangesRequested {
		t.Fatalf("commented-not-rerequested: effective = false (%+v)", res.After)
	}
	wantTimePtr(t, "waiting_since (commented, not re-requested)", res.WaitingSince, nil)

	// Same but re-requested: bypass -> clock starts (here: previous
	// clock was seeded, bypass means canRun with waiting preserved?
	// No: bypass re-enters the lifecycle; a seeded waiting_since is
	// preserved by the generic preserve rule, so assert instead via
	// the sequence test above. Here assert only the derivation.)
	res = commentedAlice([]github.ReviewRequest{userRequest("alice")}, []string{"alice"})
	if res.After.EffectiveChangesRequested || !res.After.ChangesRequestedBypassed {
		t.Fatalf("commented-re-requested: after = %+v, want bypass", res.After)
	}

	// Vacuous truth guard: decision CR, CR set empty (bob only
	// COMMENTED, nothing persisted), bob requested -> never bypass.
	pr := evPR()
	pr.Checks = []github.Check{pendingCheck("ci")}
	pr.ReviewDecision = "CHANGES_REQUESTED"
	pr.LatestReviews = []github.Review{{
		AuthorLogin: "bob", State: "COMMENTED",
		SubmittedAt: evNow.Add(-time.Hour), CommitOid: "head1",
	}}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("bob")}
	res = detectOnce(pr, evNow, func(in *DetectInput) {
		in.Tracked.SelfReviewedAt = &selfAt
		in.WaitingSince = &waiting
	})
	if !res.After.EffectiveChangesRequested {
		t.Fatalf("vacuous CR set: effective = false (%+v), want true", res.After)
	}
	wantTimePtr(t, "waiting_since (vacuous CR)", res.WaitingSince, nil)
}

func TestDetectBaselineTerminalSilent(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		curr := evPR()
		curr.State = state
		curr.ReviewDecision = "APPROVED"
		curr.LatestReviews = []github.Review{{
			AuthorLogin: "alice", State: "APPROVED",
			SubmittedAt: evNow.Add(-time.Hour), CommitOid: "head1",
		}}
		for _, baseline := range []bool{true, false} {
			res := Detect(DetectInput{
				URL: curr.URL, Feature: "Feature", Repo: "owner/repo",
				Previous: nil, Current: curr, Tracked: baseTracked(),
				RequireCI: true, Baseline: baseline,
			}, evNow)
			if len(res.Events) != 0 {
				t.Fatalf("state %s baseline=%v: events = %+v, want silent", state, baseline, res.Events)
			}
			wantTimePtr(t, "waiting_since baseline", res.WaitingSince, nil)
			// B2: baseline still fires nothing, but the D17
			// dimensions seed (both = current) instead of the v1
			// empty Fired map; reminder_due stays excluded.
			if len(res.EventValues) != 27 {
				t.Fatalf("state %s baseline=%v: event_values = %v, want 27 seeded dimensions", state, baseline, res.EventValues)
			}
			if _, ok := res.EventValues["reminder_due"]; ok {
				t.Fatalf("state %s baseline=%v: reminder_due in event_values, want excluded from D17", state, baseline)
			}
			terminal := "pr_merged"
			if state == "CLOSED" {
				terminal = "pr_closed"
			}
			if ev := res.EventValues[terminal]; ev != (store.EventValue{Observed: "terminal", Fired: "terminal"}) {
				t.Fatalf("state %s baseline=%v: %s = %+v, want seeded terminal", state, baseline, terminal, ev)
			}
		}
	}
}

func TestDetectTerminalTransitionsFireOnce(t *testing.T) {
	// OPEN -> MERGED fires pr_merged once; re-detecting the same
	// merged snapshot against itself fires nothing.
	prev := evPR()
	h := newEvHarness(&prev)
	h.waiting = timePtr(evNow.Add(-72 * time.Hour))

	curr := evPR()
	curr.State = "MERGED"
	res := h.run(evNow, curr, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_merged", "status_changed")
	if got := res.EventValues["pr_merged"]; got != (store.EventValue{Observed: "terminal", Fired: "terminal"}) {
		t.Fatalf("pr_merged event value = %+v, want {terminal terminal}", got)
	}
	wantTimePtr(t, "waiting_since after merge", res.WaitingSince, nil)
	res = h.run(evNow.Add(time.Hour), curr, baseTracked(), evStepOpts{})
	wantEvents(t, res)

	// OPEN -> CLOSED fires pr_closed.
	prev2 := evPR()
	h2 := newEvHarness(&prev2)
	curr2 := evPR()
	curr2.State = "CLOSED"
	res = h2.run(evNow, curr2, baseTracked(), evStepOpts{})
	wantEvents(t, res, "pr_closed", "status_changed")
	res = h2.run(evNow.Add(time.Hour), curr2, baseTracked(), evStepOpts{})
	wantEvents(t, res)
}

func TestDetectReviewEventKeys(t *testing.T) {
	// Approved: key is sorted approving logins + latest approval time;
	// context Reviewer is the latest approver.
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.ReviewDecision = "REVIEW_REQUIRED"
	pr := prev
	pr.ReviewDecision = "APPROVED"
	pr.LatestReviews = []github.Review{
		{AuthorLogin: "bob", State: "APPROVED", SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "head1"},
		{AuthorLogin: "alice", State: "APPROVED", SubmittedAt: mustTime("2026-12-11T10:00:00Z"), CommitOid: "head1"},
	}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("carol")}
	res := Detect(DetectInput{
		URL: pr.URL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: pr, Tracked: baseTracked(), RequireCI: true,
		EventValues: seededValuesFor(prev),
	}, evNow)
	// B5: carol's new request also fires reviewer_requested.
	wantEvents(t, res, "review_approved", "reviewer_requested")
	ev := res.Events[0]
	if ev.DedupKey != "alice,bob:2026-12-11T11:00:00Z" {
		t.Fatalf("approved key = %q, want alice,bob + latest submittedAt", ev.DedupKey)
	}
	if ev.Context.Reviewer != "bob" {
		t.Fatalf("approved context reviewer = %q, want bob (latest)", ev.Context.Reviewer)
	}
	if !reflect.DeepEqual(ev.Context.ApprovingReviewers, []string{"alice", "bob"}) {
		t.Fatalf("approving reviewers = %v, want [alice bob]", ev.Context.ApprovingReviewers)
	}
	if !reflect.DeepEqual(ev.Context.Reviewers, []string{"carol"}) {
		t.Fatalf("pending reviewers = %v, want [carol]", ev.Context.Reviewers)
	}

	// Changes requested: single event for the latest CR reviewer.
	prev2 := evPR()
	prev2.Checks = []github.Check{pendingCheck("ci")}
	pr2 := prev2
	pr2.ReviewDecision = "CHANGES_REQUESTED"
	pr2.LatestReviews = []github.Review{
		{AuthorLogin: "alice", State: "CHANGES_REQUESTED", SubmittedAt: mustTime("2026-12-11T10:00:00Z"), CommitOid: "c1"},
		{AuthorLogin: "bob", State: "CHANGES_REQUESTED", SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "c2"},
	}
	res = Detect(DetectInput{
		URL: pr2.URL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev2, Current: pr2, Tracked: baseTracked(), RequireCI: true,
		EventValues: seededValuesFor(prev2),
	}, evNow)
	wantEvents(t, res, "review_changes_requested", "status_changed")
	ev = res.Events[0]
	if ev.DedupKey != "bob:2026-12-11T11:00:00Z:c2" {
		t.Fatalf("CR key = %q, want bob + submittedAt + commitOid", ev.DedupKey)
	}
	if ev.Context.Reviewer != "bob" {
		t.Fatalf("CR context reviewer = %q, want bob", ev.Context.Reviewer)
	}
	if !reflect.DeepEqual(ev.Context.ChangesRequestedReviewers, []string{"alice", "bob"}) {
		t.Fatalf("CR reviewers = %v, want [alice bob]", ev.Context.ChangesRequestedReviewers)
	}
}

func TestDetectReadyAndStackUnblocked(t *testing.T) {
	lowerOpen := []Sibling{{Number: 7001, Position: 1, State: "OPEN"}, {Number: 7002, Position: 2, State: "OPEN"}}
	lowerMerged := []Sibling{{Number: 7001, Position: 1, State: "MERGED"}, {Number: 7002, Position: 2, State: "OPEN"}}

	// Stack-only: not approved, so no ready event — just the unblock.
	prev := evPR()
	h := newEvHarness(&prev)
	tracked := baseTracked()
	tracked.Stack = 2
	pr := evPR()
	pr.ReviewRequests = []github.ReviewRequest{userRequest("alice")}
	res := h.run(evNow, pr, tracked, evStepOpts{
		beforeSiblings: lowerOpen,
		afterSiblings:  lowerMerged,
	})
	// B5: alice's request was absent from prev, so
	// reviewer_requested fires ahead of the unblock.
	wantEvents(t, res, "reviewer_requested", "stack_unblocked", "status_changed")
	ev := res.Events[1]
	if ev.DedupKey != "head1:7001" {
		t.Fatalf("stack_unblocked key = %q, want head1:7001", ev.DedupKey)
	}
	if ev.Context.BlockedBy != 7001 {
		t.Fatalf("stack_unblocked context blocked_by = %d, want removed blocker 7001", ev.Context.BlockedBy)
	}
	if ev.Context.StackPosition != 2 {
		t.Fatalf("stack position = %d, want 2", ev.Context.StackPosition)
	}
	if res.StackBlockedBy != 0 {
		t.Fatalf("persisted stack_blocked_by = %d, want 0 after unblock", res.StackBlockedBy)
	}

	// Still blocked after: no event, blocker persisted for next poll.
	prev2 := evPR()
	h2 := newEvHarness(&prev2)
	res = h2.run(evNow, evPR(), tracked, evStepOpts{
		beforeSiblings: lowerOpen,
		afterSiblings:  lowerOpen,
	})
	wantEvents(t, res)
	if res.StackBlockedBy != 7001 {
		t.Fatalf("persisted stack_blocked_by = %d, want 7001 while blocked", res.StackBlockedBy)
	}

	// Approved + green: the unblock also transitions into ready, in
	// section 3 order (stack_unblocked before ready_to_merge).
	prev3 := evPR()
	prev3.ReviewDecision = "APPROVED"
	h3 := newEvHarness(&prev3)
	pr3 := evPR()
	pr3.ReviewDecision = "APPROVED"
	res = h3.run(evNow, pr3, tracked, evStepOpts{
		beforeSiblings: lowerOpen,
		afterSiblings:  lowerMerged,
	})
	wantEvents(t, res, "stack_unblocked", "ready_to_merge", "status_changed")
	if res.Events[1].DedupKey != "head1" {
		t.Fatalf("ready key = %q, want headOid", res.Events[1].DedupKey)
	}
	if res.After.Status != StatusReadyToMerge {
		t.Fatalf("status = %q, want ready_to_merge", res.After.Status)
	}

	// Ready via threads clearing (approved, green, same head).
	prev4 := evPR()
	prev4.ReviewDecision = "APPROVED"
	prev4.UnresolvedThreadCount = 1
	h4 := newEvHarness(&prev4)
	pr4 := evPR()
	pr4.ReviewDecision = "APPROVED"
	res = h4.run(evNow, pr4, baseTracked(), evStepOpts{})
	// B5: clearing the last thread fires threads_resolved too.
	wantEvents(t, res, "threads_resolved", "ready_to_merge", "status_changed")
}

func TestDetectDedupSuppressesRefires(t *testing.T) {
	approvedAt := mustTime("2026-12-11T11:00:00Z")
	cases := []struct {
		name  string
		prev  *github.PR
		curr  github.PR
		fired map[string]store.EventValue
	}{
		{
			name: "review_approved same key",
			curr: func() github.PR {
				pr := evPR()
				pr.Checks = []github.Check{pendingCheck("ci")}
				pr.ReviewDecision = "APPROVED"
				pr.LatestReviews = []github.Review{{
					AuthorLogin: "alice", State: "APPROVED", SubmittedAt: approvedAt, CommitOid: "head1",
				}}
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.Checks = []github.Check{pendingCheck("ci")}
				return &pr
			}(),
			fired: map[string]store.EventValue{"review_approved": {Fired: "alice:2026-12-11T11:00:00Z"}},
		},
		{
			name: "ci_passed same completedAt key",
			curr: func() github.PR {
				pr := evPR()
				pr.Checks = []github.Check{greenAt("ci", "2026-12-11T10:00:00Z")}
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.Checks = []github.Check{pendingCheck("ci")}
				return &pr
			}(),
			fired: map[string]store.EventValue{"ci_passed": {Fired: "head1:2026-12-11T10:00:00Z"}},
		},
		{
			name: "ci_failed gain but same set key",
			curr: func() github.PR {
				pr := evPR()
				pr.Checks = []github.Check{
					failedAt("A", "2026-12-11T10:00:00Z"),
					failedAt("B", "2026-12-11T10:05:00Z"),
				}
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
				return &pr
			}(),
			fired: map[string]store.EventValue{"ci_failed": {Fired: "head1:A,B"}},
		},
		{
			name: "pr_conflicted same base key",
			curr: func() github.PR {
				pr := evPR()
				pr.Mergeable = "CONFLICTING"
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				return &pr
			}(),
			fired: map[string]store.EventValue{"pr_conflicted": {Fired: "head1:base1"}},
		},
		{
			name: "pr_merged terminal key already stored",
			curr: func() github.PR {
				pr := evPR()
				pr.State = "MERGED"
				pr.Checks = []github.Check{pendingCheck("ci")}
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.Checks = []github.Check{pendingCheck("ci")}
				return &pr
			}(),
			fired: map[string]store.EventValue{"pr_merged": {Fired: "terminal"}},
		},
		{
			name: "ready_to_merge same head key",
			curr: func() github.PR {
				pr := evPR()
				pr.ReviewDecision = "APPROVED"
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.ReviewDecision = "APPROVED"
				pr.UnresolvedThreadCount = 1
				return &pr
			}(),
			fired: map[string]store.EventValue{"ready_to_merge": {Fired: "head1"}},
		},
		{
			name: "new_unresolved_comment same epoch key",
			curr: func() github.PR {
				pr := evPR()
				pr.UnresolvedThreadCount = 2
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.UnresolvedThreadCount = 1
				return &pr
			}(),
			fired: map[string]store.EventValue{"new_unresolved_comment": {Fired: "head1:2:0"}},
		},
		{
			name: "review_changes_requested same review key",
			curr: func() github.PR {
				pr := evPR()
				pr.Checks = []github.Check{pendingCheck("ci")}
				pr.ReviewDecision = "CHANGES_REQUESTED"
				pr.LatestReviews = []github.Review{{
					AuthorLogin: "alice", State: "CHANGES_REQUESTED",
					SubmittedAt: approvedAt, CommitOid: "c9",
				}}
				return pr
			}(),
			prev: func() *github.PR {
				pr := evPR()
				pr.Checks = []github.Check{pendingCheck("ci")}
				pr.LatestReviews = []github.Review{{
					AuthorLogin: "alice", State: "COMMENTED",
					SubmittedAt: mustTime("2026-12-11T09:00:00Z"), CommitOid: "head1",
				}}
				return &pr
			}(),
			fired: map[string]store.EventValue{"review_changes_requested": {Fired: "alice:2026-12-11T11:00:00Z:c9"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := Detect(DetectInput{
				URL: evURL, Feature: "Feature", Repo: "owner/repo",
				Previous: tc.prev, Current: tc.curr, Tracked: baseTracked(),
				RequireCI: true, EventValues: tc.fired,
			}, evNow)
			if len(res.Events) != 0 {
				t.Fatalf("events = %+v, want none (dedup key already fired)", res.Events)
			}
		})
	}
}

func TestDetectUnchangedRepollFiresNothing(t *testing.T) {
	// A rich snapshot re-polled byte-identical: every per-dimension
	// comparison is equal, so nothing fires and lifecycle is preserved.
	pr := evPR()
	// No APPROVED decision: approval would (correctly) clear the
	// seeded clock tested below. The rich fields exercise the
	// per-dimension equality checks regardless.
	pr.Mergeable = "CONFLICTING"
	pr.UnresolvedThreadCount = 2
	pr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
	pr.LatestReviews = []github.Review{
		{AuthorLogin: "alice", State: "APPROVED", SubmittedAt: mustTime("2026-12-11T10:00:00Z"), CommitOid: "head1"},
		{AuthorLogin: "bob", State: "CHANGES_REQUESTED", SubmittedAt: mustTime("2026-12-11T10:30:00Z"), CommitOid: "head1"},
	}
	pr.ReviewRequests = []github.ReviewRequest{userRequest("carol")}
	waiting := evNow.Add(-time.Hour)
	siblings := []Sibling{{Number: 7001, Position: 1, State: "OPEN"}, {Number: 7002, Position: 2, State: "OPEN"}}
	res := detectOnce(pr, evNow, func(in *DetectInput) {
		in.Tracked.Stack = 2
		in.WaitingSince = &waiting
		in.UnresolvedEpoch = 3
		in.BeforeSiblings = siblings
		in.AfterSiblings = siblings
	})
	wantEvents(t, res)
	wantTimePtr(t, "waiting_since unchanged", res.WaitingSince, &waiting)
	if res.UnresolvedEpoch != 3 {
		t.Fatalf("epoch = %d, want preserved 3", res.UnresolvedEpoch)
	}
	if res.StackBlockedBy != 7001 {
		t.Fatalf("stack_blocked_by = %d, want 7001 (still blocked, persisted)", res.StackBlockedBy)
	}
}

func TestDetectFirstSeenOpenSeedsSilently(t *testing.T) {
	// B2/D15 (deliberate change from the v1 expectation this test
	// used to assert — zero-previous dimension firing): a
	// first-seen OPEN snapshot with no stored EventValues seeds
	// observed=fired=current for every D17 event and fires
	// nothing for them, even though every dimension condition
	// holds against the zero previous. pr_added (B4) is the sole
	// first-poll event: it fires alone, with the URL as its key.
	curr := evPR()
	curr.ReviewDecision = "CHANGES_REQUESTED"
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "CHANGES_REQUESTED",
		SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "head1",
	}}
	curr.UnresolvedThreadCount = 2
	curr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
	curr.Mergeable = "CONFLICTING"

	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: nil, Current: curr, Tracked: baseTracked(), RequireCI: true,
	}, evNow)
	wantEvents(t, res, "pr_added")
	if got := res.Events[0].DedupKey; got != evURL {
		t.Fatalf("pr_added key = %q, want tracked URL %q", got, evURL)
	}
	if len(res.EventValues) != 27 {
		t.Fatalf("event_values = %v, want 27 seeded dimensions", res.EventValues)
	}
	wantSeeded := map[string]string{
		"pr_added":                 evURL,
		"review_changes_requested": "alice:2026-12-11T11:00:00Z:head1",
		"new_unresolved_comment":   "head1:2:0",
		"ci_failed":                "head1:A",
		"pr_conflicted":            "head1:base1",
		"review_approved":          "",
	}
	for name, want := range wantSeeded {
		if ev := res.EventValues[name]; ev != (store.EventValue{Observed: want, Fired: want}) {
			t.Errorf("%s = %+v, want seeded {%q %q}", name, ev, want, want)
		}
	}
	if _, ok := res.EventValues["reminder_due"]; ok {
		t.Error("reminder_due stored in event_values, want excluded from D17")
	}
}

func TestDetectOrderingWithinPR(t *testing.T) {
	prev := evPR()
	prev.Checks = []github.Check{pendingCheck("ci")}
	prev.UnresolvedThreadCount = 1

	curr := evPR()
	curr.ReviewDecision = "APPROVED"
	curr.LatestReviews = []github.Review{{
		AuthorLogin: "alice", State: "APPROVED",
		SubmittedAt: mustTime("2026-12-11T11:00:00Z"), CommitOid: "head1",
	}}
	curr.Checks = []github.Check{failedAt("A", "2026-12-11T10:00:00Z")}
	curr.Mergeable = "CONFLICTING"
	curr.UnresolvedThreadCount = 2

	res := Detect(DetectInput{
		URL: evURL, Feature: "Feature", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: baseTracked(), RequireCI: true,
		EventValues: seededValuesFor(prev),
	}, evNow)
	wantEvents(t, res,
		"pr_conflicted",
		"ci_failed",
		"review_approved",
		"new_unresolved_comment",
		"status_changed")
}

func TestDetectReminderContextFields(t *testing.T) {
	curr := evPR()
	curr.Title = "Rich PR"
	curr.Number = 7002
	curr.Checks = []github.Check{
		failedAt("B", "2026-12-11T10:00:00Z"),
		failedAt("A", "2026-12-11T10:00:00Z"),
	}
	curr.ReviewRequests = []github.ReviewRequest{
		{Kind: "User", Login: "alice"},
		{Kind: "Team", Slug: "backend-team"},
	}
	curr.UnresolvedThreadCount = 3

	tracked := baseTracked()
	tracked.Stack = 3
	tracked.SelfReviewedAt = timePtr(evNow.Add(-100 * time.Hour))
	waiting := evNow.Add(-49*time.Hour - 30*time.Minute)
	siblings := []Sibling{
		{Number: 7001, Position: 1, State: "OPEN"},
		{Number: 7002, Position: 3, State: "OPEN"},
	}
	prev := curr
	res := Detect(DetectInput{
		URL: evURL, Feature: "Entity resolution", Repo: "owner/repo",
		Previous: &prev, Current: curr, Tracked: tracked, RequireCI: true,
		WaitingSince: &waiting, BeforeSiblings: siblings, AfterSiblings: siblings,
	}, evNow)
	wantEvents(t, res, "reminder_due")

	ctx := res.Events[0].Context
	checks := []struct{ label, got, want string }{
		{"event", string(ctx.Event), "reminder_due"},
		{"pr_url", ctx.PRURL, evURL},
		{"title", ctx.Title, "Rich PR"},
		{"repo", ctx.Repo, "owner/repo"},
		{"feature", ctx.Feature, "Entity resolution"},
		{"reviewer", ctx.Reviewer, ""},
		{"status", string(ctx.Status), "ci_failed"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("context %s = %q, want %q", c.label, c.got, c.want)
		}
	}
	if ctx.Number != 7002 {
		t.Errorf("context number = %d, want 7002", ctx.Number)
	}
	if !reflect.DeepEqual(ctx.Reviewers, []string{"alice", "backend-team"}) {
		t.Errorf("context reviewers = %v, want [alice backend-team] (user login + team slug)", ctx.Reviewers)
	}
	if !reflect.DeepEqual(ctx.FailingChecks, []string{"A", "B"}) {
		t.Errorf("context failing_checks = %v, want sorted [A B]", ctx.FailingChecks)
	}
	if ctx.UnresolvedCount != 3 {
		t.Errorf("context unresolved = %d, want 3", ctx.UnresolvedCount)
	}
	if ctx.WaitingHours != 49 {
		t.Errorf("context waiting_hours = %d, want 49 (whole hours)", ctx.WaitingHours)
	}
	if ctx.StackPosition != 3 {
		t.Errorf("context stack_position = %d, want 3", ctx.StackPosition)
	}
	if ctx.BlockedBy != 7001 {
		t.Errorf("context blocked_by = %d, want 7001", ctx.BlockedBy)
	}
	if ctx.HeadRefOid != "head1" || ctx.BaseRefOid != "base1" {
		t.Errorf("context heads = %q/%q, want head1/base1", ctx.HeadRefOid, ctx.BaseRefOid)
	}
}

// B7 sync test (SPEC-HOOKS-V2 section 3, owner ruling: engine order
// follows section 3 exactly). Three sources must agree in order:
// the engine event constants (listed here in section 3 poll order),
// config.KnownEvents, and the hard-coded section 3 list below.
// eventDimensions must yield the same order minus reminder_due
// (not a D17 dimension; Detect splices it between team_asked and
// status_changed). Package choice: engine tests import
// internal/config — config imports only internal/store, so there is
// no cycle (engine itself does not import config).
func TestEventOrderSyncSection3(t *testing.T) {
	want := []string{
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

	constants := []EventName{
		EventPRAdded, EventPRMerged, EventPRClosed, EventDraftEntered,
		EventReadyForReview, EventNewCommits, EventPRConflicted,
		EventConflictResolved, EventCIFailed, EventCIPending, EventCIPassed,
		EventReviewApproved, EventReviewChangesRequested, EventReviewCommented,
		EventReviewDismissed, EventReviewerRequested, EventReviewerRemoved,
		EventNewUnresolvedComment, EventThreadsResolved,
		EventBecameStackBlocked, EventStackUnblocked, EventReadyToMerge,
		EventTitleChanged, EventBaseRetargeted, EventSelfReviewed, EventTeamAsked,
		EventReminderDue, EventStatusChanged,
	}
	gotConstants := make([]string, len(constants))
	for i, c := range constants {
		gotConstants[i] = string(c)
	}
	if !slices.Equal(gotConstants, want) {
		t.Errorf("engine constants (section 3 order) = %v, want %v", gotConstants, want)
	}
	if !slices.Equal(config.KnownEvents, want) {
		t.Errorf("config.KnownEvents = %v, want section 3 order %v", config.KnownEvents, want)
	}

	dims := eventDimensions(DetectInput{}, github.PR{}, Derived{}, nil, 0, nil)
	gotDims := make([]string, 0, len(dims))
	for _, d := range dims {
		gotDims = append(gotDims, string(d.name))
	}
	wantDims := make([]string, 0, len(want)-1)
	for _, name := range want {
		if name != string(EventReminderDue) {
			wantDims = append(wantDims, name)
		}
	}
	if !slices.Equal(gotDims, wantDims) {
		t.Errorf("eventDimensions order = %v, want section 3 minus reminder_due %v", gotDims, wantDims)
	}
}
