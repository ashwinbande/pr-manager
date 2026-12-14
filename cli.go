package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pr-manager/internal/core"
	"pr-manager/internal/daemon"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// CLI plumbing shared by all commands (SPEC section 10.2 global flags and
// section 10.5 output/exit-code contract).

type globalOptions struct {
	configDir     string
	json          bool
	yes           bool
	overrideStack bool
}

type cli struct {
	stdout io.Writer
	stderr io.Writer
	opts   globalOptions

	// stdin/interactive support SPEC section 10.6 confirm prompts:
	// interactive is true only when both stdin and stdout are TTYs
	// and --json is not set (--json never prompts, even in a PTY;
	// in tests stdout is a buffer, so interactive is always false
	// and confirm-gated ops require --yes).
	stdin       io.Reader
	interactive bool

	// now supplies the current time for read rendering (ages,
	// freshness-relative text). Nil means time.Now. Tests inject a
	// pinned clock via runWithClock so golden output is deterministic.
	now func() time.Time

	// Daemon launchd seams (Task 10; nil/zero = production defaults):
	// daemonRunner runs launchctl, daemonUID is the gui domain owner
	// (0 = os.Getuid), daemonBinary overrides os.Executable for the
	// plist ProgramArguments. Unit tests set these to avoid real
	// launchd; `daemon run` itself needs no seam (channels + signals).
	daemonRunner daemon.CommandRunner
	daemonUID    int
	daemonBinary string
	// daemonSignal delivers SIGUSR1 for `daemon poll` (nil = syscall.Kill).
	daemonSignal func(pid int, sig syscall.Signal) error
}

func (c *cli) nowTime() time.Time {
	if c != nil && c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

// isInteractiveMode reports whether confirm prompts may be shown:
// never in --json mode, and only when both stdout and stdin are
// TTYs (SPEC section 10.6).
func isInteractiveMode(jsonMode bool, stdout, stdin any) bool {
	return !jsonMode && isTerminalFile(stdout) && isTerminalFile(stdin)
}

// isTerminalFile reports whether w/r is an *os.File attached to a
// character device (a TTY in practice).
func isTerminalFile(v any) bool {
	f, ok := v.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// splitGlobalFlags extracts the global flags (--config-dir, --json, --yes,
// --override-stack) wherever they appear and returns the remaining args
// for subcommand dispatch. Command-specific flags are left in place for
// the command handlers to parse.
func splitGlobalFlags(args []string) (globalOptions, []string, error) {
	var opts globalOptions
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--config-dir":
			if i+1 >= len(args) {
				return opts, nil, fmt.Errorf("--config-dir requires a path value")
			}
			opts.configDir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--config-dir="):
			opts.configDir = strings.TrimPrefix(arg, "--config-dir=")
			if opts.configDir == "" {
				return opts, nil, fmt.Errorf("--config-dir requires a path value")
			}
		case arg == "--json":
			opts.json = true
		case arg == "--yes":
			opts.yes = true
		case arg == "--override-stack":
			opts.overrideStack = true
		default:
			rest = append(rest, arg)
		}
	}
	return opts, rest, nil
}

// parseBoolFlags parses command-specific boolean flags (--force, --strict,
// ...), including --flag=true/false forms. It returns any positional args.
func parseBoolFlags(args []string, boolFlags map[string]*bool) ([]string, error) {
	var positional []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			name, value, hasValue := arg[2:], "", false
			if eq := strings.Index(arg, "="); eq >= 0 {
				name, value, hasValue = arg[2:eq], arg[eq+1:], true
			}
			target, known := boolFlags[name]
			if !known {
				return nil, fmt.Errorf("unknown flag --%s", name)
			}
			if hasValue {
				v, err := strconv.ParseBool(value)
				if err != nil {
					return nil, fmt.Errorf("flag --%s: invalid boolean value %q", name, value)
				}
				*target = v
			} else {
				*target = true
			}
			continue
		}
		positional = append(positional, arg)
	}
	return positional, nil
}

func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// newStore resolves the config dir (explicit --config-dir >
// $PR_MANAGER_CONFIG_DIR > ~/.config/pr-manager). ok=false means the error has
// already been reported and the caller should return exit code 2.
func (c *cli) newStore() (s *store.Store, ok bool) {
	s, err := store.New(c.opts.configDir)
	if err != nil {
		c.fail("usage_error", err.Error(), "Set --config-dir to a writable directory or fix $HOME")
		return nil, false
	}
	return s, true
}

// JSON envelopes (SPEC section 10.5).

