package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"pr-manager/internal/config"
	"pr-manager/internal/daemon"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// TUI read/execute operations (SPEC sections 6, 8.5, 9.3-9.4; Task 13):
// the additive core surface the TUI's daemon menu (D), action-log pane
// (L) and owner keybindings need, beyond the Task 11 write ops and the
// Task 7 reads. Everything here is a thin reuse of existing machinery:
// hooks.LoadConfig + config.NormalizedKeybindings for keybindings,
// hooks.Runner.RunCommandWithVars (via/scope=keybinding) for execution,
// hooks.ReadTail for the log, and daemon.ReadPIDFile + state/config
// reads for daemon status. No launchd lifecycle action (install /
// uninstall / restart) is exposed to the TUI in v1 — D is display +
// CLI hints only (SPEC section 6: the TUI never auto-installs).

// LoadKeybindings loads config.yaml's keybindings map normalised per
// SPEC section 9.4 (named forms lowercased, reserved keys and
// post-normalisation collisions rejected). A missing config.yaml
// reads as no keybindings. An invalid map is an error — callers (the
// TUI) surface it as a transient notice and keep running with no
// custom keys; reserved-key collisions are config errors at
// validation time (Task 2), never a crash here.
func (s *Service) LoadKeybindings() (map[string]string, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	cfg, err := hooks.LoadConfig(s.Store)
	if err != nil {
		return nil, err
	}
	if len(cfg.Keybindings) == 0 {
		return map[string]string{}, nil
	}
	return config.NormalizedKeybindings(cfg.Keybindings)
}

// RunKeybinding executes one owner keybinding command exactly like a
// hook command (SPEC sections 8.2-8.3, 9.4): {{placeholder}} rendering
// from ectx, PR_MANAGER_* environment, hook_defaults timeout,
// `sh -c` in the config dir, and an actions.log record with
// via=keybinding (hooks.ViaKeybinding) and scope=keybinding
// (PR_MANAGER_SCOPE=keybinding in the child env, D26).
// ectx.ConfigDir is filled from the store when empty. A render
// failure executes nothing and writes no log record (the hooks
// runner's fail-safe) — except an unset referenced var, which skips
// with a skipped_unset_var log record (D13); the returned
// CommandResult carries Outcome/Var either way. Execution failures,
// non-zero exits and timeouts are data in the result, not a Go error
// — the TUI surfaces them as a transient line and never crashes.
//
// User vars resolve here from the selected row (D26, ticket A7):
// ectx carries the row identity (PRURL+Feature on a PR row, Feature
// alone on a feature/repo row — see the TUI's runKeybindingCmd).
// A PR row resolves G+F+P, a feature/repo row G+F of that feature,
// nearer scopes winning per key (config.MergeVars — the same merge
// the poll snapshot uses), then the A6 runtime drop rule
// (config.DropInvalidVars: bad charset, unrenderable/oversize,
// env-colliding keys dropped all, over-total-cap vars dropped
// largest-first) applies exactly as for snapshot runs. A referenced
// var absent after that — including one dropped by the rules above —
// skips the command via the runner's unset-var rule; the TUI turns
// that outcome into its `unset var: <key>` transient line.
func (s *Service) RunKeybinding(ctx context.Context, command string, ectx engine.EventContext) (hooks.CommandResult, error) {
	if err := s.requireStore(); err != nil {
		return hooks.CommandResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := hooks.LoadConfig(s.Store)
	if err != nil {
		return hooks.CommandResult{}, err
	}
	vars, err := s.keybindingRowVars(cfg.Vars, ectx)
	if err != nil {
		return hooks.CommandResult{}, err
	}
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = s.Store.Dir
	}
	runner := &hooks.Runner{
		Store:  s.Store,
		Dir:    s.Store.Dir,
		Config: cfg,
		Now:    func() time.Time { return s.now() },
	}
	return runner.RunCommandWithVars(ctx, command, ectx, hooks.ViaKeybinding, vars), nil
}

// keybindingRowVars resolves the selected row's effective vars for
// RunKeybinding (D26): global vars merged with the row's feature
// vars, plus the PR's vars when ectx names a PR (G+F+P), else G+F.
// The PR is located by URL across all features (its containing
// feature supplies F, so a stale ectx.Feature cannot attach the
// wrong feature's vars); with no URL the feature named by
// ectx.Feature supplies F. A missing tracking.yaml (or a row that is
// not in it) resolves to G only — an unset referenced var then skips
// in the runner. Tracking decodes tolerantly (the poll's decode):
// a structurally broken file is this call's Go error (the TUI shows
// it as a failed keybinding), while a bad vars/hooks/schedules unit
// is simply absent from that entry. The merged set then goes
// through config.DropInvalidVars, the same runtime drop rule the
// poll snapshot applies; drops here are silent (there is no poll
// SkippedUnit channel on this path — a referenced dropped var still
// skips+logs as unset in the runner).
func (s *Service) keybindingRowVars(global store.VarMap, ectx engine.EventContext) (store.VarMap, error) {
	tr, err := s.loadTrackingTolerant()
	if err != nil {
		return nil, err
	}
	var featureVars, prVars store.VarMap
	foundPR := false
	if ectx.PRURL != "" {
		for _, f := range tr.Features {
			for _, pr := range f.PRs {
				if pr.URL == ectx.PRURL {
					featureVars, prVars, foundPR = f.Vars, pr.Vars, true
					break
				}
			}
			if foundPR {
				break
			}
		}
		// An untracked PR URL: fall back to the ectx-named feature
		// (G+F, no P) rather than attaching nothing — the PR row
		// context the TUI builds names its feature.
		if !foundPR {
			for _, f := range tr.Features {
				if f.Name == ectx.Feature {
					featureVars = f.Vars
					break
				}
			}
		}
	} else if ectx.Feature != "" {
		for _, f := range tr.Features {
			if f.Name == ectx.Feature {
				featureVars = f.Vars
				break
			}
		}
	}
	kept, _ := config.DropInvalidVars(config.MergeVars(global, featureVars, prVars))
	return kept, nil
}

