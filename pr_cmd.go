package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"pr-manager/internal/core"
)

// `pr-manager pr ...` tracking writes (SPEC sections 10.2, 10.3, 10.6;
// Task 6), reads (pr list/show, SPEC sections 9.1, 10.5; Task 7, in
// pr_read_cmd.go) and GitHub writes (open/diff/re-request/approve/
// comment/merge, SPEC sections 11-12; Task 11, in pr_write_cmd.go).
// Thin CLI adapters over internal/core.

const prUsage = `Usage: pr-manager pr <list|show|add|untrack|move-feature|stack|mark|snooze|unsnooze|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|add-action|remove-action|list-actions|run-action|apply-defaults|open|diff|re-request|approve|comment|comments|reply|merge> [options]

Commands:
  list [--feature <name>] [--repo <owner/repo>] [--status <s>] [--open-only] [--require-fresh]
                                       List tracked PRs as a Feature > Repo > PR tree
  show <PRREF> [--require-fresh]       Show one tracked PR in full detail
  add <url>... --feature <name> [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[...]'] [--schedule '[...]'] [--self-reviewed] [--snooze <dur>|--snooze-until <ts>] [--skip-global-defaults]
                                       Add PR URL(s) to a feature (atomic; vars+marks land on every PR; JSON hooks/schedules land in the same transaction, strict duplicates; config.yaml defaults template copied at pr scope unless --skip-global-defaults; default stack determined from base branch, else 0)
  set-var <PRREF> <key> <value> [--as-list]  Set one PR var (same value = noop)
  unset-var <PRREF> <key>              Remove one PR var (missing = noop)
  list-vars <PRREF>                    List PR vars per scope (G / G+F / G+F+P)
  add-hook <PRREF> <event> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                        Append a PR hook action (identical action = noop)
  remove-hook <PRREF> <event> [--index N]
                                        Remove one PR hook (index required when >1)
  list-hooks <PRREF>                   List effective hooks per scope (global/feature/pr)
  add-schedule <PRREF> <name> --cron "<expr>" [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                         Add a named PR schedule with one initial action (existing name = exit 2)
  add-schedule-action <PRREF> <name> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                         Append an action to a PR schedule (identical action = noop)
  remove-schedule-action <PRREF> <name> [--index N]
                                         Remove one PR schedule action (index required when >1; last action rejected)
  remove-schedule <PRREF> <name>       Remove one PR schedule (absent = exit 2)
  list-schedules <PRREF>               List PR schedules with next-due + last slot
  add-action <PRREF> --name <action> --on pr (--command "<shell>" | --notify-body "<text>") [--confirm] [--timeout <s>] [--repo <repo>]
                                     Add a named custom action to this PR
  remove-action <PRREF> --name <action>  Remove the first PR action with that name
  list-actions <PRREF>                   List effective custom actions for this PR row
  run-action <PRREF> <action> [--yes]    Queue a named custom action (daemon runs it; confirm:true needs --yes)
  apply-defaults <PRREF>             Backfill config.yaml defaults template onto this PR (fill-missing only)
  untrack <PRREF> [--yes]                Stop tracking a PR (confirm-gated)
  move-feature <PRREF> --feature <name>  Move a PR to another feature
  stack <PRREF> <position>               Set stack position within feature+repo (0 = independent/unstacked)
  mark self-reviewed <PRREF> [--unset]   Mark/unmark self-reviewed
  mark team-asked <PRREF>                Mark team asked now
  snooze <PRREF> (--for <dur>|--until <RFC3339>)  Snooze reminders
  unsnooze <PRREF>                       Clear a snooze
  open <PRREF>                         Open the PR in the browser
  diff <PRREF> [--json]                Print the PR diff (raw, or JSON counts+patch)
  re-request <PRREF>                   Re-request review from current/past reviewers
  approve <PRREF> [--body <text>|--body-file <path>]   Approve the PR
  comment <PRREF> (--body <text>|--body-file <path>)   Comment on the PR
  comments <PRREF> [--json]              List live PR conversation (oldest first)
  reply <PRREF> --thread <id> (--body <text>|--body-file <path>)  Reply in a review thread
  merge <PRREF> [--method merge|squash|rebase] [--delete-branch] [--yes] [--override-stack]
                                       Merge the PR after live preflight (confirm-gated)

PRREF: full URL, <owner/repo>#<number>, or <number> with --repo <owner/repo>.
Global flags: --config-dir <path>, --json, --yes, --override-stack (merge only)
`

