package poll

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"pr-manager/internal/cronparse"
	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Schedule scheduler inside PollOnce (SPEC-HOOKS-V2 section 6, D3):
// after PR detection and feature aggregates, each poll evaluates
// every PR and feature schedule in tracking order (schedule names
// sorted within an entry), spends due slots in the one state write,
// and appends fired schedule_due events (with their poll-time
// ResolvedRuns) after all PR/feature events. The daemon executes
// those runs from the snapshot exactly like hook events.
//
// Baseline rule (D3 choice, documented): a schedule with no stored
// state, a stored state whose cron/timezone no longer match
// (ScheduleState.NeedsReset), a stored state with a nil slot, or an
// unarchive poll for its entry baselines by storing
// LastFiredSlot = now and firing nothing this poll. Storing now as
// the watermark means due slots on later polls are exactly
// (baseline, nextNow] — no poll-interval arithmetic anywhere. The
// accepted cost: a slot falling exactly at the baseline instant
// never fires (it is at, not after, the watermark).
//
// Suppression: archived entries are skipped entirely (no evaluation,
// no state change, D19). A PR schedule whose PR was not fetched this
// poll (repo failure, bad URL) is suppressed without moving its
// slot; a feature schedule is suppressed when any tracked
// non-terminal PR in the feature was not fetched (the same wider
// rule as feature aggregates, section 5.3). Suppressed polls also
// create no baseline, so a failed-fetch unarchive keeps its slot
// state untouched and the retry poll (stamp retained, C4 HIGH-1)
// re-derives the unarchive reset. Terminal PRs (next snapshot
// MERGED/CLOSED) skip PR schedules with the slot frozen (D23).
// Snooze never suppresses schedules.
//
// Bad units never fire and never move state: a cron/timezone that
// cronparse.Parse rejects, a bad/negative expiry, a mode on a PR
// schedule, and an invalid feature-schedule mode each skip the
// schedule this poll and append one SkippedUnit via the snapshot
// builder's deduped addSkip (daemon.log line per poll while bad,
// like the A3 tolerant-decode skips).
//
// Feature mode: per_pr (D4): the fired latest slot fans out — one
// schedule_due event (one run) per universe-A PR (fresh snapshot
// OPEN && !draft this poll) in tracking order, each in that PR's
// PR context with G+F+P vars (snapshot.resolveSchedulePerPR).
// All fan-out runs share the feature schedule's single slot: the
// slot advances once in evaluateSchedule before fan-out, so a
// crash mid-fan-out loses the remaining PR runs (at-most-once,
// section 6). A fired slot whose universe A is empty consumes the
// slot with zero runs (superseded/expired counting from selection
// still records its dropped summary; nothing else fires). Fan-out
// run scope is "feature" (the owning entry), consistently with
// mode: feature runs — scope names the owner, context names the PR.
//
// Dropped slots (expiry/superseded, D27): evaluation returns the
// counts; PollOnce carries them in Result.ScheduleDropped and the
// daemon writes the one-summary actions.log record per schedule
// per poll (outcome dropped) before running the snapshot.

// ScheduleDropped is one schedule's dropped-slot summary for one
// poll (SPEC-HOOKS-V2 section 6, D27): slots older than the
// schedule's expiry counted Expired, older remaining due slots
// behind the fired latest counted Superseded. A slot counts in
// exactly one bucket. PollOnce never writes actions.log; the
// daemon turns each summary into that poll's actions.log record.
type ScheduleDropped struct {
	Feature    string
	PRURL      string // "" for a feature schedule
	Schedule   string
	Scope      engine.HookScope // "pr" for a PR schedule, "feature" for a feature schedule
	Expired    int
	Superseded int
}

// scheduleStepper is the slice of cron.Schedule the scheduler
// enumerates slots with (robfig's SpecSchedule via cronparse.Parse
// in production; small fakes in unit tests).
type scheduleStepper interface {
	Next(time.Time) time.Time
}

// scheduleEvaluation is the pure outcome of evaluating one schedule
// for one poll (evaluateSchedule): the new stored state to persist
// in PollOnce's single write, whether the latest due slot fires,
// and the dropped-slot counts for the summary record.
type scheduleEvaluation struct {
	Baselined  bool // baseline (re)created at now; never fires
	Fire       bool
	FiredSlot  time.Time // valid when Fire
	Expired    int
	Superseded int
	State      store.ScheduleState
}

