package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"pr-manager/internal/config"
	"pr-manager/internal/core"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
)

// `pr-manager hooks list|test|log` (SPEC sections 8.4, 8.5, 10.2; Task 9).
// Thin CLI adapters over internal/hooks (render/run/log) and
// internal/core (PRREF resolution + test-context building). Rendering
// or PRREF failures exit 2; a hook command that ran and failed or
// timed out is data in the output, not a CLI failure (see
// hooks.CommandResult) — only render/spawn/log errors make
// `hooks test --execute` exit 2, after printing the results.

const hooksUsage = `Usage: pr-manager hooks <list|test|log> [options]

Commands:
  list [--json]                              Configured events + their commands, in full
  test <event> (--pr <PRREF>|--feature <name>) [--scope global|feature|pr|all] [--execute]
                                             Render (dry-run) or run an event's hooks
  test schedule <name> (--pr <PRREF>|--feature <name>) [--execute]
                                             Render or run one schedule's command (no --scope)
  log [--pr <PRREF>] [--scope <scope>] [--feature <name>] [--tail N] [--json]
                                             Tail actions.log (live file only)

PRREF: full URL, <owner/repo>#<number>, or <number> with --repo <owner/repo>.
Global flags: --config-dir <path>, --json
`

func (c *cli) cmdHooks(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager hooks: missing subcommand (list, test, log)", "Run 'pr-manager hooks --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, hooksUsage)
		return 0
	case "list":
		return c.cmdHooksList(args[1:])
	case "test":
		return c.cmdHooksTest(args[1:])
	case "log":
		return c.cmdHooksLog(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks: unknown subcommand %q", args[0]), "Run 'pr-manager hooks --help' for usage")
	}
}

// --- hooks list -------------------------------------------------------------

