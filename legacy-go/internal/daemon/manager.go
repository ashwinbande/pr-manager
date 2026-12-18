package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"pr-manager/internal/cronparse"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// CommandRunner runs an external command and returns its combined
// output. Tests substitute a fake launchctl; production uses
// execCommandRunner.
type CommandRunner func(name string, args ...string) (string, error)

// execCommandRunner is the production CommandRunner (exec + combined output).
func execCommandRunner(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

// Manager owns the launchd lifecycle for one config dir. Fields are
// set by the CLI (binary = current executable, captured PATH = the
// installing shell's PATH, Environment = config.yaml's environment
// block); tests may also set HomeDir/UID/Runner/New fakes.
type Manager struct {
	// Store supplies the config dir (pidfile, state, daemon.log).
	// When nil, a store rooted at ConfigDir is used.
	Store *store.Store
	// ConfigDir is the resolved --config-dir (defaults to Store.Dir).
	ConfigDir string
	// HomeDir overrides $HOME for the LaunchAgents location (tests).
	HomeDir string
	// UID is the gui domain owner; 0 means os.Getuid().
	UID int
	// BinaryPath is the absolute pr-manager binary for ProgramArguments;
	// "" means os.Executable() at install time.
	BinaryPath string
	// CapturedPATH is the installing shell's PATH (BuildPATH input).
	CapturedPATH string
	// Environment is config.yaml's environment block (raw). Its PATH
	// entry, when set, overrides CapturedPATH verbatim; other entries
	// are carried into the plist verbatim.
	Environment map[string]string
	// Runner runs launchctl; nil means execCommandRunner.
	Runner CommandRunner
	// PIDAliveFunc checks pidfile liveness; nil means store.PIDAlive.
	PIDAliveFunc func(int) bool
	// SignalFunc delivers a signal to a PID; nil means syscall.Kill.
	// Poll uses it (SIGUSR1); tests inject a recording fake.
	SignalFunc func(pid int, sig syscall.Signal) error
	// Now supplies status timestamps; nil means time.Now.
	Now func() time.Time

	plistPathOverride string // same-package tests redirect the plist file
}

func (m *Manager) store() *store.Store {
	if m.Store != nil {
		return m.Store
	}
	dir := m.ConfigDir
	if dir == "" {
		dir = m.configDir()
	}
	return &store.Store{Dir: dir}
}

func (m *Manager) configDir() string {
	if m.ConfigDir != "" {
		return m.ConfigDir
	}
	if m.Store != nil {
		return m.Store.Dir
	}
	if d, err := store.DefaultDir(); err == nil {
		return d
	}
	return ""
}

func (m *Manager) home() (string, error) {
	if m.HomeDir != "" {
		return m.HomeDir, nil
	}
	return os.UserHomeDir()
}

func (m *Manager) uid() int {
	if m.UID != 0 {
		return m.UID
	}
	return os.Getuid()
}

func (m *Manager) runner() CommandRunner {
	if m.Runner != nil {
		return m.Runner
	}
	return execCommandRunner
}

func (m *Manager) pidAlive(pid int) bool {
	if m.PIDAliveFunc != nil {
		return m.PIDAliveFunc(pid)
	}
	return store.PIDAlive(pid)
}

func (m *Manager) signalFunc() func(int, syscall.Signal) error {
	if m.SignalFunc != nil {
		return m.SignalFunc
	}
	return syscall.Kill
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// PlistPath returns this manager's plist file path.
func (m *Manager) PlistPath() (string, error) {
	if m.plistPathOverride != "" {
		return m.plistPathOverride, nil
	}
	home, err := m.home()
	if err != nil {
		return "", err
	}
	return PlistPathForHome(home)
}

func (m *Manager) domainTarget() string {
	return fmt.Sprintf("gui/%d/%s", m.uid(), Label)
}

func (m *Manager) guiDomain() string { return fmt.Sprintf("gui/%d", m.uid()) }

// ResolvedEnvironment is the plist EnvironmentVariables map: the
// config environment verbatim except PATH, which is the override when
// set, else BuildPATH(captured, "").
func (m *Manager) ResolvedEnvironment() map[string]string {
	env := make(map[string]string, len(m.Environment)+1)
	for k, v := range m.Environment {
		env[k] = v
	}
	env["PATH"] = BuildPATH(m.CapturedPATH, m.Environment["PATH"])
	return env
}

// LeanDaemonBinary is the sibling lean daemon binary name (see
// cmd/pr-manager-daemon): when an executable file of this name sits
// next to the resolved pr-manager binary, install points the plist
// at it instead — same `daemon run` argv, a fraction of the idle
// RSS (no TUI/markdown stack linked in). Absent sibling: the main
// binary is used, as before.
const LeanDaemonBinary = "pr-manager-daemon"

func (m *Manager) binaryPath() (string, error) {
	path, _, err := m.resolvedBinaryPath()
	return path, err
}

// resolvedBinaryPath picks the binary the plist should point at:
// the lean sibling next to the *resolved* main binary when it is
// executable, else the main binary itself. Symlinks are evaluated
// first (Homebrew/stow/~/bin farms): without EvalSymlinks the
// sibling lookup happens beside the link and silently picks a
// stale executable or misses the real sibling. The fallback to
// the main binary is never silent: the returned warning is ""
// only when the lean sibling was chosen, and explains the
// fallback otherwise (absent, directory, or non-executable).
func (m *Manager) resolvedBinaryPath() (path string, warning string, err error) {
	raw := m.BinaryPath
	if raw == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", "", fmt.Errorf("daemon: locate current binary: %w", err)
		}
		raw = exe
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", "", fmt.Errorf("daemon: binary path %q: %w", raw, err)
	}
	if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		abs = resolved
	}
	sibling := filepath.Join(filepath.Dir(abs), LeanDaemonBinary)
	if sibling == abs {
		return abs, "", nil
	}
	st, serr := os.Stat(sibling)
	switch {
	case serr != nil:
		return abs, fmt.Sprintf("lean daemon binary %s not found next to %s; falling back to the main binary (less memory-efficient); install both binaries side by side, e.g. scripts/install.sh", sibling, abs), nil
	case st.IsDir() || st.Mode().Perm()&0o111 == 0:
		return abs, fmt.Sprintf("lean daemon binary %s exists but is not executable; falling back to the main binary %s (less memory-efficient); make it executable or reinstall both binaries, e.g. scripts/install.sh", sibling, abs), nil
	default:
		return sibling, "", nil
	}
}

