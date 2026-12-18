// Package hooks is the owner-defined event action runner (SPEC
// sections 8 and 8.5; Task 9): placeholder rendering with
// injection-safe shell escaping, `sh -c` execution with per-command
// timeouts and process-group kill, the append-only actions.log audit
// trail, and the daemon-facing entry point Task 10's daemon loop calls
// after PollOnce.
//
// Rendering (SPEC section 8.2): {{placeholder}} tokens are substituted
// only as bare, unquoted tokens, each replaced by its value wrapped as
// a single shell-escaped token ('value' with embedded ' escaped as
// '\”). Config validation (internal/config) already rejects quoted
// placeholders and unknown tokens; Render re-checks with the same
// quote-state scanner and fails safe (error, no execution) on anything
// it cannot render. The PR_MANAGER_* environment variables mirror the
// placeholders for use inside the owner's own quoted strings.
//
// Execution (SPEC section 8.3): commands run via `sh -c <rendered>`
// with cwd = the config dir and stdin closed (Go's nil Stdin attaches
// /dev/null, i.e. immediate EOF). Commands for one event run
// sequentially in config order and events in the order given; each
// command is independent — a failure, timeout, render error, or log
// append failure is recorded in its result and never stops the next
// command. There is no confirmation for event hooks by design.
//
// Daemon contract (Task 10): after PollOnce returns its events, call
// Runner.RunSnapshot once per poll. PollOnce has already persisted
// every dedup key and (for reminders) last_reminded_at in its single
// state.yaml write, so events are at-most-once: RunSnapshot never
// asks the poll to roll anything back, and a failed hook is only
// logged. Each event carries its poll-time snapshot (Event.Runs;
// SPEC-HOOKS-V2 section 4), which RunSnapshot executes verbatim —
// no config reload happens between PollOnce and execution.
//
// No-hooks behaviour (SPEC section 8.1): an event with no configured
// commands still appends one actions.log record whose
// rendered_command is exactly NoHooksRenderedCommand
// ("event-detected (no hooks configured)") and whose EventResult has
// NoHooks=true — visible in `pr-manager hooks log`, never silent. The same
// applies to a `hooks test --execute` run of an event with no commands
// (via=hooks-test on the synthesised record).
package hooks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"pr-manager/internal/config"
	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// Via values recorded in actions.log (SPEC section 8.5).
const (
	ViaDaemon    = "daemon"
	ViaHooksTest = "hooks-test"
	// ViaKeybinding is the via value for owner keybinding commands
	// executed from the TUI (SPEC section 9.4; Task 13).
	ViaKeybinding = "keybinding"
	// ViaAction is the via value for owner-triggered named custom
	// actions executed by the daemon from its queue (issue #26).
	ViaAction = "action"
)

// NoHooksRenderedCommand is the rendered_command of the synthesised
// actions.log record for an event with no configured hooks (SPEC
// section 8.1).
const NoHooksRenderedCommand = "event-detected (no hooks configured)"

// DefaultTimeoutSeconds is the per-command timeout when neither the
// hook nor hook_defaults sets one (SPEC section 8.3). It aliases
// store.DefaultHookTimeoutSeconds, the single definition shared
// with poll-time snapshot resolution.
const DefaultTimeoutSeconds = store.DefaultHookTimeoutSeconds

// TailBytesCap caps each of stdout_tail/stderr_tail in results and in
// actions.log (SPEC section 8.5: 4 KiB each).
const TailBytesCap = 4 * 1024

// ExitCodeNotRun is the exit_code recorded for a command that never
// exited normally: not executed (render failure), killed on timeout
// or context cancellation, or failed to spawn.
const ExitCodeNotRun = -1

// LoadConfig loads config.yaml's decoded view for the hooks commands
// and the runner. A missing config.yaml reads as an empty config
// (hooks list/test then simply see no hooks configured, matching the
// read-side default in internal/core); a malformed one is an error.
func LoadConfig(s *store.Store) (store.Config, error) {
	if s == nil {
		return store.Config{}, errors.New("hooks: nil store")
	}
	f, err := s.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Config{}, nil
		}
		return store.Config{}, err
	}
	return store.DecodeConfig(f)
}

// placeholderEnvPairs maps each SPEC section 8.2 placeholder to its
// PR_MANAGER_* environment variable, in spec order.
var placeholderEnvPairs = []struct{ placeholder, env string }{
	{"event", "PR_MANAGER_EVENT"},
	{"pr_url", "PR_MANAGER_PR_URL"},
	{"pr_number", "PR_MANAGER_PR_NUMBER"},
	{"title", "PR_MANAGER_TITLE"},
	{"repo", "PR_MANAGER_REPO"},
	{"feature", "PR_MANAGER_FEATURE"},
	{"reviewer", "PR_MANAGER_REVIEWER"},
	{"reviewers", "PR_MANAGER_REVIEWERS"},
	{"failing_checks", "PR_MANAGER_FAILING_CHECKS"},
	{"unresolved_count", "PR_MANAGER_UNRESOLVED_COUNT"},
	{"waiting", "PR_MANAGER_WAITING_HOURS"},
	{"status", "PR_MANAGER_STATUS"},
	{"stack_position", "PR_MANAGER_STACK_POSITION"},
	{"blocked_by", "PR_MANAGER_BLOCKED_BY"},
	{"config_dir", "PR_MANAGER_CONFIG_DIR"},
	{"from_status", "PR_MANAGER_FROM_STATUS"},
	{"to_status", "PR_MANAGER_TO_STATUS"},
	{"feature_pr_count", "PR_MANAGER_FEATURE_PR_COUNT"},
	{"feature_open_count", "PR_MANAGER_FEATURE_OPEN_COUNT"},
	{"feature_merged_count", "PR_MANAGER_FEATURE_MERGED_COUNT"},
	{"prs", "PR_MANAGER_PRS"},
	{"schedule_name", "PR_MANAGER_SCHEDULE_NAME"},
}

