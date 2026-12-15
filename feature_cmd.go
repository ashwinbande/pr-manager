package main

import (
	"fmt"
	"strings"

	"pr-manager/internal/core"
	"pr-manager/internal/store"
)

// `pr-manager feature ...` (SPEC sections 4.2, 10.2; Task 6). Thin CLI
// adapter over internal/core: parsing, confirm prompt for archive,
// envelope/text rendering.

const featureUsage = `Usage: pr-manager feature <create|list|show|archive|unarchive|set-on-merged|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|add-action|remove-action|list-actions|run-action|apply-defaults> [options]

Commands:
  create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[...]'] [--schedule '[...]'] [--self-reviewed] [--snooze <dur>|--snooze-until <ts>] [--on-merged keep|remove] [--icon <emoji>] [--color <name>] [--skip-global-defaults]
                                      Create a feature, or upsert-merge into an existing one (archived = exit 2), optionally with PR URLs (atomic), vars, JSON hooks/schedules (scope defaults to feature), and marks
  list [--archived]                 List features (archived only with --archived)
  show <name>                       Show a feature and its PRs
  archive <name> [--yes]            Archive a feature (confirm-gated)
  unarchive <name>                  Unarchive a feature
  set-on-merged <name> keep|remove  Set merged-PR handling: keep (default) or remove after pr_merged hooks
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
  add-action <name> --name <action> --on pr|feature (--command "<shell>" | --notify-body "<text>") [--confirm] [--timeout <s>]
                                    Add a named custom action to this feature
  remove-action <name> --name <action> Remove the first feature action with that name
  list-actions <name>                 List effective custom actions for this feature row
  run-action <name> <action> [--yes]  Queue a named custom action (daemon runs it; confirm:true needs --yes)
  apply-defaults <name>             Backfill config.yaml defaults template onto every PR of this feature (fill-missing only)

Global flags: --config-dir <path>, --json, --yes
`

func (c *cli) cmdFeature(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager feature: missing subcommand (create, list, show, archive, unarchive, set-on-merged, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, add-action, remove-action, list-actions, run-action, apply-defaults)", "Run 'pr-manager feature --help' for usage")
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
	case "set-on-merged":
		return c.cmdFeatureSetOnMerged(args[1:])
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
	case "add-action":
		return c.cmdFeatureAddAction(args[1:])
	case "remove-action":
		return c.cmdFeatureRemoveAction(args[1:])
	case "list-actions":
		return c.cmdFeatureListActions(args[1:])
	case "run-action":
		return c.cmdFeatureRunAction(args[1:])
	case "apply-defaults":
		return c.cmdFeatureApplyDefaults(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature: unknown subcommand %q", args[0]), "Run 'pr-manager feature --help' for usage")
	}
}

