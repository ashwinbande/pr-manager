package main

import (
	"fmt"

	"pr-manager/internal/core"
)

// `pr-manager pr|feature apply-defaults` (issue #11 Q4/Q5):
// on-demand fill-missing backfill of the current defaults
// template onto existing PRs. Not confirm-gated; archived
// targets reject exit 2 with nothing written.

func (c *cli) cmdPRApplyDefaults(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr apply-defaults <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nCopy the current config.yaml defaults template onto this PR, fill-missing only (never overwrites). Running it twice is a noop. Archived features reject (exit 2).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr apply-defaults: %v", err), "Run 'pr-manager pr apply-defaults --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr apply-defaults: exactly one PRREF is required", "Run 'pr-manager pr apply-defaults --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.ApplyDefaultsToPR(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	lines := defaultsSummaryLines(result.DefaultsApplied)
	if result.Noop {
		lines = append(lines, "defaults already applied (no change)")
	}
	return c.printSuccess(result, nil, lines...)
}

func (c *cli) cmdFeatureApplyDefaults(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature apply-defaults <name> [--config-dir <path>] [--json]\n\nCopy the current config.yaml defaults template onto every PR of this feature in one transaction, fill-missing only (never overwrites). Running it twice is a noop. Archived features reject (exit 2).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature apply-defaults: %v", err), "Run 'pr-manager feature apply-defaults --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager feature apply-defaults: exactly one feature name is required", "Run 'pr-manager feature apply-defaults --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.ApplyDefaultsToFeature(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	lines := defaultsSummaryLines(result.DefaultsApplied)
	if result.Noop {
		lines = append(lines, fmt.Sprintf("defaults already applied to feature %q (no change)", positional[0]))
	}
	return c.printSuccess(result, nil, lines...)
}
