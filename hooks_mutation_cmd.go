package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"pr-manager/internal/core"
)

// `pr-manager pr|feature add-hook|remove-hook|list-hooks`
// (SPEC-HOOKS-V2 §9 hooks block, ticket A9). Thin CLI adapters over
// internal/core entry-hooks methods: flag parsing here, the binding
// matrix, identity, and every node-tree write in core.

// hookInputFromValues builds a core.HookInput from parsed --command /
// --notify-body / --notify-title / --timeout / --mode flags. A
// present-but-unparseable or non-positive --timeout is a usage
// error here; the action payload itself is validated in core
// (ScanCommand / plain grammar, kind matrix) so all add-hook bars
// keep their core error codes. present reports whether any action
// flag was given (--command presence, --notify-body presence, or a
// non-empty --notify-title); the empty-vs-present cells of the
// matrix are decided in core from the Set flags.
func (c *cli) hookInputFromValues(values map[string][]string, cmdName string, allowMode bool) (core.HookInput, bool, int) {
	command, hasCommand := values["command"]
	_, hasBody := values["notify-body"]
	_, hasTitle := values["notify-title"]
	in := core.HookInput{CommandSet: hasCommand, NotifyBodySet: hasBody, NotifyTitleSet: hasTitle}
	if hasCommand && len(command) > 0 {
		in.Command = command[0]
	}
	in.NotifyBody = singleValue(values, "notify-body")
	in.NotifyTitle = singleValue(values, "notify-title")
	hasKind := hasCommand || hasBody || strings.TrimSpace(in.NotifyTitle) != ""
	if raw := singleValue(values, "timeout"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return in, hasKind, c.fail("usage_error", fmt.Sprintf("pr-manager %s: invalid --timeout %q (want positive seconds)", cmdName, raw), "Run 'pr-manager "+cmdName+" --help' for usage")
		}
		in.Timeout = &n
	} else if _, present := values["timeout"]; present {
		// --timeout= (empty inline) reaches here with raw "".
		return in, hasKind, c.fail("usage_error", fmt.Sprintf("pr-manager %s: invalid --timeout \"\" (want positive seconds)", cmdName), "Run 'pr-manager "+cmdName+" --help' for usage")
	}
	if allowMode {
		if _, present := values["mode"]; present {
			in.Mode = singleValue(values, "mode")
			in.ModeSet = true
		}
	}
	return in, hasKind, 0
}

// decodeStrictJSON decodes one JSON value with unknown-field
// rejection and a trailing-data check (one-command --hook /
// --schedule / --actions flags, issue #4; agent-first input).
func decodeStrictJSON[T any](raw string, out *T) error {
	if err := checkNoDuplicateJSONKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("trailing data after JSON value")
		}
		return err
	}
	return nil
}

// checkNoDuplicateJSONKeys rejects repeated object keys at any
// depth (Go's decoder otherwise silently keeps the last value).
func checkNoDuplicateJSONKeys(raw string) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	return scanJSONValue(dec)
}

func scanJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			keyTok, kerr := dec.Token()
			if kerr != nil {
				return kerr
			}
			key, _ := keyTok.(string)
			if seen[key] {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = true
			if err := scanJSONValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume }
		return err
	case '[':
		for dec.More() {
			if err := scanJSONValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume ]
		return err
	}
	return nil
}

// failSpecJSON reports a --hook/--schedule/--actions decode
// failure as a usage error naming the flag.
func (c *cli) failSpecJSON(cmdName, flag string, err error) int {
	return c.fail("usage_error",
		fmt.Sprintf("pr-manager %s: invalid --%s JSON: %v", cmdName, flag, err),
		fmt.Sprintf("Pass one JSON array; field names mirror the tracking.yaml shape — see 'pr-manager %s --help'", cmdName))
}

func isJSONNull(raw string) bool {
	return strings.TrimSpace(raw) == "null"
}

func (c *cli) hookSpecsFromValues(values map[string][]string, cmdName string) ([]core.HookSpec, int) {
	raw, present := values["hook"]
	if !present {
		return nil, 0
	}
	if isJSONNull(raw[0]) {
		return nil, c.failSpecJSON(cmdName, "hook", fmt.Errorf("must be a JSON array, got null"))
	}
	var specs []core.HookSpec
	if err := decodeStrictJSON(raw[0], &specs); err != nil {
		return nil, c.failSpecJSON(cmdName, "hook", err)
	}
	return specs, 0
}

func (c *cli) scheduleSpecsFromValues(values map[string][]string, cmdName string) ([]core.ScheduleSpec, int) {
	raw, present := values["schedule"]
	if !present {
		return nil, 0
	}
	if isJSONNull(raw[0]) {
		return nil, c.failSpecJSON(cmdName, "schedule", fmt.Errorf("must be a JSON array, got null"))
	}
	var specs []core.ScheduleSpec
	if err := decodeStrictJSON(raw[0], &specs); err != nil {
		return nil, c.failSpecJSON(cmdName, "schedule", err)
	}
	return specs, 0
}