func (c *cli) cmdFeatureCreate(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[{...}]'] [--schedule '[{...}]'] [--self-reviewed] [--snooze <dur>|--snooze-until <RFC3339>] [--icon <emoji>] [--color <name>] [--config-dir <path>] [--json]\n\nCreate a feature, or upsert-merge into an existing non-archived feature of the same name (adds only new items; archived = exit 2). --add takes one or more PR URLs (repeatable) and is atomic: all validate or none is added. --var/--as-list vars land on the feature (a key already on an existing feature is a duplicate error). --hook/--schedule take one strict JSON array each (one item per action; nested notify:{title,body}; per-item \"scope\", default feature) in the SAME transaction — any invalid or duplicate item fails everything. --self-reviewed/--snooze/--snooze-until stamp every --add PR. Stack for --add PRs: by default determined from base branches within the batch (URL order), else stack 0 independent. --stack 0 forces independent; --stack <n>=1 inserts the single added PR at that position (single --add only). --icon takes a single emoji grapheme shown before the feature name in the TUI; --color takes a preset row background name ("+strings.Join(store.FeatureColorNames, ", ")+"; no hex). On a NEW feature an omitted flag is randomized (pool icon; preset color excluding the top two non-archived features' colors); explicit flags win and upserts never re-randomize. Both are stored on the feature in tracking.yaml; change them later by editing tracking.yaml.\n")
		return 0
	}
	rest, assignments, err := varAssignmentsFromArgs(args)
	if err != nil {
		return c.failVarParse(err, "feature create")
	}
	selfReviewed := false
	skipDefaults := false
	positional, values, err := parseCmdFlags(rest, map[string]bool{"add": true, "stack": false, "hook": false, "schedule": false, "snooze": false, "snooze-until": false, "on-merged": false, "icon": false, "color": false}, map[string]*bool{"self-reviewed": &selfReviewed, "skip-global-defaults": &skipDefaults})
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
	stack, serr := stackFlagValue(values)
	if serr != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature create: --stack %v", serr), "Use --stack 0 for independent, a positive 1-based position (single --add), or omit --stack")
	}
	hookSpecs, bad := c.hookSpecsFromValues(values, "feature create")
	if bad != 0 {
		return bad
	}
	scheduleSpecs, bad := c.scheduleSpecsFromValues(values, "feature create")
	if bad != 0 {
		return bad
	}
	snoozeFor, snoozeUntil, bad := c.snoozeFlagsFromValues(values, "feature create")
	if bad != 0 {
		return bad
	}
	result, err := svc.CreateFeatureWithOptions(positional[0], values["add"], core.CreateFeatureOptions{
		Vars: assignments, Stack: stack, Hooks: hookSpecs, Schedules: scheduleSpecs,
		SelfReviewed: selfReviewed, SnoozeFor: snoozeFor, SnoozeUntil: snoozeUntil,
		OnMerged: singleValue(values, "on-merged"), Icon: singleValue(values, "icon"), Color: singleValue(values, "color"), WithDefaults: !skipDefaults,
	})
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{fmt.Sprintf("Created feature %q", result.Feature.Name)}
	if result.Noop {
		lines[0] = fmt.Sprintf("Feature %q already exists (no change)", result.Feature.Name)
	}
	if len(result.VarsApplied) > 0 {
		lines = append(lines, fmt.Sprintf("vars applied to feature %q: %s", result.Feature.Name, strings.Join(result.VarsApplied, ", ")))
	}
	// Text lines list only PRs this command added (upsert must
	// not re-announce pre-existing PRs as added, review m1).
	addedSet := map[string]bool{}
	for _, raw := range values["add"] {
		if _, _, canon, cerr := core.ParsePRURL(raw); cerr == nil {
			addedSet[canon] = true
		}
	}
	for _, pr := range result.Feature.PRs {
		if _, _, canon, cerr := core.ParsePRURL(pr.URL); cerr == nil && addedSet[canon] {
			lines = append(lines, "added "+formatPRLine(pr))
		}
	}
	lines = append(lines, appliedSummaryLines(result.Feature.Name, result.HooksApplied, result.SchedulesApplied)...)
	lines = append(lines, defaultsSummaryLines(result.DefaultsApplied)...)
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

func (c *cli) cmdFeatureSetOnMerged(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature set-on-merged <name> keep|remove [--config-dir <path>] [--json]\n\nSet what happens to a PR after it merges: keep (default, stays tracked) or remove (entry deleted after pr_merged hooks run).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature set-on-merged: %v", err), "Run 'pr-manager feature set-on-merged --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager feature set-on-merged: exactly a feature name and keep|remove are required", "Run 'pr-manager feature set-on-merged --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.SetOnMerged(positional[0], positional[1])
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Feature %q on_merged=%s", positional[0], positional[1])
	if result.Noop {
		line = fmt.Sprintf("Feature %q already on_merged=%s (no change)", positional[0], positional[1])
	}
	return c.printSuccess(result, result.Warnings, line)
}
