package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"pr-manager/internal/daemoncmd"
	"pr-manager/internal/tui"
)

// version is the pr-manager build version. It can be overridden at build time:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "dev"

const usage = `pr-manager - Personal PR Tracker TUI/CLI

Usage:
  pr-manager <command> [options]
  pr-manager --help
  pr-manager --version

Commands:
  help        Show this help
  version     Show the pr-manager version
  config      Manage config.yaml: init, validate, path, set-var, unset-var, list-vars, add-action, remove-action, list-actions, defaults (add-hook, add-hooks, remove-hook, list-hooks, add-schedule, add-schedules, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, set-var, set-vars, unset-var, list-vars)
  doctor      Check gh, auth, and config validity
  feature     Manage features: create, list, show, archive, unarchive, set-on-merged, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, add-action, remove-action, list-actions, run-action, apply-defaults
  pr          Track PRs: list, show, add, apply-defaults, untrack, move-feature, stack, mark, snooze, unsnooze, set-var, unset-var, list-vars, add-hook, remove-hook, list-hooks, add-schedule, add-schedule-action, remove-schedule-action, remove-schedule, list-schedules, add-action, remove-action, list-actions, run-action, open, diff, re-request, approve, comment, comments, reply, merge
  hooks       Inspect hooks: list, test, log
  notifications Notification history: list
  daemon      Background poll loop: run, install, uninstall, restart, status, poll
  completion  Print shell completion: bash, zsh, fish
  commands    Print the machine-readable command catalog (see --json)
  skills      Built-in agent skills: list, search, read, add
  agent       Install agent snippet: setup

Global flags (all commands): --config-dir <path>, --json, --yes
With no command, pr-manager launches the TUI (SPEC section 9).
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches top-level args and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	return runWithClock(args, stdout, stderr, time.Now)
}

// runWithClock is run with an injectable clock (golden tests pin it;
// production passes time.Now via run).
func runWithClock(args []string, stdout, stderr io.Writer, nowFn func() time.Time) int {
	opts, rest, err := splitGlobalFlags(args)
	if err != nil {
		c := &cli{stdout: stdout, stderr: stderr, opts: opts}
		return c.fail("usage_error", err.Error(), "Run 'pr-manager --help' for usage")
	}
	c := &cli{stdout: stdout, stderr: stderr, opts: opts, stdin: os.Stdin, now: nowFn,
		interactive: isInteractiveMode(opts.json, stdout, os.Stdin)}

	if len(rest) == 0 {
		// No subcommand launches the TUI (Task 12); the global
		// --config-dir was already extracted above.
		return launchTUI(c)
	}

	switch rest[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "version", "--version":
		// ldflag version wins; unset shows the VCS revision
		// when built from a checkout (daemoncmd.VersionString).
		fmt.Fprintf(stdout, "pr-manager %s\n", daemoncmd.VersionString(version))
		return 0
	case "config":
		return c.cmdConfig(rest[1:])
	case "doctor":
		return c.cmdDoctor(rest[1:])
	case "feature":
		return c.cmdFeature(rest[1:])
	case "pr":
		return c.cmdPR(rest[1:])
	case "hooks":
		return c.cmdHooks(rest[1:])
	case "notifications":
		return c.cmdNotifications(rest[1:])
	case "daemon":
		return c.cmdDaemon(rest[1:])
	case "completion":
		return c.cmdCompletion(rest[1:])
	case "commands":
		return c.cmdCommands(rest[1:])
	case "skills":
		return c.cmdSkills(rest[1:])
	case "agent":
		return c.cmdAgent(rest[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("unknown command %q", rest[0]), "Run 'pr-manager --help' for usage")
	}
}

// `pr-manager` with no subcommand launches the TUI (SPEC section 9;
// Task 12). Global flags (--config-dir) are stripped by
// splitGlobalFlags before dispatch, so they are honoured here by
// construction.
//
// launchTUI is a seam: production runs the BubbleTea program on
// the real terminal; tests substitute a recorder to prove the
// no-subcommand path launches (and honours --config-dir) without
// a TTY.
var launchTUI = func(c *cli) int {
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	if err := svc.Store.EnsureDir(); err != nil {
		return c.fail("usage_error", err.Error(), "Set --config-dir to a writable directory")
	}
	if err := tui.RunWithOptions(svc, svc.Store, tui.Options{Now: c.now}); err != nil {
		return c.fail("tui_error", err.Error(), "Run 'pr-manager --help' for usage")
	}
	return 0
}
