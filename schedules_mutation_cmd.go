package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"pr-manager/internal/core"
)

// `pr-manager pr|feature add-schedule|remove-schedule|list-schedules`
// (SPEC-HOOKS-V2 §9 schedules block, ticket D5). Thin CLI adapters
// over internal/core schedule methods: flag parsing here, every
// validation bar and node-tree write in core. PR add-schedule has
// NO --mode flag (the parser rejects it as unknown); feature
// add-schedule accepts --mode feature|per_pr.

// scheduleInputFromValues builds a core.ScheduleInput from parsed
// flags: the schedule fields (--cron/--tz/--expiry/--mode) plus the
// initial/appended action payload (--command XOR --notify-body
// ± --notify-title, --timeout on command actions only). Presence
// flags travel on the input so core decides every present-vs-empty
// cell of the SPEC-ACTIONS section 6 matrix. present reports
// whether any action flag was given.
func (c *cli) scheduleInputFromValues(values map[string][]string, cmdName string) (core.ScheduleInput, bool, int) {
	command, hasCommand := values["command"]
	_, hasBody := values["notify-body"]
	_, hasTitle := values["notify-title"]
	in := core.ScheduleInput{
		Cron:           singleValue(values, "cron"),
		Timezone:       singleValue(values, "tz"),
		Expiry:         singleValue(values, "expiry"),
		CommandSet:     hasCommand,
		NotifyBodySet:  hasBody,
		NotifyTitleSet: hasTitle,
	}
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
	if _, present := values["mode"]; present {
		in.Mode = singleValue(values, "mode")
		in.ModeSet = true
	}
	return in, hasKind, 0
}

// scheduleActionsFromValues applies the --actions JSON array
// (issue #4) to a ScheduleInput built from legacy flags. Returns a
// non-zero exit code when it has already reported the failure.
// Legacy action flags combined with --actions are a usage error.
func (c *cli) scheduleActionsFromValues(values map[string][]string, cmdName string, in *core.ScheduleInput, hasKind bool) int {
	raw, present := values["actions"]
	if !present {
		return 0
	}
	_, hasTimeout := values["timeout"]
	legacyPresent := hasKind || hasTimeout
	// Presence, not non-empty value (review m5): even an empty
	// --notify-title '' counts as the legacy form being in use.
	for _, legacy := range []string{"command", "notify-body", "notify-title", "timeout"} {
		if _, present := values[legacy]; present {
			legacyPresent = true
		}
	}
	if isJSONNull(raw[0]) {
		return c.failSpecJSON(cmdName, "actions", fmt.Errorf("must be a JSON array, got null"))
	}
	if legacyPresent {
		return c.fail("usage_error",
			fmt.Sprintf("pr-manager %s: --actions cannot be combined with --command/--notify-body/--notify-title/--timeout", cmdName),
			fmt.Sprintf("Pass --actions '[...]' alone, or one legacy --command/--notify-body action; see 'pr-manager %s --help'", cmdName))
	}
	var specs []core.ScheduleActionSpec
	if err := decodeStrictJSON(raw[0], &specs); err != nil {
		return c.failSpecJSON(cmdName, "actions", err)
	}
	if len(specs) == 0 {
		return c.fail("usage_error",
			fmt.Sprintf("pr-manager %s: --actions must contain at least one action", cmdName),
			fmt.Sprintf("Run 'pr-manager %s --help' for usage", cmdName))
	}
	for _, spec := range specs {
		in.Actions = append(in.Actions, spec.Input())
	}
	return 0
}

// scheduleActionPayloadText renders one action's payload in text
// views: the raw command, or `notify: <title> — <body>` (raw).
func scheduleActionPayloadText(kind, command, notifyTitle, notifyBody string) string {
	if kind == "notify" {
		return notifyRawLine(notifyTitle, notifyBody)
	}
	return command
}

func scheduleMutationLine(result core.ScheduleMutationResult, verb string) string {
	target := result.URL
	if target == "" {
		target = result.Feature
	}
	if result.Noop {
		return fmt.Sprintf("Schedule action already present on %s (no change)", target)
	}
	extra := ""
	if result.TimeoutSeconds != nil {
		extra += fmt.Sprintf(" (timeout %ds)", *result.TimeoutSeconds)
	}
	if result.Mode != "" {
		extra += fmt.Sprintf(" (mode %s)", result.Mode)
	}
	payload := scheduleActionPayloadText(result.Kind, result.Command, result.NotifyTitle, result.NotifyBody)
	return fmt.Sprintf("%s schedule %s (%s) [%s]%s on %s", verb, result.Name, result.Cron, payload, extra, target)
}

