package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"pr-manager/internal/core"
)

// `pr-manager config defaults ...` (issue #11 Q7): nested writers
// for the PR-shaped `defaults:` template block in config.yaml
// (distinct from flat `config set-var`, which writes live global
// vars). Mirrors the pr/feature hook/schedule/var families; bulk
// forms take one strict JSON array (--hooks / --schedules /
// --vars), atomic all-or-none per call. Stamps are hand-edit
// only in v1 (no set-stamp writer).

const configDefaultsUsage = `Usage: pr-manager config defaults <add-hook|add-hooks|remove-hook|list-hooks|add-schedule|add-schedules|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|set-var|set-vars|unset-var|list-vars> [options]

Commands (all write the defaults: template block, PR shape only):
  add-hook <event> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
  add-hooks --hooks '[{...}]'           Bulk add (strict JSON array, atomic, strict duplicates)
  remove-hook <event> [--index N]
  list-hooks                            List template hooks
  add-schedule <name> --cron "<expr>" [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"] | --actions '[...]')
  add-schedules --schedules '[{...}]'   Bulk add (strict JSON array, atomic, duplicate name = exit 2)
  add-schedule-action <name> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
  remove-schedule-action <name> [--index N]
  remove-schedule <name>
  list-schedules                        List template schedules
  set-var <key> <value> [--as-list]     Upsert one template var (same value = noop)
  set-vars --vars '[{...}]'             Bulk upsert (strict JSON array of {key, value[, as_list]}, atomic)
  unset-var <key>                       Remove one template var (missing = noop)
  list-vars                             List template vars

The template never fires by itself: the CLI copies it onto each
PR at pr add / feature create --add time (pr scope,
--skip-global-defaults opts out), and pr/feature apply-defaults
backfills it fill-missing. Stamps (defaults.stamps:) are
hand-edit only in v1.

Global flags: --config-dir <path>, --json
`

func (c *cli) cmdConfigDefaults(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager config defaults: missing subcommand (add-hook, add-hooks, remove-hook, list-hooks, add-schedule, add-schedules, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, set-var, set-vars, unset-var, list-vars)", "Run 'pr-manager config defaults --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, configDefaultsUsage)
		return 0
	case "add-hook":
		return c.cmdConfigDefaultsAddHook(args[1:])
	case "add-hooks":
		return c.cmdConfigDefaultsAddHooks(args[1:])
	case "remove-hook":
		return c.cmdConfigDefaultsRemoveHook(args[1:])
	case "list-hooks":
		return c.cmdConfigDefaultsListHooks(args[1:])
	case "add-schedule":
		return c.cmdConfigDefaultsAddSchedule(args[1:])
	case "add-schedules":
		return c.cmdConfigDefaultsAddSchedules(args[1:])
	case "add-schedule-action":
		return c.cmdConfigDefaultsAddScheduleAction(args[1:])
	case "remove-schedule-action":
		return c.cmdConfigDefaultsRemoveScheduleAction(args[1:])
	case "remove-schedule":
		return c.cmdConfigDefaultsRemoveSchedule(args[1:])
	case "list-schedules":
		return c.cmdConfigDefaultsListSchedules(args[1:])
	case "set-var":
		return c.cmdConfigDefaultsSetVar(args[1:])
	case "set-vars":
		return c.cmdConfigDefaultsSetVars(args[1:])
	case "unset-var":
		return c.cmdConfigDefaultsUnsetVar(args[1:])
	case "list-vars":
		return c.cmdConfigDefaultsListVars(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults: unknown subcommand %q", args[0]), "Run 'pr-manager config defaults --help' for usage")
	}
}

// --- text lines -------------------------------------------------------

func defaultsHookLine(result core.HookMutationResult, verb string) string {
	payload := result.Command
	if result.Kind == "notify" {
		payload = notifyRawLine(result.NotifyTitle, result.NotifyBody)
	}
	extra := ""
	if result.TimeoutSeconds != nil {
		extra = fmt.Sprintf(" (timeout %ds)", *result.TimeoutSeconds)
	}
	if result.Noop {
		return fmt.Sprintf("Defaults hook %s [%s]%s already present (no change)", payload, result.Event, extra)
	}
	return fmt.Sprintf("%s defaults hook %s [%s]%s", verb, payload, result.Event, extra)
}