// evaluateSchedule is the pure per-schedule evaluation (SPEC-HOOKS-V2
// section 6): given the schedule config, its stored state (present
// false = absent), the poll time, whether this poll resets the
// baseline (unarchive), the parsed cron schedule, and the parsed
// expiry (0 = no expiry), it returns the new stored state and the
// firing/count outcome. Callers handle parse/mode/suppression
// skips before calling; this function always returns a state to
// store (baseline or slot-advanced).
//
// Enumeration walks slot-by-slot from the watermark via Next while
// slot <= now, classifying each slot expired (age > expiry, only
// when expiry > 0) or remaining, keeping only the latest remaining
// and the counts — never a slice of slots. A year of every-minute
// slots is ~525k Next calls of cheap arithmetic (bounded by elapsed
// time, no runs); that is accepted as-is, with no approximate cap.
// A zero Next (robfig gives up ~5 years out) or a non-advancing
// Next ends enumeration defensively.
func evaluateSchedule(cfg store.ScheduleConfig, stored store.ScheduleState, present bool, now time.Time, reset bool, sched scheduleStepper, expiry time.Duration) scheduleEvaluation {
	trimmedCron := strings.TrimSpace(cfg.Cron)
	trimmedTZ := strings.TrimSpace(cfg.Timezone)
	if !present || reset || stored.LastFiredSlot == nil || stored.NeedsReset(cfg) {
		baseline := now
		slot := baseline
		return scheduleEvaluation{
			Baselined: true,
			State: store.ScheduleState{
				LastFiredSlot: &slot,
				Cron:          trimmedCron,
				Timezone:      trimmedTZ,
			},
		}
	}

	cursor := *stored.LastFiredSlot
	var latestRemaining time.Time
	expired, remaining := 0, 0
	for {
		next := sched.Next(cursor)
		if next.IsZero() || !next.After(cursor) || next.After(now) {
			break
		}
		if expiry > 0 && now.Sub(next) > expiry {
			expired++
		} else {
			remaining++
			latestRemaining = next
		}
		cursor = next
	}

	// cursor only moved over due slots, so it already equals the
	// latest due slot overall (expired ones consumed too); when
	// nothing was due it still holds the stored watermark.
	slot := cursor
	out := scheduleEvaluation{
		Expired: expired,
		State: store.ScheduleState{
			LastFiredSlot: &slot,
			Cron:          trimmedCron,
			Timezone:      trimmedTZ,
		},
	}
	if remaining > 0 {
		out.Fire = true
		out.FiredSlot = latestRemaining
		out.Superseded = remaining - 1
	}
	return out
}

// parseScheduleExpiry parses a schedule's expiry duration (SPEC-
// HOOKS-V2 section 6): "" and "0" mean no expiry (0, valid = unset);
// a bad duration or a negative value is an error (skip + record).
func parseScheduleExpiry(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("negative expiry %q", raw)
	}
	return d, nil
}

// schedulePollInputs is everything one poll's schedule pass needs
// from PollOnce's locals. next is mutated entry-by-entry (schedule
// maps are always copied before a write — never mutated in place,
// so the prior state's maps/pointers are never aliased); events
// and dropped are appended through the pointers.
type schedulePollInputs struct {
	cfg                 store.Config
	tracking            store.Tracking
	next                *store.State
	prior               *store.State
	now                 time.Time
	fetchedPRs          map[string]github.PR // fresh snapshots stored this poll, by URL
	derivedByURL        map[string]engine.Derived
	unarchivingPRs      map[string]bool
	unarchivingFeatures map[string]bool
	snapshot            *snapshotBuilder
	events              *[]engine.Event
	dropped             *[]ScheduleDropped
}

