// Package daemon is pr-manager's background poll loop and launchd lifecycle
// (SPEC section 6; Task 10): the foreground `daemon run` loop wrapping
// poll.PollOnce + hooks.Runner.RunEvents, the daemon.pid single-instance
// guard, startup daemon.log rotation, and install/uninstall/restart/
// status via launchd plists.
//
// Loop contract (single goroutine, never concurrent polls):
//   - PollOnce runs immediately on start, then after each computed
//     delay (config poll_interval_seconds clamped per SPEC 4.1, or the
//     post-failure backoff poll already persisted in state.yaml:
//     NextPollDelaySeconds, doubling per consecutive failure, cap 900s).
//   - Events returned by PollOnce are already spent: their dedup keys
//     (and last_reminded_at) were persisted in PollOnce's single atomic
//     state.yaml write, and each event carries its poll-time hook
//     snapshot (SPEC-HOOKS-V2 section 4: resolved runs + merged vars).
//     The loop executes exactly that snapshot via
//     hooks.Runner.RunSnapshot without reloading config for hooks;
//     config is reloaded only to compute the next poll delay. Hook
//     results never affect scheduling or state and are never rolled
//     back.
//   - Shutdown is context cancellation (the CLI wires SIGTERM/SIGINT
//     to it). If shutdown is requested during a poll, the poll runs to
//     completion on a background context so its atomic state write
//     lands (SPEC 6: "finish current poll write"); hooks for that poll
//     are then skipped, and an in-flight hook run gets the cancelling
//     context (the runner kills the in-flight command's process group
//     and reports the cancellation; remaining commands do not start).
//     Exit is then clean (nil error) and the pidfile is removed.
//   - Immediate polls are requested by sending on the wake channel
//     (the CLI forwards SIGUSR1 there). Wake must be buffered with
//     capacity 1 and senders must not block: a wake arriving during a
//     poll/hooks cycle sits in the buffer and causes exactly one
//     follow-up poll (multiple SIGUSR1s during one poll coalesce);
//     sends beyond the buffered slot are dropped by the sender, which
//     is the same coalescing. The loop never spawns poll goroutines,
//     so there is nothing to leak on shutdown.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"pr-manager/internal/config"
	"pr-manager/internal/hooks"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// MaxDaemonLogBytes is the startup daemon.log rotation threshold
// (SPEC section 6: 10 MB, max 3 rotated generations kept).
const MaxDaemonLogBytes = 10 << 20

// Daemon heap tuning (README "Budgets": idle RSS). One poll
// allocates ~180 MB transiently (YAML codec churn over ~54 PRs)
// while retaining <1 MB live heap between polls, so the default
// heap goal (2x live, no limit) lets the arena settle at tens of
// MB and RSS stay there for the whole idle gap. Run therefore
// sets a soft memory limit and a lower GC target for its lifetime,
// and the loop returns each cycle's free pages to the OS (see
// Run). The limit is soft: if live heap ever exceeds it, GC runs
// more often and correctness is unaffected; 12 MiB is ~2x the
// measured poll live peak (measured daemon-own ps peak over a
// full 54-PR poll: 30.6 MiB at 16 MiB vs 26.0 MiB at 12 MiB; the
// heap arena high-water mark floors at ~24 MB regardless).
const (
	daemonMemoryLimitBytes = 12 << 20
	daemonGCPercent        = 25
)

var (
	// ErrAlreadyRunning is returned when daemon.pid records a live PID.
	ErrAlreadyRunning = errors.New("daemon already running")
	// ErrInvalidConfig is returned when config.yaml is missing/invalid
	// at daemon startup (SPEC 8.2: the daemon refuses to start).
	ErrInvalidConfig = errors.New("invalid config")
	// ErrNotLoaded is returned by restart when launchd has no such service.
	ErrNotLoaded = errors.New("daemon not loaded")
	// ErrNotRunning is returned by Poll when no live daemon PID is
	// recorded in the pidfile (missing, unparseable, stale, or died
	// between the liveness check and the signal).
	ErrNotRunning = errors.New("daemon not running")
)