func defaultsScheduleLine(result core.ScheduleMutationResult, verb string) string {
	if result.Noop {
		return fmt.Sprintf("Defaults schedule action already present on %s (no change)", result.Name)
	}
	payload := scheduleActionPayloadText(result.Kind, result.Command, result.NotifyTitle, result.NotifyBody)
	return fmt.Sprintf("%s defaults schedule %s (%s): %s", verb, result.Name, result.Cron, payload)
}

func defaultsVarLine(result core.VarMutationResult, verb string) string {
	if verb == "Unset" {
		if result.Noop {
			return fmt.Sprintf("Defaults var %s not set (no change)", result.Key)
		}
		return fmt.Sprintf("Unset defaults var %s", result.Key)
	}
	if result.Noop {
		return fmt.Sprintf("Defaults var %s unchanged (no change)", result.Key)
	}
	return fmt.Sprintf("Set defaults var %s=%s", result.Key, formatVarValue(result.Value))
}

// --- hooks --------------------------------------------------------------

func (c *cli) cmdConfigDefaultsAddHook(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults add-hook <event> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--mode <m>] [--config-dir <path>] [--json]\n\nAppend one PR-shaped hook to the defaults template. PR events only (feature events and schedule_due rejected); --mode is rejected (defaults use PR shape). Identical hook = noop.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"command": false, "notify-body": false, "notify-title": false, "timeout": false, "mode": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-hook: %v", err), "Run 'pr-manager config defaults add-hook --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults add-hook: an event is required", "Run 'pr-manager config defaults add-hook --help' for usage")
	}
	in, hasKind, bad := c.hookInputFromValues(values, "config defaults add-hook", true)
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager config defaults add-hook: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager config defaults add-hook --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddDefaultsHook(positional[0], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsHookLine(result, "Added"))
}

type bulkHooksData struct {
	Scope string                    `json:"scope"`
	Hooks []core.HookMutationResult `json:"hooks"`
}

func (c *cli) cmdConfigDefaultsAddHooks(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults add-hooks --hooks '[{...}]' [--config-dir <path>] [--json]\n\nBulk-add hooks to the defaults template from one strict JSON array (same item shape as pr add --hook, pr scope only). Atomic: any invalid or duplicate (in-array or already present) item fails everything.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"hooks": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-hooks: %v", err), "Run 'pr-manager config defaults add-hooks --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-hooks: unexpected argument %q", positional[0]), "Run 'pr-manager config defaults add-hooks --help' for usage")
	}
	raw, present := values["hooks"]
	if !present {
		return c.fail("usage_error", "pr-manager config defaults add-hooks: --hooks '[...]' is required", "Run 'pr-manager config defaults add-hooks --help' for usage")
	}
	if isJSONNull(raw[0]) {
		return c.failSpecJSON("config defaults add-hooks", "hooks", fmt.Errorf("must be a JSON array, got null"))
	}
	var specs []core.HookSpec
	if err := decodeStrictJSON(raw[0], &specs); err != nil {
		return c.failSpecJSON("config defaults add-hooks", "hooks", err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	results, err := svc.AddDefaultsHooks(specs)
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{}
	for _, r := range results {
		lines = append(lines, defaultsHookLine(r, "Added"))
	}
	return c.printSuccess(bulkHooksData{Scope: "defaults", Hooks: results}, nil, lines...)
}

func (c *cli) cmdConfigDefaultsRemoveHook(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults remove-hook <event> [--index N] [--config-dir <path>] [--json]\n\nRemove one template hook. --index required when the event has more than one. Removing the last hook of an event deletes it; an emptied template deletes defaults:.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"index": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults remove-hook: %v", err), "Run 'pr-manager config defaults remove-hook --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults remove-hook: an event is required", "Run 'pr-manager config defaults remove-hook --help' for usage")
	}
	index, bad := hookIndexBad(values, "config defaults remove-hook", c)
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveDefaultsHook(positional[0], index)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsHookLine(result, "Removed"))
}