// PlaceholderValues returns the raw (unescaped) value of every SPEC
// section 8.2 placeholder for one event context. Decisions where the
// SPEC leaves the representation open:
//
//   - reviewers / failing_checks join with "," (no spaces), matching
//     the reviewers "comma-joined" wording extended to checks.
//   - blocked_by is the PR number, or "" when the PR is not blocked
//     (SPEC: "PR number or empty"); it renders as the empty token ”.
//   - waiting is whole hours (engine.EventContext.WaitingHours) as a
//     decimal; unresolved_count, pr_number and stack_position render
//     their decimal value even when 0.
func PlaceholderValues(ctx engine.EventContext) map[string]string {
	blockedBy := ""
	if ctx.BlockedBy != 0 {
		blockedBy = strconv.Itoa(ctx.BlockedBy)
	}
	return map[string]string{
		"event":            string(ctx.Event),
		"pr_url":           ctx.PRURL,
		"pr_number":        strconv.Itoa(ctx.Number),
		"title":            ctx.Title,
		"repo":             ctx.Repo,
		"feature":          ctx.Feature,
		"reviewer":         ctx.Reviewer,
		"reviewers":        strings.Join(ctx.Reviewers, ","),
		"failing_checks":   strings.Join(ctx.FailingChecks, ","),
		"unresolved_count": strconv.Itoa(ctx.UnresolvedCount),
		"waiting":          strconv.Itoa(ctx.WaitingHours),
		"status":           string(ctx.Status),
		"stack_position":   strconv.Itoa(ctx.StackPosition),
		"blocked_by":       blockedBy,
		"config_dir":       ctx.ConfigDir,
		// from_status / to_status (B6): only status_changed events
		// populate FromStatus/ToStatus (engine.Detect); every other
		// event renders them empty.
		"from_status": string(ctx.FromStatus),
		"to_status":   string(ctx.ToStatus),
		// Feature counts / prs (C3/FIX-A, SPEC-HOOKS-V2 section 7
		// unconditional): stamped on PR and feature contexts alike
		// (engine.FeatureCounts); zero/empty only on unstamped
		// legacy contexts. prs joins universe-A URLs with ",".
		"feature_pr_count":     strconv.Itoa(ctx.FeaturePRCount),
		"feature_open_count":   strconv.Itoa(ctx.FeatureOpenCount),
		"feature_merged_count": strconv.Itoa(ctx.FeatureMergedCount),
		"prs":                  strings.Join(ctx.Prs, ","),
		// schedule_name (SPEC-HOOKS-V2 section 7, D4): the owning
		// schedule's name; engine sets EventContext.Schedule only
		// on schedule_due contexts, so every other event (PR
		// events included) renders it empty.
		"schedule_name": ctx.Schedule,
	}
}

