// Package daemoncmd is the shared foreground-daemon entrypoint for
// both binaries: the fat `pr-manager daemon run` (root main, which
// keeps its JSON envelope/help/hints rendering) and the lean
// `pr-manager-daemon` (cmd/pr-manager-daemon, plain stderr). It
// lives under internal/ because root package-main code is not
// importable by cmd/, which is what forced the duplicated
// signal/wake wiring this package replaces (issue #1).
//
// Signal semantics are exactly the former two copies: SIGTERM/SIGINT
// cancel the loop context (finish current poll, then stop);
// SIGUSR1 forwards to the loop's buffered-1 wake channel with a
// non-blocking send, so repeated signals during a poll coalesce
// into one follow-up poll and the forwarder goroutine never blocks.
package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

// Typed errors. ErrAlreadyRunning and ErrInvalidConfig alias the
// daemon package errors so callers can errors.Is against either;
// launch failures from Loop.Run are returned unwrapped likewise.
var (
	ErrAlreadyRunning = daemon.ErrAlreadyRunning
	ErrInvalidConfig  = daemon.ErrInvalidConfig
	// ErrUsage marks invalid daemon-run arguments (exit 2).
	ErrUsage = errors.New("usage error")
)

// Options configures RunDaemonForeground. Store, when set, is used
// as-is (the root-main adapter builds it via its own store helper
// so its error rendering stays byte-identical); otherwise a store
// is built from ConfigDir.
type Options struct {
	ConfigDir string
	Store     *store.Store
	Log       io.Writer // loop log; nil discards (daemon.Loop default)
	Now       func() time.Time
}

// RunDaemonForeground wires signals to a daemon.Loop over the
// configured store and runs it until ctx is cancelled or a signal
// arrives. Returns nil on a clean stop.
func RunDaemonForeground(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s := opts.Store
	if s == nil {
		var err error
		s, err = store.New(opts.ConfigDir)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUsage, err)
		}
	}
	loop := &daemon.Loop{Store: s, Log: opts.Log, Now: opts.Now}

	// SIGTERM/SIGINT cancel the loop context; SIGUSR1 is forwarded
	// to the loop's buffered-1 wake channel with a non-blocking
	// send, so repeated signals during a poll coalesce into one
	// follow-up and the forwarder goroutine never blocks (joined
	// before return).
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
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
	return runErr
}

// Parsed is the lean binary's argv after ParseArgs. The boolean
// global flags (--json/--yes/--override-stack) are accepted as
// no-ops for parity with the main binary's global-flag parsing
// (splitGlobalFlags): the lean binary renders plain text/stderr
// regardless, and the plist never passes them.
type Parsed struct {
	ConfigDir string
	Help      bool
	Version   bool
}

// ParseArgs parses the lean daemon's argv forms:
//
//	bare | daemon run | help           (positionals)
//	--config-dir <path> | --config-dir=<path>   (anywhere)
//	--json | --yes | --override-stack        (accepted no-ops)
//	--help | -h (anywhere; wins over positional validation,
//	             as `daemon run --help` does in the main binary)
//	--version | version                      (sole form only)
//
// Anything else is an ErrUsage (wrapped) error.
func ParseArgs(args []string) (Parsed, error) {
	var p Parsed
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--config-dir":
			if i+1 >= len(args) {
				return p, fmt.Errorf("%w: --config-dir requires a path value", ErrUsage)
			}
			p.ConfigDir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--config-dir="):
			p.ConfigDir = strings.TrimPrefix(arg, "--config-dir=")
			if p.ConfigDir == "" {
				return p, fmt.Errorf("%w: --config-dir requires a path value", ErrUsage)
			}
		case arg == "--help" || arg == "-h":
			p.Help = true
		case arg == "--version":
			p.Version = true
		case arg == "--json" || arg == "--yes" || arg == "--override-stack":
			// accepted no-op, see Parsed doc.
		default:
			positional = append(positional, arg)
		}
	}
	if p.Help {
		return p, nil
	}
	if len(positional) == 1 && positional[0] == "help" {
		p.Help = true
		return p, nil
	}
	if p.Version {
		if len(positional) == 0 {
			return p, nil
		}
		return p, fmt.Errorf("%w: unexpected argument %q", ErrUsage, strings.Join(positional, " "))
	}
	if len(positional) == 1 && positional[0] == "version" {
		p.Version = true
		return p, nil
	}
	if len(positional) != 0 && !(len(positional) == 2 && positional[0] == "daemon" && positional[1] == "run") {
		return p, fmt.Errorf("%w: unexpected argument %q", ErrUsage, strings.Join(positional, " "))
	}
	return p, nil
}

// UsageText is the lean binary's --help output.
const UsageText = `Usage: pr-manager-daemon [daemon run] [--config-dir <path>]

Run the foreground poll loop: poll immediately, then per config
poll_interval_seconds. SIGTERM/SIGINT finish the current poll and
exit 0; SIGUSR1 queues one immediate poll. The "daemon run" prefix
is optional. --version prints the build version.
`

// VersionString resolves the display version for both binaries:
// an ldflag-set version (-X main.version=<v>) wins; otherwise the
// VCS revision from the build info when built from a checkout;
// otherwise "dev".
func VersionString(ldVersion string) string {
	if ldVersion != "" && ldVersion != "dev" {
		return ldVersion
	}
	if rev := vcsRevision(); rev != "" {
		return "dev (" + rev + ")"
	}
	return "dev"
}

// vcsRevision returns the short VCS revision stamped into the
// binary at build time ("" when built outside a checkout).
func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" && setting.Value != "" {
			rev := setting.Value
			if len(rev) > 12 {
				rev = rev[:12]
			}
			return rev
		}
	}
	return ""
}