// runSchedules evaluates every schedule for one poll (see the file
// comment) and appends fired events and dropped summaries. It runs
// after feature aggregates and before PollOnce's single state
// write, so every slot spent here lands in that write (at-most-
// once: a crash after the write loses the run, same as events).
func runSchedules(in schedulePollInputs) {
	for _, feature := range in.tracking.Features {
		if feature.Archived {
			// D19: archived entries evaluate nothing — no
			// baseline, no fire, no state change, no records.
			continue
		}
		// Feature schedules first (the feature entry precedes its
		// PR entries in tracking order), then PR schedules in
		// tracking order; names sorted within each entry.
		in.evaluateFeatureSchedules(feature)
		for _, tracked := range feature.PRs {
			in.evaluatePRSchedules(feature, tracked)
		}
	}
}

// evaluateFeatureSchedules runs one feature's schedules. Suppres-
// sion mirrors feature aggregates (section 5.3 wider rule): any
// tracked non-terminal PR (per its PRIOR snapshot; nil counts as
// non-terminal) not fetched this poll suppresses the feature's
// schedules without moving any slot. A feature with zero PRs is
// never suppressed and fires in a zero-count feature context.
func (in schedulePollInputs) evaluateFeatureSchedules(feature store.TrackingFeature) {
	if len(feature.Schedules) == 0 {
		return
	}
	for _, tracked := range feature.PRs {
		if _, fetched := in.fetchedPRs[tracked.URL]; fetched {
			continue
		}
		if entry, ok := in.prior.PRs[tracked.URL]; ok {
			if state, has := priorSnapshotState(entry.Snapshot); has && isTerminalState(state) {
				continue
			}
		}
		return // suppressed this poll: slots stay due, no records
	}
	reset := in.unarchivingFeatures[feature.Name]
	for _, name := range sortedScheduleNames(feature.Schedules) {
		cfg := feature.Schedules[name]
		// Mode gate: ""/feature fire once in feature context;
		// per_pr fans out over universe A (D4, below); anything
		// else is invalid — skip+record, slot untouched.
		switch cfg.Mode {
		case "", "feature", "per_pr":
		default:
			in.snapshot.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				Block:   "schedules",
				Item:    name,
				Reason:  fmt.Sprintf("invalid schedule mode %q: schedule skipped", cfg.Mode),
			})
			continue
		}
		sched, expiry, ok := in.parseSchedule(feature.Name, "", name, cfg)
		if !ok {
			continue
		}
		featureState := in.next.Features[feature.Name]
		stored, present := store.ScheduleState{}, false
		if featureState.Schedules != nil {
			stored, present = featureState.Schedules[name]
		}
		ev := evaluateSchedule(cfg, stored, present, in.now, reset, sched, expiry)
		writeFeatureScheduleState(in.next, feature.Name, name, ev.State)
		in.recordOutcome(feature.Name, "", name, engine.ScopeFeature, ev)
		if !ev.Fire {
			continue
		}
		if cfg.Mode == "per_pr" {
			// One shared slot (already advanced above): fan
			// out over universe A as of evaluation. An empty
			// universe consumes the slot with zero runs.
			in.fanOutFeatureSchedule(feature, name, cfg)
			continue
		}
		ctx := engine.EventContext{
			Event:    engine.EventScheduleDue,
			Feature:  feature.Name,
			Schedule: name,
		}
		*in.events = append(*in.events, in.snapshot.resolveScheduleFeature(ctx, feature, name, cfg))
	}
}