// shellEscape wraps value as a single shell token: 'value' with every
// embedded ' escaped as '\” (close, escaped quote, reopen). The
// empty string becomes ”.
func shellEscape(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// Render substitutes every bare {{placeholder}} in command with its
// shell-escaped value from ctx. It fails safe — error, and the caller
// must not execute anything — on any placeholder it cannot render:
// quoted, unknown, empty or unterminated tokens, and unknown
// $PR_MANAGER_* environment variables, all detected by the same
// quote-state scanner config validation uses (config.ScanCommand).
// The scanner also rejects unterminated quotes.
//
// The optional vars argument carries the run's resolved user vars
// (SPEC-HOOKS-V2 A5), passed variadically so existing two-argument
// callers keep compiling: omitted means the empty var set. Bare
// {{vars.<key>}} placeholders render shell-escaped from it exactly
// like fixed placeholders. A referenced var that is ABSENT from the
// map — via {{vars.<key>}} or an expandable $PR_MANAGER_VAR_<KEY> —
// is a hard refusal (an *UnsetVarError wrapping no partial output):
// Render never renders an unset var empty, so no caller can execute
// the D13 hazard (`rm -rf {{vars.repo_path}}/build` with no repo_path).
// Set-but-empty ("" or null) vars render empty on purpose.
func Render(command string, ctx engine.EventContext, vars ...store.VarMap) (string, error) {
	varsMap := varsFromArg(vars)
	if problems := config.ScanCommand(command); len(problems) > 0 {
		messages := make([]string, len(problems))
		for i, p := range problems {
			messages[i] = p.Message
		}
		return "", fmt.Errorf("cannot render hook command %q: %s", command, strings.Join(messages, "; "))
	}
	if missing, found := FirstMissingVar(command, varsMap); found {
		return "", fmt.Errorf("cannot render hook command %q: %w", command, &UnsetVarError{Var: missing})
	}
	// Referenced vars must render cleanly BEFORE anything executes —
	// including vars referenced only via $PR_MANAGER_VAR_* env text,
	// which the substitution loop below never touches (A5 HIGH-1).
	if badKey, rerr := FirstReferencedVarRenderError(command, varsMap); rerr != nil {
		return "", fmt.Errorf("cannot render hook command %q: var %q: %w", command, badKey, rerr)
	}
	values := PlaceholderValues(ctx)
	var b strings.Builder
	for i := 0; i < len(command); {
		// Mirror the scanner's escape handling (A5 HIGH-2): a
		// backslash copies itself and the next char verbatim and
		// never starts a placeholder — `\{{title}}` stays the
		// literal text {{title}} instead of substituting an
		// escaped value into the owner's quotes. Escaped backslash
		// pairs (\\) consume both chars, so a placeholder after
		// them still substitutes, exactly as the scanner sees it.
		if command[i] == '\\' && i+1 < len(command) {
			b.WriteString(command[i : i+2])
			i += 2
			continue
		}
		if strings.HasPrefix(command[i:], "{{") {
			closeIdx := strings.Index(command[i+2:], "}}")
			if closeIdx < 0 {
				return "", fmt.Errorf("cannot render hook command %q: unterminated placeholder at offset %d", command, i)
			}
			end := i + 2 + closeIdx + 2
			inner := strings.TrimSpace(command[i+2 : i+2+closeIdx])
			var value string
			if key, isVar := config.VarPlaceholderKey(inner); isVar {
				node, ok := varsMap[key]
				if !ok {
					return "", fmt.Errorf("cannot render hook command %q: %w", command, &UnsetVarError{Var: key})
				}
				v, verr := store.RenderVarValue(node)
				if verr != nil {
					return "", fmt.Errorf("cannot render hook command %q: var %q: %w", command, key, verr)
				}
				value = v
			} else if fixed, ok := values[inner]; ok {
				value = fixed
			} else {
				return "", fmt.Errorf("cannot render hook command %q: unknown placeholder %s", command, command[i:end])
			}
			b.WriteString(shellEscape(value))
			i = end
			continue
		}
		b.WriteByte(command[i])
		i++
	}
	return b.String(), nil
}

// EnvFor builds the child process environment for one event: the
// owner's current environment with every inherited PR_MANAGER_* variable
// removed, then the SPEC section 8.2 PR_MANAGER_* variables set from ctx
// (raw, unescaped values — the shell expands them).
//
// The optional vars argument (variadic so existing one-argument
// callers keep compiling; omitted means no user vars) additionally
// sets PR_MANAGER_VAR_<KEY> for every resolved var, rendered raw
// exactly like {{vars.<key>}} placeholder values. Inherited
// PR_MANAGER_VAR_* entries are stripped with all other PR_MANAGER_*
// entries, and var-derived names cannot collide with the fixed names:
// no fixed placeholderEnvPairs entry carries the VAR_ prefix.
func EnvFor(ctx engine.EventContext, vars ...store.VarMap) []string {
	return envForScope(ctx, varsFromArg(vars), "")
}

// envForScope builds the child env plus the env-only PR_MANAGER_SCOPE mirror
// (SPEC-HOOKS-V2 section 7, D26): when scope is non-empty the child
// env carries PR_MANAGER_SCOPE=<scope> — the run's scope ("global"/
// "feature"/"pr" for snapshot and legacy hook runs). RunCommandWithVars
// passes "keybinding" only when via == ViaKeybinding (its sole
// production caller, core.RunKeybinding, always does); any other via
// there gets scope "" — no PR_MANAGER_SCOPE entry, record scope "".
// The public EnvFor forms also pass "" (no run scope). Inherited
// PR_MANAGER_* entries are stripped either way, so a stale scope can
// never leak.
func envForScope(ctx engine.EventContext, vars store.VarMap, scope string) []string {
	values := PlaceholderValues(ctx)
	varEntries := varEnvEntries(vars)
	env := make([]string, 0, len(os.Environ())+len(placeholderEnvPairs)+len(varEntries)+1)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "PR_MANAGER_") {
			continue
		}
		env = append(env, kv)
	}
	for _, pair := range placeholderEnvPairs {
		env = append(env, pair.env+"="+values[pair.placeholder])
	}
	if scope != "" {
		env = append(env, "PR_MANAGER_SCOPE="+scope)
	}
	env = append(env, varEntries...)
	return env
}