func printSchedulesViewText(c *cli, view core.SchedulesView) {
	if view.URL != "" {
		fmt.Fprintf(c.stdout, "url: %s\n", view.URL)
	}
	if view.Feature != "" {
		fmt.Fprintf(c.stdout, "feature: %s\n", view.Feature)
	}
	if len(view.Schedules) == 0 {
		fmt.Fprintln(c.stdout, "schedules: (none)")
		return
	}
	for _, s := range view.Schedules {
		fmt.Fprintf(c.stdout, "- %s: cron %q", s.Name, s.Cron)
		if s.Timezone != "" {
			fmt.Fprintf(c.stdout, " tz %s", s.Timezone)
		}
		if s.Mode != "" {
			fmt.Fprintf(c.stdout, " (mode %s)", s.Mode)
		}
		if s.Expiry != "" {
			fmt.Fprintf(c.stdout, " (expiry %s)", s.Expiry)
		}
		fmt.Fprintln(c.stdout)
		for i, act := range s.Actions {
			extra := ""
			if act.Kind != "notify" && act.TimeoutSeconds != 0 {
				extra += fmt.Sprintf(" (timeout %ds)", act.TimeoutSeconds)
			}
			payload := scheduleActionPayloadText(act.Kind, act.Command, act.NotifyTitle, act.NotifyBody)
			fmt.Fprintf(c.stdout, "    - [%d] %s%s\n", i, payload, extra)
		}
		last := "never"
		if s.LastFiredSlot != nil {
			last = s.LastFiredSlot.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(c.stdout, "    last_fired_slot: %s\n", last)
		if s.Error != "" {
			fmt.Fprintf(c.stdout, "    error: %s\n", s.Error)
		} else if s.NextDue != nil {
			fmt.Fprintf(c.stdout, "    next_due: %s\n", s.NextDue.UTC().Format(time.RFC3339))
		}
	}
}

// --- pr add-schedule / remove-schedule / list-schedules ------------------------

func (c *cli) cmdPRAddSchedule(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr add-schedule <PRREF> <name> --cron \"<expr>\" [--tz <zone>] [--expiry <dur>] (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"] | --actions '[...]') [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nAdd a named cron schedule to this PR with one initial action: a shell command (--timeout lands on it), or a notify action (--notify-body, optional --notify-title defaulting to pr-manager; --timeout is not allowed on notify). Existing name = exit 2, no overwrite. PR schedules have no --mode. Expiry 0/unset = no expiry (field omitted). Append more actions with add-schedule-action, or pass --actions '[...]' (1+ JSON actions) instead of the single-action flags (not both).\n")
		return 0
	}
	// No "mode" value flag: unknown flag --mode is rejected by the parser.
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "cron": false, "tz": false, "expiry": false, "timeout": false, "command": false, "notify-body": false, "notify-title": false, "actions": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr add-schedule: %v", err), "Run 'pr-manager pr add-schedule --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr add-schedule: a PRREF and a schedule name are required", "Run 'pr-manager pr add-schedule --help' for usage")
	}
	in, hasKind, bad := c.scheduleInputFromValues(values, "pr add-schedule")
	if bad != 0 {
		return bad
	}
	if bad := c.scheduleActionsFromValues(values, "pr add-schedule", &in, hasKind); bad != 0 {
		return bad
	}
	if len(in.Actions) > 0 {
		hasKind = true
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager pr add-schedule: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager pr add-schedule --help' for usage")
	}
	if _, present := values["cron"]; !present {
		return c.fail("usage_error", "pr-manager pr add-schedule: --cron \"<expr>\" is required", "Run 'pr-manager pr add-schedule --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddPRSchedule(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Added"))
}

func (c *cli) cmdPRRemoveSchedule(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr remove-schedule <PRREF> <name> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRemove one named schedule from this PR (absent name = exit 2). Removing the last schedule deletes the schedules block.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr remove-schedule: %v", err), "Run 'pr-manager pr remove-schedule --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr remove-schedule: a PRREF and a schedule name are required", "Run 'pr-manager pr remove-schedule --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemovePRSchedule(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Removed"))
}

func (c *cli) cmdPRAddScheduleAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr add-schedule-action <PRREF> <name> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nAppend one action to an existing PR schedule (unknown schedule = exit 2). The action is a shell command (--timeout lands on it), or a notify action (--notify-body, optional --notify-title defaulting to pr-manager; --timeout is not allowed on notify). An identical action already present is a noop (exit 0). An old-shape or malformed schedule exits 2 without writing (remove and re-add the schedule).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "command": false, "notify-body": false, "notify-title": false, "timeout": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr add-schedule-action: %v", err), "Run 'pr-manager pr add-schedule-action --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr add-schedule-action: a PRREF and a schedule name are required", "Run 'pr-manager pr add-schedule-action --help' for usage")
	}
	in, hasKind, bad := c.scheduleInputFromValues(values, "pr add-schedule-action")
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager pr add-schedule-action: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager pr add-schedule-action --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddPRScheduleAction(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Added"))
}

func (c *cli) cmdPRRemoveScheduleAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr remove-schedule-action <PRREF> <name> [--index N] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRemove one action from a PR schedule. --index is 0-based, optional when the schedule has exactly one action, required when it has more. Removing the last remaining action is rejected (remove the schedule instead).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "index": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr remove-schedule-action: %v", err), "Run 'pr-manager pr remove-schedule-action --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr remove-schedule-action: a PRREF and a schedule name are required", "Run 'pr-manager pr remove-schedule-action --help' for usage")
	}
	index, bad := hookIndexBad(values, "pr remove-schedule-action", c)
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemovePRScheduleAction(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1], index)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Removed"))
}

