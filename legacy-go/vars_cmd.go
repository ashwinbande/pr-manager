package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"pr-manager/internal/core"
)

// Shared CLI plumbing for the vars commands (SPEC-HOOKS-V2 §9 vars
// block, ticket A8) plus the pr/feature set-var, unset-var and
// list-vars handlers. Config-var handlers live in config_cmd.go.
// Flag extraction, assignment parsing (via core), and list-vars
// text rendering live here. All state changes go through
// internal/core; this file only parses flags and renders.

// extractVarFlags lifts repeatable single-value --var / --as-list
// flags out of args (both "--flag value" and "--flag=value" forms),
// preserving command-line order. It exists because parseCmdFlags'
// multi-value mode would swallow following positionals (URLs) as
// flag values; --var takes exactly one token per occurrence.
func extractVarFlags(args []string) ([]string, []core.VarFlagInput, error) {
	var rest []string
	var inputs []core.VarFlagInput
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := arg, "", false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.Index(arg, "="); eq >= 0 {
				name, inline, hasInline = arg[:eq], arg[eq+1:], true
			}
		}
		switch name {
		case "--var", "--as-list":
			var raw string
			if hasInline {
				raw = inline
			} else {
				if i+1 >= len(args) {
					return nil, nil, fmt.Errorf("flag %s requires a k=v value", name)
				}
				i++
				raw = args[i]
			}
			inputs = append(inputs, core.VarFlagInput{Raw: raw, AsList: name == "--as-list"})
		default:
			rest = append(rest, arg)
		}
	}
	return rest, inputs, nil
}

// varAssignmentsFromArgs extracts and parses --var/--as-list flags
// via core (charset, duplicate-key, and size bars all live there).
func varAssignmentsFromArgs(args []string) ([]string, []core.VarAssignment, error) {
	rest, inputs, err := extractVarFlags(args)
	if err != nil {
		return nil, nil, err
	}
	assignments, err := core.ParseVarAssignments(inputs)
	if err != nil {
		return nil, nil, err
	}
	return rest, assignments, nil
}

// failVarParse maps a flag-extraction/assignment-parse error to the
// envelope: core validation errors keep their code/exit 2, plain
// extraction errors are usage errors.
func (c *cli) failVarParse(err error, cmd string) int {
	var ce *core.Error
	if errors.As(err, &ce) {
		return c.failCore(err)
	}
	return c.fail("usage_error", fmt.Sprintf("pr-manager %s: %v", cmd, err), fmt.Sprintf("Run 'pr-manager %s --help' for usage", cmd))
}

// formatVarValue renders a JSON var value (as in VarsView maps) for
// text output: scalars verbatim, lists comma-joined (the §7
// rendering), mappings as compact JSON, null as empty.
func formatVarValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []string:
		return strings.Join(t, ",")
	case []any:
		parts := make([]string, 0, len(t))
		for _, elem := range t {
			parts = append(parts, formatVarValue(elem))
		}
		return strings.Join(parts, ",")
	default:
		data, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(data)
	}
}

func sortedAnyKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// printVarsViewText renders a list-vars view in text mode: scope
// sections first, then the cumulative effective columns with the
// winning scope per key.
func (c *cli) printVarsViewText(view core.VarsView) {
	section := func(title string, m map[string]any) {
		fmt.Fprintf(c.stdout, "%s:\n", title)
		if len(m) == 0 {
			fmt.Fprintln(c.stdout, "  (none)")
			return
		}
		for _, k := range sortedAnyKeys(m) {
			fmt.Fprintf(c.stdout, "  %s=%s\n", k, formatVarValue(m[k]))
		}
	}
	effective := func(title string, m map[string]any) {
		fmt.Fprintf(c.stdout, "%s:\n", title)
		if len(m) == 0 {
			fmt.Fprintln(c.stdout, "  (none)")
			return
		}
		for _, k := range sortedAnyKeys(m) {
			line := fmt.Sprintf("  %s=%s", k, formatVarValue(m[k]))
			if src := view.Sources[k]; src != "" {
				line += fmt.Sprintf(" [%s]", src)
			}
			fmt.Fprintln(c.stdout, line)
		}
	}
	switch view.Scope {
	case "global":
		section("global", view.Global)
	case "feature":
		fmt.Fprintf(c.stdout, "feature: %s\n", view.Feature)
		section("global (G)", view.Global)
		section("feature (F)", view.FeatureVars)
		effective("effective (G+F)", view.EffectiveFeature)
	case "pr":
		fmt.Fprintf(c.stdout, "url: %s\n", view.URL)
		fmt.Fprintf(c.stdout, "feature: %s\n", view.Feature)
		section("global (G)", view.Global)
		section("feature (F)", view.FeatureVars)
		section("pr (P)", view.PRVars)
		effective("effective (G+F+P)", view.EffectivePR)
	default:
		section("global", view.Global)
	}
}

// setVarLine / unsetVarLine render mutation results in text mode.
func setVarLine(result core.VarMutationResult) string {
	target := result.URL
	if target == "" {
		target = result.Feature
	}
	if target == "" {
		target = "global config"
	}
	if result.Noop {
		return fmt.Sprintf("Var %s on %s unchanged (no change)", result.Key, target)
	}
	return fmt.Sprintf("Set var %s=%s on %s", result.Key, formatVarValue(result.Value), target)
}

func unsetVarLine(result core.VarMutationResult) string {
	target := result.URL
	if target == "" {
		target = result.Feature
	}
	if target == "" {
		target = "global config"
	}
	if result.Noop {
		return fmt.Sprintf("Var %s on %s not set (no change)", result.Key, target)
	}
	return fmt.Sprintf("Unset var %s on %s", result.Key, target)
}

// --- pr set-var / unset-var / list-vars (SPEC-HOOKS-V2 §9, A8) ---------------

func (c *cli) cmdPRSetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr set-var <PRREF> <key> <value> [--as-list] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nSet one PR var (scalar string; --as-list comma-splits into a string list, keeping empty segments). Setting the same value again is a noop (exit 0).\n")
		return 0
	}
	asList := false
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{"as-list": &asList})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr set-var: %v", err), "Run 'pr-manager pr set-var --help' for usage")
	}
	if len(positional) != 3 {
		return c.fail("usage_error", "pr-manager pr set-var: a PRREF, a key, and a value are required", "Run 'pr-manager pr set-var --help' for usage")
	}
	assignment, err := core.NewVarAssignment(positional[1], positional[2], asList)
	if err != nil {
		return c.failCore(err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.SetPRVar(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, assignment)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, setVarLine(result))
}

func (c *cli) cmdPRUnsetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr unset-var <PRREF> <key> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRemove one PR var. A missing key is a noop (exit 0).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr unset-var: %v", err), "Run 'pr-manager pr unset-var --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr unset-var: a PRREF and a key are required", "Run 'pr-manager pr unset-var --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.UnsetPRVar(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, unsetVarLine(result))
}

func (c *cli) cmdPRListVars(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr list-vars <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nList vars for one PR per scope: global/feature/pr maps, effective G, G+F and G+F+P columns, and the winning scope per key.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list-vars: %v", err), "Run 'pr-manager pr list-vars --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr list-vars: exactly one PRREF is required", "Run 'pr-manager pr list-vars --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRVars(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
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