// appliedSummaryLines renders hooks_applied/schedules_applied
// result entries as text lines grouped by target entry.
func appliedSummaryLines(featureName string, hooks []core.HookApplied, schedules []core.ScheduleApplied) []string {
	var lines []string
	hookGroups := map[string][]string{}
	var hookOrder []string
	label := func(scope, url string) string {
		if scope == "feature" {
			return fmt.Sprintf("feature %q", featureName)
		}
		return url
	}
	for _, h := range hooks {
		k := label(h.Scope, h.URL)
		if _, ok := hookGroups[k]; !ok {
			hookOrder = append(hookOrder, k)
		}
		hookGroups[k] = append(hookGroups[k], h.Event)
	}
	for _, k := range hookOrder {
		lines = append(lines, fmt.Sprintf("hooks applied to %s: %s", k, strings.Join(hookGroups[k], ", ")))
	}
	schedGroups := map[string][]string{}
	var schedOrder []string
	for _, s := range schedules {
		k := label(s.Scope, s.URL)
		if _, ok := schedGroups[k]; !ok {
			schedOrder = append(schedOrder, k)
		}
		schedGroups[k] = append(schedGroups[k], s.Name)
	}
	for _, k := range schedOrder {
		lines = append(lines, fmt.Sprintf("schedules applied to %s: %s", k, strings.Join(schedGroups[k], ", ")))
	}
	return lines
}

func hookMutationLine(result core.HookMutationResult, verb string) string {
	target := result.URL
	if target == "" {
		target = result.Feature
	}
	extra := ""
	if result.TimeoutSeconds != nil {
		extra += fmt.Sprintf(" (timeout %ds)", *result.TimeoutSeconds)
	}
	if result.Mode != "" {
		extra += fmt.Sprintf(" (mode %s)", result.Mode)
	}
	if result.Noop {
		return fmt.Sprintf("Hook %s on %s already present (no change)", verb, target)
	}
	payload := result.Command
	if result.Kind == "notify" {
		payload = notifyRawLine(result.NotifyTitle, result.NotifyBody)
	}
	return fmt.Sprintf("%s hook %s [%s]%s on %s", verb, payload, result.Event, extra, target)
}

// hookListEntryText renders one list entry's payload: the raw
// command for command hooks, `notify: <title> — <body>` (raw
// title, or pr-manager when absent) for notify hooks
// (SPEC-ACTIONS section 6 show-view form).
func hookListEntryText(entry core.HookListEntry) string {
	if entry.Kind == "notify" {
		return notifyRawLine(entry.NotifyTitle, entry.NotifyBody)
	}
	return entry.Command
}

// formatHooksViewLines renders a show-view hooks block minimally
// (one line per action): `hooks (<scope>): <event>: <command>` or
// `...: notify: <title> — <body>` for notify entries. Nil/empty
// views render nothing (hook-free shows stay unchanged).
func formatHooksViewLines(view *core.HooksView) []string {
	if view == nil {
		return nil
	}
	lines := []string{}
	for _, scope := range view.Scopes {
		for _, ev := range scope.Events {
			for _, cmd := range ev.Commands {
				lines = append(lines, fmt.Sprintf("hooks (%s): %s: %s", scope.Scope, ev.Event, hookListEntryText(cmd)))
			}
		}
	}
	return lines
}

func printHooksViewText(c *cli, view core.HooksView) {
	if view.URL != "" {
		fmt.Fprintf(c.stdout, "url: %s\n", view.URL)
	}
	if view.Feature != "" {
		fmt.Fprintf(c.stdout, "feature: %s\n", view.Feature)
	}
	for _, scope := range view.Scopes {
		fmt.Fprintf(c.stdout, "%s:\n", scope.Scope)
		if len(scope.Events) == 0 {
			fmt.Fprintln(c.stdout, "  (no hooks)")
			continue
		}
		for _, ev := range scope.Events {
			fmt.Fprintf(c.stdout, "  %s:\n", ev.Event)
			for i, cmd := range ev.Commands {
				extra := ""
				if cmd.TimeoutSeconds != nil {
					extra += fmt.Sprintf(" (timeout %ds)", *cmd.TimeoutSeconds)
				}
				if cmd.Mode != "" {
					extra += fmt.Sprintf(" (mode %s)", cmd.Mode)
				}
				fmt.Fprintf(c.stdout, "    - [%d] %s%s\n", i, hookListEntryText(cmd), extra)
			}
		}
	}
}

// --- pr add-hook / remove-hook / list-hooks ------------------------------------