func (c *cli) cmdPRListSchedules(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr list-schedules <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nList this PR's schedules with next-due (Next after max(now, last fired slot)) and last fired slot. A hand-edited bad cron/timezone reports a per-entry error, non-fatal.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list-schedules: %v", err), "Run 'pr-manager pr list-schedules --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr list-schedules: exactly one PRREF is required", "Run 'pr-manager pr list-schedules --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRSchedules(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	printSchedulesViewText(c, view)
	return 0
}

// --- feature add-schedule / remove-schedule / list-schedules ---------------------

func (c *cli) cmdFeatureAddSchedule(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature add-schedule <name> <sname> --cron \"<expr>\" [--mode feature|per_pr] [--tz <zone>] [--expiry <dur>] (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"] | --actions '[...]') [--config-dir <path>] [--json]\n\nAdd a named cron schedule to this feature with one initial action: a shell command (--timeout lands on it), or a notify action (--notify-body, optional --notify-title defaulting to pr-manager; --timeout is not allowed on notify). Existing name = exit 2. --mode defaults to feature (stored without a mode field); mode: per_pr fans out per PR and is stored. Append more actions with add-schedule-action, or pass --actions '[...]' (1+ JSON actions) instead of the single-action flags (not both).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"cron": false, "tz": false, "expiry": false, "timeout": false, "command": false, "notify-body": false, "notify-title": false, "mode": false, "actions": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature add-schedule: %v", err), "Run 'pr-manager feature add-schedule --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature add-schedule: a feature name and a schedule name are required", "Run 'pr-manager feature add-schedule --help' for usage")
	}
	in, hasKind, bad := c.scheduleInputFromValues(values, "feature add-schedule")
	if bad != 0 {
		return bad
	}
	if bad := c.scheduleActionsFromValues(values, "feature add-schedule", &in, hasKind); bad != 0 {
		return bad
	}
	if len(in.Actions) > 0 {
		hasKind = true
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager feature add-schedule: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager feature add-schedule --help' for usage")
	}
	if _, present := values["cron"]; !present {
		return c.fail("usage_error", "pr-manager feature add-schedule: --cron \"<expr>\" is required", "Run 'pr-manager feature add-schedule --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddFeatureSchedule(positional[0], positional[1], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Added"))
}

func (c *cli) cmdFeatureRemoveSchedule(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature remove-schedule <name> <sname> [--config-dir <path>] [--json]\n\nRemove one named schedule from this feature (absent name = exit 2). Removing the last schedule deletes the schedules block.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature remove-schedule: %v", err), "Run 'pr-manager feature remove-schedule --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature remove-schedule: a feature name and a schedule name are required", "Run 'pr-manager feature remove-schedule --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveFeatureSchedule(positional[0], positional[1])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Removed"))
}

func (c *cli) cmdFeatureAddScheduleAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature add-schedule-action <name> <sname> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--config-dir <path>] [--json]\n\nAppend one action to an existing feature schedule (unknown schedule = exit 2). The action is a shell command (--timeout lands on it), or a notify action (--notify-body, optional --notify-title defaulting to pr-manager; --timeout is not allowed on notify). An identical action already present is a noop (exit 0). An old-shape or malformed schedule exits 2 without writing (remove and re-add the schedule).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"command": false, "notify-body": false, "notify-title": false, "timeout": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature add-schedule-action: %v", err), "Run 'pr-manager feature add-schedule-action --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature add-schedule-action: a feature name and a schedule name are required", "Run 'pr-manager feature add-schedule-action --help' for usage")
	}
	in, hasKind, bad := c.scheduleInputFromValues(values, "feature add-schedule-action")
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager feature add-schedule-action: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager feature add-schedule-action --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddFeatureScheduleAction(positional[0], positional[1], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Added"))
}

func (c *cli) cmdFeatureRemoveScheduleAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature remove-schedule-action <name> <sname> [--index N] [--config-dir <path>] [--json]\n\nRemove one action from a feature schedule. --index is 0-based, optional when the schedule has exactly one action, required when it has more. Removing the last remaining action is rejected (remove the schedule instead).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"index": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature remove-schedule-action: %v", err), "Run 'pr-manager feature remove-schedule-action --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature remove-schedule-action: a feature name and a schedule name are required", "Run 'pr-manager feature remove-schedule-action --help' for usage")
	}
	index, bad := hookIndexBad(values, "feature remove-schedule-action", c)
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveFeatureScheduleAction(positional[0], positional[1], index)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, scheduleMutationLine(result, "Removed"))
}

func (c *cli) cmdFeatureListSchedules(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature list-schedules <name> [--config-dir <path>] [--json]\n\nList this feature's schedules (effective mode shown; feature is the default) with next-due and last fired slot.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature list-schedules: %v", err), "Run 'pr-manager feature list-schedules --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature list-schedules: exactly one feature name is required", "Run 'pr-manager feature list-schedules --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListFeatureSchedules(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	printSchedulesViewText(c, view)
	return 0
}