func (c *cli) cmdPR(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager pr: missing subcommand (list, show, add, apply-defaults, untrack, move-feature, stack, mark, snooze, unsnooze, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, add-action, remove-action, list-actions, run-action, open, diff, re-request, approve, comment, comments, reply, merge)", "Run 'pr-manager pr --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, prUsage)
		return 0
	case "list":
		return c.cmdPRList(args[1:])
	case "show":
		return c.cmdPRShow(args[1:])
	case "add":
		return c.cmdPRAdd(args[1:])
	case "untrack":
		return c.cmdPRUntrack(args[1:])
	case "move-feature":
		return c.cmdPRMoveFeature(args[1:])
	case "stack":
		return c.cmdPRStack(args[1:])
	case "mark":
		return c.cmdPRMark(args[1:])
	case "snooze":
		return c.cmdPRSnooze(args[1:])
	case "unsnooze":
		return c.cmdPRUnsnooze(args[1:])
	case "set-var":
		return c.cmdPRSetVar(args[1:])
	case "unset-var":
		return c.cmdPRUnsetVar(args[1:])
	case "list-vars":
		return c.cmdPRListVars(args[1:])
	case "add-hook":
		return c.cmdPRAddHook(args[1:])
	case "remove-hook":
		return c.cmdPRRemoveHook(args[1:])
	case "list-hooks":
		return c.cmdPRListHooks(args[1:])
	case "add-schedule":
		return c.cmdPRAddSchedule(args[1:])
	case "add-schedule-action":
		return c.cmdPRAddScheduleAction(args[1:])
	case "remove-schedule-action":
		return c.cmdPRRemoveScheduleAction(args[1:])
	case "remove-schedule":
		return c.cmdPRRemoveSchedule(args[1:])
	case "list-schedules":
		return c.cmdPRListSchedules(args[1:])
	case "add-action":
		return c.cmdPRAddAction(args[1:])
	case "remove-action":
		return c.cmdPRRemoveAction(args[1:])
	case "list-actions":
		return c.cmdPRListActions(args[1:])
	case "run-action":
		return c.cmdPRRunAction(args[1:])
	case "apply-defaults":
		return c.cmdPRApplyDefaults(args[1:])
	case "open":
		return c.cmdPROpen(args[1:])
	case "diff":
		return c.cmdPRDiff(args[1:])
	case "re-request":
		return c.cmdPRReRequest(args[1:])
	case "approve":
		return c.cmdPRApprove(args[1:])
	case "comment":
		return c.cmdPRComment(args[1:])
	case "comments":
		return c.cmdPRComments(args[1:])
	case "reply":
		return c.cmdPRReply(args[1:])
	case "merge":
		return c.cmdPRMerge(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr: unknown subcommand %q", args[0]), "Run 'pr-manager pr --help' for usage")
	}
}