// Loop runs the foreground daemon against one store. The zero value is
// usable with Store set; Poller/Client/Now/PID/Log are optional.
type Loop struct {
	Store  *store.Store
	Poller *poll.Poller
	// Client is the poll fetcher when Poller is nil (nil = real gh client).
	Client poll.Fetcher
	// Runner, when set, is reused across polls for snapshot
	// execution (its Config is not refreshed per poll — snapshot
	// runs carry their own command/timeout); nil constructs a fresh
	// Runner per poll.
	Runner *hooks.Runner
	// Now supplies timestamps; nil means time.Now.
	Now func() time.Time
	// PID is written to daemon.pid; 0 means os.Getpid().
	PID int
	// Log receives one-line daemon log messages; nil discards them.
	Log io.Writer

	// Test seams (same-package tests only).
	pollOnce      func(ctx context.Context) (poll.Result, error)
	delayOverride func(result poll.Result, cfg store.Config, fallback time.Duration) time.Duration
}

func (l *Loop) now() time.Time {
	if l != nil && l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *Loop) pid() int {
	if l != nil && l.PID > 0 {
		return l.PID
	}
	return os.Getpid()
}

func (l *Loop) logf(format string, args ...any) {
	if l == nil || l.Log == nil {
		return
	}
	fmt.Fprintf(l.Log, "%s "+format+"\n", append([]any{l.now().UTC().Format(time.RFC3339)}, args...)...)
}

func (l *Loop) poller() *poll.Poller {
	if l.Poller != nil {
		return l.Poller
	}
	return &poll.Poller{Store: l.Store, Client: l.Client, Now: l.Now}
}

func (l *Loop) runPoll(ctx context.Context) (poll.Result, error) {
	if l.pollOnce != nil {
		return l.pollOnce(ctx)
	}
	return l.poller().PollOnce(ctx)
}

// NextDelay computes the wait after one poll cycle: the persisted
// backoff delay when the poll failed (state next_poll_delay_seconds,
// already doubling/capped inside poll), else the clamped config
// interval.
func NextDelay(result poll.Result, cfg store.Config) time.Duration {
	if result.NextPollDelaySeconds > 0 {
		return time.Duration(result.NextPollDelaySeconds) * time.Second
	}
	return time.Duration(poll.ClampPollIntervalSeconds(cfg.PollIntervalSeconds)) * time.Second
}

func (l *Loop) applyDelay(result poll.Result, cfg store.Config, fallback time.Duration) time.Duration {
	if l.delayOverride != nil {
		return l.delayOverride(result, cfg, fallback)
	}
	return fallback
}

// LoadConfigLenient loads the decoded config for delay/hook purposes:
// a missing config.yaml reads as empty (defaults apply), a malformed
// one is an error. Startup validation is stricter (ValidateConfig).
func LoadConfigLenient(s *store.Store) (store.Config, error) {
	return hooks.LoadConfig(s)
}

// ValidateConfig enforces SPEC 8.2 at daemon startup: config.yaml must
// exist and validate with no errors, otherwise the daemon refuses to
// start (ErrInvalidConfig).
func ValidateConfig(s *store.Store) error {
	if s == nil {
		return fmt.Errorf("%w: nil store", ErrInvalidConfig)
	}
	f, err := s.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: config.yaml not found at %s (run 'pr-manager config init')", ErrInvalidConfig, s.ConfigPath())
		}
		return fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	result := config.Validate(f, false)
	if result.HasErrors() {
		msgs := make([]string, len(result.Errors))
		for i, e := range result.Errors {
			msgs[i] = formatIssue(f.Path, e)
		}
		return fmt.Errorf("%w: %s", ErrInvalidConfig, strings.Join(msgs, "; "))
	}
	return nil
}

func formatIssue(filePath string, e config.Issue) string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s: %s", filePath, e.Line, e.Path, e.Message)
	}
	if e.Path != "" {
		return fmt.Sprintf("%s: %s: %s", filePath, e.Path, e.Message)
	}
	return fmt.Sprintf("%s: %s", filePath, e.Message)
}