func (c *cli) cmdConfigDefaultsListHooks(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults list-hooks [--config-dir <path>] [--json]\n\nList the defaults template hooks (never live global hooks).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults list-hooks: %v", err), "Run 'pr-manager config defaults list-hooks --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults list-hooks: unexpected argument %q", positional[0]), "Run 'pr-manager config defaults list-hooks --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListDefaultsHooks()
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

// --- schedules ------------------------------------------------------------

func (c *cli) cmdConfigDefaultsAddSchedule(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults add-schedule <name> --cron \"<expr>\" [--tz <zone>] [--expiry <dur>] (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"] | --actions '[...]') [--config-dir <path>] [--json]\n\nAdd one PR-shaped schedule to the defaults template (no --mode). Existing name = exit 2.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"cron": false, "tz": false, "expiry": false, "timeout": false, "command": false, "notify-body": false, "notify-title": false, "actions": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-schedule: %v", err), "Run 'pr-manager config defaults add-schedule --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults add-schedule: a schedule name is required", "Run 'pr-manager config defaults add-schedule --help' for usage")
	}
	in, hasKind, bad := c.scheduleInputFromValues(values, "config defaults add-schedule")
	if bad != 0 {
		return bad
	}
	if bad := c.scheduleActionsFromValues(values, "config defaults add-schedule", &in, hasKind); bad != 0 {
		return bad
	}
	if len(in.Actions) > 0 {
		hasKind = true
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager config defaults add-schedule: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager config defaults add-schedule --help' for usage")
	}
	if _, present := values["cron"]; !present {
		return c.fail("usage_error", "pr-manager config defaults add-schedule: --cron \"<expr>\" is required", "Run 'pr-manager config defaults add-schedule --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddDefaultsSchedule(positional[0], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsScheduleLine(result, "Added"))
}

type bulkSchedulesData struct {
	Scope     string                        `json:"scope"`
	Schedules []core.ScheduleMutationResult `json:"schedules"`
}

func (c *cli) cmdConfigDefaultsAddSchedules(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults add-schedules --schedules '[{...}]' [--config-dir <path>] [--json]\n\nBulk-add schedules to the defaults template from one strict JSON array (same item shape as pr add --schedule, pr scope only). Atomic: any invalid item or duplicate name fails everything.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"schedules": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-schedules: %v", err), "Run 'pr-manager config defaults add-schedules --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-schedules: unexpected argument %q", positional[0]), "Run 'pr-manager config defaults add-schedules --help' for usage")
	}
	raw, present := values["schedules"]
	if !present {
		return c.fail("usage_error", "pr-manager config defaults add-schedules: --schedules '[...]' is required", "Run 'pr-manager config defaults add-schedules --help' for usage")
	}
	if isJSONNull(raw[0]) {
		return c.failSpecJSON("config defaults add-schedules", "schedules", fmt.Errorf("must be a JSON array, got null"))
	}
	var specs []core.ScheduleSpec
	if err := decodeStrictJSON(raw[0], &specs); err != nil {
		return c.failSpecJSON("config defaults add-schedules", "schedules", err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	results, err := svc.AddDefaultsSchedules(specs)
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{}
	for _, r := range results {
		lines = append(lines, defaultsScheduleLine(r, "Added"))
	}
	return c.printSuccess(bulkSchedulesData{Scope: "defaults", Schedules: results}, nil, lines...)
}

func (c *cli) cmdConfigDefaultsAddScheduleAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults add-schedule-action <name> (--command \"<shell>\" [--timeout <s>] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--config-dir <path>] [--json]\n\nAppend one action to a template schedule (unknown schedule = exit 2; identical action = noop).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"command": false, "notify-body": false, "notify-title": false, "timeout": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults add-schedule-action: %v", err), "Run 'pr-manager config defaults add-schedule-action --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults add-schedule-action: a schedule name is required", "Run 'pr-manager config defaults add-schedule-action --help' for usage")
	}
	in, hasKind, bad := c.scheduleInputFromValues(values, "config defaults add-schedule-action")
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return c.fail("usage_error", "pr-manager config defaults add-schedule-action: --command \"<shell>\" or --notify-body \"<text>\" is required", "Run 'pr-manager config defaults add-schedule-action --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddDefaultsScheduleAction(positional[0], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsScheduleLine(result, "Added"))
}

