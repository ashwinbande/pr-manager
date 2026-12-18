package main

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"pr-manager/internal/config"
	"pr-manager/internal/core"
	"pr-manager/internal/store"
)

const configUsage = `Usage: pr-manager config <init|validate|path|set-var|unset-var|list-vars|defaults> [options]

Commands:
  init [--force]        Write starter config.yaml (hooks commented; shipped defaults execute nothing external)
  validate [--strict]   Validate config.yaml + tracking.yaml (tracking findings warn unless --strict)
  path                  Print the config.yaml path
  set-var <k> <v> [--as-list]  Set one global var (same value = noop)
  unset-var <k>         Remove one global var (missing = noop; last removal deletes vars:)
  list-vars             List global vars
  add-action            Add a global named custom action (--name, --on pr|feature, --command|--notify-body, [--confirm])
  remove-action         Remove the first global action with --name
  list-actions          List global custom actions (--on pr|feature, default pr)
  defaults ...          Manage the defaults: template block (add-hook, add-hooks, remove-hook, list-hooks, add-schedule, add-schedules, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, set-var, set-vars, unset-var, list-vars)

Global flags: --config-dir <path>, --json
`

func (c *cli) cmdConfig(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager config: missing subcommand (init, validate, path, set-var, unset-var, list-vars, add-action, remove-action, list-actions, defaults)", "Run 'pr-manager config defaults --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, configUsage)
		return 0
	case "init":
		return c.cmdConfigInit(args[1:])
	case "validate":
		return c.cmdConfigValidate(args[1:])
	case "path":
		return c.cmdConfigPath(args[1:])
	case "set-var":
		return c.cmdConfigSetVar(args[1:])
	case "unset-var":
		return c.cmdConfigUnsetVar(args[1:])
	case "list-vars":
		return c.cmdConfigListVars(args[1:])
	case "add-action":
		return c.cmdConfigAddAction(args[1:])
	case "remove-action":
		return c.cmdConfigRemoveAction(args[1:])
	case "list-actions":
		return c.cmdConfigListActions(args[1:])
	case "defaults":
		return c.cmdConfigDefaults(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager config: unknown subcommand %q", args[0]), "Run 'pr-manager config --help' for usage")
	}
}

type configInitData struct {
	Path        string   `json:"path"`
	ConfigDir   string   `json:"config_dir"`
	Overwritten bool     `json:"overwritten"`
	Warnings    []string `json:"warnings"`
}

func (c *cli) cmdConfigInit(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config init [--force] [--config-dir <path>] [--json]\n\nWrite the starter config.yaml (all hook/keybinding examples commented out).\n")
		return 0
	}
	force := false
	positional, err := parseBoolFlags(args, map[string]*bool{"force": &force})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config init: %v", err), "Run 'pr-manager config init --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config init: unexpected argument %q", positional[0]), "Run 'pr-manager config init --help' for usage")
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	result, err := config.Init(s, force)
	if err != nil {
		if errors.Is(err, config.ErrConfigExists) {
			return c.fail("config_exists", err.Error(), "Pass --force to overwrite the existing config.yaml")
		}
		return c.fail("config_init_failed", err.Error(), "")
	}

	if c.opts.json {
		c.printJSONSuccess(configInitData{
			Path:        result.Path,
			ConfigDir:   s.Dir,
			Overwritten: result.Overwritten,
			Warnings:    []string{config.NoExternalCommandsMessage},
		})
		return 0
	}
	if result.Overwritten {
		fmt.Fprintf(c.stdout, "Overwrote %s\n", result.Path)
	} else {
		fmt.Fprintf(c.stdout, "Created %s\n", result.Path)
	}
	fmt.Fprintln(c.stdout, config.NoExternalCommandsMessage)
	return 0
}

type configPathData struct {
	ConfigDir  string `json:"config_dir"`
	ConfigPath string `json:"config_path"`
}

func (c *cli) cmdConfigPath(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config path [--config-dir <path>] [--json]\n\nPrint the config.yaml path.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config path: %v", err), "Run 'pr-manager config path --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config path: unexpected argument %q", positional[0]), "Run 'pr-manager config path --help' for usage")
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	if c.opts.json {
		c.printJSONSuccess(configPathData{ConfigDir: s.Dir, ConfigPath: s.ConfigPath()})
		return 0
	}
	fmt.Fprintln(c.stdout, s.ConfigPath())
	return 0
}

