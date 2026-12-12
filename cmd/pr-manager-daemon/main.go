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
// (the "daemon run" prefix is optional). Signals match
// `pr-manager daemon run`: SIGTERM/SIGINT stop after the current
// poll, SIGUSR1 queues one immediate poll.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// Global flags may precede the subcommand (as with the main
	// binary); the remaining positionals must be empty (bare form)
	// or exactly "daemon run" (the launchd form).
	var configDir string
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--config-dir":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "pr-manager-daemon: --config-dir requires a path value")
				return 2
			}
			configDir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--config-dir="):
			configDir = strings.TrimPrefix(arg, "--config-dir=")
			if configDir == "" {
				fmt.Fprintln(os.Stderr, "pr-manager-daemon: --config-dir requires a path value")
				return 2
			}
		case arg == "--json":
			// Accepted for parity with the main binary's global
			// flags; the plist never passes it, output stays the
			// human-readable daemon log lines on stderr.
		default:
			positional = append(positional, arg)
		}
	}
	if len(positional) != 0 && !(len(positional) == 2 && positional[0] == "daemon" && positional[1] == "run") {
		fmt.Fprintf(os.Stderr, "pr-manager-daemon: unexpected argument %q\n", strings.Join(positional, " "))
		return 2
	}

	s, err := store.New(configDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pr-manager-daemon: %v\n", err)
		return 2
	}
	loop := &daemon.Loop{Store: s, Log: os.Stderr}

	// SIGTERM/SIGINT cancel the loop context; SIGUSR1 forwards to
	// the loop's buffered-1 wake channel (same wiring as
	// `pr-manager daemon run` in daemon_cmd.go).
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	wake := make(chan struct{}, 1)
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-usr1:
				select {
				case wake <- struct{}{}:
				default: // already queued: coalesce into the pending poll
				}
			}
		}
	}()

	runErr := loop.Run(ctx, wake)
	cancel()
	signal.Stop(usr1)
	<-done

	if runErr != nil {
		// Startup failures only (pidfile held, invalid config):
		// per-poll failures are logged by the loop, never fatal.
		fmt.Fprintf(os.Stderr, "pr-manager-daemon: %v\n", runErr)
		return 2
	}
	fmt.Fprintln(os.Stdout, "daemon stopped")
	return 0
}
