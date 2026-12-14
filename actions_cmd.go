package main

import (
	"fmt"

	"pr-manager/internal/core"
)

// `pr-manager config|feature|pr add-action|remove-action|list-actions`
// and `pr|feature run-action` (issue #26, SPEC 8.8). Thin CLI
// adapters over internal/core action methods: flag parsing here,
// validation/resolution/enqueue in core. add-action plants a
// daemon-executed command (same trust class as add-hook: owner
// confirmation rule in agent setup text).

func (c *cli) actionInputFromValues(values map[string][]string, confirm bool, cmdName string) (core.ActionInput, bool, int) {
	hi, hasKind, bad := c.hookInputFromValues(values, cmdName, false)
	if bad != 0 {
		return core.ActionInput{}, hasKind, bad
	}
	return core.ActionInput{
		Name: singleValue(values, "name"), On: singleValue(values, "on"),
		Confirm: confirm, HookInput: hi,
	}, hasKind, 0
}

func actionUsageFail(c *cli, cmdName, msg string) int {
	return c.fail("usage_error", fmt.Sprintf("pr-manager %s: %s", cmdName, msg), "Run 'pr-manager "+cmdName+" --help' for usage")
}

func actionMutationLine(r core.ActionMutationResult, verb string) string {
	kind := "command"
	payload := r.Command
	if r.Kind == "notify" {
		kind = "notify"
		payload = r.NotifyBody
	}
	line := fmt.Sprintf("%s action %s (on: %s, %s) %q", verb, r.Name, r.On, kind, payload)
	if r.Noop {
		line += " (already present, noop)"
	}
	return line
}

func printActionsView(c *cli, view core.ActionsView) int {
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	if len(view.Actions) == 0 {
		fmt.Fprintln(c.stdout, "no actions for this row")
		return 0
	}
	for _, a := range view.Actions {
		kind := "command"
		payload := a.Command
		if a.Kind == "notify" {
			kind = "notify"
			payload = a.NotifyBody
		}
		confirm := ""
		if a.Confirm {
			confirm = " confirm"
		}
		fmt.Fprintf(c.stdout, "%s [%s] (on: %s, %s%s) %q\n", a.Name, a.Level, a.On, kind, confirm, payload)
	}
	return 0
}

func printActionReceipt(c *cli, r core.ActionRunReceipt) int {
	if c.opts.json {
		c.printJSONSuccess(r)
		return 0
	}
	row := r.Feature
	if r.PRURL != "" {
		row = r.PRURL
	}
	if r.Outcome != "" {
		detail := r.Outcome
		if r.Var != "" {
			detail += " " + r.Var
		}
		fmt.Fprintf(c.stdout, "action %s (%s, %s) skipped: %s\n", r.Action, r.Level, row, detail)
		return 0
	}
	fmt.Fprintf(c.stdout, "action %s (%s, %s) queued\n", r.Action, r.Level, row)
	return 0
}

var actionValueFlags = map[string]bool{
	"name": false, "on": false, "command": false,
	"notify-body": false, "notify-title": false, "timeout": false,
}

// --- config add-action / remove-action / list-actions ------------------------

func (c *cli) cmdConfigAddAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config add-action --name <name> --on pr|feature (--command \"<shell>\" [--timeout <s>] [--confirm] | --notify-body \"<text>\" [--notify-title \"<title>\"] [--confirm]) [--config-dir <path>] [--json]\n\nAdd a global named custom action to config.yaml. It fires by hand from the TUI/CLI on rows its on: allows; --confirm gates it. An existing name with a different definition is an error; an identical one is a noop.\n")
		return 0
	}
	var confirm bool
	positional, values, err := parseCmdFlags(args, actionValueFlags, map[string]*bool{"confirm": &confirm})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config add-action: %v", err), "Run 'pr-manager config add-action --help' for usage")
	}
	_ = positional
	in, hasKind, bad := c.actionInputFromValues(values, confirm, "config add-action")
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return actionUsageFail(c, "config add-action", "--command \"<shell>\" or --notify-body \"<text>\" is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddGlobalAction(in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, actionMutationLine(result, "Added"))
}