type successEnvelope struct {
	SchemaVersion int  `json:"schema_version"`
	OK            bool `json:"ok"`
	Data          any  `json:"data"`
}

type errorEnvelope struct {
	SchemaVersion int       `json:"schema_version"`
	OK            bool      `json:"ok"`
	Error         errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (c *cli) printJSONSuccess(data any) {
	env := successEnvelope{SchemaVersion: 1, OK: true, Data: data}
	writeJSON(c.stdout, env)
}

// fail reports an error (JSON envelope to stderr in --json mode, text
// otherwise) and returns the exit code to use.
func (c *cli) fail(code, message, hint string) int {
	return c.failExit(code, message, hint, 2)
}

func (c *cli) failExit(code, message, hint string, exit int) int {
	if c.opts.json {
		writeJSON(c.stderr, errorEnvelope{
			SchemaVersion: 1,
			OK:            false,
			Error:         errorBody{Code: code, Message: message, Hint: hint},
		})
		return exit
	}
	fmt.Fprintf(c.stderr, "error: %s\n", message)
	if hint != "" {
		fmt.Fprintf(c.stderr, "hint: %s\n", hint)
	}
	return exit
}

func writeJSON(w io.Writer, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return // our envelope types always marshal
	}
	_, _ = w.Write(append(data, '\n'))
}

// formatFileIssue renders an issue with its file (and line, when known):
// "<file>:<line>: <path>: <message>".
func formatFileIssue(filePath, path, message string, line int) string {
	if line > 0 {
		return fmt.Sprintf("%s:%d: %s: %s", filePath, line, path, message)
	}
	if path != "" {
		return fmt.Sprintf("%s: %s: %s", filePath, path, message)
	}
	return fmt.Sprintf("%s: %s", filePath, message)
}

// Shared CLI plumbing for the Task 6 tracking commands (feature / pr).
// Flag parsing, confirm prompts, core-error mapping, and success
// rendering live here; the commands themselves are thin adapters over
// internal/core (see internal/core package docs for the placement
// rationale). Output follows the Task 2 envelope conventions
// (SPEC section 10.5): --json success/error envelopes, text lines in
// text mode, warnings in data.warnings / as `warning:` lines.

func (c *cli) coreService() (*core.Service, bool) {
	s, ok := c.newStore()
	if !ok {
		return nil, false
	}
	svc := core.NewService(s)
	if c.daemonSignal != nil {
		svc.Signal = c.daemonSignal
	}
	// Wire the real gh client so add-time stack determination can
	// live-fetch base/head branches (best-effort; core tests inject
	// fakes or leave GitHub nil). CLI write tests put the fakegh
	// stub on PATH, so no test touches real GitHub through this.
	svc.GitHub = github.NewClient()
	if c.now != nil {
		svc.Now = c.now
	}
	return svc, true
}

// fallbackHintForCode supplies a hint for code-mapped store/core
// errors that arrive without one (SPEC section 10.5: errors carry a
// hint). Only the file-invalid codes get a fallback; other codes
// keep their existing (possibly empty) hint.
func fallbackHintForCode(code string) string {
	switch code {
	case "tracking_invalid":
		return "Fix the YAML in tracking.yaml; nothing was written"
	case "config_invalid":
		return "Fix the YAML in config.yaml (run 'pr-manager config validate'); nothing was written"
	default:
		return ""
	}
}

// failCore maps a core/store error to the envelope + exit code.
func (c *cli) failCore(err error) int {
	var ce *core.Error
	if errors.As(err, &ce) {
		hint := ce.Hint
		if hint == "" {
			hint = fallbackHintForCode(ce.Code)
		}
		return c.failExit(ce.Code, ce.Message, hint, ce.ExitCode)
	}
	// Store errors (parse, lock, IO): exit 2 validation-style, with a
	// file-flavoured code when the message names the file.
	code := "usage_error"
	if strings.Contains(err.Error(), "config.yaml") {
		code = "config_invalid"
	} else if strings.Contains(err.Error(), "tracking.yaml") {
		code = "tracking_invalid"
	}
	return c.fail(code, err.Error(), fallbackHintForCode(code))
}

// printSuccess renders a successful mutation: JSON envelope in --json
// mode (warnings travel inside data), human lines plus warning lines
// in text mode.
func (c *cli) printSuccess(data any, warnings []string, lines ...string) int {
	if c.opts.json {
		c.printJSONSuccess(data)
		return 0
	}
	for _, line := range lines {
		fmt.Fprintln(c.stdout, line)
	}
	for _, w := range warnings {
		fmt.Fprintf(c.stdout, "warning: %s\n", w)
	}
	return 0
}