// fanOutFeatureSchedule appends one schedule_due event per
// universe-A PR (D4): fresh snapshot this poll with state OPEN
// and !isDraft, in tracking order. PRs without a fresh snapshot
// are excluded — they are either terminal-prior (never refetched,
// excluded by state anyway) or the feature was suppressed above
// (any non-terminal prior not fetched suppresses the whole
// feature schedule before evaluation). A fetched PR with no
// derived result this poll is a degraded-never-polled guard:
// skip that PR + record, never build a context from a snapshot
// detection never derived (PRContextForSchedule itself takes a
// value snapshot and cannot nil-panic; the missing piece here is
// the derived status/CI input, so the run is skipped instead).
func (in schedulePollInputs) fanOutFeatureSchedule(feature store.TrackingFeature, name string, cfg store.ScheduleConfig) {
	for _, tracked := range feature.PRs {
		snap, fetched := in.fetchedPRs[tracked.URL]
		if !fetched || snap.State != "OPEN" || snap.IsDraft {
			continue // universe A only (section 5.3)
		}
		derived, ok := in.derivedByURL[tracked.URL]
		if !ok {
			in.snapshot.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				PRURL:   tracked.URL,
				Block:   "schedules",
				Item:    name,
				Reason:  "fetched PR has no derived result this poll (degraded never-polled): schedule run skipped",
			})
			continue
		}
		repo, _, err := ParsePRURL(tracked.URL)
		if err != nil {
			in.snapshot.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				PRURL:   tracked.URL,
				Block:   "schedules",
				Item:    name,
				Reason:  fmt.Sprintf("bad PR URL: %v: schedule run skipped", err),
			})
			continue
		}
		entry, exists := in.next.PRs[tracked.URL]
		if !exists {
			in.snapshot.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				PRURL:   tracked.URL,
				Block:   "schedules",
				Item:    name,
				Reason:  "no state entry for fetched PR: schedule run skipped",
			})
			continue
		}
		ctx := engine.PRContextForSchedule(engine.SchedulePRContextInput{
			URL:          tracked.URL,
			Feature:      feature.Name,
			Repo:         repo,
			Schedule:     name,
			Current:      snap,
			Tracked:      tracked,
			Derived:      derived,
			WaitingSince: entry.WaitingSince,
			Now:          in.now,
		})
		*in.events = append(*in.events, in.snapshot.resolveSchedulePerPR(ctx, feature, tracked, name, cfg))
	}
}

// evaluatePRSchedules runs one PR's schedules. Only a PR fetched
// this poll with a non-terminal fresh snapshot evaluates: terminal
// snapshots skip with the slot frozen (D23), and an unfetched PR
// (repo failure or bad URL) is suppressed with no slot/state move.
// Snooze is never consulted (section 6).
func (in schedulePollInputs) evaluatePRSchedules(feature store.TrackingFeature, tracked store.TrackedPR) {
	if len(tracked.Schedules) == 0 {
		return
	}
	snap, fetched := in.fetchedPRs[tracked.URL]
	if !fetched {
		return // suppressed: repo failed (or URL unparseable) this poll
	}
	if isTerminalState(snap.State) {
		return // merged/closed: no evaluation, slot frozen
	}
	repo, _, err := ParsePRURL(tracked.URL)
	if err != nil {
		return // unreachable: fetched PRs parsed cleanly in the fetch loop
	}
	reset := in.unarchivingPRs[tracked.URL]
	for _, name := range sortedScheduleNames(tracked.Schedules) {
		cfg := tracked.Schedules[name]
		if cfg.Mode != "" {
			// PR schedules carry no mode (section 2.2 table;
			// validate rejects at write time, poll is tolerant).
			in.snapshot.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				PRURL:   tracked.URL,
				Block:   "schedules",
				Item:    name,
				Reason:  fmt.Sprintf("PR schedule with mode %q: mode is only valid on feature schedules; schedule skipped", cfg.Mode),
			})
			continue
		}
		sched, expiry, ok := in.parseSchedule(feature.Name, tracked.URL, name, cfg)
		if !ok {
			continue
		}
		entry, exists := in.next.PRs[tracked.URL]
		if !exists {
			continue // unreachable for a fetched PR; never invent an entry
		}
		if _, ok := in.derivedByURL[tracked.URL]; !ok {
			// Degraded guard (D4): a fetched PR always derives
			// in the detection loop; a missing derivation means
			// the PR was never polled through detection, so
			// skip+record instead of rendering a context with
			// a zero derived status/CI.
			in.snapshot.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				PRURL:   tracked.URL,
				Block:   "schedules",
				Item:    name,
				Reason:  "fetched PR has no derived result this poll (degraded never-polled): schedule skipped",
			})
			continue
		}
		stored, present := store.ScheduleState{}, false
		if entry.Schedules != nil {
			stored, present = entry.Schedules[name]
		}
		ev := evaluateSchedule(cfg, stored, present, in.now, reset, sched, expiry)
		writePRScheduleState(in.next, tracked.URL, name, ev.State)
		in.recordOutcome(feature.Name, tracked.URL, name, engine.ScopePR, ev)
		if !ev.Fire {
			continue
		}
		ctx := engine.PRContextForSchedule(engine.SchedulePRContextInput{
			URL:          tracked.URL,
			Feature:      feature.Name,
			Repo:         repo,
			Schedule:     name,
			Current:      snap,
			Tracked:      tracked,
			Derived:      in.derivedByURL[tracked.URL],
			WaitingSince: entry.WaitingSince,
			Now:          in.now,
		})
		*in.events = append(*in.events, in.snapshot.resolveSchedulePR(ctx, feature, tracked, name, cfg))
	}
}

