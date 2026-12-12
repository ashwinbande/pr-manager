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
// block, ticket A8). Handlers live with their command families
// (pr_write_cmd.go, feature_cmd.go, config_cmd.go); flag extraction,
// assignment parsing (via core), and list-vars text rendering live
// here. All state changes go through internal/core; this file only
// parses flags and renders.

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