// ReadPIDFile reads a daemon.pid file. present is false only when the
// file is absent; an unparseable file yields pid=0, present=true and a
// non-nil err.
func ReadPIDFile(path string) (pid int, present bool, err error) {
	data, rerr := os.ReadFile(path)
	if errors.Is(rerr, fs.ErrNotExist) {
		return 0, false, nil
	}
	if rerr != nil {
		return 0, false, rerr
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, true, fmt.Errorf("parse %s: empty pidfile", path)
	}
	pid, cerr := strconv.Atoi(fields[0])
	if cerr != nil || pid <= 0 {
		return 0, true, fmt.Errorf("parse %s: %q is not a PID", path, strings.TrimSpace(string(data)))
	}
	return pid, true, nil
}

// AcquirePIDFile claims <config-dir>/daemon.pid for pid and returns the
// release function (removes the file only if it still records pid).
// The check-and-write is serialised by the pidfile's own lockfile
// (store.AcquireLock, held only for the claim, not for the daemon's
// lifetime) and the write itself is atomic (store.WriteFileAtomic).
// A recorded live PID refuses with ErrAlreadyRunning naming the
// holder — including a numerically equal PID (pid reuse after a crash
// is indistinguishable here; deleting the stale file is the remedy).
// A dead or unparseable recorded PID is replaced.
func AcquirePIDFile(s *store.Store, pid int) (func() error, error) {
	if s == nil {
		return nil, errors.New("daemon: nil store")
	}
	if pid <= 0 {
		pid = os.Getpid()
	}
	if err := s.EnsureDir(); err != nil {
		return nil, err
	}
	path := s.DaemonPIDPath()
	releaseLock, err := s.AcquireLock(path)
	if err != nil {
		return nil, fmt.Errorf("daemon: lock pidfile %s: %w", path, err)
	}
	defer func() { _ = releaseLock() }()

	if held, present, _ := ReadPIDFile(path); present && held > 0 && store.PIDAlive(held) {
		return nil, fmt.Errorf("%w: pid %d is already running (recorded in %s)", ErrAlreadyRunning, held, path)
	}
	if err := store.WriteFileAtomic(path, []byte(fmt.Sprintf("%d\n", pid))); err != nil {
		return nil, fmt.Errorf("daemon: write pidfile %s: %w", path, err)
	}
	return func() error { return removePIDFileIfOurs(s, pid) }, nil
}

// removePIDFileIfOurs removes daemon.pid only if it still records pid,
// so a shutting-down daemon never deletes a successor's pidfile.
func removePIDFileIfOurs(s *store.Store, pid int) error {
	if s == nil {
		return errors.New("daemon: nil store")
	}
	path := s.DaemonPIDPath()
	recorded, present, err := ReadPIDFile(path)
	if err != nil || !present {
		return nil // absent/unparseable: nothing of ours to remove
	}
	if recorded != pid {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("daemon: remove pidfile %s: %w", path, err)
	}
	return nil
}

// RotateDaemonLog rotates path to path.1 (shifting .1->.2->.3, oldest
// deleted) when it exceeds MaxDaemonLogBytes. SPEC 6.
func RotateDaemonLog(path string) error {
	return rotateLogFile(path, MaxDaemonLogBytes)
}

// rotateLogFile is RotateDaemonLog with an explicit threshold.
func rotateLogFile(path string, maxBytes int64) error {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if st.Size() <= maxBytes {
		return nil
	}
	rotated := func(suffix string) string { return path + suffix }
	removeIfExists := func(p string) error {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("rotate %s: remove %s: %w", path, p, err)
		}
		return nil
	}
	renameIfExists := func(from, to string) error {
		if err := os.Rename(from, to); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("rotate %s: rename %s to %s: %w", path, from, to, err)
		}
		return nil
	}
	if err := removeIfExists(rotated(".3")); err != nil {
		return err
	}
	if err := renameIfExists(rotated(".2"), rotated(".3")); err != nil {
		return err
	}
	if err := renameIfExists(rotated(".1"), rotated(".2")); err != nil {
		return err
	}
	if err := renameIfExists(path, rotated(".1")); err != nil {
		return err
	}
	return nil
}

