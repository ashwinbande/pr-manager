// Package poll is the daemon's one-shot state writer (SPEC sections 4.3
// and 5, Tasks 5+8): one PollOnce loads config/tracking/state, fetches
// the PRs the SPEC section 5 fetch rule selects, updates snapshots and
// cr_reviewers, garbage-collects untracked entries, runs engine event
// detection (SPEC 7.2/7.3) for every fetched PR, records poll_error /
// backoff bookkeeping, and writes state.yaml atomically — snapshots
// and all updated lifecycle/dedup state in that single write. The
// detected events are returned in Result.Events; PollOnce never runs
// hooks. Task 10's daemon loop wraps PollOnce and runs hooks for the
// returned events after the write (see engine.Detect for the
// at-most-once / last_reminded_at stamping contract).
//
// Placement: poll orchestrates store + github + engine, so it gets its
// own package instead of a file in internal/engine (Task 4's engine is
// pure derivation with no IO; keeping it that way preserves its
// fake-clock testability). The daemon layer (Task 10) imports poll.
package poll

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Poll interval bounds and the SPEC section 5 backoff cap.
const (
	DefaultPollIntervalSeconds = 90
	MinPollIntervalSeconds     = 15
	MaxPollIntervalSeconds     = 3600
	MaxBackoffSeconds          = 15 * 60
)

// Fetcher is the per-repo batched read PollOnce needs. *github.Client
// satisfies it; tests exercise the real client against the fake-gh
// harness rather than a mock, so call counts are stub invocations.
type Fetcher interface {
	FetchRepoPRs(ctx context.Context, repo string, numbers []int) ([]github.PR, error)
}

// Poller runs one-shot polls against one store. It must only be called
// by the daemon (the single writer of state.yaml, SPEC section 4);
// tests call it directly against a temp config dir.
type Poller struct {
	Store *store.Store
	// Client fetches per repo; nil means github.NewClient().
	Client Fetcher
	// Now supplies poll timestamps; nil means time.Now.
	Now func() time.Time
}

// Transition records one fetched snapshot whose GitHub state changed
// (FromState is "" on a PR's first-ever snapshot). PollOnce's event
// detection (engine.Detect) consumes the underlying snapshot pairs;
// Transitions remains as structured poll output for the daemon/tests.
type Transition struct {
	URL       string
	Repo      string
	Number    int
	FromState string // prior snapshot state, "" if none
	ToState   string // freshly fetched state
	Baseline  bool   // first-ever snapshot already terminal (silent, SPEC section 5)
}

// Result is the structured outcome of one PollOnce, for later
// CLI/daemon use.
type Result struct {
	// Fetched counts snapshots fetched and stored this poll.
	Fetched int
	// Baseline counts first-ever terminal snapshots recorded silently
	// this poll (their StatePR.Baseline is set).
	Baseline int
	// Pruned counts state entries garbage-collected because their URL
	// is no longer tracked.
	Pruned int
	// Failures maps a repo (or an unparseable tracked URL) to its fetch
	// error message. Empty means the poll fully succeeded.
	Failures map[string]string
	// Transitions lists state changes observed this poll, in tracking
	// order within each repo fetch.
	Transitions []Transition
	// Events lists the events detection produced this poll, in
	// tracking order (SPEC-HOOKS-V2 section 3 order within each PR;
	// stack_unblocked/ready_to_merge are evaluated against the
	// fully recomputed post-fetch snapshots). Non-nil, possibly
	// empty. Each event carries its poll-time hook snapshot
	// (Event.Runs: resolved scope/command/timeout + merged vars,
	// resolved from this poll's config/tracking decode before any
	// fetch; SPEC-HOOKS-V2 section 4). Hooks are NOT run by
	// PollOnce: the daemon runs exactly the snapshot for these
	// events after this poll's single state.yaml write has
	// persisted their dedup keys (and, for reminder_due,
	// last_reminded_at = now), without reloading config.
	Events []engine.Event
	// GeneratedAt is state.yaml's generated_at after this poll: now on
	// full success, the last successful poll's time otherwise (zero if
	// no poll has ever fully succeeded).
	GeneratedAt time.Time
	// PollError mirrors the stored poll_error ("" when healthy).
	PollError string
	// ConsecutivePollFailures and NextPollDelaySeconds mirror the
	// stored backoff bookkeeping (see store.State).
	ConsecutivePollFailures int
	NextPollDelaySeconds    int
	// Skipped lists vars/hooks/schedules decode units dropped by the
	// tolerant tracking decode this poll (SPEC-HOOKS-V2 section 4a),
	// plus schedule evaluation skips recorded this poll (bad cron/
	// timezone/expiry, invalid or deferred modes — D3: one unit per
	// bad schedule per poll, no state change for it). Poller has no
	// logger: the daemon logs one daemon.log line per unit. No
	// actions.log record exists for a skip (nothing ran).
	Skipped []store.SkippedUnit
	// ScheduleDropped lists one summary per schedule whose due slots
	// were dropped this poll (expired by expiry, or superseded
	// behind the fired latest — SPEC-HOOKS-V2 section 6, D27), in
	// evaluation order. The daemon writes each as that poll's
	// actions.log record (event schedule_due, outcome dropped); a
	// firing schedule's run record is separate. The daemon logs a
	// summary only when the poll's state write landed (on a
	// SaveState-error result it discards them, since the slots were
	// not spent).
	ScheduleDropped []ScheduleDropped
}