func (c *cli) cmdConfigDefaultsRemoveScheduleAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults remove-schedule-action <name> [--index N] [--config-dir <path>] [--json]\n\nRemove one action from a template schedule (last action rejected).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"index": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults remove-schedule-action: %v", err), "Run 'pr-manager config defaults remove-schedule-action --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults remove-schedule-action: a schedule name is required", "Run 'pr-manager config defaults remove-schedule-action --help' for usage")
	}
	index, bad := hookIndexBad(values, "config defaults remove-schedule-action", c)
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveDefaultsScheduleAction(positional[0], index)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsScheduleLine(result, "Removed"))
}

func (c *cli) cmdConfigDefaultsRemoveSchedule(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults remove-schedule <name> [--config-dir <path>] [--json]\n\nRemove one template schedule (absent name = exit 2).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults remove-schedule: %v", err), "Run 'pr-manager config defaults remove-schedule --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults remove-schedule: a schedule name is required", "Run 'pr-manager config defaults remove-schedule --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveDefaultsSchedule(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsScheduleLine(result, "Removed"))
}

func (c *cli) cmdConfigDefaultsListSchedules(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults list-schedules [--config-dir <path>] [--json]\n\nList the defaults template schedules.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults list-schedules: %v", err), "Run 'pr-manager config defaults list-schedules --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults list-schedules: unexpected argument %q", positional[0]), "Run 'pr-manager config defaults list-schedules --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListDefaultsSchedules()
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

// --- vars -------------------------------------------------------------------

func (c *cli) cmdConfigDefaultsSetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults set-var <key> <value> [--as-list] [--config-dir <path>] [--json]\n\nUpsert one defaults template var (scalar; --as-list comma-splits; same value = noop).\n")
		return 0
	}
	asList := false
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{"as-list": &asList})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults set-var: %v", err), "Run 'pr-manager config defaults set-var --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager config defaults set-var: a key and a value are required", "Run 'pr-manager config defaults set-var --help' for usage")
	}
	assignment, err := core.NewVarAssignment(positional[0], positional[1], asList)
	if err != nil {
		return c.failCore(err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.SetDefaultsVar(assignment)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsVarLine(result, "Set"))
}

// defaultsVarSpec is one --vars bulk item (issue #11): {key,
// value[, as_list]}; value is a string (scalar, or comma-split
// list when as_list) or a string array (list).
type defaultsVarSpec struct {
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	AsList bool            `json:"as_list,omitempty"`
}

type bulkVarsData struct {
	Scope string                   `json:"scope"`
	Vars  []core.VarMutationResult `json:"vars"`
}

func (c *cli) cmdConfigDefaultsSetVars(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults set-vars --vars '[{...}]' [--config-dir <path>] [--json]\n\nBulk-upsert template vars from one strict JSON array of {\"key\":..., \"value\":...[, \"as_list\":true]} (value string = scalar or comma-split list with as_list; string array = list). Atomic: any invalid item, duplicate key, or env collision fails everything.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"vars": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults set-vars: %v", err), "Run 'pr-manager config defaults set-vars --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults set-vars: unexpected argument %q", positional[0]), "Run 'pr-manager config defaults set-vars --help' for usage")
	}
	raw, present := values["vars"]
	if !present {
		return c.fail("usage_error", "pr-manager config defaults set-vars: --vars '[...]' is required", "Run 'pr-manager config defaults set-vars --help' for usage")
	}
	if isJSONNull(raw[0]) {
		return c.failSpecJSON("config defaults set-vars", "vars", fmt.Errorf("must be a JSON array, got null"))
	}
	var specs []defaultsVarSpec
	if err := decodeStrictJSON(raw[0], &specs); err != nil {
		return c.failSpecJSON("config defaults set-vars", "vars", err)
	}
	assignments := make([]core.VarAssignment, 0, len(specs))
	for _, spec := range specs {
		a, aerr := defaultsVarAssignment(spec)
		if aerr != nil {
			return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults set-vars: %v", aerr), "Run 'pr-manager config defaults set-vars --help' for usage")
		}
		assignments = append(assignments, a)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	results, err := svc.SetDefaultsVars(assignments)
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{}
	for _, r := range results {
		lines = append(lines, defaultsVarLine(r, "Set"))
	}
	return c.printSuccess(bulkVarsData{Scope: "defaults", Vars: results}, nil, lines...)
}