// loadTrackingTolerant reads tracking.yaml through the poll's
// tolerant decode (store.DecodeTrackingTolerant): a missing file is
// an empty tracking; per-entry vars/hooks/schedules units with the
// wrong shape are dropped by that decode and simply absent here.
// Structural errors are returned (the caller surfaces them).
func (s *Service) loadTrackingTolerant() (store.Tracking, error) {
	f, err := s.Store.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Tracking{TrackingVersion: 1}, nil
		}
		return store.Tracking{}, err
	}
	tr, _, err := store.DecodeTrackingTolerant(f)
	if err != nil {
		return store.Tracking{}, err
	}
	return tr, nil
}

// ActionLogTail returns the last n actions.log entries for prURL (all
// entries when prURL is "") in chronological order, via the hooks
// reverse-chunked tail (SPEC section 8.5). A missing log reads empty.
// This backs the TUI `L` pane (`pr-manager hooks log` parity, SPEC 10.4).
func (s *Service) ActionLogTail(prURL string, n int) ([]hooks.LogEntry, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	return hooks.ReadTail(s.Store.ActionsLogPath(), prURL, n)
}

// DaemonStatusView is the file-based daemon status the TUI `D` menu
// displays (SPEC section 6; Task 13). It is deliberately read-only and
// launchctl-free: Loaded (the live launchd question) is a CLI
// `pr-manager daemon status` concern; the TUI shows the plist's presence
// (Installed), the pidfile PID and its liveness, and the last-poll
// facts from state.yaml, plus CLI hints. Nothing here installs,
// uninstalls or restarts anything.
type DaemonStatusView struct {
	ConfigDir               string     `json:"config_dir"`
	PIDFilePID              *int       `json:"pid_file_pid"`
	PIDFilePresent          bool       `json:"pid_file_present"`
	PIDFileError            string     `json:"pid_file_error,omitempty"`
	Running                 bool       `json:"running"`
	PlistPath               string     `json:"plist_path,omitempty"`
	PlistError              string     `json:"plist_error,omitempty"`
	Installed               bool       `json:"installed"`
	LastPollAt              *time.Time `json:"last_poll_at"`
	PollError               string     `json:"poll_error"`
	PollErrorAt             *time.Time `json:"poll_error_at,omitempty"`
	ConsecutivePollFailures int        `json:"consecutive_poll_failures"`
	NextPollDelaySeconds    int        `json:"next_poll_delay_seconds"`
	PollIntervalSeconds     int        `json:"poll_interval_seconds"`
}

// PollDaemon queues an immediate poll on the running daemon
// (daemon.Manager.Poll: SIGUSR1 to the daemon.pid PID, via the
// Service.Signal seam). It returns the signalled PID; a missing,
// unparseable, or stale pidfile yields daemon.ErrNotRunning. Async
// by contract — the poll itself lands later via state.yaml.
func (s *Service) PollDaemon() (int, error) {
	if err := s.requireStore(); err != nil {
		return 0, err
	}
	mgr := &daemon.Manager{Store: s.Store, SignalFunc: s.Signal}
	result, err := mgr.Poll()
	if err != nil {
		return 0, err
	}
	return result.PID, nil
}

// DaemonStatus reads the daemon status facts from the pidfile,
// state.yaml and config.yaml (plus plist existence under $HOME). A
// malformed state.yaml is returned as an error (the TUI shows it in
// the menu); a missing/unparseable pidfile is reported in-band
// (PIDFileError), mirroring daemon.Manager.Status's diagnostic style.
func (s *Service) DaemonStatus() (DaemonStatusView, error) {
	if err := s.requireStore(); err != nil {
		return DaemonStatusView{}, err
	}
	out := DaemonStatusView{ConfigDir: s.Store.Dir}

	if pid, present, err := daemon.ReadPIDFile(s.Store.DaemonPIDPath()); err != nil {
		out.PIDFilePresent = true
		out.PIDFileError = err.Error()
	} else if present {
		p := pid
		out.PIDFilePID = &p
		out.PIDFilePresent = true
		out.Running = pid > 0 && store.PIDAlive(pid)
	}

	if plistPath, err := daemon.PlistPathForHome(""); err != nil {
		out.PlistError = err.Error()
	} else {
		out.PlistPath = plistPath
		if _, serr := os.Stat(plistPath); serr == nil {
			out.Installed = true
		}
	}

	if cfg, cerr := hooks.LoadConfig(s.Store); cerr == nil {
		out.PollIntervalSeconds = poll.ClampPollIntervalSeconds(cfg.PollIntervalSeconds)
	} else {
		out.PollIntervalSeconds = poll.ClampPollIntervalSeconds(0)
	}

	state, err := s.Store.LoadState()
	if err != nil {
		return out, err
	}
	if state != nil {
		out.LastPollAt = state.GeneratedAt
		out.PollError = state.PollError
		out.PollErrorAt = state.PollErrorAt
		out.ConsecutivePollFailures = state.ConsecutivePollFailures
		out.NextPollDelaySeconds = state.NextPollDelaySeconds
	}
	return out, nil
}