// parseSchedule parses one schedule's cron/timezone and expiry for
// this poll. A failure records one schedules SkippedUnit (deduped
// per poll by the builder) and reports ok=false — the schedule is
// skipped with no state change and retried next poll.
func (in schedulePollInputs) parseSchedule(featureName, prURL, name string, cfg store.ScheduleConfig) (cron.Schedule, time.Duration, bool) {
	sched, err := cronparse.Parse(cfg.Cron, cfg.Timezone)
	if err != nil {
		in.snapshot.addSkip(store.SkippedUnit{
			Feature: featureName,
			PRURL:   prURL,
			Block:   "schedules",
			Item:    name,
			Reason:  fmt.Sprintf("bad cron/timezone: %v: schedule skipped", err),
		})
		return nil, 0, false
	}
	expiry, err := parseScheduleExpiry(cfg.Expiry)
	if err != nil {
		in.snapshot.addSkip(store.SkippedUnit{
			Feature: featureName,
			PRURL:   prURL,
			Block:   "schedules",
			Item:    name,
			Reason:  fmt.Sprintf("bad expiry: %v: schedule skipped", err),
		})
		return nil, 0, false
	}
	return sched, expiry, true
}

// recordOutcome appends the dropped-slot summary for one evaluated
// schedule when anything was dropped (expired or superseded), per
// D27. A firing schedule with dropped slots gets its summary too
// (the fired run is a separate actions.log record at run time).
func (in schedulePollInputs) recordOutcome(featureName, prURL, name string, scope engine.HookScope, ev scheduleEvaluation) {
	if ev.Expired == 0 && ev.Superseded == 0 {
		return
	}
	*in.dropped = append(*in.dropped, ScheduleDropped{
		Feature:    featureName,
		PRURL:      prURL,
		Schedule:   name,
		Scope:      scope,
		Expired:    ev.Expired,
		Superseded: ev.Superseded,
	})
}

func sortedScheduleNames(schedules map[string]store.ScheduleConfig) []string {
	names := make([]string, 0, len(schedules))
	for name := range schedules {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// cloneScheduleState copies a state with a fresh slot pointer, so
// stored states never share a *time.Time with the prior poll's.
func cloneScheduleState(s store.ScheduleState) store.ScheduleState {
	if s.LastFiredSlot != nil {
		slot := *s.LastFiredSlot
		s.LastFiredSlot = &slot
	}
	return s
}

// writePRScheduleState stores one PR schedule state into next,
// copying the entry's schedules map first (the prior poll's map —
// possibly shared with next via the D2 GC carry-over — is never
// mutated).
func writePRScheduleState(next *store.State, url, name string, state store.ScheduleState) {
	entry, ok := next.PRs[url]
	if !ok {
		return
	}
	schedules := make(map[string]store.ScheduleState, len(entry.Schedules)+1)
	for n, s := range entry.Schedules {
		schedules[n] = cloneScheduleState(s)
	}
	schedules[name] = cloneScheduleState(state)
	entry.Schedules = schedules
	next.PRs[url] = entry
}

// writeFeatureScheduleState is writePRScheduleState for a feature
// entry, creating the feature's state entry when none exists yet
// (a feature whose aggregates were suppressed but whose schedules
// evaluate — or any first-baseline feature).
func writeFeatureScheduleState(next *store.State, featureName, name string, state store.ScheduleState) {
	featureState, ok := next.Features[featureName]
	if !ok {
		featureState = store.StateFeature{}
	}
	schedules := make(map[string]store.ScheduleState, len(featureState.Schedules)+1)
	for n, s := range featureState.Schedules {
		schedules[n] = cloneScheduleState(s)
	}
	schedules[name] = cloneScheduleState(state)
	featureState.Schedules = schedules
	next.Features[featureName] = featureState
}