// InstallResult describes a completed install.
type InstallResult struct {
	Label      string
	PlistPath  string
	BinaryPath string
	// BinaryWarning is non-empty when the plist fell back to the
	// main binary instead of the lean sibling (see
	// resolvedBinaryPath); "" when the lean sibling was chosen.
	BinaryWarning    string
	ConfigDir        string
	DaemonLogPath    string
	ProgramArguments []string
	PlistPATH        string
	Loaded           bool
}

// Install writes the plist and loads it (SPEC 6). It is idempotent:
// any existing service is booted out first, the plist is replaced
// atomically, then `launchctl bootstrap gui/<uid> <plist>` loads it.
func (m *Manager) Install() (InstallResult, error) {
	binary, binaryWarning, err := m.resolvedBinaryPath()
	if err != nil {
		return InstallResult{}, err
	}
	configDir := m.configDir()
	if configDir == "" {
		return InstallResult{}, errors.New("daemon: empty config dir")
	}
	home, err := m.home()
	if err != nil {
		return InstallResult{}, err
	}
	plistPath, err := m.PlistPath()
	if err != nil {
		return InstallResult{}, err
	}
	env := m.ResolvedEnvironment()
	includeConfigDir := !IsDefaultConfigDir(configDir, home)
	data, err := GeneratePlist(PlistParams{
		BinaryPath:       binary,
		ConfigDir:        configDir,
		IncludeConfigDir: includeConfigDir,
		Environment:      env,
	})
	if err != nil {
		return InstallResult{}, err
	}
	result := InstallResult{
		Label:            Label,
		PlistPath:        plistPath,
		BinaryPath:       binary,
		BinaryWarning:    binaryWarning,
		ConfigDir:        configDir,
		DaemonLogPath:    filepath.Join(configDir, "daemon.log"),
		ProgramArguments: ProgramArguments(binary, configDir, includeConfigDir),
		PlistPATH:        env["PATH"],
	}
	// Idempotent reinstall: unload whatever is there (tolerating
	// "not loaded"), replace the plist, load again.
	_, _ = m.runner()("launchctl", "bootout", m.domainTarget())
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return result, fmt.Errorf("daemon: create LaunchAgents dir: %w", err)
	}
	if err := store.WriteFileAtomic(plistPath, data); err != nil {
		return result, fmt.Errorf("daemon: write plist %s: %w", plistPath, err)
	}
	out, err := m.runner()("launchctl", "bootstrap", m.guiDomain(), plistPath)
	if err != nil {
		return result, fmt.Errorf("daemon: launchctl bootstrap gui/%d %s failed: %w: %s", m.uid(), plistPath, err, condense(out))
	}
	result.Loaded = true
	return result, nil
}