// Run is the foreground loop. wake (SIGUSR1-forwarded, buffered-1)
// requests an immediate poll; cancelling ctx requests a clean stop
// after the current poll (see the package doc). It returns nil on a
// clean stop and a non-nil error only for startup failures (pidfile
// held, config invalid, IO setup) — per-poll failures are logged and
// looped over with backoff, never fatal (SPEC 5).
func (l *Loop) Run(ctx context.Context, wake <-chan struct{}) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if l == nil || l.Store == nil {
		return errors.New("daemon: nil store")
	}
	if err := l.Store.EnsureDir(); err != nil {
		return err
	}
	if err := RotateDaemonLog(l.Store.DaemonLogPath()); err != nil {
		// Rotation must not crash-loop a launchd daemon; log and go.
		l.logf("daemon.log rotation failed (continuing): %v", err)
	}
	pid := l.pid()
	release, err := AcquirePIDFile(l.Store, pid)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()

	if err := ValidateConfig(l.Store); err != nil {
		return err
	}

	// Heap tuning for the daemon's lifetime (see the const block),
	// restored on return so embedding/tests are unaffected. The
	// unset memory limit is math.MaxInt64 (the runtime default
	// unless GOMEMLIMIT is set), NOT a negative value: only that
	// sentinel means "no operator limit", so only then does ours
	// stay in force for the run. Any other previous limit is an
	// operator-set GOMEMLIMIT: it wins and is put back immediately.
	if prevLimit := debug.SetMemoryLimit(daemonMemoryLimitBytes); prevLimit == math.MaxInt64 {
		defer debug.SetMemoryLimit(math.MaxInt64)
	} else {
		debug.SetMemoryLimit(prevLimit)
	}
	if prevGC := debug.SetGCPercent(daemonGCPercent); prevGC != 100 {
		debug.SetGCPercent(prevGC)
	} else {
		defer debug.SetGCPercent(100)
	}

	l.logf("pr-manager daemon started pid=%d config_dir=%s", pid, l.Store.Dir)
	for {
		if ctx.Err() != nil {
			l.logf("pr-manager daemon stopped")
			return nil
		}
		delay := l.runCycle(ctx)
		// Return the cycle's free heap pages to the OS so idle RSS
		// falls back toward the live heap + binary instead of
		// holding the poll burst's arena until the scavenger
		// trickles it back. Skipped on the same-package test seam
		// (pollOnce), whose many tiny cycles would only pay the
		// forced-GC cost.
		if l.pollOnce == nil {
			debug.FreeOSMemory()
		}
		if ctx.Err() != nil {
			l.logf("pr-manager daemon stopped (after current poll)")
			return nil
		}
		if !l.wait(ctx, wake, delay) {
			l.logf("pr-manager daemon stopped")
			return nil
		}
	}
}