type configValidateData struct {
	Path                string         `json:"path"`
	Valid               bool           `json:"valid"`
	Strict              bool           `json:"strict"`
	Warnings            []config.Issue `json:"warnings"`
	Errors              []config.Issue `json:"errors"`
	UnknownKeys         []string       `json:"unknown_keys"`
	TrackingIssues      []config.Issue `json:"tracking_issues,omitempty"`
	TrackingWarnings    []config.Issue `json:"tracking_warnings,omitempty"`
	UnknownTrackingKeys []string       `json:"unknown_tracking_keys,omitempty"`
}

// configLoadHint selects the hint for a failed config.yaml load:
// a missing file keeps the caller's init hint, a permission error
// names the path and the read-permission fix (plus the command to
// re-run), and any other error (parse, ...) keeps the caller's
// fallback hint. The error code is unchanged by callers.
func configLoadHint(err error, configPath, missingHint, fallbackHint, rerun string) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return fmt.Sprintf("Check read permission on %s, then re-run '%s'", configPath, rerun)
	case errors.Is(err, fs.ErrNotExist):
		return missingHint
	default:
		return fallbackHint
	}
}

func (c *cli) cmdConfigValidate(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config validate [--strict] [--config-dir <path>] [--json]\n\nValidate config.yaml and tracking.yaml. Unknown keys and tracking.yaml findings are warnings (exit 0) unless --strict makes them errors (exit 2); config.yaml errors always exit 2.\n")
		return 0
	}
	strict := false
	positional, err := parseBoolFlags(args, map[string]*bool{"strict": &strict})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config validate: %v", err), "Run 'pr-manager config validate --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config validate: unexpected argument %q", positional[0]), "Run 'pr-manager config validate --help' for usage")
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	f, err := s.LoadConfig()
	if err != nil {
		code := "config_invalid"
		if errors.Is(err, fs.ErrNotExist) {
			code = "config_not_found"
		}
		hint := configLoadHint(err, s.ConfigPath(),
			"Run 'pr-manager config init' to create a starter config.yaml",
			"Fix the YAML at the reported line; pr-manager never rewrites a malformed config.yaml",
			"pr-manager config validate")
		return c.fail(code, err.Error(), hint)
	}

	// Tracking-aware validation (SPEC-HOOKS-V2 D24, A6): tracking
	// findings warn at exit 0 unless --strict. A missing tracking.yaml
	// is simply "no entries"; an unparseable one is one tracking
	// issue (never a config error).
	var trackingFile *store.NodeFile
	var trackingLoadIssue *config.Issue
	if tf, terr := s.LoadTracking(); terr != nil {
		if !errors.Is(terr, fs.ErrNotExist) {
			trackingLoadIssue = &config.Issue{Path: s.TrackingPath(), Message: terr.Error()}
		}
	} else {
		trackingFile = tf
	}
	result := config.ValidateAll(f, trackingFile, strict)
	if trackingLoadIssue != nil {
		result.TrackingIssues = append([]config.Issue{*trackingLoadIssue}, result.TrackingIssues...)
	}
	trackingPath := s.TrackingPath()
	strictTrackingFail := strict && len(result.TrackingIssues) > 0

	if result.HasErrors() || strictTrackingFail {
		trackingSeverity := "warning"
		if strict {
			trackingSeverity = "error"
		}
		if c.opts.json {
			messages := make([]string, 0, len(result.Errors)+len(result.TrackingIssues))
			for _, e := range result.Errors {
				messages = append(messages, formatFileIssue(f.Path, e.Path, e.Message, e.Line))
			}
			if strict {
				for _, e := range result.TrackingIssues {
					messages = append(messages, formatFileIssue(trackingPath, e.Path, e.Message, e.Line))
				}
			}
			return c.fail("config_invalid", strings.Join(messages, "; "), "Fix the errors above and re-run 'pr-manager config validate'")
		}
		for _, w := range result.Warnings {
			fmt.Fprintf(c.stderr, "warning: %s\n", formatFileIssue(f.Path, w.Path, w.Message, w.Line))
		}
		for _, w := range result.TrackingWarnings {
			fmt.Fprintf(c.stderr, "warning: %s\n", formatFileIssue(trackingPath, w.Path, w.Message, w.Line))
		}
		for _, e := range result.TrackingIssues {
			fmt.Fprintf(c.stderr, "%s: %s\n", trackingSeverity, formatFileIssue(trackingPath, e.Path, e.Message, e.Line))
		}
		for _, e := range result.Errors {
			fmt.Fprintf(c.stderr, "error: %s\n", formatFileIssue(f.Path, e.Path, e.Message, e.Line))
		}
		fmt.Fprintln(c.stderr, "hint: Fix the errors above and re-run 'pr-manager config validate'")
		return 2
	}

	warnings := result.Warnings
	if warnings == nil {
		warnings = []config.Issue{}
	}
	errs := result.Errors
	if errs == nil {
		errs = []config.Issue{}
	}
	unknown := make([]string, 0, len(result.UnknownKeys))
	for _, uk := range result.UnknownKeys {
		unknown = append(unknown, uk.Path)
	}
	unknownTracking := make([]string, 0, len(result.UnknownTrackingKeys))
	for _, uk := range result.UnknownTrackingKeys {
		unknownTracking = append(unknownTracking, uk.Path)
	}

	if c.opts.json {
		c.printJSONSuccess(configValidateData{
			Path:                f.Path,
			Valid:               true,
			Strict:              strict,
			Warnings:            warnings,
			Errors:              errs,
			UnknownKeys:         unknown,
			TrackingIssues:      result.TrackingIssues,
			TrackingWarnings:    result.TrackingWarnings,
			UnknownTrackingKeys: unknownTracking,
		})
		return 0
	}
	for _, w := range warnings {
		fmt.Fprintf(c.stderr, "warning: %s\n", formatFileIssue(f.Path, w.Path, w.Message, w.Line))
	}
	for _, w := range result.TrackingWarnings {
		fmt.Fprintf(c.stderr, "warning: %s\n", formatFileIssue(trackingPath, w.Path, w.Message, w.Line))
	}
	for _, e := range result.TrackingIssues {
		fmt.Fprintf(c.stderr, "warning: %s\n", formatFileIssue(trackingPath, e.Path, e.Message, e.Line))
	}
	fmt.Fprintf(c.stdout, "config OK: %s is valid (%s mode)\n", f.Path, map[bool]string{true: "strict", false: "default"}[strict])
	return 0
}

