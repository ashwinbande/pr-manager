// pr-manager-daemon is the lean launchd daemon binary: the same
// foreground poll loop as `pr-manager daemon run`, but built only
// from the daemon's own packages (store/poll/engine/hooks) — it
// does not import the TUI, so the glamour/chroma/goldmark stack
// linked into the main binary (which cost ~15 MB of idle RSS at
// package-init time) is absent. `pr-manager daemon install` points
// the plist at this binary when it sits next to the main binary
// (see daemon.Manager.binaryPath); otherwise it falls back to the
// main binary, preserving the previous behaviour.
//
// Usage mirrors the plist form: [daemon run] [--config-dir <path>]
// (the "daemon run" prefix is optional); see daemoncmd.ParseArgs
// for the full accepted argv forms. Signals match
// `pr-manager daemon run`: SIGTERM/SIGINT stop after the current
// poll, SIGUSR1 queues one immediate poll — the wiring itself
// lives in internal/daemoncmd (shared with the main binary).
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"pr-manager/internal/daemoncmd"
)

// version is the lean daemon build version, overridable at build
// time like the main binary's:
//
//	go build -ldflags "-X main.version=1.2.3" ./cmd/pr-manager-daemon
//
// Unset ("dev"), --version shows the VCS revision instead (see
// daemoncmd.VersionString).
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	parsed, err := daemoncmd.ParseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "pr-manager-daemon: %v\n", err)
		return 2
	}
	if parsed.Help {
		fmt.Fprint(stdout, daemoncmd.UsageText)
		return 0
	}
	if parsed.Version {
		fmt.Fprintf(stdout, "pr-manager-daemon %s\n", daemoncmd.VersionString(version))
		return 0
	}

	runErr := daemoncmd.RunDaemonForeground(context.Background(), daemoncmd.Options{
		ConfigDir: parsed.ConfigDir,
		Log:       stderr,
	})
	if runErr != nil {
		// Startup failures only (pidfile held, invalid config):
		// per-poll failures are logged by the loop, never fatal.
		fmt.Fprintf(stderr, "pr-manager-daemon: %v\n", runErr)
		return 2
	}
	fmt.Fprintln(stdout, "daemon stopped")
	return 0
}