func (c *cli) cmdConfigRemoveAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config remove-action --name <name> [--config-dir <path>] [--json]\n\nRemove the first global action with this name. Removing the last action deletes the actions block.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"name": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config remove-action: %v", err), "Run 'pr-manager config remove-action --help' for usage")
	}
	_ = positional
	name := singleValue(values, "name")
	if name == "" {
		return actionUsageFail(c, "config remove-action", "--name is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveGlobalAction(name)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, actionMutationLine(result, "Removed"))
}

func (c *cli) cmdConfigListActions(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager config list-actions [--on pr|feature] [--config-dir <path>] [--json]\n\nList global custom actions (default on: pr rows).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"on": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager config list-actions: %v", err), "Run 'pr-manager config list-actions --help' for usage")
	}
	_ = positional
	on := singleValue(values, "on")
	if on == "" {
		on = "pr"
	}
	if on != "pr" && on != "feature" {
		return actionUsageFail(c, "config list-actions", fmt.Sprintf("invalid --on %q (want pr or feature)", on))
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListGlobalActions(on)
	if err != nil {
		return c.failCore(err)
	}
	return printActionsView(c, view)
}

// --- feature add-action / remove-action / list-actions / run-action ----------

func (c *cli) cmdFeatureAddAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature add-action <name> --name <action> --on pr|feature (--command \"<shell>\" [--timeout <s>] [--confirm] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--config-dir <path>] [--json]\n\nAdd a named custom action to a feature entry. on: pr actions fire on this feature's PR rows; on: feature on its feature row.\n")
		return 0
	}
	var confirm bool
	positional, values, err := parseCmdFlags(args, actionValueFlags, map[string]*bool{"confirm": &confirm})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature add-action: %v", err), "Run 'pr-manager feature add-action --help' for usage")
	}
	if len(positional) != 1 {
		return actionUsageFail(c, "feature add-action", "a feature <name> is required")
	}
	in, hasKind, bad := c.actionInputFromValues(values, confirm, "feature add-action")
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return actionUsageFail(c, "feature add-action", "--command \"<shell>\" or --notify-body \"<text>\" is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddFeatureAction(positional[0], in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, actionMutationLine(result, "Added"))
}

func (c *cli) cmdFeatureRemoveAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature remove-action <name> --name <action> [--config-dir <path>] [--json]\n\nRemove the first action with this name from a feature entry.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"name": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature remove-action: %v", err), "Run 'pr-manager feature remove-action --help' for usage")
	}
	if len(positional) != 1 {
		return actionUsageFail(c, "feature remove-action", "a feature <name> is required")
	}
	name := singleValue(values, "name")
	if name == "" {
		return actionUsageFail(c, "feature remove-action", "--name is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemoveFeatureAction(positional[0], name)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, actionMutationLine(result, "Removed"))
}

func (c *cli) cmdFeatureListActions(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature list-actions <name> [--config-dir <path>] [--json]\n\nList the effective custom actions for a feature row (winning level marked).\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature list-actions: %v", err), "Run 'pr-manager feature list-actions --help' for usage")
	}
	if len(positional) != 1 {
		return actionUsageFail(c, "feature list-actions", "a feature <name> is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListFeatureActions(positional[0])
	if err != nil {
		return c.failCore(err)
	}
	return printActionsView(c, view)
}

func (c *cli) cmdFeatureRunAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager feature run-action <name> <action> [--yes] [--config-dir <path>] [--json]\n\nQueue a named custom action for a feature row; the daemon runs it in the background. A confirm:true action requires --yes (exit 4 confirmation_required otherwise, rendered command in the hint). Refuses when the daemon is down.\n")
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager feature run-action: %v", err), "Run 'pr-manager feature run-action --help' for usage")
	}
	if len(positional) != 2 {
		return actionUsageFail(c, "feature run-action", "a feature <name> and an <action> are required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	// Liveness first (round-2 N3), then prepare once: the prompted
	// preview is the exact snapshot enqueued.
	if err := svc.CheckDaemonRunning(); err != nil {
		return c.failCore(err)
	}
	prepared, err := svc.PrepareActionRunForFeature(positional[0], positional[1])
	if err != nil {
		return c.failCore(err)
	}
	confirmed := c.opts.yes
	if !confirmed && c.interactive && prepared.Confirm && !prepared.Skipped() {
		confirmed = c.promptConfirm(fmt.Sprintf("run action %q? %s", prepared.Name, prepared.Rendered))
	}
	receipt, err := svc.RunPreparedAction(prepared, confirmed)
	if err != nil {
		return c.failCore(err)
	}
	return printActionReceipt(c, receipt)
}

// --- pr add-action / remove-action / list-actions / run-action ---------------

func (c *cli) cmdPRAddAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr add-action <PRREF> --name <action> --on pr (--command \"<shell>\" [--timeout <s>] [--confirm] | --notify-body \"<text>\" [--notify-title \"<title>\"]) [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nAdd a named custom action to a PR entry (on: pr only — feature-row actions do not belong here).\n")
		return 0
	}
	var confirm bool
	flags := map[string]bool{"repo": false}
	for k, v := range actionValueFlags {
		flags[k] = v
	}
	positional, values, err := parseCmdFlags(args, flags, map[string]*bool{"confirm": &confirm})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr add-action: %v", err), "Run 'pr-manager pr add-action --help' for usage")
	}
	if len(positional) != 1 {
		return actionUsageFail(c, "pr add-action", "a PRREF is required")
	}
	in, hasKind, bad := c.actionInputFromValues(values, confirm, "pr add-action")
	if bad != 0 {
		return bad
	}
	if !hasKind {
		return actionUsageFail(c, "pr add-action", "--command \"<shell>\" or --notify-body \"<text>\" is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.AddPRAction(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, in)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, actionMutationLine(result, "Added"))
}

func (c *cli) cmdPRRemoveAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr remove-action <PRREF> --name <action> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRemove the first action with this name from a PR entry.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "name": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr remove-action: %v", err), "Run 'pr-manager pr remove-action --help' for usage")
	}
	if len(positional) != 1 {
		return actionUsageFail(c, "pr remove-action", "a PRREF is required")
	}
	name := singleValue(values, "name")
	if name == "" {
		return actionUsageFail(c, "pr remove-action", "--name is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.RemovePRAction(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, name)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, actionMutationLine(result, "Removed"))
}

func (c *cli) cmdPRListActions(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr list-actions <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nList the effective custom actions for a PR row (winning level marked).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list-actions: %v", err), "Run 'pr-manager pr list-actions --help' for usage")
	}
	if len(positional) != 1 {
		return actionUsageFail(c, "pr list-actions", "a PRREF is required")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRActions(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	return printActionsView(c, view)
}

func (c *cli) cmdPRRunAction(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr run-action <PRREF> <action> [--repo <owner/repo>] [--yes] [--config-dir <path>] [--json]\n\nQueue a named custom action for a PR row; the daemon runs it in the background. A confirm:true action requires --yes (exit 4 confirmation_required otherwise, rendered command in the hint). Refuses when the daemon is down.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr run-action: %v", err), "Run 'pr-manager pr run-action --help' for usage")
	}
	if len(positional) != 2 {
		return actionUsageFail(c, "pr run-action", "a PRREF and an <action> are required")
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	// Liveness first (round-2 N3), then prepare once: the prompted
	// preview is the exact snapshot enqueued.
	if err := svc.CheckDaemonRunning(); err != nil {
		return c.failCore(err)
	}
	prepared, err := svc.PrepareActionRunForPR(ref, positional[1])
	if err != nil {
		return c.failCore(err)
	}
	confirmed := c.opts.yes
	if !confirmed && c.interactive && prepared.Confirm && !prepared.Skipped() {
		confirmed = c.promptConfirm(fmt.Sprintf("run action %q? %s", prepared.Name, prepared.Rendered))
	}
	receipt, err := svc.RunPreparedAction(prepared, confirmed)
	if err != nil {
		return c.failCore(err)
	}
	return printActionReceipt(c, receipt)
}