func defaultsVarAssignment(spec defaultsVarSpec) (core.VarAssignment, error) {
	if len(spec.Value) == 0 {
		return core.VarAssignment{}, fmt.Errorf("var %q: missing \"value\"", spec.Key)
	}
	if spec.AsList {
		var s string
		if err := json.Unmarshal(spec.Value, &s); err == nil {
			return core.NewVarAssignment(spec.Key, s, true)
		}
	}
	if strings.TrimSpace(string(spec.Value)) == "null" {
		return core.VarAssignment{}, fmt.Errorf("var %q: value must be a string or a non-empty list of strings, got null", spec.Key)
	}
	var list []string
	if err := json.Unmarshal(spec.Value, &list); err == nil {
		if len(list) == 0 {
			return core.VarAssignment{}, fmt.Errorf("var %q: value list must not be empty", spec.Key)
		}
		return core.VarAssignment{Key: spec.Key, AsList: true, List: list}, nil
	}
	var s string
	if err := json.Unmarshal(spec.Value, &s); err != nil {
		return core.VarAssignment{}, fmt.Errorf("var %q: value must be a string or a list of strings", spec.Key)
	}
	return core.NewVarAssignment(spec.Key, s, false)
}

func (c *cli) cmdConfigDefaultsUnsetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults unset-var <key> [--config-dir <path>] [--json]\n\nRemove one template var (missing = noop; last removal deletes the subkey).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults unset-var: %v", err), "Run 'pr-manager config defaults unset-var --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config defaults unset-var: exactly one key is required", "Run 'pr-manager config defaults unset-var --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.UnsetDefaultsVar(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, defaultsVarLine(result, "Unset"))
}

func (c *cli) cmdConfigDefaultsListVars(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config defaults list-vars [--config-dir <path>] [--json]\n\nList the defaults template vars.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults list-vars: %v", err), "Run 'pr-manager config defaults list-vars --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config defaults list-vars: unexpected argument %q", positional[0]), "Run 'pr-manager config defaults list-vars --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListDefaultsVars()
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	fmt.Fprintln(c.stdout, "defaults vars:")
	if len(view.Vars) == 0 {
		fmt.Fprintln(c.stdout, "  (none)")
		return 0
	}
	keys := make([]string, 0, len(view.Vars))
	for k := range view.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(c.stdout, "  %s=%s\n", k, formatVarValue(view.Vars[k]))
	}
	return 0
}

// defaultsSummaryLines renders defaults_applied reports as text:
// one line per URL with applied items, one with skipped items.
func defaultsSummaryLines(applied map[string]*core.DefaultsApplied) []string {
	if len(applied) == 0 {
		return nil
	}
	urls := make([]string, 0, len(applied))
	for u := range applied {
		urls = append(urls, u)
	}
	sort.Strings(urls)
	var lines []string
	for _, u := range urls {
		a := applied[u]
		if a == nil {
			continue
		}
		var parts []string
		if len(a.Hooks) > 0 {
			events := make([]string, 0, len(a.Hooks))
			for _, h := range a.Hooks {
				events = append(events, h.Event)
			}
			parts = append(parts, "hooks "+strings.Join(events, ", "))
		}
		if len(a.Schedules) > 0 {
			parts = append(parts, "schedules "+strings.Join(a.Schedules, ", "))
		}
		if len(a.Vars) > 0 {
			parts = append(parts, "vars "+strings.Join(a.Vars, ", "))
		}
		if len(a.Stamps) > 0 {
			parts = append(parts, "stamps "+strings.Join(a.Stamps, ", "))
		}
		if len(parts) > 0 {
			lines = append(lines, fmt.Sprintf("defaults applied to %s: %s", u, strings.Join(parts, "; ")))
		}
		if len(a.Skipped) > 0 {
			skipped := make([]string, 0, len(a.Skipped))
			for _, s := range a.Skipped {
				id := s.Event
				if s.Name != "" {
					id = s.Name
				}
				if s.Key != "" {
					id = s.Key
				}
				skipped = append(skipped, fmt.Sprintf("%s %s (%s)", s.Kind, id, s.Reason))
			}
			lines = append(lines, fmt.Sprintf("defaults skipped on %s: %s", u, strings.Join(skipped, ", ")))
		}
	}
	return lines
}