// runCycle performs one poll (+ hooks when events fired) and returns
// the computed delay before the next poll. Poll runs on a background
// context so a shutdown requested mid-poll still finishes the atomic
// state write; hooks run on ctx so shutdown cancels them.
func (l *Loop) runCycle(ctx context.Context) time.Duration {
	// Manual-action queue first (issue #26, SPEC 8.8): queued runs
	// drain before this cycle's poll, verbatim from their
	// enqueue-time snapshots. An entry enqueued during the poll
	// below drains at the next cycle (or promptly on wake).
	DrainActionQueue(ctx, l.Store, l.runner(), l.now(), func(line string) { l.logf("%s", line) })
	result, err := l.runPoll(context.Background())
	// One daemon.log line per tolerant-decode skipped unit
	// (SPEC-HOOKS-V2 section 4a). PollOnce returns skips in Result
	// on every path that collects them after decode — success,
	// structural decode abort, and state-load abort alike.
	for _, unit := range result.Skipped {
		l.logf("%s", unit)
	}
	if err != nil {
		l.logf("poll failed: %v", err)
		cfg, _ := LoadConfigLenient(l.Store)
		fallback := time.Duration(poll.ClampPollIntervalSeconds(cfg.PollIntervalSeconds)) * time.Second
		delay := l.applyDelay(result, cfg, fallback)
		l.logf("next poll in %s", delay)
		return delay
	}

	// Dropped schedule slots (SPEC-HOOKS-V2 section 6, D27): one
	// actions.log summary record per schedule per poll. The poll's
	// state write already spent those slots (this path is past the
	// error return), so the summaries log even when shutdown then
	// skips the runs themselves.
	l.logScheduleDropped(result.ScheduleDropped)

	// Deferral is per-candidate (review round 2): a failing hook
	// defers only removals it belongs to (its PR, or its feature
	// for feature-scope runs), so one unrelated broken hook
	// cannot starve every removal forever. Shutdown-skip defers
	// all. Intentional skips (cr.Outcome set, e.g. unset var)
	// carry ExitCodeNotRun and are not failures.
	deferAll := false
	deferURLs := map[string]bool{}
	deferFeatures := map[string]bool{}
	if len(result.Events) > 0 {
		if ctx.Err() != nil {
			l.logf("shutdown requested: skipping hooks for %d event(s) (dedup already persisted by the poll)", len(result.Events))
			deferAll = true
		} else {
			// Execute the poll-time snapshot exactly as PollOnce
			// resolved it (SPEC-HOOKS-V2 section 4): no config
			// reload for hooks, so a mid-poll edit cannot change
			// what fires for already-spent events.
			results := l.runner().RunSnapshot(ctx, result.Events)
			deferFor := func(er hooks.EventResult, cr *hooks.CommandResult) {
				switch {
				case er.PRURL != "":
					deferURLs[er.PRURL] = true
				case cr != nil && cr.Feature != "":
					deferFeatures[cr.Feature] = true
				default:
					deferAll = true
				}
			}
			for _, er := range results {
				if er.Error != "" {
					l.logf("hook event %s: %s", er.Event, er.Error)
					deferFor(er, nil)
				}
				for i := range er.Commands {
					cr := &er.Commands[i]
					switch {
					case cr.Error != "":
						l.logf("hook %s command %q: %s", er.Event, cr.Command, cr.Error)
						deferFor(er, cr)
					case cr.Outcome == "" && cr.ExitCode != 0:
						// Non-zero exit is data (cr.Error stays
						// empty), but the hook did not succeed:
						// defer its removals like any failure.
						l.logf("hook %s command %q: exit %d", er.Event, cr.Command, cr.ExitCode)
						deferFor(er, cr)
					}
				}
			}
		}
	}
	// Merged-PR auto-removal (issue #9): only after this poll's
	// hooks completed without error. When a candidate's hooks
	// were skipped (shutdown) or failed, its removal defers to the next
	// poll (candidates recompute from the retained MERGED
	// snapshot; the failed hooks themselves never rerun — dedup
	// is spent — but the deferral window lets the owner flip
	// on_merged/archived/move before anything is deleted). Next
	// poll's GC prunes the orphaned state.yaml snapshot after a
	// removal. Never fatal: a failed removal is logged and
	// retried next poll.
	var ready []poll.MergedRemoveCandidate
	for _, c := range result.MergedRemoveCandidates {
		if deferAll || deferURLs[c.URL] || deferFeatures[c.Feature] {
			l.logf("merged-remove deferred for %s (feature %q): its hooks were skipped or failed this poll; will retry next poll", c.URL, c.Feature)
			continue
		}
		ready = append(ready, c)
	}
	l.applyMergedRemovals(ready)

	// Delay computation may reload config for the interval
	// (SPEC-HOOKS-V2 section 4c) — this reload feeds NextDelay only,
	// never hook execution.
	cfg := store.Config{}
	if loaded, cfgErr := LoadConfigLenient(l.Store); cfgErr == nil {
		cfg = loaded
	}
	delay := l.applyDelay(result, cfg, NextDelay(result, cfg))
	if len(result.Failures) == 0 {
		l.logf("poll ok fetched=%d events=%d next_poll_in=%s", result.Fetched, len(result.Events), delay)
	} else {
		l.logf("poll partial/failed fetched=%d events=%d failures=%d consecutive=%d next_poll_in=%s poll_error=%q",
			result.Fetched, len(result.Events), len(result.Failures), result.ConsecutivePollFailures, delay, result.PollError)
	}
	return delay
}