func (c *cli) cmdPRAdd(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr add <url>... --feature <name> [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[{...}]'] [--schedule '[{...}]'] [--self-reviewed] [--snooze <dur>|--snooze-until <RFC3339>] [--config-dir <path>] [--json]\n\nAdd PR URL(s) to a feature atomically: all validate or none is added. --var/--as-list vars land on EVERY added PR; a URL already tracked in this feature is a noop-add that still receives the vars (reported as vars_applied per URL). --hook/--schedule take one strict JSON array each (one item per action; nested notify:{title,body}, fields mirror tracking.yaml; per-item \"scope\":\"pr\"|\"feature\", default pr) and land in the SAME transaction — any invalid or duplicate item (in-array or already present) fails the whole command with nothing written. --self-reviewed/--snooze/--snooze-until stamp every added PR. Stack: by default determined from the PR's base branch (stacked above a tracked sibling whose head branch is its base, else stack 0 independent). --stack 0 forces independent; --stack <n>=1 inserts at that 1-based position (single URL only). Unless --skip-global-defaults is given, the config.yaml defaults: template (hooks/schedules/vars/stamps) is copied onto each PR at pr scope in the same transaction, fill-missing with explicit flags winning (reported as defaults_applied; a same-feature already-tracked URL is then a noop-add); an invalid template fails the whole add. Unknown repos are appended to config.yaml with a warning.\n")
		return 0
	}
	rest, assignments, err := varAssignmentsFromArgs(args)
	if err != nil {
		return c.failVarParse(err, "pr add")
	}
	selfReviewed := false
	skipDefaults := false
	positional, values, err := parseCmdFlags(rest, map[string]bool{"feature": false, "stack": false, "hook": false, "schedule": false, "snooze": false, "snooze-until": false}, map[string]*bool{"self-reviewed": &selfReviewed, "skip-global-defaults": &skipDefaults})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr add: %v", err), "Run 'pr-manager pr add --help' for usage")
	}
	if len(positional) == 0 {
		return c.fail("usage_error", "pr-manager pr add: at least one PR URL is required", "Run 'pr-manager pr add --help' for usage")
	}
	stack, serr := stackFlagValue(values)
	if serr != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr add: --stack %v", serr), "Use --stack 0 for independent, a positive 1-based position (single URL), or omit --stack")
	}
	hookSpecs, bad := c.hookSpecsFromValues(values, "pr add")
	if bad != 0 {
		return bad
	}
	scheduleSpecs, bad := c.scheduleSpecsFromValues(values, "pr add")
	if bad != 0 {
		return bad
	}
	snoozeFor, snoozeUntil, bad := c.snoozeFlagsFromValues(values, "pr add")
	if bad != 0 {
		return bad
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	_, hookPresent := values["hook"]
	_, schedulePresent := values["schedule"]
	result, err := svc.AddPRsWithOptions(singleValue(values, "feature"), positional, core.AddPRsOptions{
		Vars: assignments, Stack: stack, Hooks: hookSpecs, Schedules: scheduleSpecs,
		SelfReviewed: selfReviewed, SnoozeFor: snoozeFor, SnoozeUntil: snoozeUntil,
		StrictAdd: hookPresent || schedulePresent, WithDefaults: !skipDefaults,
	})
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{}
	for _, pr := range result.Added {
		lines = append(lines, fmt.Sprintf("Added %s to feature %q", formatPRLine(pr), result.Feature))
	}
	if len(result.VarsApplied) > 0 {
		urls := make([]string, 0, len(result.VarsApplied))
		for u := range result.VarsApplied {
			urls = append(urls, u)
		}
		sort.Strings(urls)
		for _, u := range urls {
			lines = append(lines, fmt.Sprintf("vars applied to %s: %s", u, strings.Join(result.VarsApplied[u], ", ")))
		}
	}
	lines = append(lines, appliedSummaryLines(result.Feature, result.HooksApplied, result.SchedulesApplied)...)
	lines = append(lines, defaultsSummaryLines(result.DefaultsApplied)...)
	return c.printSuccess(result, result.Warnings, lines...)
}

// snoozeFlagsFromValues parses the one-command --snooze /
// --snooze-until flags shared by pr add and feature create
// (issue #4). Exactly one may be given; both absent = no snooze.
func (c *cli) snoozeFlagsFromValues(values map[string][]string, cmdName string) (*time.Duration, *time.Time, int) {
	// Presence-keyed (review M3): an empty value (--snooze=) is
	// present and fails parsing below, never silently absent.
	rawFor := singleValue(values, "snooze")
	rawUntil := singleValue(values, "snooze-until")
	_, hasFor := values["snooze"]
	_, hasUntil := values["snooze-until"]
	if hasFor && hasUntil {
		return nil, nil, c.fail("usage_error",
			fmt.Sprintf("pr-manager %s: pass exactly one of --snooze <dur> or --snooze-until <RFC3339>", cmdName),
			fmt.Sprintf("Run 'pr-manager %s --help' for usage", cmdName))
	}
	if hasFor {
		d, derr := core.ParseDuration(rawFor)
		if derr != nil {
			return nil, nil, c.fail("invalid_duration", derr.Error(), "Use e.g. --snooze 30m, --snooze 24h, --snooze 2d, --snooze 1h30m")
		}
		return &d, nil, 0
	}
	if hasUntil {
		t, terr := time.Parse(time.RFC3339Nano, rawUntil)
		if terr != nil {
			return nil, nil, c.fail("invalid_snooze", fmt.Sprintf("invalid --snooze-until %q: %v", rawUntil, terr), "Use RFC3339, e.g. 2026-12-13T09:00:00Z")
		}
		return nil, &t, 0
	}
	return nil, nil, 0
}