func (c *cli) cmdPRAddHook(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr add-hook <PRREF> <event> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nAppend a hook action for a PR event to this PR: a shell command, or a notify action (--notify-body, optional --notify-title defaulting to pr-manager; --timeout is not allowed on notify). Identity is (kind, payload, timeout, mode) with effective-title normalization (absent title = pr-manager); an identical hook is a noop (exit 0). Feature events and schedule_due cannot bind at PR scope. Unset vars are not checked here (runtime skips unset vars).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "command": false, "notify-body": false, "notify-title": false, "timeout": false, "mode": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr add-hook: %v", err), "Run 'pr-manager pr add-hook --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr add-hook: a PRREF and an event are required", "Run 'pr-manager pr add-hook --help' for usage")
	}
	// --mode is parsed (not unknown-flag) so the core bar rejects
	// it with invalid_hook_mode: mode exists only on feature hooks.
	in, hasKind, bad := c.hookInputFromValues(values, "pr add-hook", true)
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager pr add-hook: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager pr add-hook --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddPRHook(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, hookMutationLine(result, "Added"))
}

func (c *cli) cmdPRRemoveHook(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr remove-hook <PRREF> <event> [--index N] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRemove one hook command for an event from this PR. --index is 0-based and required when the event has more than one hook. Removing the last hook of an event deletes the event; removing the last event deletes the hooks block.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "index": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr remove-hook: %v", err), "Run 'pr-manager pr remove-hook --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr remove-hook: a PRREF and an event are required", "Run 'pr-manager pr remove-hook --help' for usage")
	}
	index, bad := hookIndexBad(values, "pr remove-hook", c)
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemovePRHook(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1], index)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, hookMutationLine(result, "Removed"))
}

func hookIndexBad(values map[string][]string, cmdName string, c *cli) (*int, int) {
	raw, present := values["index"]
	if !present {
		return nil, 0
	}
	n, err := strconv.Atoi(raw[0])
	if err != nil {
		return nil, c.fail("usage_error", fmt.Sprintf("pr-manager %s: invalid --index %q (want a 0-based integer)", cmdName, raw[0]), "Run 'pr-manager "+cmdName+" --help' for usage")
	}
	return &n, 0
}

func (c *cli) cmdPRListHooks(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr list-hooks <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nList effective hooks for one PR, grouped by scope in global, feature, pr order.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list-hooks: %v", err), "Run 'pr-manager pr list-hooks --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr list-hooks: exactly one PRREF is required", "Run 'pr-manager pr list-hooks --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRHooks(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	printHooksViewText(c, view)
	return 0
}

// --- feature add-hook / remove-hook / list-hooks --------------------------------

func (c *cli) cmdFeatureAddHook(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature add-hook <name> <event> (--command \"<shell>\" | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--mode per_pr|feature] [--timeout <s>] [--config-dir <path>] [--json]\n\nAppend a hook action for an event to this feature: a shell command, or a notify action (--notify-body, optional --notify-title defaulting to pr-manager; --timeout is not allowed on notify). --mode defaults to per_pr (stored without a mode field); mode: feature runs once per feature (stored). Feature-event hooks always run once per feature: --mode per_pr is rejected there. schedule_due cannot bind anywhere. Identity is (kind, payload, timeout, mode) with effective-title normalization (absent title = pr-manager); an identical hook is a noop (exit 0).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"command": false, "notify-body": false, "notify-title": false, "timeout": false, "mode": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature add-hook: %v", err), "Run 'pr-manager feature add-hook --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature add-hook: a feature name and an event are required", "Run 'pr-manager feature add-hook --help' for usage")
	}
	in, hasKind, bad := c.hookInputFromValues(values, "feature add-hook", true)
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager feature add-hook: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager feature add-hook --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddFeatureHook(positional[0], positional[1], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, hookMutationLine(result, "Added"))
}

func (c *cli) cmdFeatureRemoveHook(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature remove-hook <name> <event> [--index N] [--config-dir <path>] [--json]\n\nRemove one hook command for an event from this feature. --index is 0-based and required when the event has more than one hook.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"index": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature remove-hook: %v", err), "Run 'pr-manager feature remove-hook --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature remove-hook: a feature name and an event are required", "Run 'pr-manager feature remove-hook --help' for usage")
	}
	index, bad := hookIndexBad(values, "feature remove-hook", c)
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveFeatureHook(positional[0], positional[1], index)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, hookMutationLine(result, "Removed"))
}

func (c *cli) cmdFeatureListHooks(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature list-hooks <name> [--config-dir <path>] [--json]\n\nList effective hooks for one feature, grouped by scope in global, feature order.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature list-hooks: %v", err), "Run 'pr-manager feature list-hooks --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature list-hooks: exactly one feature name is required", "Run 'pr-manager feature list-hooks --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListFeatureHooks(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	printHooksViewText(c, view)
	return 0
}