// UninstallResult describes an uninstall.
type UninstallResult struct {
	Label        string
	PlistPath    string
	PlistRemoved bool
	// BootoutError records a tolerated bootout failure (typically
	// "not loaded"); uninstall still succeeds when the plist is gone.
	BootoutError string
}

// Uninstall boots the service out (tolerating not-loaded) and removes
// the plist (tolerating absent). SPEC 6.
func (m *Manager) Uninstall() (UninstallResult, error) {
	plistPath, err := m.PlistPath()
	if err != nil {
		return UninstallResult{Label: Label}, err
	}
	result := UninstallResult{Label: Label, PlistPath: plistPath}
	out, bootErr := m.runner()("launchctl", "bootout", m.domainTarget())
	if bootErr != nil {
		result.BootoutError = strings.TrimSpace(out)
		if result.BootoutError == "" {
			result.BootoutError = bootErr.Error()
		}
	}
	if err := os.Remove(plistPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return result, nil
		}
		return result, fmt.Errorf("daemon: remove plist %s: %w", plistPath, err)
	}
	result.PlistRemoved = true
	return result, nil
}

// RestartResult describes a restart.
type RestartResult struct {
	Label string
}

// Restart kickstarts the loaded service (`launchctl kickstart -k`).
// When the service is not loaded it fails with ErrNotLoaded naming
// the install fix.
func (m *Manager) Restart() (RestartResult, error) {
	out, err := m.runner()("launchctl", "kickstart", "-k", m.domainTarget())
	if err != nil {
		return RestartResult{Label: Label}, fmt.Errorf("%w: %s (launchctl kickstart failed: %v: %s); run 'pr-manager daemon install' to install and load it", ErrNotLoaded, m.domainTarget(), err, condense(out))
	}
	return RestartResult{Label: Label}, nil
}

// PollResult describes a queued poll.
type PollResult struct {
	Label string
	PID   int
}

// Poll queues an immediate poll on the running daemon by sending
// SIGUSR1 to the PID recorded in daemon.pid (same pidfile + liveness
// logic Status uses). Missing, unparseable, or stale pidfile fails
// with ErrNotRunning and nothing is signalled; a daemon that dies
// between the liveness check and the signal (ESRCH) is likewise
// ErrNotRunning. Unreadable pidfiles and other signal failures are
// plain errors. Poll is async by contract: it queues the poll, it
// does not wait for it.
//
// Residual risk (accepted, pre-existing — Service.SignalDaemon has
// the same shape): liveness is not identity. A stale pidfile whose
// PID was reused by an unrelated process passes PIDAlive and the
// signal lands there. Verifying process identity before signalling
// is a possible follow-up.
func (m *Manager) Poll() (PollResult, error) {
	st := m.store()
	pidPath := st.DaemonPIDPath()
	pid, present, err := ReadPIDFile(pidPath)
	switch {
	case err != nil && present:
		return PollResult{Label: Label}, fmt.Errorf("%w: pidfile %s is unparseable: %v", ErrNotRunning, pidPath, err)
	case err != nil:
		return PollResult{Label: Label}, fmt.Errorf("read pidfile %s: %w", pidPath, err)
	case !present:
		return PollResult{Label: Label}, fmt.Errorf("%w: no pidfile at %s", ErrNotRunning, pidPath)
	case !m.pidAlive(pid):
		return PollResult{Label: Label}, fmt.Errorf("%w: pid %d in %s is not alive (stale pidfile)", ErrNotRunning, pid, pidPath)
	}
	if err := m.signalFunc()(pid, syscall.SIGUSR1); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return PollResult{Label: Label}, fmt.Errorf("%w: pid %d died before it could be signalled", ErrNotRunning, pid)
		}
		return PollResult{Label: Label}, fmt.Errorf("signal daemon pid %d: %w", pid, err)
	}
	return PollResult{Label: Label, PID: pid}, nil
}