// logScheduleDropped writes one actions.log record per dropped-
// slot summary (SPEC-HOOKS-V2 section 6, D27): event schedule_due,
// outcome dropped, separate expired/superseded counts, the
// schedule's scope/feature/PR identity, and no rendered command
// (not a run). A write failure is daemon-logged, never fatal —
// the slots are already spent in state.yaml.
func (l *Loop) logScheduleDropped(dropped []poll.ScheduleDropped) {
	if len(dropped) == 0 {
		return
	}
	writer := &hooks.LogWriter{Path: hooks.LogPath(l.Store.Dir), Store: l.Store, Now: l.Now}
	for _, d := range dropped {
		entry := hooks.LogEntry{
			Ts:         l.now(),
			Event:      config.ScheduleDueEvent,
			PRURL:      d.PRURL,
			ExitCode:   hooks.ExitCodeNotRun,
			Via:        hooks.ViaDaemon,
			Scope:      string(d.Scope),
			Feature:    d.Feature,
			Schedule:   d.Schedule,
			Outcome:    "dropped",
			Expired:    d.Expired,
			Superseded: d.Superseded,
		}
		if err := writer.Append(entry); err != nil {
			l.logf("schedule dropped-slot log for %q: %v", d.Schedule, err)
		}
	}
}

// applyMergedRemovals removes merged PRs from tracking.yaml for
// features with on_merged=remove (issue #9), after the poll's
// hooks completed. Errors are daemon-logged, never fatal.
func (l *Loop) applyMergedRemovals(candidates []poll.MergedRemoveCandidate) {
	for _, c := range candidates {
		removed, err := l.Store.RemoveTrackedPR(c.URL, c.Feature)
		switch {
		case err != nil:
			l.logf("merged-remove %s (feature %q): %v", c.URL, c.Feature, err)
		case removed:
			l.logf("merged-remove removed %s from tracking", c.URL)
		default:
			l.logf("merged-remove skipped %s (feature %q): no longer matches removal precondition (moved, archived, or on_merged changed)", c.URL, c.Feature)
		}
	}
}

// runner returns the hooks runner for snapshot execution. Its
// Config is deliberately untouched: snapshot runs carry their own
// command/timeout/vars (SPEC-HOOKS-V2 section 4), so no per-poll
// config reload feeds hook execution. (RunSnapshot is strict — a
// nil-Runs event, which PollOnce never produces, records an error
// rather than falling back to a reused Runner's Config.)
func (l *Loop) runner() *hooks.Runner {
	if l.Runner != nil {
		if l.Runner.Store == nil {
			l.Runner.Store = l.Store
		}
		if l.Runner.Dir == "" {
			l.Runner.Dir = l.Store.Dir
		}
		if l.Runner.Now == nil {
			l.Runner.Now = l.Now
		}
		return l.Runner
	}
	return &hooks.Runner{Store: l.Store, Dir: l.Store.Dir, Now: l.Now}
}

// wait blocks until the delay elapses, a wake arrives, or ctx is
// cancelled. It returns false only on ctx cancellation. A wake that
// arrived during the preceding poll/hooks cycle is already buffered
// and wakes immediately (the one coalesced follow-up poll).
func (l *Loop) wait(ctx context.Context, wake <-chan struct{}, delay time.Duration) bool {
	if delay < 0 {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case _, ok := <-wake:
			if !ok {
				wake = nil // closed wake: fall back to timer/ctx only
				continue
			}
			return true
		case <-timer.C:
			return true
		}
	}
}
