package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"pr-manager/internal/daemon"
	"pr-manager/internal/daemoncmd"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// `pr-manager daemon run|install|uninstall|restart|status|poll` (SPEC sections
// 3, 6, 10.2; Task 10). Thin CLI adapters over internal/daemon: loop
// + pidfile + log rotation for `run`, launchd plist lifecycle for the
// rest. Signal wiring for `run` lives in internal/daemoncmd
// (SIGTERM/SIGINT -> loop context, SIGUSR1 -> buffered wake
// channel), shared with the lean daemon binary; the loop itself
// is signal-free and unit-tested with plain channels.

const daemonUsage = `Usage: pr-manager daemon <run|install|uninstall|restart|status|poll> [options]

Commands:
  run                  Foreground poll loop (polls immediately, then per config interval/backoff; SIGUSR1 polls now)
  install              Write the launchd plist and load it (captures PATH; config environment.PATH overrides)
  uninstall            Unload the launchd service and remove the plist (tolerant if absent)
  restart              launchctl kickstart -k the loaded daemon
  status [--json]      Loaded?, PID, plist PATH, last poll, next poll estimate
  poll [--json]        Queue an immediate poll on the running daemon (SIGUSR1; async)

Global flags: --config-dir <path>, --json
`

func (c *cli) cmdDaemon(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager daemon: missing subcommand (run, install, uninstall, restart, status, poll)", "Run 'pr-manager daemon --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, daemonUsage)
		return 0
	case "run":
		return c.cmdDaemonRun(args[1:])
	case "install":
		return c.cmdDaemonInstall(args[1:])
	case "uninstall":
		return c.cmdDaemonUninstall(args[1:])
	case "restart":
		return c.cmdDaemonRestart(args[1:])
	case "status":
		return c.cmdDaemonStatus(args[1:])
	case "poll":
		return c.cmdDaemonPoll(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon: unknown subcommand %q", args[0]), "Run 'pr-manager daemon --help' for usage")
	}
}

func (c *cli) daemonManager(s *store.Store) *daemon.Manager {
	m := &daemon.Manager{
		Store:        s,
		ConfigDir:    s.Dir,
		CapturedPATH: os.Getenv("PATH"),
		Runner:       c.daemonRunner,
		UID:          c.daemonUID,
		BinaryPath:   c.daemonBinary,
		SignalFunc:   c.daemonSignal,
	}
	if c.now != nil {
		m.Now = c.now
	}
	return m
}

// --- daemon run ---------------------------------------------------------------

func (c *cli) cmdDaemonRun(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager daemon run [--config-dir <path>]\n\nRun the foreground poll loop: poll immediately, then every poll_interval_seconds (failure backoff up to 15m). SIGTERM/SIGINT finish the current poll and exit 0; SIGUSR1 queues one immediate poll. Refuses to start if another daemon holds daemon.pid.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon run: %v", err), "Run 'pr-manager daemon run --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon run: unexpected argument %q", positional[0]), "Run 'pr-manager daemon run --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}

	// Signal/wake wiring lives in internal/daemoncmd, shared with
	// the lean pr-manager-daemon binary; this adapter keeps the
	// JSON envelope/help/hints rendering below.
	runErr := daemoncmd.RunDaemonForeground(nil, daemoncmd.Options{
		Store: s,
		Log:   c.stderr,
		Now:   c.now,
	})

	if runErr != nil {
		switch {
		case errors.Is(runErr, daemon.ErrAlreadyRunning):
			return c.failExit("daemon_already_running", runErr.Error(), "Stop the running daemon (SIGTERM the PID in daemon.pid) first; if that PID is dead, the stale pidfile is replaced automatically", 2)
		case errors.Is(runErr, daemon.ErrInvalidConfig):
			return c.failExit("config_invalid", runErr.Error(), "Fix config.yaml ('pr-manager config validate') and re-run 'pr-manager daemon run'", 2)
		default:
			return c.failExit("daemon_failed", runErr.Error(), "", 2)
		}
	}
	if c.opts.json {
		c.printJSONSuccess(map[string]any{"stopped": true})
		return 0
	}
	fmt.Fprintln(c.stdout, "daemon stopped")
	return 0
}