// Status is the `daemon status` data object (schema_version 1,
// additive-only). Unknown values are explicit: NextPollUnknown with a
// reason, pid fields nil when no pidfile exists, LastPollAt nil when
// no poll has ever succeeded. Nothing is fabricated: the next-poll
// estimate is anchored at the last recorded poll time plus the stored
// delay (or the clamped interval after a success), and nil whenever
// the daemon is not provably running or no poll has run yet.
type Status struct {
	Label            string   `json:"label"`
	ConfigDir        string   `json:"config_dir"`
	PlistPath        string   `json:"plist_path"`
	Installed        bool     `json:"installed"`
	PlistError       string   `json:"plist_error,omitempty"`
	PlistPATH        string   `json:"plist_environment_path"`
	ProgramArguments []string `json:"program_arguments,omitempty"`
	// BinaryPath is the installed plist's program (ProgramArguments[0]);
	// "" when not installed/unreadable. BinaryWarning explains a
	// stale/mismatched plist program or a lean-sibling fallback;
	// "" when the plist program matches the resolved binary.
	BinaryPath              string     `json:"binary_path,omitempty"`
	BinaryWarning           string     `json:"binary_warning,omitempty"`
	Loaded                  bool       `json:"loaded"`
	LoadedError             string     `json:"loaded_error,omitempty"`
	PIDFile                 string     `json:"pid_file"`
	PIDFilePID              *int       `json:"pid_file_pid"`
	PIDFileError            string     `json:"pid_file_error,omitempty"`
	Running                 bool       `json:"running"`
	DaemonLogPath           string     `json:"daemon_log_path"`
	LastPollAt              *time.Time `json:"last_poll_at"`
	PollError               string     `json:"poll_error"`
	PollErrorAt             *time.Time `json:"poll_error_at,omitempty"`
	ConsecutivePollFailures int        `json:"consecutive_poll_failures"`
	NextPollDelaySeconds    int        `json:"next_poll_delay_seconds"`
	PollIntervalSeconds     int        `json:"poll_interval_seconds"`
	NextPollAt              *time.Time `json:"next_poll_at"`
	NextPollUnknown         bool       `json:"next_poll_unknown"`
	NextPollUnknownReason   string     `json:"next_poll_unknown_reason,omitempty"`
	StateError              string     `json:"state_error,omitempty"`
	// NextSchedule is the soonest upcoming schedule slot across all
	// entries (D5); nil/absent when no parseable schedule exists.
	// Unparseable hand-edited cron/timezone entries are skipped
	// silently (no error count in v1).
	NextSchedule *NextSchedule `json:"next_schedule,omitempty"`
}

// NextSchedule is one soonest upcoming schedule slot (D5).
type NextSchedule struct {
	Name    string    `json:"name"`
	Scope   string    `json:"scope"` // feature|pr (owning entry)
	Feature string    `json:"feature"`
	PRURL   string    `json:"pr_url,omitempty"`
	NextDue time.Time `json:"next_due"`
}

// soonestSchedule computes NextSchedule from tracking + state:
// per schedule, cronparse.NextDue(cron, tz, lastSlot, now). Archived
// features (and their PRs) are skipped — the poll never evaluates
// them (D19). Ties keep the first in tracking order (feature
// schedules before PR schedules within a feature, names sorted);
// state may be nil (slots then absent). Tracking decodes tolerantly
// (MED-1): a bad-shaped schedule unit (e.g. timeout_seconds: "abc")
// is omitted like in poll, siblings still count; skips are ignored
// because status is best-effort. Structural errors still yield nil.
func (m *Manager) soonestSchedule(st *store.Store, state *store.State) *NextSchedule {
	f, err := st.LoadTracking()
	if err != nil {
		return nil
	}
	tr, _, err := store.DecodeTrackingTolerant(f)
	if err != nil {
		return nil
	}
	now := m.now()
	var best *NextSchedule
	consider := func(scope, feature, prURL, name string, cfg store.ScheduleConfig, slots map[string]store.ScheduleState) {
		var lastSlot *time.Time
		if sst, present := slots[name]; present && sst.LastFiredSlot != nil {
			lastSlot = sst.LastFiredSlot
		}
		next, nerr := cronparse.NextDue(cfg.Cron, cfg.Timezone, lastSlot, now)
		if nerr != nil {
			return
		}
		next = next.UTC().Truncate(time.Second)
		if best == nil || next.Before(best.NextDue) {
			best = &NextSchedule{Name: name, Scope: scope, Feature: feature, PRURL: prURL, NextDue: next}
		}
	}
	sortedNames := func(m map[string]store.ScheduleConfig) []string {
		names := make([]string, 0, len(m))
		for n := range m {
			names = append(names, n)
		}
		sort.Strings(names)
		return names
	}
	for _, feat := range tr.Features {
		if feat.Archived {
			continue
		}
		var fSlots map[string]store.ScheduleState
		if state != nil {
			if fs, ok := state.Features[feat.Name]; ok {
				fSlots = fs.Schedules
			}
		}
		for _, name := range sortedNames(feat.Schedules) {
			consider("feature", feat.Name, "", name, feat.Schedules[name], fSlots)
		}
		for _, pr := range feat.PRs {
			var pSlots map[string]store.ScheduleState
			if state != nil {
				if entry, ok := state.PRs[pr.URL]; ok {
					pSlots = entry.Schedules
				}
			}
			for _, name := range sortedNames(pr.Schedules) {
				consider("pr", feat.Name, pr.URL, name, pr.Schedules[name], pSlots)
			}
		}
	}
	return best
}