// OrderedEvents lists the events present in cfg.Hooks in a
// deterministic order: SPEC-HOOKS-V2 section 3 poll order first
// (config's KnownEvents), then any other keys alphabetically. Events with an
// empty command list are included (configured but no-op).
func OrderedEvents(cfg store.Config) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, event := range config.KnownEvents {
		if _, ok := cfg.Hooks[event]; ok {
			out = append(out, event)
			seen[event] = true
		}
	}
	rest := []string{}
	for event := range cfg.Hooks {
		if !seen[event] {
			rest = append(rest, event)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// CommandResult is the outcome of one configured hook command.
// ExitCode is the process exit code, or ExitCodeNotRun (-1) when the
// command did not exit normally (render failure, spawn failure,
// timeout kill, context cancellation). TimedOut is true only for a
// per-command timeout kill. Error describes a render, spawn, or log
// failure (a command that ran and merely exited non-zero or timed out
// has no Error — that is data, recorded in ExitCode/TimedOut).
type CommandResult struct {
	// Scope is the resolved run's scope ("global", "feature", "pr")
	// for snapshot runs, "global" for legacy config-resolved event
	// hooks, and "keybinding" for TUI keybinding runs (A7, D26).
	Scope string `json:"scope,omitempty"`
	// Action is the custom-action name on manual runs (issue #26).
	Action string `json:"action,omitempty"`
	// Feature is the run's feature name (SPEC-HOOKS-V2 section 4
	// run record); Schedule stays "" until stage (d) schedule runs
	// land in the same snapshot shape.
	Feature  string `json:"feature,omitempty"`
	Schedule string `json:"schedule,omitempty"`
	// Outcome/Var record an unset-var skip (D13, A5): Outcome is
	// OutcomeSkippedUnsetVar and Var is the first missing referenced
	// key; RenderedCommand stays "" and nothing executed.
	Outcome string `json:"outcome,omitempty"`
	Var     string `json:"var,omitempty"`
	// Kind/NotifyTitle/NotifyBody/RenderedNotifyTitle carry the
	// SPEC-ACTIONS section 4 notify contract: Kind "notify" (omitted
	// for command results, whose JSON stays byte-identical),
	// raw title/body templates, and the effective rendered title.
	// Command holds "" for notify (stays non-omitempty); for notify,
	// RenderedCommand holds the rendered body.
	Kind                string `json:"kind,omitempty"`
	NotifyTitle         string `json:"notify_title,omitempty"`
	NotifyBody          string `json:"notify_body,omitempty"`
	RenderedNotifyTitle string `json:"rendered_notify_title,omitempty"`
	Command             string `json:"command"`
	RenderedCommand     string `json:"rendered_command"`
	ExitCode            int    `json:"exit_code"`
	TimedOut            bool   `json:"timed_out"`
	DurationMs          int64  `json:"duration_ms"`
	StdoutTail          string `json:"stdout_tail"`
	StderrTail          string `json:"stderr_tail"`
	Error               string `json:"error,omitempty"`
}

// EventResult is the outcome of running all configured commands for
// one event. NoHooks is true when the event had no configured
// commands (see the package doc for the synthesised log record).
type EventResult struct {
	Event    string          `json:"event"`
	PRURL    string          `json:"pr_url"`
	NoHooks  bool            `json:"no_hooks,omitempty"`
	Commands []CommandResult `json:"commands"`
	// Error is set only for the no-hooks synthesised record's log
	// failure; per-command failures live in Commands[i].Error.
	Error string `json:"error,omitempty"`
}

// Runner executes hook commands for detected events. Config applies
// only to legacy events without a poll snapshot (RunEvent /
// RunEvents, e.g. `hooks test`, and RunCommand keybindings), read
// as it stands at call time for those; RunSnapshot (the daemon
// path) never consults Config — snapshot events execute their
// Event.Runs exactly as PollOnce resolved them, and a nil-Runs
// event records an error instead (SPEC-HOOKS-V2 section 4), so the
// daemon does not reload config to run hooks. Store, when set,
// supplies the config dir fallback and the actions.log lock settings;
// Dir overrides Store.Dir. Now supplies log timestamps (nil =
// time.Now); durations are always measured with the monotonic clock.
type Runner struct {
	Store  *store.Store
	Dir    string
	Config store.Config
	Now    func() time.Time

	// Log, when set, replaces the default actions.log writer
	// (tests). LogMaxBytes overrides the rotation threshold when > 0.
	Log         *LogWriter
	LogMaxBytes int64

	// ExecNotify is the notify injection seam (SPEC-ACTIONS
	// section 4): when set it receives the platform argv/env under
	// a 10s-capped context and must honour ctx; nil means the real
	// exec path in notify.go.
	ExecNotify func(ctx context.Context, argv []string, env []string) (int, error)
}

func (r *Runner) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Runner) dir() string {
	if r == nil {
		return ""
	}
	if r.Dir != "" {
		return r.Dir
	}
	if r.Store != nil {
		return r.Store.Dir
	}
	return ""
}

func (r *Runner) logWriter() *LogWriter {
	if r.Log != nil {
		return r.Log
	}
	dir := r.dir()
	st := r.Store
	if st == nil {
		st = &store.Store{Dir: dir}
	}
	return &LogWriter{
		Path:     filepath.Join(dir, "actions.log"),
		Store:    st,
		MaxBytes: r.LogMaxBytes,
		Now:      r.Now,
	}
}

// LogPath returns the actions.log path this runner appends to.
func (r *Runner) LogPath() string { return r.logWriter().Path }

// RunSnapshot runs the poll-time snapshot carried on each event
// (engine.Event.Runs, resolved by PollOnce; SPEC-HOOKS-V2 section 4)
// exactly as resolved — scope, raw command template, resolved
// timeout seconds, merged vars, and per-run context — without
// consulting r.Config at all, so the daemon needs no config reload
// between PollOnce and execution. It is the daemon's entry point
// after PollOnce (whose state.yaml write has already spent the
// dedup keys — see the package doc) and it is strict: an event
// with a nil Runs (no snapshot — a PollOnce contract violation, or
// a hand-built event that belongs on the legacy path) executes
// nothing, reads no Config, and returns an EventResult with Error
// set (no actions.log record: nothing ran). An event whose snapshot
// list is empty (non-nil) synthesises the no-hooks record (scope
// "none"). Each command is independent: a failure, timeout, or
// render failure never stops the next run, whatever its scope.
// Fixed placeholders render from the run's snapshot context as
// before; {{vars.*}} placeholders and PR_MANAGER_VAR_* env vars
// render from the run's snapshot Vars (A5), and a referenced var
// absent from that map skips that one run with a
// skipped_unset_var actions.log record (D13) instead of executing.
// A cancelled ctx stops launching new commands (the in-flight
// command is killed and its result records the cancellation).
func (r *Runner) RunSnapshot(ctx context.Context, events []engine.Event) []EventResult {
	return r.runEvents(ctx, events, true)
}

// RunResolved executes one event's resolved snapshot runs (built by
// the caller, e.g. `hooks test --execute --scope` via core's test-run
// resolution) with an explicit via value, exactly like a daemon
// snapshot run but logging under via (ViaHooksTest). An event with
// no Runs (nil) executes nothing and records an error, mirroring
// RunSnapshot's strictness; a non-nil empty Runs synthesises the
// no-hooks record.
func (r *Runner) RunResolved(ctx context.Context, ev engine.Event, via string) EventResult {
	if ev.Runs == nil {
		return missingSnapshotResult(ev)
	}
	if via == "" {
		via = ViaDaemon
	}
	return r.runSnapshotEvent(ctx, ev, via)
}

// RunEvents runs the hooks for every event, in the order given,
// and returns one result per event in the same order. Snapshot
// events (non-nil Event.Runs) execute their poll snapshot exactly
// as RunSnapshot does; events without one (nil Runs) resolve from
// r.Config as before — this legacy fallback is ONLY here (and in
// RunEvent, used by `hooks test` / keybindings), never on the
// daemon's RunSnapshot path, so a stale Config can never fire.
// The daemon calls RunSnapshot.
func (r *Runner) RunEvents(ctx context.Context, events []engine.Event) []EventResult {
	return r.runEvents(ctx, events, false)
}

func (r *Runner) runEvents(ctx context.Context, events []engine.Event, strict bool) []EventResult {
	out := make([]EventResult, 0, len(events))
	for _, ev := range events {
		switch {
		case ev.Runs != nil:
			out = append(out, r.runSnapshotEvent(ctx, ev, ViaDaemon))
		case strict:
			out = append(out, missingSnapshotResult(ev))
		default:
			out = append(out, r.RunEvent(ctx, ev, ViaDaemon))
		}
		if ctx != nil && ctx.Err() != nil {
			break
		}
	}
	return out
}

// missingSnapshotResult is RunSnapshot's strict-path result for an
// event with no poll snapshot: recorded as an error, nothing
// executed, no Config read, no actions.log record.
func missingSnapshotResult(ev engine.Event) EventResult {
	ectx := ev.Context
	if ev.Name != "" {
		ectx.Event = ev.Name
	}
	return EventResult{
		Event:    string(ectx.Event),
		PRURL:    ectx.PRURL,
		Commands: []CommandResult{},
		Error:    "no poll snapshot on event (Runs is nil): refusing to resolve hooks from config",
	}
}

// RunEvent runs the configured commands for one event with the given
// actions.log via value (ViaDaemon for the daemon, ViaHooksTest for
// `pr-manager hooks test --execute`). Legacy path (A5): user vars
// resolve from r.Config.Vars only — there is no entry context here
// (A9 adapts context building for entry scopes); a referenced var
// absent from Config.Vars skips that command and logs it with the
// caller's via value.
func (r *Runner) RunEvent(ctx context.Context, ev engine.Event, via string) EventResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if via == "" {
		via = ViaDaemon
	}
	ectx := ev.Context
	if ev.Name != "" {
		// The Event's name is authoritative (engine.Detect sets the
		// context's Event to the same value); never let a stale
		// context field reroute the run to another event's hooks.
		ectx.Event = ev.Name
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	eventName := string(ectx.Event)
	result := EventResult{Event: eventName, PRURL: ectx.PRURL, Commands: []CommandResult{}}

	hooks := r.Config.Hooks[eventName]
	if len(hooks) == 0 {
		result.NoHooks = true
		entry := LogEntry{
			Ts: r.now(), Event: eventName, PRURL: ectx.PRURL,
			RenderedCommand: NoHooksRenderedCommand, ExitCode: ExitCodeNotRun,
			Via: via, Scope: "none", Feature: ectx.Feature, Schedule: ectx.Schedule,
		}
		if err := r.logWriter().Append(entry); err != nil {
			result.Error = fmt.Sprintf("log append: %v", err)
		}
		return result
	}

	for _, hook := range hooks {
		result.Commands = append(result.Commands, r.runOne(ctx, ectx, hook, via, string(engine.ScopeGlobal), r.Config.Vars))
		if ctx.Err() != nil {
			break
		}
	}
	return result
}

// runSnapshotEvent executes one event's poll-time snapshot runs in
// order. The result's PRURL is the event's own context (a
// mode: feature run's empty PR identity shows only in that run's
// rendering). An empty run list synthesises the no-hooks record
// exactly like the legacy path.
func (r *Runner) runSnapshotEvent(ctx context.Context, ev engine.Event, via string) EventResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if via == "" {
		via = ViaDaemon
	}
	ectx := ev.Context
	if ev.Name != "" {
		ectx.Event = ev.Name
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	eventName := string(ectx.Event)
	result := EventResult{Event: eventName, PRURL: ectx.PRURL, Commands: []CommandResult{}}
	if len(ev.Runs) == 0 {
		result.NoHooks = true
		entry := LogEntry{
			Ts: r.now(), Event: eventName, PRURL: ectx.PRURL,
			RenderedCommand: NoHooksRenderedCommand, ExitCode: ExitCodeNotRun,
			Via: via, Scope: "none", Feature: ectx.Feature, Schedule: ectx.Schedule,
		}
		if err := r.logWriter().Append(entry); err != nil {
			result.Error = fmt.Sprintf("log append: %v", err)
		}
		return result
	}
	for _, run := range ev.Runs {
		result.Commands = append(result.Commands, r.runResolved(ctx, ev.Name, run, via))
		if ctx.Err() != nil {
			break
		}
	}
	return result
}

// runResolved executes one snapshot run: fixed placeholders render
// from the run's own context (a mode: feature run carries its pure
// feature context), user vars render from the run's snapshot Vars
// (already merged nearer-wins by PollOnce, D4), the timeout is the
// snapshot's resolved seconds (never r.Config), and the record
// carries the run's scope/feature.
func (r *Runner) runResolved(parent context.Context, eventName engine.EventName, run engine.ResolvedRun, via string) CommandResult {
	ectx := run.Context
	if ectx.Event == "" {
		ectx.Event = eventName
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	// Dispatch by kind BEFORE timeout coercion (SPEC-ACTIONS
	// section 4): notify carries TimeoutSeconds 0 and must never
	// be coerced to the command default. Kind "" reads as command.
	if run.Kind == "notify" {
		return r.runNotify(parent, ectx, run.NotifyTitle, run.NotifyBody, via, string(run.Scope), run.Feature, run.Schedule, run.Vars)
	}
	timeoutSeconds := run.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = DefaultTimeoutSeconds
	}
	return r.runCmd(parent, ectx, run.Command, timeoutSeconds, via, string(run.Scope), run.Feature, run.Schedule, run.Vars)
}

// RunCommand executes one arbitrary owner command (a TUI keybinding,
// SPEC section 9.4) exactly like a hook command: same rendering,
// environment, timeout resolution (hook_defaults, since a keybinding
// carries no per-command timeout of its own), process-group kill, and
// actions.log record. via should be ViaKeybinding for keybindings.
//
// The optional variadic vars argument (so existing four-argument
// callers keep compiling) supplies the run's resolved user vars for
// A7's keybinding runtime vars: pass the selected row's vars and an
// unset referenced var skips+logs (D13/D26). Omitted means
// r.Config.Vars (today's behaviour for the core.RunKeybinding caller,
// whose Runner.Config is freshly loaded). Use RunCommandWithVars for
// an explicit non-variadic call; an explicit nil map counts as the
// empty var set, not as omitted.
func (r *Runner) RunCommand(ctx context.Context, command string, ectx engine.EventContext, via string, vars ...store.VarMap) CommandResult {
	varsMap := r.Config.Vars
	if len(vars) > 0 {
		varsMap = vars[0]
	}
	return r.RunCommandWithVars(ctx, command, ectx, via, varsMap)
}

// RunCommandWithVars is RunCommand with an explicit resolved-vars map
// (the non-variadic form; see RunCommand). Scope note (A7 review
// LOW-2): the run records scope "keybinding" (and exports
// PR_MANAGER_SCOPE=keybinding) only when via == ViaKeybinding; any
// other via gets scope "" and no PR_MANAGER_SCOPE entry. The sole
// production caller (core.RunKeybinding) always passes ViaKeybinding.
func (r *Runner) RunCommandWithVars(ctx context.Context, command string, ectx engine.EventContext, via string, vars store.VarMap) CommandResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if via == "" {
		via = ViaDaemon
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	scope := ""
	if via == ViaKeybinding {
		scope = string(engine.ScopeKeybinding)
	}
	return r.runOne(ctx, ectx, store.HookConfig{Command: command}, via, scope, vars)
}

// runOne renders and executes a single legacy (Config-resolved)
// hook command. scope is the record's scope value ("global" for
// event hooks, "keybinding" for keybindings). vars is the run's
// resolved var set (Config.Vars for event hooks, the caller's map
// for keybindings).
func (r *Runner) runOne(parent context.Context, ectx engine.EventContext, hook store.HookConfig, via, scope string, vars store.VarMap) CommandResult {
	// Dispatch by kind before timeout resolution (SPEC-ACTIONS
	// section 4): a notify hook never resolves a command timeout.
	if hook.Notify != nil {
		return r.runNotify(parent, ectx, hook.Notify.Title, hook.Notify.Body, via, scope, ectx.Feature, "", vars)
	}
	return r.runCmd(parent, ectx, hook.Command, store.EffectiveTimeoutSeconds(hook, r.Config), via, scope, ectx.Feature, "", vars)
}

// runNotify renders and executes one notify action (SPEC-ACTIONS
// section 4): pair-render with all-missing precedence, unset/empty
// skips recorded without calling the notifier, render errors with
// Error only and no record, executed/spawn records with the raw
// templates and the effective rendered title. timed_out is always
// false for notify; stdout/stderr tails are always "".
func (r *Runner) runNotify(parent context.Context, ectx engine.EventContext, titleRaw, bodyRaw, via, scope, feature, schedule string, vars store.VarMap) CommandResult {
	result := CommandResult{
		Scope: scope, Feature: feature, Schedule: schedule,
		Kind: "notify", NotifyTitle: titleRaw, NotifyBody: bodyRaw,
		Command: "", ExitCode: ExitCodeNotRun,
	}
	appendLog := func(entry LogEntry) {
		entry.Kind = "notify"
		entry.NotifyTitle = titleRaw
		entry.NotifyBody = bodyRaw
		if err := r.logWriter().Append(entry); err != nil {
			logErr := fmt.Sprintf("log append: %v", err)
			if result.Error != "" {
				result.Error += "; " + logErr
			} else {
				result.Error = logErr
			}
		}
	}

	renderedTitle, renderedBody, err := RenderPlainPair(titleRaw, bodyRaw, ectx, vars)
	if err != nil {
		var unset *UnsetVarError
		if errors.As(err, &unset) {
			result.Outcome = OutcomeSkippedUnsetVar
			result.Var = unset.Var
			appendLog(LogEntry{
				Ts: r.now(), Event: string(ectx.Event), PRURL: ectx.PRURL,
				RenderedCommand: "", ExitCode: ExitCodeNotRun,
				Via: via, Scope: scope, Feature: feature, Schedule: schedule,
				Outcome: OutcomeSkippedUnsetVar, Var: unset.Var,
			})
			return result
		}
		result.Error = err.Error()
		return result
	}

	if strings.TrimSpace(renderedBody) == "" {
		result.Outcome = OutcomeSkippedEmpty
		if strings.TrimSpace(renderedTitle) != "" {
			result.RenderedNotifyTitle = renderedTitle
		}
		appendLog(LogEntry{
			Ts: r.now(), Event: string(ectx.Event), PRURL: ectx.PRURL,
			RenderedCommand: "", RenderedNotifyTitle: result.RenderedNotifyTitle,
			ExitCode: ExitCodeNotRun,
			Via:      via, Scope: scope, Feature: feature, Schedule: schedule,
			Outcome: OutcomeSkippedEmpty,
		})
		return result
	}

	effectiveTitle := EffectiveNotifyTitle(renderedTitle)
	return r.executeRenderedNotify(parent, ectx, titleRaw, bodyRaw, effectiveTitle, renderedBody, via, scope, feature, schedule, "", vars)
}

// executeRenderedNotify is runNotify's post-render half (issue #26
// pre-rendered seam): deliver an already-rendered notify verbatim
// and append its actions.log record.
func (r *Runner) executeRenderedNotify(parent context.Context, ectx engine.EventContext, titleRaw, bodyRaw, renderedTitle, renderedBody, via, scope, feature, schedule, action string, vars store.VarMap) CommandResult {
	result := CommandResult{
		Scope: scope, Feature: feature, Schedule: schedule, Action: action,
		Kind: "notify", NotifyTitle: titleRaw, NotifyBody: bodyRaw,
		Command: "", ExitCode: ExitCodeNotRun,
		RenderedNotifyTitle: renderedTitle, RenderedCommand: renderedBody,
	}
	start := time.Now()
	exitCode, execErrText := r.execNotify(parent, ectx, vars, scope, renderedTitle, renderedBody)
	result.ExitCode = exitCode
	result.TimedOut = false
	result.DurationMs = time.Since(start).Milliseconds()
	if execErrText != "" {
		result.Error = execErrText
	}
	entry := LogEntry{
		Ts: r.now(), Event: string(ectx.Event), PRURL: ectx.PRURL,
		RenderedCommand: renderedBody, RenderedNotifyTitle: renderedTitle,
		Kind: "notify", NotifyTitle: titleRaw, NotifyBody: bodyRaw,
		ExitCode: exitCode, TimedOut: false,
		DurationMs: result.DurationMs, StdoutTail: "", StderrTail: "",
		Via: via, Scope: scope, Feature: feature, Schedule: schedule, Action: action,
	}
	if err := r.logWriter().Append(entry); err != nil {
		logErr := fmt.Sprintf("log append: %v", err)
		if result.Error != "" {
			result.Error += "; " + logErr
		} else {
			result.Error = logErr
		}
	}
	return result
}

// RunRenderedNotify executes an already-rendered notify snapshot
// verbatim (issue #26 daemon queue drain). renderedTitle must
// already be the effective title (default applied by the writer).
func (r *Runner) RunRenderedNotify(ctx context.Context, titleRaw, bodyRaw, renderedTitle, renderedBody string, ectx engine.EventContext, via, scope, feature, action string, vars store.VarMap) CommandResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	return r.executeRenderedNotify(ctx, ectx, titleRaw, bodyRaw, renderedTitle, renderedBody, via, scope, feature, "", action, vars)
}