// --- daemon install / uninstall / restart -------------------------------------

type daemonInstallData struct {
	Label            string   `json:"label"`
	PlistPath        string   `json:"plist_path"`
	BinaryPath       string   `json:"binary_path"`
	BinaryWarning    string   `json:"binary_warning,omitempty"`
	ProgramArguments []string `json:"program_arguments"`
	PlistPATH        string   `json:"plist_environment_path"`
	ConfigDir        string   `json:"config_dir"`
	DaemonLogPath    string   `json:"daemon_log_path"`
	Loaded           bool     `json:"loaded"`
}

func (c *cli) cmdDaemonInstall(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager daemon install [--config-dir <path>] [--json]\n\nWrite ~/Library/LaunchAgents/com.pr-manager.daemon.plist (absolute path to this binary + 'daemon run', RunAtLoad/KeepAlive, logs to <config-dir>/daemon.log, PATH captured from this shell or config environment.PATH verbatim) and load it with launchctl bootstrap. Idempotent; reinstall replaces.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon install: %v", err), "Run 'pr-manager daemon install --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon install: unexpected argument %q", positional[0]), "Run 'pr-manager daemon install --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	cfg, err := hooks.LoadConfig(s)
	if err != nil {
		return c.failExit("config_invalid", err.Error(), "Fix config.yaml first; nothing was installed", 2)
	}
	mgr := c.daemonManager(s)
	mgr.Environment = cfg.Environment
	result, err := mgr.Install()
	if err != nil {
		return c.failExit("daemon_install_failed", err.Error(), "Check launchctl output above; the plist may have been written even if loading failed", 2)
	}
	data := daemonInstallData{
		Label:            result.Label,
		PlistPath:        result.PlistPath,
		BinaryPath:       result.BinaryPath,
		BinaryWarning:    result.BinaryWarning,
		ProgramArguments: result.ProgramArguments,
		PlistPATH:        result.PlistPATH,
		ConfigDir:        result.ConfigDir,
		DaemonLogPath:    result.DaemonLogPath,
		Loaded:           result.Loaded,
	}
	if c.opts.json {
		c.printJSONSuccess(data)
		return 0
	}
	fmt.Fprintf(c.stdout, "installed %s\nplist: %s\nbinary: %s\nprogram: %s\nPATH: %s\nloaded: yes\n",
		result.Label, result.PlistPath, result.BinaryPath, strings.Join(result.ProgramArguments, " "), result.PlistPATH)
	if result.BinaryWarning != "" {
		fmt.Fprintf(c.stdout, "warning: %s\n", result.BinaryWarning)
	}
	return 0
}

type daemonUninstallData struct {
	Label        string `json:"label"`
	PlistPath    string `json:"plist_path"`
	PlistRemoved bool   `json:"plist_removed"`
	Loaded       bool   `json:"loaded"`
	BootoutError string `json:"bootout_error,omitempty"`
}

func (c *cli) cmdDaemonUninstall(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager daemon uninstall [--config-dir <path>] [--json]\n\nUnload the launchd service (launchctl bootout) and remove the plist. Tolerant when nothing is installed.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon uninstall: %v", err), "Run 'pr-manager daemon uninstall --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon uninstall: unexpected argument %q", positional[0]), "Run 'pr-manager daemon uninstall --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	result, err := c.daemonManager(s).Uninstall()
	if err != nil {
		return c.failExit("daemon_uninstall_failed", err.Error(), "", 2)
	}
	data := daemonUninstallData{
		Label:        result.Label,
		PlistPath:    result.PlistPath,
		PlistRemoved: result.PlistRemoved,
		Loaded:       false,
		BootoutError: result.BootoutError,
	}
	if c.opts.json {
		c.printJSONSuccess(data)
		return 0
	}
	if result.PlistRemoved {
		fmt.Fprintf(c.stdout, "uninstalled %s (plist removed: %s)\n", result.Label, result.PlistPath)
	} else {
		fmt.Fprintf(c.stdout, "uninstalled %s (no plist at %s; nothing to remove)\n", result.Label, result.PlistPath)
	}
	return 0
}