// Status reports installed/loaded/running/last-poll honestly. A
// state.yaml or plist problem is reported in its error field rather
// than failing the whole status (status is a diagnostic).
func (m *Manager) Status() (Status, error) {
	st := m.store()
	plistPath, err := m.PlistPath()
	if err != nil {
		return Status{}, err
	}
	out := Status{
		Label:         Label,
		ConfigDir:     st.Dir,
		PlistPath:     plistPath,
		PIDFile:       st.DaemonPIDPath(),
		DaemonLogPath: st.DaemonLogPath(),
	}

	if info, present, perr := ReadPlist(plistPath); present {
		out.Installed = true
		if perr != nil {
			out.PlistError = perr.Error()
		} else {
			out.PlistPATH = info.EnvPATH()
			out.ProgramArguments = info.ProgramArguments
			if len(info.ProgramArguments) > 0 {
				out.BinaryPath = info.ProgramArguments[0]
			}
		}
	}
	// Binary visibility (issue #1): the chosen daemon binary must
	// never be invisible. When the plist program differs from the
	// binary resolution would pick now (stale repo-path plist,
	// sibling appeared/disappeared), say so; when not installed,
	// surface the lean-sibling fallback warning that install
	// would emit.
	if resolved, resolveWarning, rerr := m.resolvedBinaryPath(); rerr == nil {
		switch {
		case out.Installed && out.BinaryPath != "" && out.BinaryPath != resolved:
			out.BinaryWarning = fmt.Sprintf("installed plist program %s differs from resolved daemon binary %s; run 'pr-manager daemon install' to refresh", out.BinaryPath, resolved)
		case !out.Installed && resolveWarning != "":
			out.BinaryWarning = resolveWarning
		}
	}

	if lout, lerr := m.runner()("launchctl", "print", m.domainTarget()); lerr != nil {
		out.Loaded = false
		out.LoadedError = condense(lout)
		if out.LoadedError == "" {
			out.LoadedError = lerr.Error()
		}
	} else {
		out.Loaded = true
	}

	if pid, present, perr := ReadPIDFile(st.DaemonPIDPath()); perr != nil {
		out.PIDFileError = perr.Error()
	} else if present {
		p := pid
		out.PIDFilePID = &p
		out.Running = pid > 0 && m.pidAlive(pid)
	}

	cfg, _ := LoadConfigLenient(st)
	out.PollIntervalSeconds = poll.ClampPollIntervalSeconds(cfg.PollIntervalSeconds)

	state, serr := st.LoadState()
	if serr != nil {
		out.StateError = serr.Error()
	} else {
		out.LastPollAt = state.GeneratedAt
		out.PollError = state.PollError
		out.PollErrorAt = state.PollErrorAt
		out.ConsecutivePollFailures = state.ConsecutivePollFailures
		out.NextPollDelaySeconds = state.NextPollDelaySeconds
	}
	if serr == nil {
		out.NextSchedule = m.soonestSchedule(st, state)
	} else {
		out.NextSchedule = m.soonestSchedule(st, nil)
	}

	switch {
	case !out.Running:
		out.NextPollUnknown = true
		out.NextPollUnknownReason = "daemon not running (no live pid in pidfile)"
	default:
		anchor := laterTime(out.LastPollAt, out.PollErrorAt)
		if anchor == nil {
			out.NextPollUnknown = true
			out.NextPollUnknownReason = "no poll has run yet (no generated_at/poll_error_at in state.yaml)"
		} else {
			delaySec := out.NextPollDelaySeconds
			if delaySec <= 0 {
				delaySec = out.PollIntervalSeconds
			}
			next := anchor.Add(time.Duration(delaySec) * time.Second).UTC()
			out.NextPollAt = &next
		}
	}
	return out, nil
}

func laterTime(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case b.After(*a):
		return b
	default:
		return a
	}
}

func condense(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	parts := strings.Fields(s)
	joined := strings.Join(parts, " ")
	if len(joined) > 500 {
		return joined[:500] + "..."
	}
	return joined
}
