package main

import (
	"fmt"
	"sort"
	"strings"
)

// Shell completion (Task 15): `pr-manager completion <bash|zsh|fish>`
// prints a static script generated from the single command-spec table
// below. The table enumerates the real command surface (SPEC section
// 10.2 plus the `--help` texts): top-level commands, their subcommands
// (including `pr mark <self-reviewed|team-asked>`), and the principal
// flags each command actually accepts. No flag is offered for a
// command that does not parse it.

type completionNode struct {
	path        string   // space-separated command path; "" is the root
	words       []string // subcommand words offered at this path
	flags       []string // flags offered at this path (principal + common globals)
	desc        string   // one-line description (Task 16 `commands` catalog)
	args        string   // positional arguments as actually parsed ("" = none)
	effect      string   // group|read|local-write|github-write|local-action
	requiresYes bool     // parsing actually gates on --yes/interactive confirm
}

var completionGlobalFlags = []string{"--config-dir", "--json", "--help"}

func withGlobals(extra ...string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, f := range append(append([]string{}, extra...), completionGlobalFlags...) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

var completionSpec = []completionNode{
	{path: "", words: []string{"feature", "pr", "daemon", "config", "hooks", "notifications", "doctor", "completion", "commands", "skills", "agent", "version", "help"},
		flags: []string{"--help", "--version", "--config-dir", "--json", "--yes"},
		desc:  "No subcommand launches the TUI; with a subcommand, dispatch it", args: "", effect: "local-action"},
	{path: "feature", words: []string{"create", "list", "show", "archive", "unarchive", "set-on-merged", "set-var", "unset-var", "list-vars", "add-hook", "remove-hook", "list-hooks", "add-schedule", "add-schedule-action", "remove-schedule-action", "remove-schedule", "list-schedules", "add-action", "remove-action", "list-actions", "run-action", "apply-defaults"}, flags: withGlobals(),
		desc: "Manage features", effect: "group"},
	{path: "feature set-on-merged", flags: withGlobals(),
		desc: "Set merged-PR handling for a feature: keep (default) or remove the PR entry after pr_merged hooks run (same value = noop)", args: "<name> keep|remove", effect: "local-write"},
	{path: "feature create", flags: withGlobals("--add", "--var", "--as-list", "--stack", "--hook", "--schedule", "--self-reviewed", "--snooze", "--snooze-until", "--on-merged", "--skip-global-defaults", "--icon", "--color"),
		desc: "Create a feature or upsert-merge into an existing one (archived = exit 2), optionally adding PR URLs atomically (--add, repeatable), vars (--var/--as-list), JSON hooks/schedules (--hook/--schedule '[...]', scope defaults to feature), and marks (--self-reviewed, --snooze/--snooze-until); config.yaml defaults template copied at pr scope unless --skip-global-defaults; stack determined from base branches by default (--stack 0 = independent, --stack n>=1 single --add only)", args: "<name>", effect: "local-write"},
	{path: "feature set-var", flags: withGlobals("--as-list"),
		desc: "Set one feature var (scalar; --as-list comma-splits; same value = noop)", args: "<name> <key> <value>", effect: "local-write"},
	{path: "feature unset-var", flags: withGlobals(),
		desc: "Remove one feature var (missing key = noop)", args: "<name> <key>", effect: "local-write"},
	{path: "feature list-vars", flags: withGlobals(),
		desc: "List feature vars per scope (G / G+F effective, winning scope per key)", args: "<name>", effect: "read"},
	{path: "feature add-hook", flags: withGlobals("--command", "--notify-body", "--notify-title", "--mode", "--timeout"),
		desc: "Append a feature hook action (--command XOR --notify-body/--notify-title) for an event (identical action = noop; feature events need --mode feature)", args: "<name> <event>", effect: "local-write"},
	{path: "feature remove-hook", flags: withGlobals("--index"),
		desc: "Remove one feature hook for an event (--index 0-based, required when >1)", args: "<name> <event>", effect: "local-write"},
	{path: "feature list-hooks", flags: withGlobals(),
		desc: "List effective feature hooks per scope (global/feature)", args: "<name>", effect: "read"},
	{path: "feature add-schedule", flags: withGlobals("--cron", "--tz", "--expiry", "--timeout", "--command", "--notify-body", "--notify-title", "--mode", "--actions"),
		desc: "Add a named feature schedule with one initial action (--command XOR --notify-body/--notify-title) or many via --actions '[...]' JSON (not both; existing name = exit 2; --mode feature default omitted, per_pr stored)", args: "<name> <sname>", effect: "local-write"},
	{path: "feature add-schedule-action", flags: withGlobals("--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Append an action to a feature schedule (--command XOR --notify-body/--notify-title; identical action = noop; unknown schedule = exit 2)", args: "<name> <sname>", effect: "local-write"},
	{path: "feature remove-schedule-action", flags: withGlobals("--index"),
		desc: "Remove one feature schedule action (--index 0-based, optional iff 1 action, required when >1; last action rejected)", args: "<name> <sname>", effect: "local-write"},
	{path: "feature remove-schedule", flags: withGlobals(),
		desc: "Remove one named feature schedule (absent name = exit 2)", args: "<name> <sname>", effect: "local-write"},
	{path: "feature list-schedules", flags: withGlobals(),
		desc: "List feature schedules with next-due and last fired slot", args: "<name>", effect: "read"},
	{path: "feature list", flags: withGlobals("--archived"),
		desc: "List features (archived only with --archived)", effect: "read"},
	{path: "feature show", flags: withGlobals(),
		desc: "Show a feature and its tracked PRs", args: "<name>", effect: "read"},
	{path: "feature archive", flags: withGlobals("--yes"),
		desc: "Archive a feature (confirm-gated)", args: "<name>", effect: "local-write", requiresYes: true},
	{path: "feature unarchive", flags: withGlobals(),
		desc: "Unarchive a feature", args: "<name>", effect: "local-write"},
	{path: "pr", words: []string{"list", "show", "add", "untrack", "move-feature", "stack", "mark", "snooze", "unsnooze", "set-var", "unset-var", "list-vars", "add-hook", "remove-hook", "list-hooks", "add-schedule", "add-schedule-action", "remove-schedule-action", "remove-schedule", "list-schedules", "add-action", "remove-action", "list-actions", "run-action", "apply-defaults", "open", "diff", "re-request", "approve", "comment", "comments", "reply", "merge"}, flags: withGlobals(),
		desc: "Track and act on PRs", effect: "group"},
	{path: "pr set-var", flags: withGlobals("--repo", "--as-list"),
		desc: "Set one PR var (scalar; --as-list comma-splits; same value = noop)", args: "<PRREF> <key> <value>", effect: "local-write"},
	{path: "pr unset-var", flags: withGlobals("--repo"),
		desc: "Remove one PR var (missing key = noop)", args: "<PRREF> <key>", effect: "local-write"},
	{path: "pr list-vars", flags: withGlobals("--repo"),
		desc: "List PR vars per scope (G / G+F / G+F+P effective, winning scope per key)", args: "<PRREF>", effect: "read"},
	{path: "pr add-hook", flags: withGlobals("--repo", "--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Append a PR hook action (--command XOR --notify-body/--notify-title) for a PR event (identical action = noop; feature events/schedule_due rejected)", args: "<PRREF> <event>", effect: "local-write"},
	{path: "pr remove-hook", flags: withGlobals("--repo", "--index"),
		desc: "Remove one PR hook for an event (--index 0-based, required when >1)", args: "<PRREF> <event>", effect: "local-write"},
	{path: "pr list-hooks", flags: withGlobals("--repo"),
		desc: "List effective PR hooks per scope (global/feature/pr)", args: "<PRREF>", effect: "read"},
	{path: "pr add-schedule", flags: withGlobals("--repo", "--cron", "--tz", "--expiry", "--timeout", "--command", "--notify-body", "--notify-title", "--actions"),
		desc: "Add a named PR schedule with one initial action (--command XOR --notify-body/--notify-title) or many via --actions '[...]' JSON (not both; existing name = exit 2; no --mode)", args: "<PRREF> <name>", effect: "local-write"},
	{path: "pr add-schedule-action", flags: withGlobals("--repo", "--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Append an action to a PR schedule (--command XOR --notify-body/--notify-title; identical action = noop; unknown schedule = exit 2)", args: "<PRREF> <name>", effect: "local-write"},
	{path: "pr remove-schedule-action", flags: withGlobals("--repo", "--index"),
		desc: "Remove one PR schedule action (--index 0-based, optional iff 1 action, required when >1; last action rejected)", args: "<PRREF> <name>", effect: "local-write"},
	{path: "pr remove-schedule", flags: withGlobals("--repo"),
		desc: "Remove one named PR schedule (absent name = exit 2)", args: "<PRREF> <name>", effect: "local-write"},
	{path: "pr list-schedules", flags: withGlobals("--repo"),
		desc: "List PR schedules with next-due and last fired slot", args: "<PRREF>", effect: "read"},
	{path: "pr list", flags: withGlobals("--feature", "--repo", "--status", "--open-only", "--require-fresh"),
		desc: "List tracked PRs as a Feature > Repo > PR tree; --require-fresh exits 5 when stale", effect: "read"},
	{path: "pr show", flags: withGlobals("--repo", "--require-fresh"),
		desc: "Show one tracked PR in full detail; --require-fresh exits 5 when stale", args: "<PRREF>", effect: "read"},
	{path: "pr add", flags: withGlobals("--feature", "--var", "--as-list", "--stack", "--hook", "--schedule", "--self-reviewed", "--snooze", "--snooze-until", "--skip-global-defaults"),
		desc: "Add PR URL(s) to a feature atomically (all validate or none is added); --var/--as-list vars land on every PR; JSON hooks/schedules (--hook/--schedule '[...]', scope defaults to pr, \"feature\" allowed) and marks (--self-reviewed, --snooze/--snooze-until) land in the same transaction; config.yaml defaults template copied at pr scope unless --skip-global-defaults (fill-missing, explicit wins); stack determined from base branch by default (--stack 0 = independent, --stack n>=1 single URL only)", args: "<url>...", effect: "local-write"},
	{path: "pr untrack", flags: withGlobals("--repo", "--yes"),
		desc: "Stop tracking a PR (confirm-gated; GitHub untouched)", args: "<PRREF>", effect: "local-write", requiresYes: true},
	{path: "pr move-feature", flags: withGlobals("--feature", "--repo"),
		desc: "Move a PR to another feature, preserving its manual flags", args: "<PRREF>", effect: "local-write"},
	{path: "pr stack", flags: withGlobals("--repo"),
		desc: "Set a PR's 1-based stack position within its feature+repo (0 = independent/unstacked)", args: "<PRREF> <position>", effect: "local-write"},
	{path: "pr mark", words: []string{"self-reviewed", "team-asked"}, flags: withGlobals("--repo"),
		desc: "Set manual flags GitHub cannot know", effect: "group"},
	{path: "pr mark self-reviewed", flags: withGlobals("--repo", "--unset"),
		desc: "Mark a PR self-reviewed, or clear it with --unset", args: "<PRREF>", effect: "local-write"},
	{path: "pr mark team-asked", flags: withGlobals("--repo"),
		desc: "Mark team asked now (sets team_asked_at; resets the reminder clock)", args: "<PRREF>", effect: "local-write"},
	{path: "pr snooze", flags: withGlobals("--repo", "--for", "--until"),
		desc: "Snooze reminders for a PR (--for <dur> or --until <RFC3339>; waiting time is preserved)", args: "<PRREF>", effect: "local-write"},
	{path: "pr unsnooze", flags: withGlobals("--repo"),
		desc: "Clear a PR's snooze", args: "<PRREF>", effect: "local-write"},
	{path: "pr open", flags: withGlobals("--repo"),
		desc: "Open the PR in the browser (gh pr view --web)", args: "<PRREF>", effect: "local-action"},
	{path: "pr diff", flags: withGlobals("--repo"),
		desc: "Print the PR diff (gh pr diff; raw patch in text, JSON counts+patch with --json)", args: "<PRREF>", effect: "local-action"},
	{path: "pr re-request", flags: withGlobals("--repo"),
		desc: "Re-request review from current reviewers, falling back to past reviewers", args: "<PRREF>", effect: "github-write"},
	{path: "pr approve", flags: withGlobals("--repo", "--body", "--body-file"),
		desc: "Approve the PR (gh pr review --approve; body optional, via temp --body-file)", args: "<PRREF>", effect: "github-write"},
	{path: "pr comment", flags: withGlobals("--repo", "--body", "--body-file"),
		desc: "Comment on the PR (gh pr review --comment; --body or --body-file required)", args: "<PRREF>", effect: "github-write"},
	{path: "pr comments", flags: withGlobals("--repo"),
		desc: "List the live PR conversation (comments, reviews, review threads) oldest first; thread ids here feed pr reply (read-only)", args: "<PRREF>", effect: "read"},
	{path: "pr reply", flags: withGlobals("--repo", "--thread", "--body", "--body-file"),
		desc: "Reply inside a review thread (thread ids from pr comments --json; --body or --body-file required)", args: "<PRREF> --thread <id>", effect: "github-write"},
	{path: "pr merge", flags: withGlobals("--repo", "--method", "--delete-branch", "--yes", "--override-stack"),
		desc: "Merge the PR after live preflight (hard blocks never overridable; confirm-gated)", args: "<PRREF>", effect: "github-write", requiresYes: true},
	{path: "feature add-action", flags: withGlobals("--name", "--on", "--confirm", "--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Add a named custom action to a feature entry (--on pr fires on this feature's PR rows, --on feature on its feature row; identical = noop, different same-name = exit 2; plants a daemon-executed command)", args: "<name>", effect: "local-write"},
	{path: "feature remove-action", flags: withGlobals("--name"),
		desc: "Remove the first feature action with --name (last removal deletes the actions block)", args: "<name>", effect: "local-write"},
	{path: "feature list-actions", flags: withGlobals(),
		desc: "List the effective custom actions for a feature row (winning level marked)", args: "<name>", effect: "read"},
	{path: "feature run-action", flags: withGlobals("--yes"),
		desc: "Queue a named custom action for a feature row (daemon runs it in the background); CONDITIONALLY confirm-gated: a confirm:true winning action requires --yes (exit 4 confirmation_required, rendered command in hint); exit 2 daemon_not_running when the daemon is down", args: "<name> <action>", effect: "local-action"},
	{path: "feature apply-defaults", flags: withGlobals(),
		desc: "Backfill the config.yaml defaults template onto every PR of this feature (fill-missing only; second run is a noop; archived = exit 2)", args: "<name>", effect: "local-write"},
	{path: "pr add-action", flags: withGlobals("--repo", "--name", "--on", "--confirm", "--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Add a named custom action to a PR entry (--on pr only; identical = noop, different same-name = exit 2; plants a daemon-executed command)", args: "<PRREF>", effect: "local-write"},
	{path: "pr remove-action", flags: withGlobals("--repo", "--name"),
		desc: "Remove the first PR action with --name (last removal deletes the actions block)", args: "<PRREF>", effect: "local-write"},
	{path: "pr list-actions", flags: withGlobals("--repo"),
		desc: "List the effective custom actions for a PR row (winning level marked)", args: "<PRREF>", effect: "read"},
	{path: "pr run-action", flags: withGlobals("--repo", "--yes"),
		desc: "Queue a named custom action for a PR row (daemon runs it in the background); CONDITIONALLY confirm-gated: a confirm:true winning action requires --yes (exit 4 confirmation_required, rendered command in hint); exit 2 daemon_not_running when the daemon is down", args: "<PRREF> <action>", effect: "local-action"},
	{path: "pr apply-defaults", flags: withGlobals("--repo"),
		desc: "Backfill the config.yaml defaults template onto one PR (fill-missing only; second run is a noop; archived feature = exit 2)", args: "<PRREF>", effect: "local-write"},
	{path: "daemon", words: []string{"run", "install", "uninstall", "restart", "status", "poll"}, flags: withGlobals(),
		desc: "Background poll loop and launchd service", effect: "group"},
	{path: "daemon run", flags: withGlobals(),
		desc: "Run the foreground poll loop (SIGUSR1 polls now; single-instance via daemon.pid)", effect: "local-action"},
	{path: "daemon install", flags: withGlobals(),
		desc: "Write the launchd plist (capturing PATH) and load the daemon; idempotent", effect: "local-write"},
	{path: "daemon uninstall", flags: withGlobals(),
		desc: "Unload the launchd service and remove the plist (tolerant if absent)", effect: "local-write"},
	{path: "daemon restart", flags: withGlobals(),
		desc: "Restart the loaded daemon with launchctl kickstart -k", effect: "local-action"},
	{path: "daemon status", flags: withGlobals(),
		desc: "Report loaded state, PID, plist PATH, last poll/error, next-poll estimate, and soonest next_schedule (absent when no schedule can fire)", effect: "read"},
	{path: "daemon poll", flags: withGlobals(),
		desc: "Queue an immediate poll on the running daemon (SIGUSR1 to daemon.pid PID; async, exits 2 daemon_not_running when absent)", effect: "local-action"},
	{path: "config", words: []string{"init", "validate", "path", "set-var", "unset-var", "list-vars", "add-action", "remove-action", "list-actions", "defaults"}, flags: withGlobals(),
		desc: "Manage config.yaml", effect: "group"},
	{path: "config set-var", flags: withGlobals("--as-list"),
		desc: "Set one global var in config.yaml (scalar; --as-list comma-splits; same value = noop)", args: "<key> <value>", effect: "local-write"},
	{path: "config unset-var", flags: withGlobals(),
		desc: "Remove one global var (missing key = noop; last removal deletes vars:)", args: "<key>", effect: "local-write"},
	{path: "config list-vars", flags: withGlobals(),
		desc: "List the global vars in config.yaml", effect: "read"},
	{path: "config init", flags: withGlobals("--force"),
		desc: "Write starter config.yaml (hooks commented out; --force overwrites)", effect: "local-write"},
	{path: "config validate", flags: withGlobals("--strict"),
		desc: "Validate config.yaml (--strict makes unknown keys errors, exit 2)", effect: "read"},
	{path: "config path", flags: withGlobals(),
		desc: "Print the resolved config.yaml path", effect: "read"},
	{path: "config add-action", flags: withGlobals("--name", "--on", "--confirm", "--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Add a global named custom action to config.yaml (--on pr|feature; identical = noop, different same-name = exit 2; plants a daemon-executed command)", args: "", effect: "local-write"},
	{path: "config remove-action", flags: withGlobals("--name"),
		desc: "Remove the first global action with --name (last removal deletes the actions block)", args: "", effect: "local-write"},
	{path: "config list-actions", flags: withGlobals("--on"),
		desc: "List global custom actions for --on rows (default pr)", args: "", effect: "read"},
	{path: "config defaults", words: []string{"add-hook", "add-hooks", "remove-hook", "list-hooks", "add-schedule", "add-schedules", "add-schedule-action", "remove-schedule-action", "remove-schedule", "list-schedules", "set-var", "set-vars", "unset-var", "list-vars"}, flags: withGlobals(),
		desc: "Manage the PR-shaped defaults: template block in config.yaml (copied onto PRs at CLI add time; never fires by itself)", effect: "group"},
	{path: "config defaults add-hook", flags: withGlobals("--command", "--notify-body", "--notify-title", "--timeout", "--mode"),
		desc: "Append one PR-shaped hook to the defaults template (--mode rejected; identical hook = noop)", args: "<event>", effect: "local-write"},
	{path: "config defaults add-hooks", flags: withGlobals("--hooks"),
		desc: "Bulk-add hooks to the defaults template from one strict JSON array (atomic; strict duplicates)", args: "", effect: "local-write"},
	{path: "config defaults remove-hook", flags: withGlobals("--index"),
		desc: "Remove one defaults template hook (--index 0-based, required when >1)", args: "<event>", effect: "local-write"},
	{path: "config defaults list-hooks", flags: withGlobals(),
		desc: "List the defaults template hooks", args: "", effect: "read"},
	{path: "config defaults add-schedule", flags: withGlobals("--cron", "--tz", "--expiry", "--timeout", "--command", "--notify-body", "--notify-title", "--actions"),
		desc: "Add one PR-shaped schedule to the defaults template (existing name = exit 2; no --mode)", args: "<name>", effect: "local-write"},
	{path: "config defaults add-schedules", flags: withGlobals("--schedules"),
		desc: "Bulk-add schedules to the defaults template from one strict JSON array (atomic; duplicate name = exit 2)", args: "", effect: "local-write"},
	{path: "config defaults add-schedule-action", flags: withGlobals("--command", "--notify-body", "--notify-title", "--timeout"),
		desc: "Append an action to a defaults template schedule (identical action = noop; unknown schedule = exit 2)", args: "<name>", effect: "local-write"},
	{path: "config defaults remove-schedule-action", flags: withGlobals("--index"),
		desc: "Remove one action from a defaults template schedule (last action rejected)", args: "<name>", effect: "local-write"},
	{path: "config defaults remove-schedule", flags: withGlobals(),
		desc: "Remove one defaults template schedule (absent name = exit 2)", args: "<name>", effect: "local-write"},
	{path: "config defaults list-schedules", flags: withGlobals(),
		desc: "List the defaults template schedules", args: "", effect: "read"},
	{path: "config defaults set-var", flags: withGlobals("--as-list"),
		desc: "Upsert one defaults template var (scalar; --as-list comma-splits; same value = noop)", args: "<key> <value>", effect: "local-write"},
	{path: "config defaults set-vars", flags: withGlobals("--vars"),
		desc: "Bulk-upsert defaults template vars from one strict JSON array of {key, value[, as_list]} (atomic)", args: "", effect: "local-write"},
	{path: "config defaults unset-var", flags: withGlobals(),
		desc: "Remove one defaults template var (missing key = noop)", args: "<key>", effect: "local-write"},
	{path: "config defaults list-vars", flags: withGlobals(),
		desc: "List the defaults template vars", args: "", effect: "read"},
	{path: "hooks", words: []string{"list", "test", "log"}, flags: withGlobals(),
		desc: "Inspect owner-configured event hooks and the action log", effect: "group"},
	{path: "hooks list", flags: withGlobals(),
		desc: "List configured hook events and their commands in full", effect: "read"},
	{path: "hooks test", flags: withGlobals("--pr", "--repo", "--feature", "--scope", "--execute"),
		desc: "Render an event's hook commands, or one schedule's command via 'schedule <name>' (--pr PR event/schedule or --feature pure feature context; --scope filters event form, rejected for schedule form; --execute runs them, requires owner ask)", args: "<event>|schedule <name>", effect: "local-action"},
	{path: "hooks log", flags: withGlobals("--pr", "--repo", "--scope", "--feature", "--tail"),
		desc: "Print the last N actions.log entries (live file only, default tail 20; --scope/--feature filter)", effect: "read"},
	{path: "notifications", words: []string{"list"}, flags: withGlobals(),
		desc: "Notification history", effect: "group"},
	{path: "notifications list", flags: withGlobals(),
		desc: "List successfully fired notifications in the retention window (newest first, live actions.log only)", effect: "read"},
	{path: "doctor", flags: withGlobals(),
		desc: "Check gh presence/auth, config validity, and the launchd plist PATH", effect: "read"},
	{path: "completion", words: []string{"bash", "zsh", "fish"}, flags: []string{"--help"},
		args: "<bash|zsh|fish>", desc: "Print a static shell completion script", effect: "read"},
	{path: "commands", flags: withGlobals(),
		desc: "Print the machine-readable catalog of every command, flag, effect, and exit code", effect: "read"},
	{path: "skills", words: []string{"list", "search", "read", "add"}, flags: withGlobals(),
		desc: "Built-in step-by-step agent skills (embedded; no MCP server)", effect: "group"},
	{path: "skills list", flags: withGlobals(),
		desc: "List built-in skills (name and description only; no content)", effect: "read"},
	{path: "skills search", flags: withGlobals(),
		desc: "Search skills by keywords (ALL must match; zero hits is an empty list, exit 0)", args: "<keyword>...", effect: "read"},
	{path: "skills read", flags: withGlobals(),
		desc: "Read one built-in skill in full", args: "<name>", effect: "read"},
	{path: "skills add", flags: withGlobals("--dir", "--force"),
		desc: "Copy a built-in skill to <skills-root>/<name>/SKILL.md (--force overwrites)", args: "<name>", effect: "local-write"},
	{path: "agent", words: []string{"setup"}, flags: withGlobals(),
		desc: "Install the agent-setup snippet into AGENTS.md/CLAUDE.md", effect: "group"},
	{path: "agent setup", flags: withGlobals("--file", "--dry-run"),
		desc: "Install/update the pr-manager block in ./AGENTS.md (or --file); idempotent, markers preserved", effect: "local-write"},
	{path: "version", flags: []string{"--help"},
		desc: "Show the pr-manager version", effect: "read"},
	{path: "help", flags: []string{"--help"},
		desc: "Show top-level usage help", effect: "read"},
}

// flagTakesValue is the single takes_value table for the `commands`
// catalog (Task 16): every flag offered anywhere in completionSpec
// appears here, accurate against the real parsers in cli.go
// (splitGlobalFlags, parseCmdFlags) and each command's
// parseBoolFlags call. A flag not listed takes no value.
var flagTakesValue = map[string]bool{
	"--add":                  true,
	"--archived":             false,
	"--as-list":              true,
	"--body":                 true,
	"--body-file":            true,
	"--config-dir":           true,
	"--delete-branch":        false,
	"--dir":                  true,
	"--dry-run":              false,
	"--execute":              false,
	"--feature":              true,
	"--file":                 true,
	"--for":                  true,
	"--force":                false,
	"--help":                 false,
	"--json":                 false,
	"--method":               true,
	"--open-only":            false,
	"--override-stack":       false,
	"--pr":                   true,
	"--repo":                 true,
	"--require-fresh":        false,
	"--stack":                true,
	"--on-merged":            true,
	"--status":               true,
	"--strict":               false,
	"--tail":                 true,
	"--unset":                false,
	"--until":                true,
	"--command":              true,
	"--actions":              true,
	"--hook":                 true,
	"--hooks":                true,
	"--schedules":            true,
	"--vars":                 true,
	"--skip-global-defaults": false,
	"--schedule":             true,
	"--snooze":               true,
	"--snooze-until":         true,
	"--self-reviewed":        false,
	"--notify-body":          true,
	"--notify-title":         true,
	"--cron":                 true,
	"--expiry":               true,
	"--index":                true,
	"--tz":                   true,
	"--mode":                 true,
	"--scope":                true,
	"--timeout":              true,
	"--var":                  true,
	"--color":                true,
	"--icon":                 true,
	"--thread":               true,
	"--name":                 true,
	"--on":                   true,
	"--confirm":              false,
	"--version":              false,
	"--yes":                  false,
}

// flagTakesValueFor reports whether flag (with leading dashes) takes a
// separate/-inline value in the parsers. Unknown flags take no value.
func flagTakesValueFor(flag string) bool {
	return flagTakesValue[flag]
}

// catalogTakesValue is the per-command takes_value used by the catalog.
// One flag is overloaded across parsers: --as-list takes a k=a,b value
// on `pr add` / `feature create` (extractVarFlags) but is a bare bool
// toggle on the `*-var set-var` commands (parseCmdFlags boolFlags), so
// the global table alone would misreport the set-var commands (A10 audit).
func catalogTakesValue(path, flag string) bool {
	if flag == "--as-list" && strings.HasSuffix(path, "set-var") {
		return false
	}
	return flagTakesValueFor(flag)
}

// --- `pr-manager commands` catalog (Task 16) -------------------------------

type catalogFlag struct {
	Name       string `json:"name"`
	TakesValue bool   `json:"takes_value"`
}

type catalogCommand struct {
	Path        string        `json:"path"`
	Description string        `json:"description"`
	Arguments   string        `json:"arguments"`
	Flags       []catalogFlag `json:"flags"`
	Effect      string        `json:"effect"`
	RequiresYes bool          `json:"requires_yes"`
}

type catalogExitCode struct {
	Code    int    `json:"code"`
	Meaning string `json:"meaning"`
}

type commandsCatalogData struct {
	Commands    []catalogCommand  `json:"commands"`
	GlobalFlags []catalogFlag     `json:"global_flags"`
	ExitCodes   []catalogExitCode `json:"exit_codes"`
}

// catalogGlobalFlags are the flags splitGlobalFlags/help handling accepts
// on every command (SPEC section 10.2; --override-stack is parsed globally
// but only honoured by `pr merge`).
var catalogGlobalFlags = []catalogFlag{
	{Name: "--json", TakesValue: false},
	{Name: "--config-dir", TakesValue: true},
	{Name: "--yes", TakesValue: false},
	{Name: "--override-stack", TakesValue: false},
	{Name: "--help", TakesValue: false},
}

// catalogExitCodes copies the SPEC section 10.5 meanings, plus exit 1
// used only by `skills add` (already_exists without --force).
var catalogExitCodes = []catalogExitCode{
	{Code: 0, Meaning: "success (including idempotent no-ops)"},
	{Code: 1, Meaning: "already_exists: skills add without --force on an existing file"},
	{Code: 2, Meaning: "usage/config/validation error"},
	{Code: 3, Meaning: "GitHub/gh failure (auth, network, API)"},
	{Code: 4, Meaning: "blocked by safeguard (ci_not_green, conflicting, unresolved_threads, stack_blocked, confirmation_required)"},
	{Code: 5, Meaning: "daemon stale (--require-fresh on pr list/show when freshness.stale is true)"},
}

// buildCommandsCatalog derives the catalog from completionSpec (the
// single command-spec table) plus flagTakesValue — there is no parallel
// command list to drift.
func buildCommandsCatalog() commandsCatalogData {
	commands := make([]catalogCommand, 0, len(completionSpec))
	for _, n := range completionSpec {
		flags := make([]catalogFlag, 0, len(n.flags))
		for _, f := range n.flags {
			flags = append(flags, catalogFlag{Name: f, TakesValue: catalogTakesValue(n.path, f)})
		}
		commands = append(commands, catalogCommand{
			Path:        n.path,
			Description: n.desc,
			Arguments:   n.args,
			Flags:       flags,
			Effect:      n.effect,
			RequiresYes: n.requiresYes,
		})
	}
	globals := make([]catalogFlag, len(catalogGlobalFlags))
	copy(globals, catalogGlobalFlags)
	codes := make([]catalogExitCode, len(catalogExitCodes))
	copy(codes, catalogExitCodes)
	return commandsCatalogData{Commands: commands, GlobalFlags: globals, ExitCodes: codes}
}

const commandsUsage = `Usage: pr-manager commands [--json]

Print the machine-readable catalog of every pr-manager command: path,
description, positional arguments, flags (with takes_value), effect
(group|read|local-write|github-write|local-action), and requires_yes.
Text mode prints a table; --json uses the schema_version:1 envelope with
data {commands, global_flags, exit_codes}. Agents: discover the command
surface here instead of guessing.
`

func (c *cli) cmdCommands(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, commandsUsage)
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager commands: %v", err), "Run 'pr-manager commands --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager commands: unexpected argument %q", positional[0]), "Run 'pr-manager commands --help' for usage")
	}
	data := buildCommandsCatalog()
	if c.opts.json {
		c.printJSONSuccess(data)
		return 0
	}
	for _, cmd := range data.Commands {
		path := cmd.Path
		if path == "" {
			path = "(root)"
		}
		line := fmt.Sprintf("%-28s %-13s %s", path, cmd.Effect, cmd.Description)
		if cmd.Arguments != "" {
			line += fmt.Sprintf("  args: %s", cmd.Arguments)
		}
		if cmd.RequiresYes {
			line += "  [requires --yes]"
		}
		fmt.Fprintln(c.stdout, line)
	}
	globalParts := make([]string, 0, len(data.GlobalFlags))
	for _, f := range data.GlobalFlags {
		if f.TakesValue {
			globalParts = append(globalParts, f.Name+" <value>")
		} else {
			globalParts = append(globalParts, f.Name)
		}
	}
	fmt.Fprintf(c.stdout, "global flags: %s\n", strings.Join(globalParts, ", "))
	codeParts := make([]string, 0, len(data.ExitCodes))
	for _, ec := range data.ExitCodes {
		codeParts = append(codeParts, fmt.Sprintf("%d %s", ec.Code, ec.Meaning))
	}
	fmt.Fprintf(c.stdout, "exit codes: %s\n", strings.Join(codeParts, "; "))
	return 0
}

// completionNodeFor returns the spec node for path, or nil.
func completionNodeFor(path string) *completionNode {
	for i := range completionSpec {
		if completionSpec[i].path == path {
			return &completionSpec[i]
		}
	}
	return nil
}

func completionWordsFor(path string) []string {
	if n := completionNodeFor(path); n != nil {
		return n.words
	}
	return nil
}

func completionFlagsFor(path string) []string {
	if n := completionNodeFor(path); n != nil && len(n.flags) > 0 {
		return n.flags
	}
	if n := completionNodeFor(""); n != nil {
		return n.flags
	}
	return nil
}

// completionPaths returns every spec path in table order.
func completionPaths() []string {
	paths := make([]string, 0, len(completionSpec))
	for _, n := range completionSpec {
		paths = append(paths, n.path)
	}
	return paths
}

const completionUsage = `Usage: pr-manager completion <bash|zsh|fish>

Print a static shell completion script for pr-manager to stdout.
Install it with:
  bash:  source <(pr-manager completion bash)
  zsh:   mkdir -p ~/.zsh/completions && pr-manager completion zsh > ~/.zsh/completions/_pr-manager
         (file on $fpath loaded by compinit — do NOT source/eval the zsh script)
  fish:  pr-manager completion fish | source
`

func (c *cli) cmdCompletion(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, completionUsage)
		return 0
	}
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager completion: missing shell (bash, zsh, fish)", "Run 'pr-manager completion --help' for usage")
	}
	if len(args) > 1 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager completion: unexpected argument %q", args[1]), "Run 'pr-manager completion --help' for usage")
	}
	var script string
	switch args[0] {
	case "bash":
		script = bashCompletionScript()
	case "zsh":
		script = zshCompletionScript()
	case "fish":
		script = fishCompletionScript()
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager completion: unknown shell %q (bash, zsh, fish)", args[0]), "Run 'pr-manager completion --help' for usage")
	}
	fmt.Fprint(c.stdout, script)
	return 0
}

// valueFlags are flags taking a separate value token; the bash cursor
// logic skips their values when reconstructing the command path.
var completionValueFlags = []string{
	"--config-dir", "--feature", "--repo", "--status", "--body",
	"--body-file", "--for", "--until", "--method", "--tail", "--pr", "--add",
	"--dir", "--file", "--var", "--as-list", "--command", "--notify-body", "--notify-title", "--timeout", "--mode", "--index", "--scope", "--cron", "--tz", "--expiry", "--stack", "--on-merged", "--hook", "--schedule", "--actions", "--snooze", "--snooze-until", "--hooks", "--schedules", "--vars", "--color", "--icon", "--thread", "--name", "--on",
}

func bashCompletionScript() string {
	var b strings.Builder
	b.WriteString("# bash completion for pr-manager (generated by 'pr-manager completion bash')\n")
	b.WriteString("_pr_manager() {\n")
	b.WriteString("    local cur cmdpath=\"\" token i\n")
	b.WriteString("    COMPREPLY=()\n")
	b.WriteString("    cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	b.WriteString("    for ((i=1; i<COMP_CWORD; i++)); do\n")
	b.WriteString("        token=\"${COMP_WORDS[i]}\"\n")
	b.WriteString("        case \"$token\" in\n")
	fmt.Fprintf(&b, "            %s)\n", strings.Join(completionValueFlags, "|"))
	b.WriteString("                i=$((i+1)) ;;\n")
	b.WriteString("            -*)\n")
	b.WriteString("                ;;\n")
	b.WriteString("            *)\n")
	b.WriteString("                if [[ -z \"$cmdpath\" ]]; then cmdpath=\"$token\"; else cmdpath=\"$cmdpath $token\"; fi ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("    done\n")
	b.WriteString("    local candidates=\"\"\n")
	b.WriteString("    if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("        case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		flags := strings.Join(completionFlagsFor(path), " ")
		fmt.Fprintf(&b, "            %q) candidates=%q ;;\n", path, flags)
	}
	b.WriteString("            *) candidates=\"--help --config-dir --json\" ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("    else\n")
	b.WriteString("        case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		words := completionWordsFor(path)
		if len(words) == 0 {
			continue
		}
		fmt.Fprintf(&b, "            %q) candidates=%q ;;\n", path, strings.Join(words, " "))
	}
	b.WriteString("            *) candidates=\"\" ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("    fi\n")
	b.WriteString("    COMPREPLY=( $(compgen -W \"$candidates\" -- \"$cur\") )\n")
	b.WriteString("    return 0\n")
	b.WriteString("}\n")
	b.WriteString("complete -F _pr_manager pr-manager\n")
	return b.String()
}

func zshCompletionScript() string {
	var b strings.Builder
	b.WriteString("#compdef pr-manager\n")
	b.WriteString("# zsh completion for pr-manager (generated by 'pr-manager completion zsh')\n")
	b.WriteString("_pr_manager() {\n")
	b.WriteString("    local cmdpath=\"\" cur\n")
	b.WriteString("    cur=\"${words[CURRENT]}\"\n")
	b.WriteString("    if (( CURRENT > 2 )); then\n")
	b.WriteString("        cmdpath=\"${words[2]}\"\n")
	b.WriteString("    fi\n")
	b.WriteString("    if (( CURRENT > 3 )) && [[ \"${words[2]}\" == \"pr\" && \"${words[3]}\" != -* ]]; then\n")
	b.WriteString("        cmdpath=\"pr ${words[3]}\"\n")
	b.WriteString("        if (( CURRENT > 4 )) && [[ \"${words[3]}\" == \"mark\" && \"${words[4]}\" != -* ]]; then\n")
	b.WriteString("            cmdpath=\"pr mark ${words[4]}\"\n")
	b.WriteString("        fi\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("        case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		flags := strings.Join(completionFlagsFor(path), " ")
		fmt.Fprintf(&b, "            %q) compadd -- %s ;;\n", path, flags)
	}
	b.WriteString("            *) compadd -- --help --config-dir --json ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		words := completionWordsFor(path)
		if len(words) == 0 {
			continue
		}
		fmt.Fprintf(&b, "        %q) compadd -- %s ;;\n", path, strings.Join(words, " "))
	}
	b.WriteString("    esac\n")
	b.WriteString("}\n")
	b.WriteString("_pr_manager \"$@\"\n")
	return b.String()
}

func fishCompletionScript() string {
	var b strings.Builder
	b.WriteString("# fish completion for pr-manager (generated by 'pr-manager completion fish')\n")
	b.WriteString("complete -c pr-manager -f\n")
	root := completionWordsFor("")
	fmt.Fprintf(&b, "complete -c pr-manager -n '__fish_use_subcommand' -a '%s'\n", strings.Join(root, " "))
	// Subcommand words, keyed by parent path tokens.
	for _, path := range completionPaths() {
		if path == "" {
			continue
		}
		words := completionWordsFor(path)
		if len(words) == 0 {
			continue
		}
		parent := strings.Fields(path)
		fmt.Fprintf(&b, "complete -c pr-manager -n '__fish_seen_subcommand_from %s' -a '%s'\n", strings.Join(parent, " "), strings.Join(words, " "))
	}
	// Flags per command path (sorted paths for stable output).
	paths := completionPaths()
	sort.Strings(paths)
	for _, path := range paths {
		flags := completionFlagsFor(path)
		if len(flags) == 0 {
			continue
		}
		var cond string
		if path == "" {
			cond = "__fish_use_subcommand"
		} else {
			cond = "__fish_seen_subcommand_from " + path
		}
		for _, f := range flags {
			long := strings.TrimPrefix(f, "--")
			fmt.Fprintf(&b, "complete -c pr-manager -n '%s' -l %s\n", cond, long)
		}
	}
	return b.String()
}