type hooksListCommand struct {
	Kind           string `json:"kind,omitempty"`
	Command        string `json:"command,omitempty"`
	NotifyTitle    string `json:"notify_title,omitempty"`
	NotifyBody     string `json:"notify_body,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
}

type hooksListEvent struct {
	Event    string             `json:"event"`
	Commands []hooksListCommand `json:"commands"`
}

type hooksListData struct {
	Events                     []hooksListEvent `json:"events"`
	HookDefaultsTimeoutSeconds int              `json:"hook_defaults_timeout_seconds"`
}

func (c *cli) cmdHooksList(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager hooks list [--config-dir <path>] [--json]\n\nList configured hook events and their commands in full (the owner's own config).\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks list: %v", err), "Run 'pr-manager hooks list --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks list: unexpected argument %q", positional[0]), "Run 'pr-manager hooks list --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	cfg, err := hooks.LoadConfig(s)
	if err != nil {
		return c.fail("config_invalid", err.Error(), "Fix the YAML in config.yaml; nothing was run")
	}
	defaultTimeout := cfg.HookDefaults.TimeoutSeconds
	if defaultTimeout <= 0 {
		defaultTimeout = hooks.DefaultTimeoutSeconds
	}
	data := hooksListData{Events: []hooksListEvent{}, HookDefaultsTimeoutSeconds: defaultTimeout}
	for _, event := range hooks.OrderedEvents(cfg) {
		ev := hooksListEvent{Event: event, Commands: []hooksListCommand{}}
		for _, hook := range cfg.Hooks[event] {
			if hook.Notify != nil {
				zero := 0
				ev.Commands = append(ev.Commands, hooksListCommand{
					Kind: "notify", NotifyTitle: hook.Notify.Title, NotifyBody: hook.Notify.Body,
					TimeoutSeconds: &zero,
				})
			} else {
				ev.Commands = append(ev.Commands, hooksListCommand{Command: hook.Command, TimeoutSeconds: hook.TimeoutSeconds})
			}
		}
		data.Events = append(data.Events, ev)
	}
	if c.opts.json {
		c.printJSONSuccess(data)
		return 0
	}
	if len(data.Events) == 0 {
		fmt.Fprintln(c.stdout, "(no hooks configured)")
	}
	for _, ev := range data.Events {
		fmt.Fprintf(c.stdout, "%s:\n", ev.Event)
		if len(ev.Commands) == 0 {
			fmt.Fprintln(c.stdout, "  (no commands)")
		}
		for _, cmd := range ev.Commands {
			if cmd.Kind == "notify" {
				fmt.Fprintf(c.stdout, "  - %s\n", notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody))
				continue
			}
			timeout := ""
			if cmd.TimeoutSeconds != nil {
				timeout = fmt.Sprintf(" (timeout %ds)", *cmd.TimeoutSeconds)
			}
			fmt.Fprintf(c.stdout, "  - %s%s\n", cmd.Command, timeout)
		}
	}
	return 0
}

// --- hooks test -------------------------------------------------------------

type hooksTestCommand struct {
	hooks.CommandResult
	TimeoutSeconds int `json:"timeout_seconds"`
}

// notifyRawLine is the pinned notify text form over raw templates
// (SPEC-ACTIONS section 4): `notify: <title|pr-manager> — <body>`.
func notifyRawLine(title, body string) string {
	if strings.TrimSpace(title) == "" {
		title = "pr-manager"
	}
	return fmt.Sprintf("notify: %s — %s", title, body)
}

// notifyRenderedLine is the pinned notify text form over rendered
// fields: `notify: <RenderedNotifyTitle> — <RenderedCommand>`.
func notifyRenderedLine(cr hooks.CommandResult) string {
	return fmt.Sprintf("notify: %s — %s", cr.RenderedNotifyTitle, cr.RenderedCommand)
}

// hookTestPreRender is one test run's pre-render outcome.
type hookTestPreRender struct {
	rendered      string
	renderedTitle string
	unsetVar      string
	emptyBody     bool
}

// preRenderHookTestRun dispatches by kind (SPEC-ACTIONS section 4):
// command runs use hooks.Render; notify runs use the shared pair
// helper hooks.RenderPlainPair (never two sequential RenderPlain
// calls). An unset var is reported in the result, not as an error;
// any other render error fails the whole test.
func preRenderHookTestRun(run core.HookTestRun) (hookTestPreRender, error) {
	if run.Hook.Notify != nil {
		rt, rb, err := hooks.RenderPlainPair(run.Hook.Notify.Title, run.Hook.Notify.Body, run.Context, run.Vars)
		if err != nil {
			var unset *hooks.UnsetVarError
			if errors.As(err, &unset) {
				return hookTestPreRender{unsetVar: unset.Var}, nil
			}
			return hookTestPreRender{}, err
		}
		return hookTestPreRender{
			rendered: rb, renderedTitle: rt,
			emptyBody: strings.TrimSpace(rb) == "",
		}, nil
	}
	r, err := hooks.Render(run.Hook.Command, run.Context, run.Vars)
	if err != nil {
		var unset *hooks.UnsetVarError
		if errors.As(err, &unset) {
			return hookTestPreRender{unsetVar: unset.Var}, nil
		}
		return hookTestPreRender{}, err
	}
	return hookTestPreRender{rendered: r}, nil
}

// hookTestCommandResult builds the dry-run CommandResult for one
// pre-rendered test run (SPEC-ACTIONS section 4 outcomes).
func hookTestCommandResult(run core.HookTestRun, pre hookTestPreRender, schedule string) hooks.CommandResult {
	cr := hooks.CommandResult{
		Scope: run.Scope, Feature: run.Feature, Schedule: schedule,
		Command: run.Hook.Command, RenderedCommand: pre.rendered, ExitCode: hooks.ExitCodeNotRun,
	}
	if run.Hook.Notify != nil {
		cr.Kind = "notify"
		cr.NotifyTitle = run.Hook.Notify.Title
		cr.NotifyBody = run.Hook.Notify.Body
		cr.Command = ""
		cr.RenderedCommand = pre.rendered
		switch {
		case pre.unsetVar != "":
			cr.Outcome = hooks.OutcomeSkippedUnsetVar
			cr.Var = pre.unsetVar
			cr.RenderedCommand = ""
		case pre.emptyBody:
			cr.Outcome = hooks.OutcomeSkippedEmpty
			cr.RenderedCommand = ""
			if strings.TrimSpace(pre.renderedTitle) != "" {
				cr.RenderedNotifyTitle = pre.renderedTitle
			}
		default:
			cr.RenderedNotifyTitle = hooks.EffectiveNotifyTitle(pre.renderedTitle)
		}
		return cr
	}
	if pre.unsetVar != "" {
		cr.Outcome = hooks.OutcomeSkippedUnsetVar
		cr.Var = pre.unsetVar
	}
	return cr
}

// resolvedRunFromTestRun copies kind + payload into the snapshot run
// `hooks test --execute` hands the runner (SPEC-ACTIONS section 4).
func resolvedRunFromTestRun(run core.HookTestRun, schedule string) engine.ResolvedRun {
	rr := engine.ResolvedRun{
		Scope: engine.HookScope(run.Scope), Feature: run.Feature, Schedule: schedule,
		Command: run.Hook.Command, TimeoutSeconds: run.TimeoutSeconds,
		Vars: run.Vars, Context: run.Context,
	}
	if run.Hook.Notify != nil {
		rr.Kind = "notify"
		rr.NotifyTitle = run.Hook.Notify.Title
		rr.NotifyBody = run.Hook.Notify.Body
		rr.Command = ""
	} else {
		rr.Kind = "command"
	}
	return rr
}

type hooksTestData struct {
	Event    string `json:"event"`
	Scope    string `json:"scope"`
	PRURL    string `json:"pr_url"`
	PRNumber int    `json:"pr_number"`
	Repo     string `json:"repo"`
	Feature  string `json:"feature"`
	// Counts are pointers so the PR form can omit them entirely
	// when a sibling PR was never polled (LOW-1: counts would be
	// incomplete); the feature form always sets them.
	FeaturePRCount     *int                   `json:"feature_pr_count,omitempty"`
	FeatureOpenCount   *int                   `json:"feature_open_count,omitempty"`
	FeatureMergedCount *int                   `json:"feature_merged_count,omitempty"`
	Skipped            []core.HookTestSkipped `json:"skipped"`
	Degraded           bool                   `json:"degraded"`
	EmptyFields        []string               `json:"empty_fields"`
	Executed           bool                   `json:"executed"`
	Commands           []hooksTestCommand     `json:"commands"`
}

func (c *cli) cmdHooksTest(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager hooks test <event> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--scope global|feature|pr|all] [--execute] [--config-dir <path>] [--json]\n       pr-manager hooks test schedule <name> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--execute] [--config-dir <path>] [--json]\n\nRender (dry-run) or run an event's hooks. --pr tests a PR event with global+feature+pr scope runs (vars G+F+P in PR context); --feature tests with no PR (PR placeholders empty, vars G+F) and is required for feature events. --pr and --feature together exit 2. --scope (default all) limits to one scope. --execute runs exactly as the daemon would and logs via=hooks-test. Schedule form: 'schedule' is special-cased as the first positional before the known-event gate; it renders/runs that schedule's own command with event=schedule_due and schedule_name set. --scope is rejected with the schedule form (schedules carry their own scope). Feature per_pr schedules fan out over universe-A PRs (snapshot OPEN non-draft).\n")
		return 0
	}
	execute := false
	positional, values, err := parseCmdFlags(args,
		map[string]bool{"pr": false, "repo": false, "feature": false, "scope": false},
		map[string]*bool{"execute": &execute})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks test: %v", err), "Run 'pr-manager hooks test --help' for usage")
	}
	// Schedule form (D5): positional[0]=="schedule" is special-cased
	// BEFORE the IsKnownEvent gate — "schedule" is not an event name.
	if len(positional) >= 1 && positional[0] == "schedule" {
		return c.cmdHooksTestSchedule(positional, values, execute)
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager hooks test: exactly one <event> is required", "Run 'pr-manager hooks test --help' for usage")
	}
	eventName := positional[0]
	if !config.IsKnownHookEvent(eventName) {
		known := append(append([]string{}, config.KnownEvents...), config.FeatureEvents...)
		return c.fail("unknown_event", fmt.Sprintf("unknown hook event %q; known events: %s", eventName, strings.Join(known, ", ")), "Pass a SPEC section 7.2 PR event or feature event name")
	}
	prRefRaw := singleValue(values, "pr")
	featureName := singleValue(values, "feature")
	if _, hasPR := values["pr"]; hasPR && prRefRaw == "" {
		return c.fail("usage_error", "pr-manager hooks test: --pr <PRREF> is required", "Run 'pr-manager hooks test --help' for usage")
	}
	if prRefRaw != "" && featureName != "" {
		return c.fail("usage_error", "pr-manager hooks test: --pr and --feature are mutually exclusive", "Pass exactly one of --pr or --feature")
	}
	scope := singleValue(values, "scope")
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "global", "feature", "pr", "all":
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks test: invalid --scope %q (want global, feature, pr or all)", scope), "Run 'pr-manager hooks test --help' for usage")
	}
	if config.IsFeatureEvent(eventName) && featureName == "" {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks test: feature event %q needs --feature <name> (PR placeholders render empty)", eventName), "Pass --feature <name> without --pr")
	}
	if prRefRaw == "" && featureName == "" {
		return c.fail("usage_error", "pr-manager hooks test: --pr <PRREF> or --feature <name> is required", "Run 'pr-manager hooks test --help' for usage")
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	svc := core.NewService(s)
	if c.now != nil {
		svc.Now = c.now
	}
	var built core.HookTestRuns
	if featureName != "" {
		built, err = svc.HookTestRunsForFeature(featureName, eventName, scope)
	} else {
		ref := core.PRRef{Raw: prRefRaw, Repo: singleValue(values, "repo")}
		built, err = svc.HookTestRunsForPR(ref, eventName, scope)
	}
	if err != nil {
		return c.failCore(err)
	}
	cfg, err := hooks.LoadConfig(s)
	if err != nil {
		return c.fail("config_invalid", err.Error(), "Fix the YAML in config.yaml; nothing was run")
	}
	runs := built.Runs

	// Pre-render every resolved command with its own context and
	// resolved vars (D4): an ordinary render failure anywhere fails
	// the whole test run (exit 2) with nothing executed. An unset
	// referenced var is NOT that failure (A5/D13): it is recorded
	// per command here, and --execute lets the runner skip that
	// command, log skipped_unset_var via=hooks-test, and still run
	// its siblings.
	preRendered := make([]hookTestPreRender, len(runs))
	for i, run := range runs {
		pre, rerr := preRenderHookTestRun(run)
		if rerr != nil {
			return c.fail("hook_render_failed", rerr.Error(), "Fix the command (bare placeholders only) and re-run")
		}
		preRendered[i] = pre
	}

	data := hooksTestData{
		Event:       eventName,
		Scope:       scope,
		PRURL:       built.Context.PRURL,
		PRNumber:    built.Context.Number,
		Repo:        built.Context.Repo,
		Feature:     built.Context.Feature,
		Degraded:    built.Degraded,
		EmptyFields: built.EmptyFields,
		Executed:    execute,
		Commands:    []hooksTestCommand{},
		Skipped:     built.Skipped,
	}
	// LOW-1: in PR form, counts over a feature with a never-polled
	// sibling are incomplete — omit the fields instead of reporting
	// wrong numbers. Feature form keeps counts + degraded (above).
	if featureName != "" || !built.FeatureCountsDegraded {
		data.FeaturePRCount = &built.FeaturePRCount
		data.FeatureOpenCount = &built.FeatureOpenCount
		data.FeatureMergedCount = &built.FeatureMergedCount
	}
	if data.Skipped == nil {
		data.Skipped = []core.HookTestSkipped{}
	}
	if data.EmptyFields == nil {
		data.EmptyFields = []string{}
	}
	for i, run := range runs {
		data.Commands = append(data.Commands, hooksTestCommand{
			CommandResult:  hookTestCommandResult(run, preRendered[i], ""),
			TimeoutSeconds: run.TimeoutSeconds,
		})
	}

	runner := &hooks.Runner{Store: s, Config: cfg, Now: c.now}
	execFailed := false
	if execute {
		resolved := make([]engine.ResolvedRun, len(runs))
		for i, run := range runs {
			resolved[i] = resolvedRunFromTestRun(run, "")
		}
		ev := engine.Event{Name: engine.EventName(eventName), Context: built.Context, Runs: resolved}
		result := runner.RunResolved(context.Background(), ev, hooks.ViaHooksTest)
		if len(runs) > 0 {
			for i := range data.Commands {
				data.Commands[i].CommandResult = result.Commands[i]
				if data.Commands[i].Scope == "" {
					data.Commands[i].Scope = runs[i].Scope
				}
				if data.Commands[i].Error != "" {
					execFailed = true
				}
			}
		} else if result.Error != "" {
			// The synthesised event-detected record could not be
			// written (see printHooksTestText's "logged:" line).
			execFailed = true
		}
	}

	if c.opts.json {
		c.printJSONSuccess(data)
	} else {
		c.printHooksTestText(data, execute)
	}
	// Exit 2 when execution itself failed (spawn/log errors recorded
	// in the results above); a hook that ran and exited non-zero or
	// timed out is data, exit 0.
	if execFailed {
		return 2
	}
	return 0
}

func (c *cli) printHooksTestText(data hooksTestData, execute bool) {
	fmt.Fprintf(c.stdout, "event: %s\n", data.Event)
	if data.PRURL != "" {
		fmt.Fprintf(c.stdout, "pr: #%d %s (%s, feature %q)\n", data.PRNumber, data.PRURL, data.Repo, data.Feature)
	} else {
		fmt.Fprintf(c.stdout, "feature: %q (prs=%d open=%d merged=%d)\n", data.Feature, intPtrVal(data.FeaturePRCount), intPtrVal(data.FeatureOpenCount), intPtrVal(data.FeatureMergedCount))
	}
	if data.Scope != "" && data.Scope != "all" {
		fmt.Fprintf(c.stdout, "scope: %s\n", data.Scope)
	}
	if data.Degraded {
		if data.PRURL != "" {
			fmt.Fprintf(c.stdout, "degraded: no snapshot (PR never polled); empty GitHub fields: %s\n", strings.Join(data.EmptyFields, ", "))
		} else {
			fmt.Fprintf(c.stdout, "degraded: some PRs never polled (counts from state may be incomplete)\n")
		}
	}
	if !execute {
		fmt.Fprintln(c.stdout, "mode: dry-run (nothing executed; pass --execute to run)")
	} else {
		fmt.Fprintln(c.stdout, "mode: execute (running as the daemon would, via=hooks-test)")
	}
	if len(data.Skipped) > 0 {
		fmt.Fprintf(c.stdout, "skipped: %d\n", len(data.Skipped))
		for _, sk := range data.Skipped {
			display := sk.Command
			if sk.Kind == "notify" {
				display = notifyRawLine(sk.NotifyTitle, sk.NotifyBody)
			}
			fmt.Fprintf(c.stdout, "  - [%s] %s (%s)\n", sk.Scope, display, sk.Reason)
		}
	}
	if len(data.Commands) == 0 {
		fmt.Fprintln(c.stdout, "commands: (none configured for this event)")
		if execute {
			fmt.Fprintf(c.stdout, "logged: %s\n", hooks.NoHooksRenderedCommand)
		}
		return
	}
	for i, cmd := range data.Commands {
		if !execute {
			if cmd.Kind == "notify" {
				switch cmd.Outcome {
				case hooks.OutcomeSkippedUnsetVar:
					fmt.Fprintf(c.stdout, "%d. %s (skipped_unset_var: %s)\n", i+1, notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody), cmd.Var)
				case hooks.OutcomeSkippedEmpty:
					fmt.Fprintf(c.stdout, "%d. %s (skipped_empty)\n", i+1, notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody))
				default:
					fmt.Fprintf(c.stdout, "%d. %s\n", i+1, notifyRenderedLine(cmd.CommandResult))
				}
				continue
			}
			if cmd.Outcome == hooks.OutcomeSkippedUnsetVar {
				fmt.Fprintf(c.stdout, "%d. %s (unset var: %s — would skip)\n", i+1, cmd.Command, cmd.Var)
				continue
			}
			fmt.Fprintf(c.stdout, "%d. %s\n", i+1, cmd.RenderedCommand)
			continue
		}
		status := fmt.Sprintf("exit=%d duration=%dms timeout=%ds", cmd.ExitCode, cmd.DurationMs, cmd.TimeoutSeconds)
		if cmd.TimedOut {
			status += " timed_out=true"
		}
		display := cmd.RenderedCommand
		if cmd.Kind == "notify" {
			switch cmd.Outcome {
			case hooks.OutcomeSkippedUnsetVar:
				display = fmt.Sprintf("%s (skipped_unset_var: %s)", notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody), cmd.Var)
				status += fmt.Sprintf(" unset_var=%s", cmd.Var)
			case hooks.OutcomeSkippedEmpty:
				display = notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody) + " (skipped_empty)"
			default:
				display = notifyRenderedLine(cmd.CommandResult)
			}
		} else if cmd.Outcome == hooks.OutcomeSkippedUnsetVar {
			display = cmd.Command
			status += fmt.Sprintf(" unset_var=%s", cmd.Var)
		}
		fmt.Fprintf(c.stdout, "%d. %s [%s]\n", i+1, display, status)
		if cmd.StdoutTail != "" {
			fmt.Fprintf(c.stdout, "   stdout: %s\n", indentTail(cmd.StdoutTail))
		}
		if cmd.StderrTail != "" {
			fmt.Fprintf(c.stdout, "   stderr: %s\n", indentTail(cmd.StderrTail))
		}
		if cmd.Error != "" {
			fmt.Fprintf(c.stdout, "   error: %s\n", cmd.Error)
		}
	}
}

func intPtrVal(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func indentTail(tail string) string {
	return strings.ReplaceAll(tail, "\n", "\n   ")
}

// --- hooks test schedule ------------------------------------------------------

type hooksTestScheduleCommand struct {
	hooks.CommandResult
	TimeoutSeconds int    `json:"timeout_seconds"`
	PRURL          string `json:"pr_url"`
}

type hooksTestScheduleData struct {
	Schedule           string                     `json:"schedule"`
	Event              string                     `json:"event"`
	Scope              string                     `json:"scope"`
	PRURL              string                     `json:"pr_url"`
	PRNumber           int                        `json:"pr_number,omitempty"`
	Repo               string                     `json:"repo,omitempty"`
	Feature            string                     `json:"feature"`
	FeaturePRCount     *int                       `json:"feature_pr_count,omitempty"`
	FeatureOpenCount   *int                       `json:"feature_open_count,omitempty"`
	FeatureMergedCount *int                       `json:"feature_merged_count,omitempty"`
	Degraded           bool                       `json:"degraded"`
	EmptyFields        []string                   `json:"empty_fields"`
	Executed           bool                       `json:"executed"`
	Commands           []hooksTestScheduleCommand `json:"commands"`
}

func (c *cli) cmdHooksTestSchedule(positional []string, values map[string][]string, execute bool) int {
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager hooks test schedule: exactly one <schedule name> is required", "Run 'pr-manager hooks test --help' for usage")
	}
	name := positional[1]
	// Decision (D5): --scope is rejected with the schedule form —
	// a schedule carries its own scope (pr for PR schedules, feature
	// for feature schedules incl. per_pr fan-out), so a scope filter
	// would be meaningless.
	if _, hasScope := values["scope"]; hasScope {
		return c.fail("usage_error", "pr-manager hooks test schedule: --scope does not apply with the schedule form (schedules carry their own scope)", "Drop --scope")
	}
	prRefRaw := singleValue(values, "pr")
	featureName := singleValue(values, "feature")
	if _, hasPR := values["pr"]; hasPR && prRefRaw == "" {
		return c.fail("usage_error", "pr-manager hooks test schedule: --pr <PRREF> is required", "Run 'pr-manager hooks test --help' for usage")
	}
	if prRefRaw != "" && featureName != "" {
		return c.fail("usage_error", "pr-manager hooks test schedule: --pr and --feature are mutually exclusive", "Pass exactly one of --pr or --feature")
	}
	if prRefRaw == "" && featureName == "" {
		return c.fail("usage_error", "pr-manager hooks test schedule: --pr <PRREF> or --feature <name> is required", "Run 'pr-manager hooks test --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	s := svc.Store
	var built core.HookTestRuns
	var scope string
	var err error
	if featureName != "" {
		scope = "feature"
		built, _, err = svc.HookTestScheduleForFeature(featureName, name)
	} else {
		scope = "pr"
		ref := core.PRRef{Raw: prRefRaw, Repo: singleValue(values, "repo")}
		built, _, err = svc.HookTestScheduleForPR(ref, name)
	}
	if err != nil {
		return c.failCore(err)
	}
	cfg, err := hooks.LoadConfig(s)
	if err != nil {
		return c.fail("config_invalid", err.Error(), "Fix the YAML in config.yaml; nothing was run")
	}
	runs := built.Runs
	preRendered := make([]hookTestPreRender, len(runs))
	for i, run := range runs {
		pre, rerr := preRenderHookTestRun(run)
		if rerr != nil {
			return c.fail("hook_render_failed", rerr.Error(), "Fix the command (bare placeholders only) and re-run")
		}
		preRendered[i] = pre
	}
	data := hooksTestScheduleData{
		Schedule: name, Event: string(engine.EventScheduleDue), Scope: scope,
		PRURL: built.Context.PRURL, PRNumber: built.Context.Number, Repo: built.Context.Repo,
		Feature: built.Context.Feature, Degraded: built.Degraded, EmptyFields: built.EmptyFields,
		Executed: execute, Commands: []hooksTestScheduleCommand{},
	}
	if featureName != "" || !built.FeatureCountsDegraded {
		data.FeaturePRCount = &built.FeaturePRCount
		data.FeatureOpenCount = &built.FeatureOpenCount
		data.FeatureMergedCount = &built.FeatureMergedCount
	}
	if data.EmptyFields == nil {
		data.EmptyFields = []string{}
	}
	for i, run := range runs {
		cr := hookTestCommandResult(run, preRendered[i], name)
		data.Commands = append(data.Commands, hooksTestScheduleCommand{CommandResult: cr, TimeoutSeconds: run.TimeoutSeconds, PRURL: run.Context.PRURL})
	}
	runner := &hooks.Runner{Store: s, Config: cfg, Now: c.now}
	execFailed := false
	if execute && len(runs) > 0 {
		resolved := make([]engine.ResolvedRun, len(runs))
		for i, run := range runs {
			resolved[i] = resolvedRunFromTestRun(run, name)
		}
		ev := engine.Event{Name: engine.EventScheduleDue, Context: built.Context, Runs: resolved}
		result := runner.RunResolved(context.Background(), ev, hooks.ViaHooksTest)
		for i := range data.Commands {
			if i < len(result.Commands) {
				data.Commands[i].CommandResult = result.Commands[i]
				if data.Commands[i].Scope == "" {
					data.Commands[i].Scope = runs[i].Scope
				}
				if data.Commands[i].Schedule == "" {
					data.Commands[i].Schedule = name
				}
				if data.Commands[i].Error != "" {
					execFailed = true
				}
			}
		}
		if result.Error != "" && len(runs) == 0 {
			execFailed = true
		}
	}
	if c.opts.json {
		c.printJSONSuccess(data)
	} else {
		c.printHooksTestScheduleText(data, execute)
	}
	if execFailed {
		return 2
	}
	return 0
}

func (c *cli) printHooksTestScheduleText(data hooksTestScheduleData, execute bool) {
	fmt.Fprintf(c.stdout, "schedule: %s\n", data.Schedule)
	fmt.Fprintf(c.stdout, "event: %s\n", data.Event)
	fmt.Fprintf(c.stdout, "scope: %s\n", data.Scope)
	if data.PRURL != "" {
		fmt.Fprintf(c.stdout, "pr: #%d %s (%s, feature %q)\n", data.PRNumber, data.PRURL, data.Repo, data.Feature)
	} else {
		fmt.Fprintf(c.stdout, "feature: %q (prs=%d open=%d merged=%d)\n", data.Feature, intPtrVal(data.FeaturePRCount), intPtrVal(data.FeatureOpenCount), intPtrVal(data.FeatureMergedCount))
	}
	if data.Degraded {
		if data.PRURL != "" {
			fmt.Fprintf(c.stdout, "degraded: no snapshot (PR never polled); empty GitHub fields: %s\n", strings.Join(data.EmptyFields, ", "))
		} else {
			fmt.Fprintf(c.stdout, "degraded: some PRs never polled (counts from state may be incomplete)\n")
		}
	}
	if !execute {
		fmt.Fprintln(c.stdout, "mode: dry-run (nothing executed; pass --execute to run)")
	} else {
		fmt.Fprintln(c.stdout, "mode: execute (running as the daemon would, via=hooks-test)")
	}
	if len(data.Commands) == 0 {
		fmt.Fprintln(c.stdout, "commands: (none — no runs resolved)")
		return
	}
	for i, cmd := range data.Commands {
		if cmd.PRURL != "" && len(data.Commands) > 1 {
			fmt.Fprintf(c.stdout, "pr: %s\n", cmd.PRURL)
		}
		if !execute {
			if cmd.Kind == "notify" {
				switch cmd.Outcome {
				case hooks.OutcomeSkippedUnsetVar:
					fmt.Fprintf(c.stdout, "%d. %s (skipped_unset_var: %s)\n", i+1, notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody), cmd.Var)
				case hooks.OutcomeSkippedEmpty:
					fmt.Fprintf(c.stdout, "%d. %s (skipped_empty)\n", i+1, notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody))
				default:
					fmt.Fprintf(c.stdout, "%d. %s\n", i+1, notifyRenderedLine(cmd.CommandResult))
				}
				continue
			}
			if cmd.Outcome == hooks.OutcomeSkippedUnsetVar {
				fmt.Fprintf(c.stdout, "%d. %s (unset var: %s — would skip)\n", i+1, cmd.Command, cmd.Var)
				continue
			}
			fmt.Fprintf(c.stdout, "%d. %s\n", i+1, cmd.RenderedCommand)
			continue
		}
		status := fmt.Sprintf("exit=%d duration=%dms timeout=%ds", cmd.ExitCode, cmd.DurationMs, cmd.TimeoutSeconds)
		if cmd.TimedOut {
			status += " timed_out=true"
		}
		display := cmd.RenderedCommand
		if cmd.Kind == "notify" {
			switch cmd.Outcome {
			case hooks.OutcomeSkippedUnsetVar:
				display = fmt.Sprintf("%s (skipped_unset_var: %s)", notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody), cmd.Var)
				status += fmt.Sprintf(" unset_var=%s", cmd.Var)
			case hooks.OutcomeSkippedEmpty:
				display = notifyRawLine(cmd.NotifyTitle, cmd.NotifyBody) + " (skipped_empty)"
			default:
				display = notifyRenderedLine(cmd.CommandResult)
			}
		} else if cmd.Outcome == hooks.OutcomeSkippedUnsetVar {
			display = cmd.Command
			status += fmt.Sprintf(" unset_var=%s", cmd.Var)
		}
		fmt.Fprintf(c.stdout, "%d. %s [%s]\n", i+1, display, status)
		if cmd.StdoutTail != "" {
			fmt.Fprintf(c.stdout, "   stdout: %s\n", indentTail(cmd.StdoutTail))
		}
		if cmd.StderrTail != "" {
			fmt.Fprintf(c.stdout, "   stderr: %s\n", indentTail(cmd.StderrTail))
		}
		if cmd.Error != "" {
			fmt.Fprintf(c.stdout, "   error: %s\n", cmd.Error)
		}
	}
}

// --- hooks log --------------------------------------------------------------

const defaultHooksLogTail = 20

type hooksLogData struct {
	Entries []hooks.LogEntry `json:"entries"`
	PRURL   string           `json:"pr_url,omitempty"`
	Scope   string           `json:"scope,omitempty"`
	Feature string           `json:"feature,omitempty"`
	Tail    int              `json:"tail"`
}

func (c *cli) cmdHooksLog(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager hooks log [--pr <PRREF>] [--repo <owner/repo>] [--scope global|feature|pr|keybinding|none] [--feature <name>] [--tail N] [--config-dir <path>] [--json]\n\nPrint the last N actions.log entries (live file only), optionally filtered to one tracked PR, one normalized scope, or one feature. A missing scope in old lines reads as global, except keybinding lines (via=keybinding). Default tail is 20.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"pr": false, "repo": false, "tail": false, "scope": false, "feature": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: %v", err), "Run 'pr-manager hooks log --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: unexpected argument %q", positional[0]), "Run 'pr-manager hooks log --help' for usage")
	}
	tail := defaultHooksLogTail
	if raw := singleValue(values, "tail"); raw != "" {
		n, cerr := strconv.Atoi(raw)
		if cerr != nil || n <= 0 {
			return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: invalid --tail %q (want a positive integer)", raw), "Run 'pr-manager hooks log --help' for usage")
		}
		tail = n
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	prURL := ""
	if prRefRaw := singleValue(values, "pr"); prRefRaw != "" {
		svc := core.NewService(s)
		resolved, rerr := svc.Resolve(core.PRRef{Raw: prRefRaw, Repo: singleValue(values, "repo")})
		if rerr != nil {
			return c.failCore(rerr)
		}
		prURL = resolved.PR.URL
	} else if singleValue(values, "repo") != "" {
		return c.fail("usage_error", "pr-manager hooks log: --repo only makes sense with --pr <number>", "Run 'pr-manager hooks log --help' for usage")
	}
	scope := singleValue(values, "scope")
	switch scope {
	case "", "global", "feature", "pr", "keybinding", "none":
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager hooks log: invalid --scope %q (want global, feature, pr, keybinding or none)", scope), "Run 'pr-manager hooks log --help' for usage")
	}
	feature := singleValue(values, "feature")

	entries, err := hooks.ReadTailFiltered(s.ActionsLogPath(), hooks.LogFilter{PRURL: prURL, Scope: scope, Feature: feature}, tail)
	if err != nil {
		return c.fail("hooks_log_failed", err.Error(), "")
	}
	if entries == nil {
		entries = []hooks.LogEntry{}
	}
	if c.opts.json {
		c.printJSONSuccess(hooksLogData{Entries: entries, PRURL: prURL, Scope: scope, Feature: feature, Tail: tail})
		return 0
	}
	if len(entries) == 0 {
		fmt.Fprintln(c.stdout, "(no actions.log entries)")
		return 0
	}
	for _, e := range entries {
		display := e.RenderedCommand
		if e.Kind == "notify" {
			display = fmt.Sprintf("notify: %s — %s", e.RenderedNotifyTitle, e.RenderedCommand)
		}
		fmt.Fprintf(c.stdout, "%s %s %s exit=%d duration=%dms via=%s %s\n",
			e.Ts.UTC().Format("2006-01-02T15:04:05Z07:00"), e.Event, e.PRURL, e.ExitCode, e.DurationMs, e.Via, display)
		if e.TimedOut {
			fmt.Fprintln(c.stdout, "  timed_out: true")
		}
		if e.StdoutTail != "" {
			fmt.Fprintf(c.stdout, "  stdout: %s\n", indentTail(e.StdoutTail))
		}
		if e.StderrTail != "" {
			fmt.Fprintf(c.stdout, "  stderr: %s\n", indentTail(e.StderrTail))
		}
	}
	return 0
}
