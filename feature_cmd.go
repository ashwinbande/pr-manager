package main

import (
	"fmt"
	"strings"

	"pr-manager/internal/core"
)

// `pr-manager feature ...` (SPEC sections 4.2, 10.2; Task 6). Thin CLI
// adapter over internal/core: parsing, confirm prompt for archive,
// envelope/text rendering.

const featureUsage = `Usage: pr-manager feature <create|list|show|archive|unarchive|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules> [options]

Commands:
  create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...]
                                      Create a feature, optionally with PR URLs (atomic) and vars
  list [--archived]                 List features (archived only with --archived)
  show <name>                       Show a feature and its PRs
  archive <name> [--yes]            Archive a feature (confirm-gated)
  unarchive <name>                  Unarchive a feature
  set-var <name> <key> <value> [--as-list]  Set one feature var (same value = noop)
  unset-var <name> <key>            Remove one feature var (missing = noop)
  list-vars <name>                  List feature vars per scope (G / G+F)
  add-hook <name> <event> (--command "<shell>" | --notify-body "<text>" [--notify-title "<title>"]) [--mode per_pr|feature] [--timeout <s>]
                                      Append a feature hook action (identical action = noop)
  remove-hook <name> <event> [--index N]
                                      Remove one feature hook (index required when >1)
  list-hooks <name>                 List effective hooks per scope (global/feature)
  add-schedule <name> <sname> --cron "<expr>" [--mode feature|per_pr] [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                       Add a named feature schedule with one initial action (existing name = exit 2)
  add-schedule-action <name> <sname> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                       Append an action to a feature schedule (identical action = noop)
  remove-schedule-action <name> <sname> [--index N]
                                       Remove one feature schedule action (index required when >1; last action rejected)
  remove-schedule <name> <sname>    Remove one feature schedule (absent = exit 2)
  list-schedules <name>             List feature schedules with next-due + last slot

Global flags: --config-dir <path>, --json, --yes
`

func (c *cli) cmdFeature(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager feature: missing subcommand (create, list, show, archive, unarchive, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules)", "Run 'pr-manager feature --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, featureUsage)
		return 0
	case "create":
		return c.cmdFeatureCreate(args[1:])
	case "list":
		return c.cmdFeatureList(args[1:])
	case "show":
		return c.cmdFeatureShow(args[1:])
	case "archive":
		return c.cmdFeatureArchive(args[1:])
	case "unarchive":
		return c.cmdFeatureUnarchive(args[1:])
	case "set-var":
		return c.cmdFeatureSetVar(args[1:])
	case "unset-var":
		return c.cmdFeatureUnsetVar(args[1:])
	case "list-vars":
		return c.cmdFeatureListVars(args[1:])
	case "add-hook":
		return c.cmdFeatureAddHook(args[1:])
	case "remove-hook":
		return c.cmdFeatureRemoveHook(args[1:])
	case "list-hooks":
		return c.cmdFeatureListHooks(args[1:])
	case "add-schedule":
		return c.cmdFeatureAddSchedule(args[1:])
	case "add-schedule-action":
		return c.cmdFeatureAddScheduleAction(args[1:])
	case "remove-schedule-action":
		return c.cmdFeatureRemoveScheduleAction(args[1:])
	case "remove-schedule":
		return c.cmdFeatureRemoveSchedule(args[1:])
	case "list-schedules":
		return c.cmdFeatureListSchedules(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature: unknown subcommand %q", args[0]), "Run 'pr-manager feature --help' for usage")
	}
}

func (c *cli) cmdFeatureCreate(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...] [--config-dir <path>] [--json]\n\nCreate a feature. --add takes one or more PR URLs (repeatable) and is atomic: all validate or none is added. --var/--as-list vars land on the feature.\n")
		return 0
	}
	rest, assignments, err := varAssignmentsFromArgs(args)
	if err != nil {
		return c.failVarParse(err, "feature create")
	}
	positional, values, err := parseCmdFlags(rest, map[string]bool{"add": true}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature create: %v", err), "Run 'pr-manager feature create --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature create: exactly one feature name is required (quote names with spaces)", "Run 'pr-manager feature create --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.CreateFeatureWithVars(positional[0], values["add"], assignments)
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{fmt.Sprintf("Created feature %q", result.Feature.Name)}
	if len(result.VarsApplied) > 0 {
		lines = append(lines, fmt.Sprintf("vars applied to feature %q: %s", result.Feature.Name, strings.Join(result.VarsApplied, ", ")))
	}
	for _, pr := range result.Feature.PRs {
		lines = append(lines, "added "+formatPRLine(pr))
	}
	return c.printSuccess(result, result.Warnings, lines...)
}

type featureListData struct {
	Features  []core.Feature `json:"features"`
	Freshness core.Freshness `json:"freshness"`
}

