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
// Runner.RunEvents once per poll. PollOnce has already persisted every
// dedup key and (for reminders) last_reminded_at in its single
// state.yaml write, so events are at-most-once: RunEvents never asks
// the poll to roll anything back, and a failed hook is only logged.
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
)

// NoHooksRenderedCommand is the rendered_command of the synthesised
// actions.log record for an event with no configured hooks (SPEC
// section 8.1).
const NoHooksRenderedCommand = "event-detected (no hooks configured)"

// DefaultTimeoutSeconds is the per-command timeout when neither the
// hook nor hook_defaults sets one (SPEC section 8.3).
const DefaultTimeoutSeconds = 30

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
	}
}

// ShellEscape wraps value as a single shell token: 'value' with every
// embedded ' escaped as '\” (close, escaped quote, reopen). The
// empty string becomes ”.
func ShellEscape(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// Render substitutes every bare {{placeholder}} in command with its
// shell-escaped value from ctx. It fails safe — error, and the caller
// must not execute anything — on any placeholder it cannot render:
// quoted, unknown, empty or unterminated tokens, and unknown
// $PR_MANAGER_* environment variables, all detected by the same
// quote-state scanner config validation uses (config.ScanCommand).
// The scanner also rejects unterminated quotes.
func Render(command string, ctx engine.EventContext) (string, error) {
	if problems := config.ScanCommand(command); len(problems) > 0 {
		messages := make([]string, len(problems))
		for i, p := range problems {
			messages[i] = p.Message
		}
		return "", fmt.Errorf("cannot render hook command %q: %s", command, strings.Join(messages, "; "))
	}
	values := PlaceholderValues(ctx)
	var b strings.Builder
	for i := 0; i < len(command); {
		if strings.HasPrefix(command[i:], "{{") {
			closeIdx := strings.Index(command[i+2:], "}}")
			if closeIdx < 0 {
				return "", fmt.Errorf("cannot render hook command %q: unterminated placeholder at offset %d", command, i)
			}
			end := i + 2 + closeIdx + 2
			inner := strings.TrimSpace(command[i+2 : i+2+closeIdx])
			value, ok := values[inner]
			if !ok {
				return "", fmt.Errorf("cannot render hook command %q: unknown placeholder %s", command, command[i:end])
			}
			b.WriteString(ShellEscape(value))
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
func EnvFor(ctx engine.EventContext) []string {
	values := PlaceholderValues(ctx)
	env := make([]string, 0, len(os.Environ())+len(placeholderEnvPairs))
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
	return env
}

// EffectiveTimeoutSeconds resolves one hook's timeout: the hook's own
// timeout_seconds, else hook_defaults.timeout_seconds, else 30s.
func EffectiveTimeoutSeconds(hook store.HookConfig, cfg store.Config) int {
	if hook.TimeoutSeconds != nil && *hook.TimeoutSeconds > 0 {
		return *hook.TimeoutSeconds
	}
	if cfg.HookDefaults.TimeoutSeconds > 0 {
		return cfg.HookDefaults.TimeoutSeconds
	}
	return DefaultTimeoutSeconds
}

// OrderedEvents lists the events present in cfg.Hooks in a
// deterministic order: SPEC section 7.2 table order first (config's
// KnownEvents), then any other keys alphabetically. Events with an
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
	Command         string `json:"command"`
	RenderedCommand string `json:"rendered_command"`
	ExitCode        int    `json:"exit_code"`
	TimedOut        bool   `json:"timed_out"`
	DurationMs      int64  `json:"duration_ms"`
	StdoutTail      string `json:"stdout_tail"`
	StderrTail      string `json:"stderr_tail"`
	Error           string `json:"error,omitempty"`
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

// Runner executes hook commands for detected events. Config is the
// config snapshot to apply: construct (or reload Config) per poll so
// owner config edits take effect on the next poll; RunEvents reads
// the Config field as it stands at call time. Store, when set,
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

// RunEvents runs the configured hooks for every event, in the order
// given, and returns one result per event in the same order. It is
// the daemon-facing entry point Task 10 calls after PollOnce (whose
// state.yaml write has already spent the dedup keys — see the package
// doc). It never fails wholesale: per-command failures and log append
// failures are recorded in the results, and a cancelled ctx stops
// launching new commands (the in-flight command is killed and its
// result records the cancellation).
func (r *Runner) RunEvents(ctx context.Context, events []engine.Event) []EventResult {
	out := make([]EventResult, 0, len(events))
	for _, ev := range events {
		out = append(out, r.RunEvent(ctx, ev, ViaDaemon))
		if ctx != nil && ctx.Err() != nil {
			break
		}
	}
	return out
}

// RunEvent runs the configured commands for one event with the given
// actions.log via value (ViaDaemon for the daemon, ViaHooksTest for
// `pr-manager hooks test --execute`).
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
			Via: via,
		}
		if err := r.logWriter().Append(entry); err != nil {
			result.Error = fmt.Sprintf("log append: %v", err)
		}
		return result
	}

	for _, hook := range hooks {
		result.Commands = append(result.Commands, r.runOne(ctx, ectx, hook, via))
		if ctx.Err() != nil {
			break
		}
	}
	return result
}

// RunCommand executes one arbitrary owner command (a TUI keybinding,
// SPEC section 9.4) exactly like a hook command: same rendering,
// environment, timeout resolution (hook_defaults, since a keybinding
// carries no per-command timeout of its own), process-group kill, and
// actions.log record. via should be ViaKeybinding for keybindings.
func (r *Runner) RunCommand(ctx context.Context, command string, ectx engine.EventContext, via string) CommandResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if via == "" {
		via = ViaDaemon
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = r.dir()
	}
	return r.runOne(ctx, ectx, store.HookConfig{Command: command}, via)
}

// runOne renders and executes a single hook command, appends its
// actions.log record (except render failures, which execute nothing
// and therefore have no execution to audit), and returns its result.
func (r *Runner) runOne(parent context.Context, ectx engine.EventContext, hook store.HookConfig, via string) CommandResult {
	result := CommandResult{Command: hook.Command, ExitCode: ExitCodeNotRun}

	rendered, err := Render(hook.Command, ectx)
	if err != nil {
		// Fail safe: error, no execution, no log record (SPEC
		// section 8.5 logs one object per command *execution*).
		result.Error = err.Error()
		return result
	}
	result.RenderedCommand = rendered

	timeout := time.Duration(EffectiveTimeoutSeconds(hook, r.Config)) * time.Second
	exitCode, timedOut, durationMs, stdoutTail, stderrTail, execErr := r.execute(parent, rendered, ectx, timeout)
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
		Via: via,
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

// execute runs one rendered command via `sh -c` in the config dir with
// stdin closed, killing the whole process group on timeout (or parent
// cancellation). It returns the exit code (ExitCodeNotRun when the
// process did not exit normally), whether the timeout fired, the
// wall duration, the 4 KiB stdout/stderr tails, and a spawn/cancel
// error if there was one.
func (r *Runner) execute(parent context.Context, rendered string, ectx engine.EventContext, timeout time.Duration) (exitCode int, timedOut bool, durationMs int64, stdoutTail, stderrTail string, execErr error) {
	exitCode = ExitCodeNotRun
	cmd := exec.Command("sh", "-c", rendered)
	cmd.Dir = r.dir()
	cmd.Env = EnvFor(ectx)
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
