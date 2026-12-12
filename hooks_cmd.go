package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"pr-manager/internal/config"
	"pr-manager/internal/core"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
)

// `pr-manager hooks list|test|log` (SPEC sections 8.4, 8.5, 10.2; Task 9).
// Thin CLI adapters over internal/hooks (render/run/log) and
// internal/core (PRREF resolution + test-context building). Rendering
// or PRREF failures exit 2; a hook command that ran and failed or
// timed out is data in the output, not a CLI failure (see
// hooks.CommandResult) — only render/spawn/log errors make
// `hooks test --execute` exit 2, after printing the results.

const hooksUsage = `Usage: pr-manager hooks <list|test|log> [options]

Commands:
  list [--json]                              Configured events + their commands, in full
  test <event> --pr <PRREF> [--execute]      Render (dry-run) or run an event's hooks for one PR
  log [--pr <PRREF>] [--tail N] [--json]     Tail actions.log (live file only)

PRREF: full URL, <owner/repo>#<number>, or <number> with --repo <owner/repo>.
Global flags: --config-dir <path>, --json
`

func (c *cli) cmdHooks(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager hooks: missing subcommand (list, test, log)", "Run 'pr-manager hooks --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, hooksUsage)
		return 0
	case "list":
		return c.cmdHooksList(args[1:])
	case "test":
		return c.cmdHooksTest(args[1:])
	case "log":
		return c.cmdHooksLog(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks: unknown subcommand %q", args[0]), "Run 'pr-manager hooks --help' for usage")
	}
}

// --- hooks list -------------------------------------------------------------