// Notify sends one notification directly, with NO actions.log
// record (issue #26 completion notifications: one record per
// execution is preserved). Returns (exitCode, errText).
func (r *Runner) Notify(ctx context.Context, ectx engine.EventContext, vars store.VarMap, scope, title, body string) (int, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	return r.execNotify(ctx, ectx, vars, scope, title, body)
}

// runCmd renders and executes a single command with an already
// resolved timeout, appends its actions.log record (except ordinary
// render failures, which execute nothing and therefore have no
// execution to audit), and returns its result. An unset referenced
// var is the D13 exception: it appends a skipped_unset_var record
// (unrendered template, first missing var, no rendered command),
// executes nothing, and returns a result carrying Outcome/Var;
// sibling commands are unaffected.
func (r *Runner) runCmd(parent context.Context, ectx engine.EventContext, command string, timeoutSeconds int, via, scope, feature, schedule string, vars store.VarMap) CommandResult {
	result := CommandResult{
		Scope: scope, Feature: feature, Schedule: schedule,
		Command: command, ExitCode: ExitCodeNotRun,
	}

	rendered, err := Render(command, ectx, vars)
	if err != nil {
		var unset *UnsetVarError
		if errors.As(err, &unset) {
			result.Outcome = OutcomeSkippedUnsetVar
			result.Var = unset.Var
			entry := LogEntry{
				Ts: r.now(), Event: string(ectx.Event), PRURL: ectx.PRURL,
				RenderedCommand: "", Command: command, ExitCode: ExitCodeNotRun,
				Via: via, Scope: scope, Feature: feature, Schedule: schedule,
				Outcome: OutcomeSkippedUnsetVar, Var: unset.Var,
			}
			if logErr := r.logWriter().Append(entry); logErr != nil {
				result.Error = fmt.Sprintf("log append: %v", logErr)
			}
			return result
		}
		// Fail safe: error, no execution, no log record (SPEC
		// section 8.5 logs one object per command *execution*).
		result.Error = err.Error()
		return result
	}
	result.RenderedCommand = rendered
	return r.executeRenderedCmd(parent, ectx, command, rendered, timeoutSeconds, via, scope, feature, schedule, "", vars)
}