// promptConfirm asks a yes/no question on an interactive terminal.
// --yes skips the prompt; non-interactive runs never prompt (SPEC
// section 10.6) and return false, which core turns into
// confirmation_required (exit 4) for confirm-gated ops.
func (c *cli) promptConfirm(prompt string) bool {
	if c.opts.yes {
		return true
	}
	if !c.interactive || c.stdin == nil {
		return false
	}
	fmt.Fprintf(c.stdout, "%s [y/N] ", prompt)
	line, _ := bufio.NewReader(c.stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// parseCmdFlags parses command flags beyond the globals already
// stripped by splitGlobalFlags. valueFlags maps a flag name to whether
// it is multi-value: a multi flag (--add) consumes its value plus any
// following non-flag arguments as further values, and may repeat;
// a single-value flag takes exactly one value and may appear once.
// boolFlags follows parseBoolFlags conventions (--flag, --flag=true).
// Returns positionals, values by flag name, and an error.
func parseCmdFlags(args []string, valueFlags map[string]bool, boolFlags map[string]*bool) ([]string, map[string][]string, error) {
	values := map[string][]string{}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		name := arg[2:]
		inlineValue := ""
		hasInline := false
		if eq := strings.Index(name, "="); eq >= 0 {
			inlineValue, name, hasInline = name[eq+1:], name[:eq], true
		}
		if target, ok := boolFlags[name]; ok {
			if hasInline {
				v, err := strconv.ParseBool(inlineValue)
				if err != nil {
					return nil, nil, fmt.Errorf("flag --%s: invalid boolean value %q", name, inlineValue)
				}
				*target = v
			} else {
				*target = true
			}
			continue
		}
		multi, ok := valueFlags[name]
		if !ok {
			return nil, nil, fmt.Errorf("unknown flag --%s", name)
		}
		if !multi && len(values[name]) > 0 {
			return nil, nil, fmt.Errorf("flag --%s given more than once", name)
		}
		if hasInline {
			values[name] = append(values[name], inlineValue)
			continue
		}
		if i+1 >= len(args) {
			return nil, nil, fmt.Errorf("flag --%s requires a value", name)
		}
		i++
		values[name] = append(values[name], args[i])
		if multi {
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				i++
				values[name] = append(values[name], args[i])
			}
		}
	}
	return positional, values, nil
}

func singleValue(values map[string][]string, name string) string {
	if vs := values[name]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// formatPRLine renders one PR view as a text line (minimal Task 6
// rendering; the full tree/read polish is Task 7).
func formatPRLine(pr core.PR) string {
	id := pr.URL
	if pr.Repo != "" && pr.Number > 0 {
		id = fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	}
	line := fmt.Sprintf("%s stack %d %s", id, pr.Stack, pr.URL)
	if pr.SelfReviewedAt != nil {
		line += fmt.Sprintf(" self-reviewed=%s", pr.SelfReviewedAt.UTC().Format("2006-01-02T15:04:05Z"))
	}
	if pr.TeamAskedAt != nil {
		line += fmt.Sprintf(" team-asked=%s", pr.TeamAskedAt.UTC().Format("2006-01-02T15:04:05Z"))
	}
	if pr.SnoozedUntil != nil {
		line += fmt.Sprintf(" snoozed-until=%s", pr.SnoozedUntil.UTC().Format("2006-01-02T15:04:05Z"))
	}
	return line
}

func formatFeatureLine(f core.Feature, includePRs bool) []string {
	state := ""
	if f.Archived {
		state = " (archived)"
	}
	lines := []string{fmt.Sprintf("%s%s (%d PRs)", f.Name, state, f.PRCount)}
	if f.OnMerged == "remove" {
		lines = append(lines, "  on_merged: remove (merged PRs leave tracking after pr_merged hooks)")
	}
	if f.Vars != nil && len(f.Vars.EffectiveFeature) > 0 {
		lines = append(lines, "vars (effective G+F):")
		for _, k := range sortedAnyKeys(f.Vars.EffectiveFeature) {
			line := fmt.Sprintf("  %s=%s", k, formatVarValue(f.Vars.EffectiveFeature[k]))
			if src := f.Vars.Sources[k]; src != "" {
				line += fmt.Sprintf(" [%s]", src)
			}
			lines = append(lines, line)
		}
	}
	lines = append(lines, formatHooksViewLines(f.Hooks)...)
	if includePRs {
		if len(f.PRs) == 0 {
			lines = append(lines, "  (no PRs)")
		}
		for _, pr := range f.PRs {
			lines = append(lines, "  "+formatPRLine(pr))
		}
	}
	return lines
}