// stackFlagValue parses the optional --stack <n> flag shared by
// pr add and feature create. Absent = nil (determine from base
// branch); 0 = independent; >=1 = explicit 1-based position.
func stackFlagValue(values map[string][]string) (*int, error) {
	raw := singleValue(values, "stack")
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return nil, fmt.Errorf("%q is not an integer", raw)
	}
	return &n, nil
}

func (c *cli) cmdPRUntrack(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr untrack <PRREF> [--repo <owner/repo>] [--yes] [--config-dir <path>] [--json]\n\nStop tracking a PR (confirm-gated; GitHub untouched).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr untrack: %v", err), "Run 'pr-manager pr untrack --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr untrack: exactly one PRREF is required", "Run 'pr-manager pr untrack --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	peek, err := svc.Resolve(ref)
	if err != nil {
		return c.failCore(err)
	}
	confirmed := c.opts.yes
	if !confirmed && c.interactive {
		confirmed = c.promptConfirm(fmt.Sprintf("Untrack %s from feature %q? GitHub is not touched.", peek.PR.URL, peek.Feature))
	}
	result, err := svc.UntrackPR(ref, confirmed)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, result.Warnings,
		fmt.Sprintf("Untracked %s from feature %q", result.PR.URL, result.PR.Feature))
}

func (c *cli) cmdPRMoveFeature(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr move-feature <PRREF> --feature <name> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nMove a PR to another feature, preserving its manual flags.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"feature": false, "repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr move-feature: %v", err), "Run 'pr-manager pr move-feature --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr move-feature: exactly one PRREF is required", "Run 'pr-manager pr move-feature --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	result, err := svc.MovePR(ref, singleValue(values, "feature"))
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Moved %s from feature %q to %q (stack %d)", result.PR.URL, result.FromFeature, result.ToFeature, result.PR.Stack)
	if result.Noop {
		line = fmt.Sprintf("%s is already in feature %q (no change)", result.PR.URL, result.ToFeature)
	}
	return c.printSuccess(result, result.Warnings, line)
}

func (c *cli) cmdPRStack(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr stack <PRREF> <position> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nSet a PR's 1-based stack position within its feature+repo. Position 0 unstacks the PR (independent: stack 0, never blocks, never blocked); a positive position on an independent PR re-enters it into the numbering.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr stack: %v", err), "Run 'pr-manager pr stack --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr stack: a PRREF and a position are required", "Run 'pr-manager pr stack --help' for usage")
	}
	position, err := strconv.Atoi(positional[1])
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr stack: position %q is not an integer", positional[1]), "Positions are 1-based within the feature+repo group; 0 unstacks the PR")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	result, err := svc.SetStack(ref, position)
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Set stack of %s to %d", result.PR.URL, result.PR.Stack)
	if result.Noop {
		line = fmt.Sprintf("%s is already at stack %d (no change)", result.PR.URL, result.PR.Stack)
	}
	return c.printSuccess(result, result.Warnings, line)
}

func (c *cli) cmdPRMark(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager pr mark: missing mark name (self-reviewed, team-asked)", "Run 'pr-manager pr mark --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, "Usage: pr-manager pr mark <self-reviewed|team-asked> <PRREF> [options]\n\n  self-reviewed [--unset] [--repo <owner/repo>]\n  team-asked [--repo <owner/repo>]\n")
		return 0
	case "self-reviewed":
		return c.cmdPRMarkSelfReviewed(args[1:])
	case "team-asked":
		return c.cmdPRMarkTeamAsked(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr mark: unknown mark %q (self-reviewed, team-asked)", args[0]), "Run 'pr-manager pr mark --help' for usage")
	}
}