// executeRenderedCmd is runCmd's post-render half (issue #26
// pre-rendered seam): execute an already-rendered command verbatim
// — no re-render, so literal {{...}} arriving via var values is
// never re-substituted — and append its actions.log record.
func (r *Runner) executeRenderedCmd(parent context.Context, ectx engine.EventContext, template, rendered string, timeoutSeconds int, via, scope, feature, schedule, action string, vars store.VarMap) CommandResult {
	result := CommandResult{
		Scope: scope, Feature: feature, Schedule: schedule, Action: action,
		Command: template, RenderedCommand: rendered, ExitCode: ExitCodeNotRun,
	}
	timeout := time.Duration(timeoutSeconds) * time.Second
	exitCode, timedOut, durationMs, stdoutTail, stderrTail, execErr := r.execute(parent, rendered, ectx, timeout, vars, scope)
	result.ExitCode = exitCode
	result.TimedOut = timedOut
	result.DurationMs = durationMs
	result.StdoutTail = stdoutTail
	result.StderrTail = stderrTail
	if execErr != nil {
		result.Error = execErr.Error()
	}

	entry := LogEntry{
		Ts: r.now(), Event: string(ectx.Event), PRURL: ectx.PRURL,
		RenderedCommand: rendered, ExitCode: exitCode, TimedOut: timedOut,
		DurationMs: durationMs, StdoutTail: stdoutTail, StderrTail: stderrTail,
		Via: via, Scope: scope, Feature: feature, Schedule: schedule, Action: action,
	}
	if err := r.logWriter().Append(entry); err != nil {
		// A log-write failure must not crash the runner (or lose
		// the other results): surface it on this result.
		logErr := fmt.Sprintf("log append: %v", err)
		if result.Error != "" {
			result.Error += "; " + logErr
		} else {
			result.Error = logErr
		}
	}
	return result
}

