// Package poll is the daemon's one-shot state writer (SPEC sections 4.3
// and 5, Task 5): one PollOnce loads config/tracking/state, fetches the
// PRs the SPEC section 5 fetch rule selects, updates snapshots and
// cr_reviewers, garbage-collects untracked entries, records poll_error /
// backoff bookkeeping, and writes state.yaml atomically. Task 10's
// daemon loop wraps PollOnce; event firing and the waiting_since
// lifecycle are Task 8 and deliberately do not live here.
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

	"prtui/internal/engine"
	"prtui/internal/github"
	"prtui/internal/store"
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
// (FromState is "" on a PR's first-ever snapshot). Task 8's event
// detection consumes these (terminal transitions included); PollOnce
// itself only stores them.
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
//
// Bookkeeping (additive state.yaml fields, schema v1): generated_at
// advances only on a fully successful poll (it is the last *successful*
// poll, SPEC section 4.3); any failure sets poll_error to
// "<RFC3339 now>: <repo>: <error>; ..." (sorted by key), poll_error_at,
// increments consecutive_poll_failures once per failed poll (not per
// repo), and sets next_poll_delay_seconds via BackoffDelaySeconds.
// Success clears poll_error/poll_error_at and resets the counter.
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
	tracking, err := store.DecodeTracking(trackingFile)
	if err != nil {
		return Result{}, fmt.Errorf("poll: decode tracking.yaml: %w", err)
	}
	prior, err := p.Store.LoadState()
	if err != nil {
		return Result{}, fmt.Errorf("poll: load state.yaml: %w", err)
	}

	result := Result{Failures: map[string]string{}}

	// Tracked URLs in tracking order. Duplicates/empty URLs are
	// structurally broken tracking (SPEC section 4.2 makes duplicates
	// an error): abort before any fetch or write.
	trackedSet := map[string]bool{}
	var orderedURLs []string
	for _, feature := range tracking.Features {
		for _, tracked := range feature.PRs {
			u := tracked.URL
			if u == "" {
				return Result{}, fmt.Errorf("poll: tracking.yaml has a PR entry with an empty url (feature %q)", feature.Name)
			}
			if trackedSet[u] {
				return Result{}, fmt.Errorf("poll: tracking.yaml lists %s more than once (feature %q)", u, feature.Name)
			}
			trackedSet[u] = true
			orderedURLs = append(orderedURLs, u)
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
	}
	for u, entry := range prior.PRs {
		next.PRs[u] = entry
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

			// Preserve waiting_since / last_reminded_at /
			// unresolved_epoch / fired untouched (their lifecycle
			// is Task 8); only snapshot, cr_reviewers and baseline
			// change here.
			entry := priorEntry
			entry.Snapshot = pr
			entry.CRReviewers = engine.UpdateCRReviewers(priorEntry.CRReviewers, pr)
			if isBaseline {
				entry.Baseline = true
			}
			next.PRs[ref.url] = entry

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
	pr, ok := SnapshotPR(snapshot)
	if !ok {
		return "", false
	}
	return pr.State, true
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