func (c *cli) cmdFeatureList(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature list [--archived] [--config-dir <path>] [--json]\n\nList features. Archived features are hidden unless --archived is passed, which lists only archived features.\n")
		return 0
	}
	archivedOnly := false
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{"archived": &archivedOnly})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature list: %v", err), "Run 'pr-manager feature list --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature list: unexpected argument %q", positional[0]), "Run 'pr-manager feature list --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	features, err := svc.ListFeatures(archivedOnly)
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		// Additive (Task 7): reads carry freshness, like pr list/show.
		fresh, ferr := svc.Freshness()
		if ferr != nil {
			return c.failCore(ferr)
		}
		c.printJSONSuccess(featureListData{Features: features, Freshness: fresh})
		return 0
	}
	if len(features) == 0 {
		if archivedOnly {
			fmt.Fprintln(c.stdout, "(no archived features)")
		} else {
			fmt.Fprintln(c.stdout, "(no features)")
		}
		return 0
	}
	for _, f := range features {
		for _, line := range formatFeatureLine(f, false) {
			fmt.Fprintln(c.stdout, line)
		}
	}
	return 0
}

func (c *cli) cmdFeatureShow(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature show <name> [--config-dir <path>] [--json]\n\nShow a feature and its tracked PRs.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature show: %v", err), "Run 'pr-manager feature show --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature show: exactly one feature name is required", "Run 'pr-manager feature show --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ShowFeature(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		// Additive (Task 7): freshness rides on the feature object,
		// keeping the Task 6 shape (data.name, data.prs, ...) intact.
		fresh, ferr := svc.Freshness()
		if ferr != nil {
			return c.failCore(ferr)
		}
		view.Freshness = &fresh
		c.printJSONSuccess(view)
		return 0
	}
	for _, line := range formatFeatureLine(view, true) {
		fmt.Fprintln(c.stdout, line)
	}
	return 0
}

func (c *cli) cmdFeatureArchive(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature archive <name> [--yes] [--config-dir <path>] [--json]\n\nArchive a feature (confirm-gated: non-interactive runs require --yes).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature archive: %v", err), "Run 'pr-manager feature archive --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature archive: exactly one feature name is required", "Run 'pr-manager feature archive --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	name := positional[0]
	// Peek so an already-archived feature is a no-op without a
	// confirmation prompt (core enforces the same ordering).
	peek, err := svc.ShowFeature(name)
	if err != nil {
		return c.failCore(err)
	}
	confirmed := c.opts.yes
	if !peek.Archived && !confirmed && c.interactive {
		confirmed = c.promptConfirm(fmt.Sprintf("Archive feature %q?", name))
	}
	result, err := svc.ArchiveFeature(name, confirmed)
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Archived feature %q", name)
	if result.Noop {
		line = fmt.Sprintf("Feature %q is already archived (no change)", name)
	}
	return c.printSuccess(result, result.Warnings, line)
}

func (c *cli) cmdFeatureUnarchive(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature unarchive <name> [--config-dir <path>] [--json]\n\nUnarchive a feature.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature unarchive: %v", err), "Run 'pr-manager feature unarchive --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature unarchive: exactly one feature name is required", "Run 'pr-manager feature unarchive --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.UnarchiveFeature(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Unarchived feature %q", positional[0])
	if result.Noop {
		line = fmt.Sprintf("Feature %q is not archived (no change)", positional[0])
	}
	return c.printSuccess(result, result.Warnings, line)
}

// --- feature set-var / unset-var / list-vars (SPEC-HOOKS-V2 §9, A8) ----------

func (c *cli) cmdFeatureSetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature set-var <name> <key> <value> [--as-list] [--config-dir <path>] [--json]\n\nSet one feature var (scalar string; --as-list comma-splits into a string list, keeping empty segments). Same value again is a noop (exit 0).\n")
		return 0
	}
	asList := false
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{"as-list": &asList})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature set-var: %v", err), "Run 'pr-manager feature set-var --help' for usage")
	}
	if len(positional) != 3 {
		return c.fail("usage_error", "pr-manager feature set-var: a feature name, a key, and a value are required", "Run 'pr-manager feature set-var --help' for usage")
	}
	assignment, err := core.NewVarAssignment(positional[1], positional[2], asList)
	if err != nil {
		return c.failCore(err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.SetFeatureVar(positional[0], assignment)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, setVarLine(result))
}

func (c *cli) cmdFeatureUnsetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature unset-var <name> <key> [--config-dir <path>] [--json]\n\nRemove one feature var. A missing key is a noop (exit 0).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature unset-var: %v", err), "Run 'pr-manager feature unset-var --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature unset-var: a feature name and a key are required", "Run 'pr-manager feature unset-var --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.UnsetFeatureVar(positional[0], positional[1])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, unsetVarLine(result))
}

func (c *cli) cmdFeatureListVars(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature list-vars <name> [--config-dir <path>] [--json]\n\nList vars for one feature per scope: global and feature maps, effective G and G+F columns, and the winning scope per key.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature list-vars: %v", err), "Run 'pr-manager feature list-vars --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature list-vars: exactly one feature name is required", "Run 'pr-manager feature list-vars --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListFeatureVars(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	c.printVarsViewText(view)
	return 0
}
