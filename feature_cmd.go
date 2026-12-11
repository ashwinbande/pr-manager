package main

import (
	"fmt"

	"pr-manager/internal/core"
)

// `pr-manager feature ...` (SPEC sections 4.2, 10.2; Task 6). Thin CLI
// adapter over internal/core: parsing, confirm prompt for archive,
// envelope/text rendering.

const featureUsage = `Usage: pr-manager feature <create|list|show|archive|unarchive> [options]

Commands:
  create <name> [--add <url> ...]   Create a feature, optionally with PR URLs (atomic)
  list [--archived]                 List features (archived only with --archived)
  show <name>                       Show a feature and its PRs
  archive <name> [--yes]            Archive a feature (confirm-gated)
  unarchive <name>                  Unarchive a feature

Global flags: --config-dir <path>, --json, --yes
`

func (c *cli) cmdFeature(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager feature: missing subcommand (create, list, show, archive, unarchive)", "Run 'pr-manager feature --help' for usage")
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
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature: unknown subcommand %q", args[0]), "Run 'pr-manager feature --help' for usage")
	}
}

func (c *cli) cmdFeatureCreate(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature create <name> [--add <url> ...] [--config-dir <path>] [--json]\n\nCreate a feature. --add takes one or more PR URLs (repeatable) and is atomic: all validate or none is added.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"add": true}, map[string]*bool{})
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
	result, err := svc.CreateFeature(positional[0], values["add"])
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{fmt.Sprintf("Created feature %q", result.Feature.Name)}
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