// OK reports whether the poll fully succeeded (no per-repo failures).
func (r Result) OK() bool { return len(r.Failures) == 0 }

// PollOnce performs one poll and atomically rewrites state.yaml.
//
// Fetch rule (SPEC section 5): a tracked PR is fetched when it has no
// snapshot yet or its snapshot state is OPEN; terminal (MERGED/CLOSED)
// snapshots are never refetched. Fetches group by repo (derived from
// the tracked URL, in first-appearance tracking order) with one
// FetchRepoPRs call per repo. A repo that fails keeps its prior
// snapshots untouched, records a failure, and does not block other
// repos' updates — a partial failure still writes the good repos.
// Archived features' PRs are never fetched (C4, D19): they form no
// fetch ref, a repo with only archived PRs is not called at all,
// and their snapshots/EventValues/waiting clock carry over stale;
// the first poll after unarchive treats each such PR as a first
// observation (see the detection pass).
//
// Bookkeeping (additive state.yaml fields, schema v1): generated_at
// advances only on a fully successful poll (it is the last *successful*
// poll, SPEC section 4.3); any failure sets poll_error to
// "<RFC3339 now>: <repo>: <error>; ..." (sorted by key), poll_error_at,
// increments consecutive_poll_failures once per failed poll (not per
// repo), and sets next_poll_delay_seconds via BackoffDelaySeconds.
// Success clears poll_error/poll_error_at and resets the counter.
//
// Event detection (SPEC 7.2/7.3, engine.Detect) then runs for every
// PR fetched this poll, in tracking order, against stack siblings
// recomputed from the post-fetch snapshots (before-siblings from the
// prior snapshots, augmented with the persisted stack_blocked_by so
// an untracked/blocker-removed sibling still counts as "was blocked
// last poll"). PRs not fetched this poll (failed repo, terminal, bad
// URL) keep their lifecycle state untouched. All lifecycle updates
// (fired keys, waiting_since, last_reminded_at, unresolved_epoch,
// cr_reviewers, stack_blocked_by) land in the same single
// SaveState below as the snapshots, so a crash can never persist a
// snapshot without its dedup state (or vice versa); the returned
// events are therefore already "spent" when the daemon runs hooks.
//
// Errors are returned only for load/save failures (and structurally
// broken tracking: duplicate or empty URLs); per-repo fetch failures
// are reported in Result.Failures and persisted, never returned, so
// the daemon never crashes because gh is broken (SPEC section 5).
func (p *Poller) PollOnce(ctx context.Context) (Result, error) {
	if p == nil || p.Store == nil {
		return Result{}, errors.New("poll: nil store")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := p.now().UTC()

	cfgFile, err := p.Store.LoadConfig()
	if err != nil {
		return Result{}, fmt.Errorf("poll: load config.yaml: %w", err)
	}
	cfg, err := store.DecodeConfig(cfgFile)
	if err != nil {
		return Result{}, fmt.Errorf("poll: decode config.yaml: %w", err)
	}
	trackingFile, err := p.Store.LoadTracking()
	if err != nil {
		return Result{}, fmt.Errorf("poll: load tracking.yaml: %w", err)
	}
	// Tolerant per-entry decode (SPEC-HOOKS-V2 section 4a): a bad
	// vars/hooks/schedules unit is skipped and reported in
	// Result.Skipped instead of aborting the poll; structural errors
	// still abort here exactly as the strict decode did.
	tracking, skipped, err := store.DecodeTrackingTolerant(trackingFile)
	if err != nil {
		// Skips collected before the structural abort ride along in
		// Result so the daemon still logs one line per bad unit.
		return Result{Skipped: skipped}, fmt.Errorf("poll: decode tracking.yaml: %w", err)
	}
	prior, err := p.Store.LoadState()
	if err != nil {
		return Result{Skipped: skipped}, fmt.Errorf("poll: load state.yaml: %w", err)
	}

	result := Result{Failures: map[string]string{}, Events: []engine.Event{}, Skipped: skipped}

	// fetchedThisPoll records every fresh snapshot stored this poll
	// (by tracked URL) for the detection pass below; detection runs
	// only for these PRs, never for retained/terminal snapshots.
	type fetchedInfo struct {
		pr       github.PR
		baseline bool
	}
	fetchedThisPoll := map[string]fetchedInfo{}

	// Tracked URLs in tracking order. Duplicate URLs are structurally
	// broken tracking (SPEC section 4.2 makes duplicates an error):
	// abort before any fetch or write. (Empty URLs cannot reach
	// here: the tolerant tracking decode aborts on a missing url.)
	trackedSet := map[string]bool{}
	// Feature names currently in tracking (archived included: they
	// stay in tracking.Features), for the feature-state GC below.
	trackedFeatureNames := map[string]bool{}
	// archivedByURL is this poll's per-PR archived flag (C4, D19):
	// the fetch loop skips archived PRs entirely, and the stamp
	// loop after GC rewrites StatePR.Archived from it. The
	// unarchive signal is the prior poll's stamp on the loaded
	// state (prior.PRs[u].Archived), compared against this map.
	archivedByURL := map[string]bool{}
	// Current tracking schedules per entry (D2), for the
	// schedule-state GC below: nil/absent means the entry has no
	// schedules this poll, so all its stored schedule state prunes.
	prSchedules := map[string]map[string]store.ScheduleConfig{}
	featureSchedules := map[string]map[string]store.ScheduleConfig{}
	var orderedURLs []string
	for _, feature := range tracking.Features {
		trackedFeatureNames[feature.Name] = true
		featureSchedules[feature.Name] = feature.Schedules
		for _, tracked := range feature.PRs {
			u := tracked.URL
			if trackedSet[u] {
				return result, fmt.Errorf("poll: tracking.yaml lists %s more than once (feature %q)", u, feature.Name)
			}
			trackedSet[u] = true
			archivedByURL[u] = feature.Archived
			prSchedules[u] = tracked.Schedules
			orderedURLs = append(orderedURLs, u)
		}
	}
	// unarchivingPRs / unarchivingFeatures (C4, D19): a PR (or its
	// feature) whose prior-poll stamp was archived and whose
	// current tracking is not archived. Computed from the loaded
	// prior state before anything rewrites the stamps.
	unarchivingPRs := map[string]bool{}
	unarchivingFeatures := map[string]bool{}
	for _, feature := range tracking.Features {
		if feature.Archived {
			continue
		}
		for _, tracked := range feature.PRs {
			if priorEntry, ok := prior.PRs[tracked.URL]; ok && priorEntry.Archived {
				unarchivingPRs[tracked.URL] = true
				unarchivingFeatures[feature.Name] = true
			}
		}
	}

	// Fetch set grouped by repo, repos in first-appearance order so
	// gh invocation order is deterministic.
	type fetchRef struct {
		url    string
		number int
	}
	type repoGroup struct {
		repo string
		refs []fetchRef
	}
	var groups []*repoGroup
	groupByRepo := map[string]*repoGroup{}
	for _, u := range orderedURLs {
		if archivedByURL[u] {
			// C4 (D19): archived PRs are not fetched at all —
			// no ref, no gh call, and a repo whose group would
			// contain only archived PRs never forms, so it is
			// not fetched. The prior snapshot carries over
			// stale below (pr show may display pre-archive
			// status while generated_at advances; documented
			// D19 limitation).
			continue
		}
		repo, number, err := ParsePRURL(u)
		if err != nil {
			// Per-URL failure isolation: keep any prior snapshot for
			// this URL (it stays tracked, so GC below keeps it) and
			// poll the rest.
			result.Failures[u] = err.Error()
			continue
		}
		if entry, ok := prior.PRs[u]; ok {
			if state, has := priorSnapshotState(entry.Snapshot); has && state != "OPEN" {
				continue // terminal (or unknown) snapshots are never refetched
			}
		}
		group, ok := groupByRepo[repo]
		if !ok {
			group = &repoGroup{repo: repo}
			groupByRepo[repo] = group
			groups = append(groups, group)
		}
		group.refs = append(group.refs, fetchRef{url: u, number: number})
	}

	// Next state starts as a copy of the prior one; entries for failed
	// repos and unfetched terminal PRs carry over untouched.
	next := &store.State{
		StateVersion: 1,
		GeneratedAt:  prior.GeneratedAt,
		PollError:    prior.PollError,
		PollErrorAt:  prior.PollErrorAt,
		PRs:          make(map[string]store.StatePR, len(prior.PRs)),
		Features:     make(map[string]store.StateFeature, len(prior.Features)),
	}
	for u, entry := range prior.PRs {
		entry.Fired = nil // legacy v1 dedup map: drop on carry-over (B2 LOW-1)
		next.PRs[u] = entry
	}
	// Feature aggregate state carries over as a deep copy (so the
	// GC below and the C2 aggregate pass never alias the prior
	// map); the GC after the fetch loop prunes it to current
	// tracking names, and the aggregate pass after PR detection
	// writes back only unsuppressed features' new bools.
	for name, feature := range prior.Features {
		if feature.Aggregates != nil {
			aggregates := make(map[string]bool, len(feature.Aggregates))
			for event, value := range feature.Aggregates {
				aggregates[event] = value
			}
			feature.Aggregates = aggregates
		}
		next.Features[name] = feature
	}

	client := p.Client
	if client == nil {
		client = github.NewClient()
	}
	for _, group := range groups {
		numbers := make([]int, 0, len(group.refs))
		for _, ref := range group.refs {
			numbers = append(numbers, ref.number)
		}
		prs, err := client.FetchRepoPRs(ctx, group.repo, numbers)
		if err != nil {
			result.Failures[group.repo] = err.Error()
			continue
		}
		byNumber := make(map[int]github.PR, len(prs))
		for _, pr := range prs {
			if _, dup := byNumber[pr.Number]; !dup {
				byNumber[pr.Number] = pr
			}
		}
		missing := 0
		for _, n := range numbers {
			if _, ok := byNumber[n]; !ok {
				missing++
			}
		}
		if missing > 0 {
			// The client errors on missing PRs itself; this guards
			// against a Fetcher that silently returns partial results.
			result.Failures[group.repo] = fmt.Sprintf("%s: fetch returned %d of %d PRs (missing snapshots treated as failure, prior state kept)", group.repo, len(numbers)-missing, len(numbers))
			continue
		}
		for _, ref := range group.refs {
			pr := byNumber[ref.number]
			priorEntry, hadEntry := prior.PRs[ref.url]
			priorState, hasSnapshot := "", false
			if hadEntry {
				priorState, hasSnapshot = priorSnapshotState(priorEntry.Snapshot)
			}
			isBaseline := !hasSnapshot && isTerminalState(pr.State)

			// Snapshot (and cr_reviewers, reaffirmed by detection
			// below) change here; the rest of the lifecycle state
			// is rewritten by the detection pass after GC.
			entry := priorEntry
			entry.Snapshot = pr
			// B1: per-PR last successful fetch (SPEC section 8;
			// reviewer_removed in B5). Only this fetch-success site
			// sets it — failed/missing repos `continue` above and
			// terminal PRs are never refetched, so both keep the
			// prior value.
			fetchedAt := now
			entry.LastPollAt = &fetchedAt
			entry.CRReviewers = engine.UpdateCRReviewers(priorEntry.CRReviewers, pr)
			if isBaseline {
				entry.Baseline = true
			}
			next.PRs[ref.url] = entry
			fetchedThisPoll[ref.url] = fetchedInfo{pr: pr, baseline: isBaseline}

			result.Fetched++
			if isBaseline {
				result.Baseline++
			}
			if priorState != pr.State {
				result.Transitions = append(result.Transitions, Transition{
					URL:       ref.url,
					Repo:      group.repo,
					Number:    ref.number,
					FromState: priorState,
					ToState:   pr.State,
					Baseline:  isBaseline,
				})
			}
		}
	}

	// Garbage collection: prune state entries whose URL is no longer
	// tracked, so untrack-then-retrack starts clean (SPEC section 5).
	for u := range next.PRs {
		if !trackedSet[u] {
			delete(next.PRs, u)
			result.Pruned++
		}
	}

	// Feature-state GC (SPEC-HOOKS-V2 section 8, C1): prune aggregates
	// to names present in tracking. Archived features are still in
	// tracking, so their state is retained (and goes stale while
	// archived, D19; C4 reseeds on unarchive). A rename (hand-edit
	// of name in tracking.yaml) orphans the old name here; the new
	// name seeds on that same poll (C2). Accepted limitation:
	// delete+recreate with the same name within one poll interval
	// keeps the old state — GC runs only at poll, and the daemon is
	// the sole state writer (the CLI cannot GC).
	for name := range next.Features {
		if !trackedFeatureNames[name] {
			delete(next.Features, name)
		}
	}

	// Schedule-state GC (SPEC-HOOKS-V2 section 8, D2): prune
	// per-entry schedule state to schedule names present in the
	// current tracking entry. Untracked PRs and deleted/renamed
	// features already lost their whole state entry above, so
	// this covers only still-tracked entries: a removed schedule
	// name drops its state, and a renamed schedule's old name
	// drops here while the new name stays absent until D3
	// baselines it. Kept entries carry over untouched (slot,
	// cron, timezone) — cron/tz-change reset and unarchive reset
	// are D3 scheduler writes on this same poll pass. A schedule
	// the tolerant decode skipped this poll is absent from the
	// current maps, so its state prunes with the unit.
	for u, entry := range next.PRs {
		if pruned, changed := pruneScheduleStates(entry.Schedules, prSchedules[u]); changed {
			entry.Schedules = pruned
			next.PRs[u] = entry
		}
	}
	for name, featureState := range next.Features {
		if pruned, changed := pruneScheduleStates(featureState.Schedules, featureSchedules[name]); changed {
			featureState.Schedules = pruned
			next.Features[name] = featureState
		}
	}

	// Archived stamp (C4, D19): rewrite StatePR.Archived on every
	// tracked entry from this poll's tracking, after GC (untracked
	// entries are already gone) and after the fetch loop (fetched
	// entries were built from the prior entry, stamp included).
	// Detection below reads the prior stamp from `prior`, so this
	// rewrite cannot hide an unarchive transition from this poll,
	// and the detection writeback preserves the new stamp. An
	// archived PR with no prior entry (archived before its first
	// fetch) gets a snapshot-less entry carrying only the stamp,
	// so a later unarchive still sees prior Archived=true; a
	// non-archived PR with no entry is left absent (first-fetch
	// failure keeps today's no-entry shape). While archived the
	// entry otherwise carries over untouched: snapshot stale (pr
	// show may display pre-archive status even though
	// generated_at advances — documented D19 limitation),
	// EventValues untouched (not seeded, not updated), and the
	// waiting clock untouched.
	//
	// Settle rule (HIGH-1): when the feature is no longer archived
	// the stamp clears to false ONLY if the PR was fetched this
	// poll (reseed ran), or the prior stamp was already false, or
	// the prior entry has no snapshot, or the prior snapshot is
	// terminal (MERGED/CLOSED — never refetched, so it must
	// settle now or the stamp would re-trigger reseeds forever).
	// Otherwise (prior stamp true, prior snapshot OPEN, not
	// fetched — the unarchive poll's fetch failed) the stamp
	// stays true, so the next successful poll re-derives the
	// unarchive signal and interim changes still never fire.
	// Re-clearing aggregates on that retry is harmless
	// (absent-seed). Stamp-only entries (no snapshot) settle
	// immediately by the no-snapshot arm.
	for _, feature := range tracking.Features {
		for _, tracked := range feature.PRs {
			entry, ok := next.PRs[tracked.URL]
			if !ok {
				if feature.Archived {
					next.PRs[tracked.URL] = store.StatePR{Archived: true}
				}
				continue
			}
			if feature.Archived {
				entry.Archived = true
			} else {
				_, fetched := fetchedThisPoll[tracked.URL]
				priorEntry, hadPrior := prior.PRs[tracked.URL]
				priorState, hasSnapshot := "", false
				if hadPrior {
					priorState, hasSnapshot = priorSnapshotState(priorEntry.Snapshot)
				}
				if fetched || !hadPrior || !priorEntry.Archived || !hasSnapshot || isTerminalState(priorState) {
					entry.Archived = false
				} else {
					entry.Archived = true
				}
			}
			next.PRs[tracked.URL] = entry
		}
	}

	// Event detection pass (SPEC 7.2/7.3): runs only after every
	// repo fetch above, so stack_unblocked/ready_to_merge see the
	// fully recomputed snapshots. Per PR in tracking order, table
	// order within the PR. Lifecycle updates are written back into
	// `next` entries here and persisted by the single SaveState
	// below, atomically with the snapshots. Every returned event
	// also gets its poll-time hook snapshot (SPEC-HOOKS-V2 section
	// 4, snapshot.go) resolved from this same decode, in tracking
	// order — that ordering is what makes mode: feature's
	// first-matching-PR trigger deterministic.
	// Per-feature counts/prs for PR-event contexts (FIX-A, SPEC
	// section 7): computed once from the next-state snapshots
	// (fetched this poll or retained) via the shared engine helper;
	// the snapshot builder stamps them onto every resolved PR
	// event, so {{feature_pr_count}}/{{prs}} render on PR hooks too.
	countsByFeature := map[string]engine.FeatureCounts{}
	for _, feature := range tracking.Features {
		snaps := make([]engine.FeaturePRSnapshot, 0, len(feature.PRs))
		for _, tracked := range feature.PRs {
			snap := engine.FeaturePRSnapshot{URL: tracked.URL}
			if entry, ok := next.PRs[tracked.URL]; ok {
				if state, isDraft, handled := snapshotLite(entry.Snapshot); handled {
					if state != "" {
						snap.State = state
						snap.IsDraft = isDraft
					}
				} else if pr, decodable := SnapshotPR(entry.Snapshot); decodable {
					snap.State = pr.State
					snap.IsDraft = pr.IsDraft
				}
			}
			snaps = append(snaps, snap)
		}
		countsByFeature[feature.Name] = engine.FeatureCountsFor(snaps)
	}
	snapshot := newSnapshotBuilder(cfg, countsByFeature)
	// Static bindable-matrix scan (A6 review MED-2): once per poll,
	// unbindable hook event keys at every scope become skip records
	// even when no detected event would ever match them.
	snapshot.scanBindable(cfg, tracking)
	// Derived per fetched PR, captured for the feature-aggregate
	// pass below (C2): Detect's After derivation is the poll's
	// per-PR derived status/CI/ready/CR input, and unfetched PRs
	// contribute the zero Derived (they are universe-excluded or
	// suppress their feature, never silently counted).
	derivedByURL := map[string]engine.Derived{}
	for _, feature := range tracking.Features {
		if feature.Archived {
			// C4 (D19): archived PRs get no Detect call at all.
			// They were not fetched above, so this is also the
			// !fetched case; the explicit skip keeps the
			// guarantee local (no events, EventValues snapshot
			// and waiting clock carried stale untouched).
			continue
		}
		for _, tracked := range feature.PRs {
			info, fetched := fetchedThisPoll[tracked.URL]
			if !fetched {
				continue
			}
			repo, _, parseErr := ParsePRURL(tracked.URL)
			if parseErr != nil {
				continue // unreachable: fetched PRs parsed cleanly above
			}
			priorEntry := prior.PRs[tracked.URL]
			var previous *github.PR
			if prevPR, ok := SnapshotPR(priorEntry.Snapshot); ok {
				copied := prevPR
				previous = &copied
			}
			// Input lifecycle/prior state, normally the prior
			// entry's. On an unarchive poll (C4, D19: prior
			// stamp Archived=true, this poll not archived —
			// unarchivingPRs was computed from `prior` before
			// the stamp rewrite) the PR is treated as a first
			// observation: Previous nil and EventValues nil, so
			// D15 absent-seeding fires nothing for interim
			// changes (the stored EventValues from before the
			// archive are stale and must not be compared
			// against), the waiting clock/last_reminded/epoch
			// and the persisted CR set start fresh (epoch 0,
			// clock starts at this poll's now when its
			// conditions hold — LastPollAt=now keeps an old
			// team_asked_at from looking "fresh" and backdating
			// the clock into an immediate reminder_due), and
			// StackBlockedBy is recomputed by Detect from the
			// after-siblings. A terminal fresh snapshot seeds
			// silently via Detect's Previous==nil baseline
			// branch. LOW-1 (owner ruling, stage gate: the
			// archive/unarchive cycle is silent): Unarchiving
			// also excludes pr_added from its seed exemption,
			// so an OPEN PR seeds every dimension and no event
			// fires on the unarchive poll — OPEN or terminal.
			// Schedule slots: D3 resets them on this same
			// unarchive signal (unarchivingPRs); D2 stores and
			// GCs the state but does not reset it here.
			persistedCRReviewers := priorEntry.CRReviewers
			waitingSince := priorEntry.WaitingSince
			lastRemindedAt := priorEntry.LastRemindedAt
			unresolvedEpoch := priorEntry.UnresolvedEpoch
			eventValues := priorEntry.EventValues
			lastPollAt := priorEntry.LastPollAt
			if unarchivingPRs[tracked.URL] {
				previous = nil
				persistedCRReviewers = nil
				waitingSince = nil
				lastRemindedAt = nil
				unresolvedEpoch = 0
				eventValues = nil
				lastPollAt = &now
			}
			detected := engine.Detect(engine.DetectInput{
				URL:                  tracked.URL,
				Feature:              feature.Name,
				Repo:                 repo,
				Previous:             previous,
				Current:              info.pr,
				Tracked:              tracked,
				RequireCI:            repoRequireCI(cfg, repo),
				FeatureReminder:      feature.Reminder,
				ConfigReminder:       cfg.Reminder,
				PersistedCRReviewers: persistedCRReviewers,
				WaitingSince:         waitingSince,
				LastRemindedAt:       lastRemindedAt,
				UnresolvedEpoch:      unresolvedEpoch,
				EventValues:          eventValues,
				BeforeSiblings:       stackSiblings(feature, repo, prior.PRs, priorEntry.StackBlockedBy),
				AfterSiblings:        stackSiblings(feature, repo, next.PRs, 0),
				Baseline:             info.baseline,
				Unarchiving:          unarchivingPRs[tracked.URL],
				LastPollAt:           lastPollAt,
			}, now)
			entry := next.PRs[tracked.URL]
			entry.WaitingSince = detected.WaitingSince
			entry.LastRemindedAt = detected.LastRemindedAt
			entry.UnresolvedEpoch = detected.UnresolvedEpoch
			// B2: detection state is EventValues now. Legacy v1
			// Fired is never written by the detection path; clear
			// it on entries this poll detected so the stale map
			// drops out of state.yaml (unfetched entries keep
			// their prior entry untouched, legacy map included,
			// until they are fetched again or pruned).
			entry.EventValues = detected.EventValues
			entry.Fired = nil
			entry.CRReviewers = detected.CRReviewers
			entry.StackBlockedBy = detected.StackBlockedBy
			next.PRs[tracked.URL] = entry
			derivedByURL[tracked.URL] = detected.After
			for _, ev := range detected.Events {
				result.Events = append(result.Events, snapshot.resolve(ev, feature, tracked))
			}
		}
	}

	// Feature aggregate detection (SPEC-HOOKS-V2 section 5.3, C2):
	// after the PR detection loop, before the single state write.
	// Per feature, inputs come from the next-state snapshots (fresh
	// for PRs fetched this poll, retained otherwise) plus the prior
	// snapshots and this poll's fetch set (fetchedThisPoll, built in
	// the fetch loop above) for the suppression rule. Fired feature
	// events append after ALL PR events. A suppressed feature
	// (partial fetch of a non-terminal PR, or archived per D19 —
	// DetectFeatures' Archived check, fed stale snapshots for
	// archived PRs which are no longer fetched) leaves its stored
	// bools untouched and creates no state entry when none exists;
	// an unsuppressed feature's new bools are persisted into
	// next.Features in this same write, so a fired event is spent
	// before the daemon runs hooks for it. On an unarchive poll
	// (C4) the feature's stored bools are cleared before
	// DetectFeatures runs, so every bool reseeds silently (D15
	// absent-seed) instead of flipping on aggregates computed
	// from pre-archive values — no feature_completed/all_* fire
	// for transitions that landed while archived. (Schedule
	// slots reset on this same unarchivingFeatures signal in
	// D3; D2 only stores/GCs them.)
	for _, feature := range tracking.Features {
		inputs := make([]engine.FeaturePRInput, 0, len(feature.PRs))
		for _, tracked := range feature.PRs {
			var currentSnap, priorSnap *github.PR
			if entry, ok := next.PRs[tracked.URL]; ok {
				if pr, decodable := SnapshotPR(entry.Snapshot); decodable {
					copied := pr
					currentSnap = &copied
				}
			}
			if entry, ok := prior.PRs[tracked.URL]; ok {
				if pr, decodable := SnapshotPR(entry.Snapshot); decodable {
					copied := pr
					priorSnap = &copied
				}
			}
			_, fetched := fetchedThisPoll[tracked.URL]
			inputs = append(inputs, engine.FeaturePRInput{
				URL:             tracked.URL,
				Tracked:         tracked,
				Snapshot:        currentSnap,
				PriorSnapshot:   priorSnap,
				Derived:         derivedByURL[tracked.URL],
				FetchedThisPoll: fetched,
			})
		}
		if unarchivingFeatures[feature.Name] {
			if stateFeature, ok := next.Features[feature.Name]; ok {
				stateFeature.Aggregates = nil
				next.Features[feature.Name] = stateFeature
			}
		}
		detection := engine.DetectFeatures(engine.FeatureInput{
			Name:            feature.Name,
			Archived:        feature.Archived,
			PRs:             inputs,
			PriorAggregates: next.Features[feature.Name].Aggregates,
		})
		if detection.Suppressed {
			continue
		}
		stateFeature := next.Features[feature.Name]
		stateFeature.Aggregates = detection.Aggregates
		next.Features[feature.Name] = stateFeature
		for _, ev := range detection.Events {
			result.Events = append(result.Events, snapshot.resolveFeature(ev, feature))
		}
	}
	// Schedule evaluation (SPEC-HOOKS-V2 section 6, D3): after PR
	// events and feature aggregates, before the single state write
	// below — slots spent here are persisted by that write (at-
	// most-once, like dedup keys). Fired schedule_due events append
	// after all PR/feature events (tracking order of entries,
	// schedule names sorted); dropped-slot summaries ride
	// Result.ScheduleDropped for the daemon's actions.log records,
	// and bad-schedule skips join the builder's deduped skip list.
	fetchedPRs := make(map[string]github.PR, len(fetchedThisPoll))
	for u, info := range fetchedThisPoll {
		fetchedPRs[u] = info.pr
	}
	runSchedules(schedulePollInputs{
		cfg:                 cfg,
		tracking:            tracking,
		next:                next,
		prior:               prior,
		now:                 now,
		fetchedPRs:          fetchedPRs,
		derivedByURL:        derivedByURL,
		unarchivingPRs:      unarchivingPRs,
		unarchivingFeatures: unarchivingFeatures,
		snapshot:            snapshot,
		events:              &result.Events,
		dropped:             &result.ScheduleDropped,
	})

	// A6 semantic-validation skips from snapshot resolution (dropped
	// invalid vars, invalid hook modes) and D3 schedule skips ride
	// along with the tolerant decode skips: the daemon logs one
	// daemon.log line per unit.
	result.Skipped = append(result.Skipped, snapshot.skipped...)

	baseInterval := ClampPollIntervalSeconds(cfg.PollIntervalSeconds)
	if len(result.Failures) == 0 {
		generated := now
		next.GeneratedAt = &generated
		next.PollError = ""
		next.PollErrorAt = nil
		next.ConsecutivePollFailures = 0
		next.NextPollDelaySeconds = 0
		result.GeneratedAt = now
	} else {
		next.PollErrorAt = &now
		next.PollError = formatPollError(now, result.Failures)
		next.ConsecutivePollFailures = prior.ConsecutivePollFailures + 1
		next.NextPollDelaySeconds = BackoffDelaySeconds(baseInterval, next.ConsecutivePollFailures)
		if prior.GeneratedAt != nil {
			result.GeneratedAt = *prior.GeneratedAt
		}
	}
	result.PollError = next.PollError
	result.ConsecutivePollFailures = next.ConsecutivePollFailures
	result.NextPollDelaySeconds = next.NextPollDelaySeconds

	if err := p.Store.SaveState(next); err != nil {
		return result, fmt.Errorf("poll: save state.yaml: %w", err)
	}
	return result, nil
}

// pruneScheduleStates returns the subset of states keyed by names
// present in current (this poll's tracking schedules for the same
// entry), and whether anything was dropped. The result is a fresh
// map (nil when empty, so a fully pruned entry emits no schedules
// key): the prior state's map is never mutated. D2 only prunes;
// D3 owns baseline creation and cron/tz/unarchive resets.
func pruneScheduleStates(states map[string]store.ScheduleState, current map[string]store.ScheduleConfig) (map[string]store.ScheduleState, bool) {
	if len(states) == 0 {
		return states, false
	}
	pruned := make(map[string]store.ScheduleState, len(states))
	for name, state := range states {
		if _, ok := current[name]; ok {
			pruned[name] = state
		}
	}
	if len(pruned) == len(states) {
		return states, false
	}
	if len(pruned) == 0 {
		return nil, true
	}
	return pruned, true
}

// repoRequireCI resolves a repo's require_ci from config (absent
// repo or absent key defaults to true, SPEC 4.1).
func repoRequireCI(cfg store.Config, repo string) bool {
	for _, rc := range cfg.Repos {
		if rc.Name == repo {
			return rc.RequireCIValue()
		}
	}
	return true
}

// stackSiblings builds the engine.Sibling list for one feature+repo
// group from a state map (prior.PRs for the before picture, next.PRs
// for the after picture): positions come from the current tracking
// entries, states from the snapshots in `states` ("" when a sibling
// has no usable snapshot, which never blocks).
//
// syntheticBlocker, when non-zero and not already a member of the
// group, is added as a synthetic lowest-position OPEN sibling. The
// poll passes the prior entry's persisted StackBlockedBy here: if
// the blocker was untracked or moved to another feature since the
// last poll it no longer appears in tracking, but it *was* the
// blocker last poll, and stack_unblocked/ready must still see that.
func stackSiblings(feature store.TrackingFeature, repo string, states map[string]store.StatePR, syntheticBlocker int) []engine.Sibling {
	siblings := []engine.Sibling{}
	seen := map[int]bool{}
	for _, tracked := range feature.PRs {
		sRepo, number, err := ParsePRURL(tracked.URL)
		if err != nil || sRepo != repo {
			continue
		}
		state := ""
		if entry, ok := states[tracked.URL]; ok {
			if s, _, handled := snapshotLite(entry.Snapshot); handled {
				state = s
			} else if pr, decodable := SnapshotPR(entry.Snapshot); decodable {
				state = pr.State
			}
		}
		siblings = append(siblings, engine.Sibling{
			Number:   number,
			Position: tracked.Stack,
			State:    state,
		})
		seen[number] = true
	}
	if syntheticBlocker != 0 && !seen[syntheticBlocker] {
		siblings = append(siblings, engine.Sibling{
			Number:   syntheticBlocker,
			Position: 0,
			State:    "OPEN",
		})
	}
	return siblings
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func isTerminalState(state string) bool {
	return state == "MERGED" || state == "CLOSED"
}

// priorSnapshotState extracts the GitHub state from a stored snapshot.
// has is false when there is no usable snapshot (nil, undecodable, or
// no state recorded), which the fetch rule treats as "no snapshot yet".
func priorSnapshotState(snapshot any) (state string, has bool) {
	if state, _, handled := snapshotLite(snapshot); handled {
		return state, state != ""
	}
	pr, ok := SnapshotPR(snapshot)
	if !ok {
		return "", false
	}
	return pr.State, true
}

// snapshotLite extracts the scalar fields the poll hot paths need
// (state, isDraft) from a stored snapshot without SnapshotPR's YAML
// marshal/unmarshal round-trip. stackSiblings alone decoded every
// sibling snapshot for every fetched PR (O(PRs^2) round-trips,
// ~120 MB of transient allocation per poll at 54 PRs). handled is
// false for snapshot forms not recognised here (nil, unexpected map
// or scalar shapes); callers then fall back to SnapshotPR, keeping
// its semantics for odd inputs. For recognised forms the result
// matches SnapshotPR: state is "" exactly when SnapshotPR would
// report undecodable.
func snapshotLite(snapshot any) (state string, isDraft bool, handled bool) {
	switch snap := snapshot.(type) {
	case github.PR:
		return snap.State, snap.IsDraft, true
	case *github.PR:
		if snap == nil {
			return "", false, true
		}
		return snap.State, snap.IsDraft, true
	case map[string]any:
		if v, present := snap["state"]; present {
			s, isStr := v.(string)
			if !isStr {
				return "", false, false
			}
			state = s
		}
		if v, present := snap["isDraft"]; present {
			b, isBool := v.(bool)
			if !isBool {
				return "", false, false
			}
			isDraft = b
		}
		return state, isDraft, true
	}
	return "", false, false
}

// SnapshotPR decodes a stored state.yaml snapshot (a github.PR value
// in memory, or the map yaml decoding produced from disk) back into a
// github.PR. ok is false when snapshot carries no usable PR (nil, or
// a PR with no state). Exported for the daemon/event layers (Tasks 8
// and 10) that compare previous vs. freshly fetched snapshots.
func SnapshotPR(snapshot any) (github.PR, bool) {
	if snapshot == nil {
		return github.PR{}, false
	}
	switch snap := snapshot.(type) {
	case github.PR:
		return snap, snap.State != ""
	case *github.PR:
		if snap == nil {
			return github.PR{}, false
		}
		return *snap, snap.State != ""
	}
	data, err := yaml.Marshal(snapshot)
	if err != nil {
		return github.PR{}, false
	}
	var pr github.PR
	if err := yaml.Unmarshal(data, &pr); err != nil {
		return github.PR{}, false
	}
	return pr, pr.State != ""
}

// ParsePRURL parses a canonical tracked PR URL
// (https://github.com/<owner>/<repo>/pull/<number>, SPEC sections 4.1
// and 5) into its repo ("<owner>/<repo>") and PR number. Anything else
// — other hosts, other schemes, extra path segments, a missing or
// non-positive number — is an error.
func ParsePRURL(raw string) (repo string, number int, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, fmt.Errorf("invalid PR URL %q: %w", raw, err)
	}
	if u.Scheme != "https" || u.Host != "github.com" || u.RawQuery != "" || u.Fragment != "" {
		return "", 0, fmt.Errorf("invalid PR URL %q: want https://github.com/<owner>/<repo>/pull/<number>", raw)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] != "pull" {
		return "", 0, fmt.Errorf("invalid PR URL %q: want https://github.com/<owner>/<repo>/pull/<number>", raw)
	}
	n, convErr := strconv.Atoi(parts[3])
	if convErr != nil || n <= 0 {
		return "", 0, fmt.Errorf("invalid PR URL %q: %q is not a positive PR number", raw, parts[3])
	}
	return parts[0] + "/" + parts[1], n, nil
}

// ClampPollIntervalSeconds applies the SPEC section 4.1 clamp
// ([15, 3600]); a non-positive value (absent key) means the 90s default.
func ClampPollIntervalSeconds(seconds int) int {
	if seconds <= 0 {
		return DefaultPollIntervalSeconds
	}
	if seconds < MinPollIntervalSeconds {
		return MinPollIntervalSeconds
	}
	if seconds > MaxPollIntervalSeconds {
		return MaxPollIntervalSeconds
	}
	return seconds
}

// BackoffDelaySeconds computes the post-failure poll delay (SPEC
// section 5): the clamped base interval doubled once per consecutive
// failure, capped at 15 minutes. The daemon (Task 10) waits this long
// after a failed poll; success stores 0 and uses the base interval.
func BackoffDelaySeconds(baseSeconds, consecutiveFailures int) int {
	delay := ClampPollIntervalSeconds(baseSeconds)
	for i := 0; i < consecutiveFailures; i++ {
		delay *= 2
		if delay >= MaxBackoffSeconds {
			return MaxBackoffSeconds
		}
	}
	if delay > MaxBackoffSeconds {
		return MaxBackoffSeconds
	}
	return delay
}

func formatPollError(now time.Time, failures map[string]string) string {
	keys := make([]string, 0, len(failures))
	for k := range failures {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+failures[k])
	}
	return now.Format(time.RFC3339) + ": " + strings.Join(parts, "; ")
}