func (c *cli) cmdPRMarkSelfReviewed(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr mark self-reviewed <PRREF> [--unset] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nMark a PR self-reviewed (or clear it with --unset).\n")
		return 0
	}
	unset := false
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{"unset": &unset})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr mark self-reviewed: %v", err), "Run 'pr-manager pr mark self-reviewed --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr mark self-reviewed: exactly one PRREF is required", "Run 'pr-manager pr mark self-reviewed --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	result, err := svc.MarkSelfReviewed(ref, unset)
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Marked %s self-reviewed", result.PR.URL)
	if unset {
		line = fmt.Sprintf("Cleared self-reviewed on %s", result.PR.URL)
	}
	if result.Noop {
		if unset {
			line = fmt.Sprintf("%s is not marked self-reviewed (no change)", result.PR.URL)
		} else {
			line = fmt.Sprintf("%s is already self-reviewed (no change)", result.PR.URL)
		}
	}
	return c.printSuccess(result, result.Warnings, line)
}

func (c *cli) cmdPRMarkTeamAsked(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr mark team-asked <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nMark team asked now (sets team_asked_at).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr mark team-asked: %v", err), "Run 'pr-manager pr mark team-asked --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr mark team-asked: exactly one PRREF is required", "Run 'pr-manager pr mark team-asked --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	result, err := svc.MarkTeamAsked(ref)
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Marked team asked on %s", result.PR.URL)
	if result.Noop {
		line = fmt.Sprintf("%s was already marked team-asked within the last minute (no change)", result.PR.URL)
	}
	return c.printSuccess(result, result.Warnings, line)
}

func (c *cli) cmdPRSnooze(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr snooze <PRREF> (--for <dur>|--until <RFC3339>) [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nSnooze reminders for a PR. Durations: 30m, 24h, 2d, 1w, 1h30m.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "for": false, "until": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr snooze: %v", err), "Run 'pr-manager pr snooze --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr snooze: exactly one PRREF is required", "Run 'pr-manager pr snooze --help' for usage")
	}
	forDur, untilRaw := singleValue(values, "for"), singleValue(values, "until")
	if (forDur == "") == (untilRaw == "") {
		return c.fail("usage_error", "pr-manager pr snooze: pass exactly one of --for <dur> or --until <RFC3339>", "Run 'pr-manager pr snooze --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	var result core.PRResult
	if forDur != "" {
		d, derr := core.ParseDuration(forDur)
		if derr != nil {
			return c.fail("invalid_duration", derr.Error(), "Use e.g. --for 30m, --for 24h, --for 2d, --for 1w or --for 1h30m")
		}
		result, err = svc.SnoozeFor(ref, d)
	} else {
		until, terr := time.Parse(time.RFC3339Nano, untilRaw)
		if terr != nil {
			return c.fail("invalid_snooze", fmt.Sprintf("invalid --until %q: %v", untilRaw, terr), "Use RFC3339, e.g. 2026-12-13T09:00:00Z")
		}
		result, err = svc.SnoozeUntil(ref, until)
	}
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Snoozed %s until %s", result.PR.URL, result.PR.SnoozedUntil.UTC().Format(time.RFC3339))
	if result.Noop {
		line = fmt.Sprintf("%s is already snoozed until %s (no change)", result.PR.URL, result.PR.SnoozedUntil.UTC().Format(time.RFC3339))
	}
	return c.printSuccess(result, result.Warnings, line)
}

func (c *cli) cmdPRUnsnooze(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr unsnooze <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nClear a PR's snooze.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr unsnooze: %v", err), "Run 'pr-manager pr unsnooze --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr unsnooze: exactly one PRREF is required", "Run 'pr-manager pr unsnooze --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	result, err := svc.Unsnooze(ref)
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Unsnoozed %s", result.PR.URL)
	if result.Noop {
		line = fmt.Sprintf("%s is not snoozed (no change)", result.PR.URL)
	}
	return c.printSuccess(result, result.Warnings, line)
}
