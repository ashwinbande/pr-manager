package main

import (
	"bufio"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"pr-manager/internal/core"
)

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