type daemonRestartData struct {
	Label  string `json:"label"`
	Loaded bool   `json:"loaded"`
}

func (c *cli) cmdDaemonRestart(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager daemon restart [--config-dir <path>] [--json]\n\nRestart the loaded daemon with 'launchctl kickstart -k'. Errors when the daemon is not loaded.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon restart: %v", err), "Run 'pr-manager daemon restart --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon restart: unexpected argument %q", positional[0]), "Run 'pr-manager daemon restart --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	result, err := c.daemonManager(s).Restart()
	if err != nil {
		return c.failExit("daemon_not_loaded", err.Error(), "Run 'pr-manager daemon install' first", 2)
	}
	if c.opts.json {
		c.printJSONSuccess(daemonRestartData{Label: result.Label, Loaded: true})
		return 0
	}
	fmt.Fprintf(c.stdout, "restarted %s\n", result.Label)
	return 0
}

// --- daemon poll --------------------------------------------------------------

type daemonPollData struct {
	Label     string `json:"label"`
	PID       int    `json:"pid"`
	Signalled bool   `json:"signalled"`
}

func (c *cli) cmdDaemonPoll(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager daemon poll [--config-dir <path>] [--json]\n\nQueue an immediate poll on the running daemon by sending SIGUSR1 to the PID in daemon.pid. Async: this queues the poll and does not wait for the GitHub fetch; confirm via 'pr-manager daemon status' (last poll) or freshness on 'pr-manager pr list'. Exits 2 daemon_not_running when no live daemon PID is recorded.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon poll: %v", err), "Run 'pr-manager daemon poll --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon poll: unexpected argument %q", positional[0]), "Run 'pr-manager daemon poll --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	result, err := c.daemonManager(s).Poll()
	if err != nil {
		if errors.Is(err, daemon.ErrNotRunning) {
			return c.failExit("daemon_not_running", err.Error(), "Run 'pr-manager daemon install' first, or start 'pr-manager daemon run'", 2)
		}
		return c.failExit("daemon_poll_failed", err.Error(), "Run 'pr-manager daemon status' to check the daemon PID", 2)
	}
	if c.opts.json {
		c.printJSONSuccess(daemonPollData{Label: result.Label, PID: result.PID, Signalled: true})
		return 0
	}
	fmt.Fprintf(c.stdout, "signalled daemon pid %d; poll queued\n", result.PID)
	return 0
}

// --- daemon status --------------------------------------------------------------

func (c *cli) cmdDaemonStatus(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager daemon status [--config-dir <path>] [--json]\n\nReport launchd loaded state, daemon PID (daemon.pid liveness), plist PATH, last poll/error/failures, the next-poll estimate when the daemon is provably running (explicit unknown otherwise), and next_schedule (soonest upcoming schedule slot; omitted when no schedule can fire).\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon status: %v", err), "Run 'pr-manager daemon status --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager daemon status: unexpected argument %q", positional[0]), "Run 'pr-manager daemon status --help' for usage")
	}
	s, ok := c.newStore()
	if !ok {
		return 2
	}
	status, err := c.daemonManager(s).Status()
	if err != nil {
		return c.failExit("daemon_status_failed", err.Error(), "", 2)
	}
	if c.opts.json {
		c.printJSONSuccess(status)
		return 0
	}
	fmt.Fprintln(c.stdout, renderDaemonStatusText(status))
	return 0
}