// --- config set-var / unset-var / list-vars (SPEC-HOOKS-V2 §9, A8) -----------

func (c *cli) cmdConfigSetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config set-var <key> <value> [--as-list] [--config-dir <path>] [--json]\n\nSet one global var in config.yaml (node edit; comments preserved). Scalar string; --as-list comma-splits into a string list, keeping empty segments. Same value again is a noop (exit 0).\n")
		return 0
	}
	asList := false
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{"as-list": &asList})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config set-var: %v", err), "Run 'pr-manager config set-var --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager config set-var: a key and a value are required", "Run 'pr-manager config set-var --help' for usage")
	}
	assignment, err := core.NewVarAssignment(positional[0], positional[1], asList)
	if err != nil {
		return c.failCore(err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.SetConfigVar(assignment)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, setVarLine(result))
}

func (c *cli) cmdConfigUnsetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config unset-var <key> [--config-dir <path>] [--json]\n\nRemove one global var from config.yaml. A missing key is a noop (exit 0); removing the last var deletes the vars: key.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config unset-var: %v", err), "Run 'pr-manager config unset-var --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager config unset-var: exactly one key is required", "Run 'pr-manager config unset-var --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.UnsetConfigVar(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, unsetVarLine(result))
}

func (c *cli) cmdConfigListVars(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config list-vars [--config-dir <path>] [--json]\n\nList the global vars in config.yaml.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config list-vars: %v", err), "Run 'pr-manager config list-vars --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config list-vars: unexpected argument %q", positional[0]), "Run 'pr-manager config list-vars --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListConfigVars()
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