// RunRenderedCommand executes an already-rendered command snapshot
// verbatim (issue #26): the daemon's queue drain path, where the
// writer rendered at enqueue time. vars still build the child env
// (env-form $PR_MANAGER_VAR_* expansion happens in the shell).
func (r *Runner) RunRenderedCommand(ctx context.Context, template, rendered string, ectx engine.EventContext, timeoutSeconds int, via, scope, feature, action string, vars store.VarMap) CommandResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	return r.executeRenderedCmd(ctx, ectx, template, rendered, timeoutSeconds, via, scope, feature, "", action, vars)
}

// execute runs one rendered command via `sh -c` in the config dir with
// stdin closed, killing the whole process group on timeout (or parent
// cancellation). It returns the exit code (ExitCodeNotRun when the
// process did not exit normally), whether the timeout fired, the
// wall duration, the 4 KiB stdout/stderr tails, and a spawn/cancel
// error if there was one.
func (r *Runner) execute(parent context.Context, rendered string, ectx engine.EventContext, timeout time.Duration, vars store.VarMap, scope string) (exitCode int, timedOut bool, durationMs int64, stdoutTail, stderrTail string, execErr error) {
	exitCode = ExitCodeNotRun
	cmd := exec.Command("sh", "-c", rendered)
	cmd.Dir = r.dir()
	cmd.Env = envForScope(ectx, vars, scope)
	cmd.Stdin = nil // /dev/null: stdin closed, reads see immediate EOF
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout := &tailBuffer{cap: TailBytesCap}
	stderr := &tailBuffer{cap: TailBytesCap}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return exitCode, false, time.Since(start).Milliseconds(), "", "", fmt.Errorf("start hook command: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		// exited on its own (any wait error is the exit status)
	case <-timer.C:
		timedOut = true
		killProcessGroup(cmd)
		<-done
	case <-parent.Done():
		execErr = fmt.Errorf("hook command aborted: %w", parent.Err())
		killProcessGroup(cmd)
		<-done
	}
	durationMs = time.Since(start).Milliseconds()
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	return exitCode, timedOut, durationMs, stdout.String(), stderr.String(), execErr
}

// killProcessGroup SIGKILLs the command's whole process group (the
// shell was started with Setpgid, so descendants that did not change
// groups die with it). Already-exited processes are ignored.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		// Group already gone (or pid reused race lost): at least
		// kill the shell itself.
		_ = cmd.Process.Kill()
	}
}

// tailBuffer retains only the last cap bytes written to it, so a
// chatty hook cannot grow memory without bound. It is safe for the
// concurrent use exec makes of Stdout/Stderr writers.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	cap int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if excess := len(t.buf) - t.cap; excess > 0 {
		t.buf = append([]byte(nil), t.buf[excess:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