type hooksListCommand struct {
	Command        string `json:"command"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
}

type hooksListEvent struct {
	Event    string             `json:"event"`
	Commands []hooksListCommand `json:"commands"`
}

type hooksListData struct {
	Events                     []hooksListEvent `json:"events"`
	HookDefaultsTimeoutSeconds int              `json:"hook_defaults_timeout_seconds"`
}

func (c *cli) cmdHooksList(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager hooks list [--config-dir <path>] [--json]\n\nList configured hook events and their commands in full (the owner's own config).\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks list: %v", err), "Run 'pr-manager hooks list --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks list: unexpected argument %q", positional[0]), "Run 'pr-manager hooks list --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	cfg, err := hooks.LoadConfig(s)
	if err != nil {
		return c.fail("config_invalid", err.Error(), "Fix the YAML in config.yaml; nothing was run")
	}
	defaultTimeout := cfg.HookDefaults.TimeoutSeconds
	if defaultTimeout <= 0 {
		defaultTimeout = hooks.DefaultTimeoutSeconds
	}
	data := hooksListData{Events: []hooksListEvent{}, HookDefaultsTimeoutSeconds: defaultTimeout}
	for _, event := range hooks.OrderedEvents(cfg) {
		ev := hooksListEvent{Event: event, Commands: []hooksListCommand{}}
		for _, hook := range cfg.Hooks[event] {
			ev.Commands = append(ev.Commands, hooksListCommand{Command: hook.Command, TimeoutSeconds: hook.TimeoutSeconds})
		}
		data.Events = append(data.Events, ev)
	}
	if c.opts.json {
		c.printJSONSuccess(data)
		return 0
	}
	if len(data.Events) == 0 {
		fmt.Fprintln(c.stdout, "(no hooks configured)")
	}
	for _, ev := range data.Events {
		fmt.Fprintf(c.stdout, "%s:\n", ev.Event)
		if len(ev.Commands) == 0 {
			fmt.Fprintln(c.stdout, "  (no commands)")
		}
		for _, cmd := range ev.Commands {
			timeout := ""
			if cmd.TimeoutSeconds != nil {
				timeout = fmt.Sprintf(" (timeout %ds)", *cmd.TimeoutSeconds)
			}
			fmt.Fprintf(c.stdout, "  - %s%s\n", cmd.Command, timeout)
		}
	}
	return 0
}

// --- hooks test -------------------------------------------------------------

type hooksTestCommand struct {
	hooks.CommandResult
	TimeoutSeconds int `json:"timeout_seconds"`
}

type hooksTestData struct {
	Event       string             `json:"event"`
	PRURL       string             `json:"pr_url"`
	PRNumber    int                `json:"pr_number"`
	Repo        string             `json:"repo"`
	Feature     string             `json:"feature"`
	Degraded    bool               `json:"degraded"`
	EmptyFields []string           `json:"empty_fields"`
	Executed    bool               `json:"executed"`
	Commands    []hooksTestCommand `json:"commands"`
}

func (c *cli) cmdHooksTest(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager hooks test <event> --pr <PRREF> [--repo <owner/repo>] [--execute] [--config-dir <path>] [--json]\n\nRender an event's hook commands for a PR from its current snapshot. Dry-run (default) prints rendered commands and runs nothing; --execute runs them exactly as the daemon would and logs via=hooks-test.\n")
		return 0
	}
	execute := false
	positional, values, err := parseCmdFlags(args,
		map[string]bool{"pr": false, "repo": false},
		map[string]*bool{"execute": &execute})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks test: %v", err), "Run 'pr-manager hooks test --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager hooks test: exactly one <event> is required", "Run 'pr-manager hooks test --help' for usage")
	}
	eventName := positional[0]
	if !config.IsKnownEvent(eventName) {
		return c.fail("unknown_event", fmt.Sprintf("unknown hook event %q; known events: %s", eventName, strings.Join(config.KnownEvents, ", ")), "Pass a SPEC section 7.2 event name")
	}
	prRefRaw := singleValue(values, "pr")
	if prRefRaw == "" {
		return c.fail("usage_error", "pr-manager hooks test: --pr <PRREF> is required", "Run 'pr-manager hooks test --help' for usage")
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	svc := core.NewService(s)
	if c.now != nil {
		svc.Now = c.now
	}
	ref := core.PRRef{Raw: prRefRaw, Repo: singleValue(values, "repo")}
	built, err := svc.HookContextForTest(ref, eventName)
	if err != nil {
		return c.failCore(err)
	}
	cfg, err := hooks.LoadConfig(s)
	if err != nil {
		return c.fail("config_invalid", err.Error(), "Fix the YAML in config.yaml; nothing was run")
	}
	ectx := built.Context
	hookList := cfg.Hooks[eventName]

	// Pre-render every command: an ordinary render failure anywhere
	// fails the whole test run (exit 2) with nothing executed — the
	// fail-safe of SPEC section 8.2 applied to the manual path. An
	// unset referenced var is NOT that failure (A5/D13): it is
	// recorded per command here, and --execute lets the runner skip
	// that command, log skipped_unset_var via=hooks-test, and still
	// run its siblings. (The daemon runner renders per command
	// instead; see internal/hooks.)
	rendered := make([]string, len(hookList))
	unsetVars := make([]string, len(hookList))
	for i, hook := range hookList {
		// Legacy vars path (A5): hooks test resolves vars from
		// Config.Vars only until A9 builds per-entry contexts.
		r, rerr := hooks.Render(hook.Command, ectx, cfg.Vars)
		if rerr != nil {
			var unset *hooks.UnsetVarError
			if errors.As(rerr, &unset) {
				unsetVars[i] = unset.Var
				continue
			}
			return c.fail("hook_render_failed", rerr.Error(), "Fix the command in config.yaml (bare placeholders only) and re-run")
		}
		rendered[i] = r
	}

	data := hooksTestData{
		Event:       eventName,
		PRURL:       ectx.PRURL,
		PRNumber:    ectx.Number,
		Repo:        ectx.Repo,
		Feature:     ectx.Feature,
		Degraded:    built.Degraded,
		EmptyFields: built.EmptyFields,
		Executed:    execute,
		Commands:    []hooksTestCommand{},
	}
	for i, hook := range hookList {
		cr := hooks.CommandResult{
			Command: hook.Command, RenderedCommand: rendered[i], ExitCode: hooks.ExitCodeNotRun,
		}
		if unsetVars[i] != "" {
			cr.Outcome = hooks.OutcomeSkippedUnsetVar
			cr.Var = unsetVars[i]
		}
		data.Commands = append(data.Commands, hooksTestCommand{
			CommandResult:  cr,
			TimeoutSeconds: hooks.EffectiveTimeoutSeconds(hook, cfg),
		})
	}

	runner := &hooks.Runner{Store: s, Config: cfg, Now: c.now}
	execFailed := false
	if execute {
		ev := engine.Event{Name: engine.EventName(eventName), Context: ectx}
		result := runner.RunEvent(context.Background(), ev, hooks.ViaHooksTest)
		if len(hookList) > 0 {
			for i := range data.Commands {
				data.Commands[i].CommandResult = result.Commands[i]
				if data.Commands[i].Error != "" {
					execFailed = true
				}
			}
		} else if result.Error != "" {
			// The synthesised event-detected record could not be
			// written (see printHooksTestText's "logged:" line).
			execFailed = true
		}
	}

	if c.opts.json {
		c.printJSONSuccess(data)
	} else {
		c.printHooksTestText(data, execute)
	}
	// Exit 2 when execution itself failed (spawn/log errors recorded
	// in the results above); a hook that ran and exited non-zero or
	// timed out is data, exit 0.
	if execFailed {
		return 2
	}
	return 0
}

func (c *cli) printHooksTestText(data hooksTestData, execute bool) {
	fmt.Fprintf(c.stdout, "event: %s\n", data.Event)
	fmt.Fprintf(c.stdout, "pr: #%d %s (%s, feature %q)\n", data.PRNumber, data.PRURL, data.Repo, data.Feature)
	if data.Degraded {
		fmt.Fprintf(c.stdout, "degraded: no snapshot (PR never polled); empty GitHub fields: %s\n", strings.Join(data.EmptyFields, ", "))
	}
	if !execute {
		fmt.Fprintln(c.stdout, "mode: dry-run (nothing executed; pass --execute to run)")
	} else {
		fmt.Fprintln(c.stdout, "mode: execute (running as the daemon would, via=hooks-test)")
	}
	if len(data.Commands) == 0 {
		fmt.Fprintln(c.stdout, "commands: (none configured for this event)")
		if execute {
			fmt.Fprintf(c.stdout, "logged: %s\n", hooks.NoHooksRenderedCommand)
		}
		return
	}
	for i, cmd := range data.Commands {
		if !execute {
			if cmd.Outcome == hooks.OutcomeSkippedUnsetVar {
				fmt.Fprintf(c.stdout, "%d. %s (unset var: %s — would skip)\n", i+1, cmd.Command, cmd.Var)
				continue
			}
			fmt.Fprintf(c.stdout, "%d. %s\n", i+1, cmd.RenderedCommand)
			continue
		}
		status := fmt.Sprintf("exit=%d duration=%dms timeout=%ds", cmd.ExitCode, cmd.DurationMs, cmd.TimeoutSeconds)
		if cmd.TimedOut {
			status += " timed_out=true"
		}
		display := cmd.RenderedCommand
		if cmd.Outcome == hooks.OutcomeSkippedUnsetVar {
			display = cmd.Command
			status += fmt.Sprintf(" unset_var=%s", cmd.Var)
		}
		fmt.Fprintf(c.stdout, "%d. %s [%s]\n", i+1, display, status)
		if cmd.StdoutTail != "" {
			fmt.Fprintf(c.stdout, "   stdout: %s\n", indentTail(cmd.StdoutTail))
		}
		if cmd.StderrTail != "" {
			fmt.Fprintf(c.stdout, "   stderr: %s\n", indentTail(cmd.StderrTail))
		}
		if cmd.Error != "" {
			fmt.Fprintf(c.stdout, "   error: %s\n", cmd.Error)
		}
	}
}

func indentTail(tail string) string {
	return strings.ReplaceAll(tail, "\n", "\n   ")
}

// --- hooks log --------------------------------------------------------------

const defaultHooksLogTail = 20

type hooksLogData struct {
	Entries []hooks.LogEntry `json:"entries"`
	PRURL   string           `json:"pr_url,omitempty"`
	Tail    int              `json:"tail"`
}

func (c *cli) cmdHooksLog(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager hooks log [--pr <PRREF>] [--repo <owner/repo>] [--tail N] [--config-dir <path>] [--json]\n\nPrint the last N actions.log entries (live file only), optionally filtered to one tracked PR. Default tail is 20.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"pr": false, "repo": false, "tail": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: %v", err), "Run 'pr-manager hooks log --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: unexpected argument %q", positional[0]), "Run 'pr-manager hooks log --help' for usage")
	}
	tail := defaultHooksLogTail
	if raw := singleValue(values, "tail"); raw != "" {
		n, cerr := strconv.Atoi(raw)
		if cerr != nil || n <= 0 {
			return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: invalid --tail %q (want a positive integer)", raw), "Run 'pr-manager hooks log --help' for usage")
		}
		tail = n
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	prURL := ""
	if prRefRaw := singleValue(values, "pr"); prRefRaw != "" {
		svc := core.NewService(s)
		resolved, rerr := svc.Resolve(core.PRRef{Raw: prRefRaw, Repo: singleValue(values, "repo")})
		if rerr != nil {
			return c.failCore(rerr)
		}
		prURL = resolved.PR.URL
	} else if singleValue(values, "repo") != "" {
		return c.fail("usage_error", "pr-manager hooks log: --repo only makes sense with --pr <number>", "Run 'pr-manager hooks log --help' for usage")
	}

	entries, err := hooks.ReadTail(s.ActionsLogPath(), prURL, tail)
	if err != nil {
		return c.fail("hooks_log_failed", err.Error(), "")
	}
	if entries == nil {
		entries = []hooks.LogEntry{}
	}
	if c.opts.json {
		c.printJSONSuccess(hooksLogData{Entries: entries, PRURL: prURL, Tail: tail})
		return 0
	}
	if len(entries) == 0 {
		fmt.Fprintln(c.stdout, "(no actions.log entries)")
		return 0
	}
	for _, e := range entries {
		fmt.Fprintf(c.stdout, "%s %s %s exit=%d duration=%dms via=%s %s\n",
			e.Ts.UTC().Format("2006-01-02T15:04:05Z07:00"), e.Event, e.PRURL, e.ExitCode, e.DurationMs, e.Via, e.RenderedCommand)
		if e.TimedOut {
			fmt.Fprintln(c.stdout, "  timed_out: true")
		}
		if e.StdoutTail != "" {
			fmt.Fprintf(c.stdout, "  stdout: %s\n", indentTail(e.StdoutTail))
		}
		if e.StderrTail != "" {
			fmt.Fprintf(c.stdout, "  stderr: %s\n", indentTail(e.StderrTail))
		}
	}
	return 0
}