func renderDaemonStatusText(st daemon.Status) string {
	var b strings.Builder
	fmt.Fprintf(&b, "daemon: %s\n", st.Label)
	fmt.Fprintf(&b, "config dir: %s\n", st.ConfigDir)
	if st.Installed {
		fmt.Fprintf(&b, "plist: %s (installed)\n", st.PlistPath)
	} else {
		fmt.Fprintf(&b, "plist: %s (not installed)\n", st.PlistPath)
	}
	if st.PlistError != "" {
		fmt.Fprintf(&b, "plist error: %s\n", st.PlistError)
	}
	if st.BinaryPath != "" {
		fmt.Fprintf(&b, "binary: %s\n", st.BinaryPath)
	} else if st.Installed {
		b.WriteString("binary: unknown (no ProgramArguments in plist)\n")
	} else {
		b.WriteString("binary: unknown (daemon not installed)\n")
	}
	if st.BinaryWarning != "" {
		fmt.Fprintf(&b, "warning: %s\n", st.BinaryWarning)
	}
	if st.Loaded {
		b.WriteString("loaded: yes\n")
	} else {
		b.WriteString("loaded: no\n")
	}
	switch {
	case st.PIDFilePID != nil && st.Running:
		fmt.Fprintf(&b, "pid: %d (running, from %s)\n", *st.PIDFilePID, st.PIDFile)
	case st.PIDFilePID != nil:
		fmt.Fprintf(&b, "pid: %d (stale, not alive, from %s)\n", *st.PIDFilePID, st.PIDFile)
	case st.PIDFileError != "":
		fmt.Fprintf(&b, "pid: unknown (%s unparseable: %s)\n", st.PIDFile, st.PIDFileError)
	default:
		fmt.Fprintf(&b, "pid: unknown (no pidfile at %s)\n", st.PIDFile)
	}
	if st.PlistPATH != "" {
		fmt.Fprintf(&b, "plist PATH: %s\n", st.PlistPATH)
	} else if st.Installed && st.PlistError != "" {
		fmt.Fprintf(&b, "plist PATH: unknown (plist unreadable: %s)\n", st.PlistError)
	} else if st.Installed && st.PlistError == "" {
		b.WriteString("plist PATH: unknown (no EnvironmentVariables.PATH in plist)\n")
	} else {
		b.WriteString("plist PATH: unknown (daemon not installed)\n")
	}
	fmt.Fprintf(&b, "daemon log: %s\n", st.DaemonLogPath)
	if st.LastPollAt != nil {
		fmt.Fprintf(&b, "last poll: %s\n", st.LastPollAt.UTC().Format("2006-01-02T15:04:05Z07:00"))
	} else {
		b.WriteString("last poll: unknown (never polled successfully)\n")
	}
	if st.PollError != "" {
		fmt.Fprintf(&b, "poll_error: %s\n", st.PollError)
	} else {
		b.WriteString("poll_error: \"\" (healthy)\n")
	}
	fmt.Fprintf(&b, "consecutive poll failures: %d\n", st.ConsecutivePollFailures)
	fmt.Fprintf(&b, "next poll delay seconds: %d (poll interval %ds)\n", st.NextPollDelaySeconds, st.PollIntervalSeconds)
	if st.NextPollAt != nil {
		fmt.Fprintf(&b, "next poll: %s (estimate)\n", st.NextPollAt.UTC().Format("2006-01-02T15:04:05Z07:00"))
	} else {
		fmt.Fprintf(&b, "next poll: unknown (%s)\n", st.NextPollUnknownReason)
	}
	if st.NextSchedule != nil {
		ns := st.NextSchedule
		owner := fmt.Sprintf("feature %q", ns.Feature)
		if ns.PRURL != "" {
			owner = ns.PRURL
		}
		fmt.Fprintf(&b, "next schedule: %s (%s %s) at %s\n", ns.Name, ns.Scope, owner, ns.NextDue.UTC().Format("2006-01-02T15:04:05Z07:00"))
	}
	if st.StateError != "" {
		fmt.Fprintf(&b, "state error: %s\n", st.StateError)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
