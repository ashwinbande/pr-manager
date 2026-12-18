package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"pr-manager/internal/config"
	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

// `pr-manager doctor` (Tasks 2+10): gh present + authed, config validates,
// config-dir paths reported, and the launchd environment verified
// (SPEC 6/10.2): the installed plist's EnvironmentVariables.PATH must
// contain the directory of the gh resolved from the current shell.
//
// Exit-code ranking for the plist checks (Task 10 decision): a plist
// PATH failure — and a missing plist program binary (issue #1) — is
// a defective *installed daemon configuration*, so it ranks with
// config failures — exit 2, just below config.yaml itself and above
// the gh checks (existing precedence config(2) > gh(3)).
// When the daemon is not installed the checks are WARNs, not failures:
// running without a daemon is a supported state (SPEC 6), so doctor
// still exits 0. A WARN also covers "gh not on the shell PATH", where
// there is no directory to test the plist against (the gh failure
// itself already exits 3; masking it as exit 2 would be wrong).

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "pass", "fail" or "warn"
	Detail string `json:"detail"`
}

type doctorData struct {
	ConfigDir    string        `json:"config_dir"`
	ConfigPath   string        `json:"config_path"`
	TrackingPath string        `json:"tracking_path"`
	StatePath    string        `json:"state_path"`
	UIPath       string        `json:"ui_path"`
	Checks       []doctorCheck `json:"checks"`
}

type doctorOutcome struct {
	data        doctorData
	exitCode    int // 0 pass, 2 config failure, 3 gh failure (SPEC 10.5)
	failCode    string
	failMessage string
	hint        string
}

func (c *cli) cmdDoctor(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager doctor [--config-dir <path>] [--json]\n\nCheck gh presence/auth, config validity, the installed launchd plist PATH, and report config-dir paths.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager doctor: %v", err), "Run 'pr-manager doctor --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager doctor: unexpected argument %q", positional[0]), "Run 'pr-manager doctor --help' for usage")
	}

	s, ok := c.newStore()
	if !ok {
		return 2
	}
	outcome := runDoctor(s)

	if outcome.exitCode != 0 {
		if c.opts.json {
			return c.failExit(outcome.failCode, outcome.failMessage, outcome.hint, outcome.exitCode)
		}
		c.printDoctorReport(outcome)
		return outcome.exitCode
	}

	if c.opts.json {
		c.printJSONSuccess(outcome.data)
		return 0
	}
	c.printDoctorReport(outcome)
	return 0
}

func (c *cli) printDoctorReport(o doctorOutcome) {
	fmt.Fprintf(c.stdout, "config dir: %s\n", o.data.ConfigDir)
	fmt.Fprintf(c.stdout, "config file: %s\n", o.data.ConfigPath)
	fmt.Fprintf(c.stdout, "tracking file: %s\n", o.data.TrackingPath)
	fmt.Fprintf(c.stdout, "state file: %s\n", o.data.StatePath)
	fmt.Fprintf(c.stdout, "ui file: %s\n", o.data.UIPath)
	for _, check := range o.data.Checks {
		status := strings.ToUpper(check.Status)
		if status != "PASS" && status != "FAIL" && status != "WARN" {
			status = "FAIL"
		}
		fmt.Fprintf(c.stdout, "%s %s: %s\n", status, check.Name, check.Detail)
	}
}

func runDoctor(s *store.Store) doctorOutcome {
	data := doctorData{
		ConfigDir:    s.Dir,
		ConfigPath:   s.ConfigPath(),
		TrackingPath: s.TrackingPath(),
		StatePath:    s.StatePath(),
		UIPath:       s.UIPath(),
	}
	var configFailed, ghFailed, plistFailed, binaryFailed bool
	var configHint, ghHint, plistHint, binaryHint string

	// Config check: exists and validates (warnings do not fail doctor).
	f, err := s.LoadConfig()
	switch {
	case err != nil:
		configFailed = true
		configHint = configLoadHint(err, s.ConfigPath(),
			"Run 'pr-manager config init' to create a starter config.yaml, then 'pr-manager config validate'",
			"Run 'pr-manager config init' to create a starter config.yaml, then 'pr-manager config validate'",
			"pr-manager doctor")
		if errors.Is(err, fs.ErrNotExist) {
			data.Checks = append(data.Checks, doctorCheck{Name: "config", Status: "fail",
				Detail: fmt.Sprintf("config file not found at %s", s.ConfigPath())})
		} else {
			data.Checks = append(data.Checks, doctorCheck{Name: "config", Status: "fail",
				Detail: fmt.Sprintf("cannot load config: %v", err)})
		}
	default:
		result := config.Validate(f, false)
		if result.HasErrors() {
			configFailed = true
			configHint = "Fix the config errors above (see 'pr-manager config validate') and re-run 'pr-manager doctor'"
			details := make([]string, len(result.Errors))
			for i, e := range result.Errors {
				details[i] = formatFileIssue(f.Path, e.Path, e.Message, e.Line)
			}
			data.Checks = append(data.Checks, doctorCheck{Name: "config", Status: "fail",
				Detail: "config is invalid: " + strings.Join(details, "; ")})
		} else {
			detail := fmt.Sprintf("%s is valid", s.ConfigPath())
			if len(result.Warnings) > 0 {
				detail += fmt.Sprintf(" (%d warning(s))", len(result.Warnings))
			}
			data.Checks = append(data.Checks, doctorCheck{Name: "config", Status: "pass", Detail: detail})
		}
	}

	// gh presence + auth checks.
	ghPath, ghErr := exec.LookPath("gh")
	if ghErr != nil {
		ghFailed = true
		ghHint = "Install the GitHub CLI (https://cli.github.com) so 'gh' is on PATH, then run 'gh auth login'"
		data.Checks = append(data.Checks, doctorCheck{Name: "gh present", Status: "fail",
			Detail: "gh not found on PATH"})
		data.Checks = append(data.Checks, doctorCheck{Name: "gh authed", Status: "fail",
			Detail: "not checked: gh is not present"})
	} else {
		data.Checks = append(data.Checks, doctorCheck{Name: "gh present", Status: "pass", Detail: ghPath})
		if detail, authErr := checkGhAuth(); authErr != nil {
			ghFailed = true
			ghHint = "Run 'gh auth login' to authenticate the GitHub CLI"
			data.Checks = append(data.Checks, doctorCheck{Name: "gh authed", Status: "fail", Detail: detail})
		} else {
			data.Checks = append(data.Checks, doctorCheck{Name: "gh authed", Status: "pass", Detail: detail})
		}
	}

	// Launchd environment check (Task 10, SPEC 6): the installed
	// plist's PATH must contain the current shell gh's directory.
	plistCheck, plistIsFailed := doctorPlistCheck(ghPath, ghErr)
	data.Checks = append(data.Checks, plistCheck)
	plistFailed = plistIsFailed
	if plistFailed {
		plistHint = "Run 'pr-manager daemon install' again so the installed plist PATH is recaptured, then re-run 'pr-manager doctor'"
	}

	// Daemon binary check (issue #1): the installed plist's
	// ProgramArguments[0] must exist — a stale repo-path plist
	// pointing at a deleted binary otherwise stays invisible.
	binaryCheck, binaryIsFailed := doctorBinaryCheck()
	data.Checks = append(data.Checks, binaryCheck)
	binaryFailed = binaryIsFailed
	if binaryFailed {
		binaryHint = "Run 'pr-manager daemon install' again so the installed plist points at an existing daemon binary, then re-run 'pr-manager doctor'"
	}

	// Action-queue check (issue #26): queued/expired manual-action
	// entries. Warn-only — an old daemon binary that never drains
	// must leave a visible trace here (SPEC 8.8).
	data.Checks = append(data.Checks, doctorQueueCheck(s))

	outcome := doctorOutcome{data: data}
	switch {
	case configFailed:
		outcome.exitCode = 2
		outcome.failCode = "config_invalid"
		outcome.hint = configHint
		outcome.failMessage = failedCheckDetails(data)
	case plistFailed:
		// Config-class failure (exit 2), ranked below config.yaml
		// itself and above gh (3); see the file doc comment.
		outcome.exitCode = 2
		outcome.failCode = "daemon_plist_path_invalid"
		outcome.hint = plistHint
		outcome.failMessage = failedCheckDetails(data)
	case binaryFailed:
		// Same config-class tier as the plist PATH failure.
		outcome.exitCode = 2
		outcome.failCode = "daemon_binary_missing"
		outcome.hint = binaryHint
		outcome.failMessage = failedCheckDetails(data)
	case ghFailed:
		outcome.exitCode = 3
		if ghErr != nil {
			outcome.failCode = "gh_missing"
		} else {
			outcome.failCode = "gh_auth_failed"
		}
		outcome.hint = ghHint
		outcome.failMessage = failedCheckDetails(data)
	}
	return outcome
}

// doctorQueueCheck lists queued manual-action entries: pass when
// the queue is empty or all entries are fresh; warn when entries
// wait (with the expired/undecodable counts named).
func doctorQueueCheck(s *store.Store) doctorCheck {
	entries, bad, err := daemon.ListQueuedActions(s.Dir)
	if err != nil {
		return doctorCheck{Name: "action queue", Status: "warn", Detail: fmt.Sprintf("cannot read action queue: %v", err)}
	}
	now := time.Now()
	expired := 0
	for _, e := range entries {
		if now.Sub(e.Action.EnqueuedAt) > daemon.QueueMaxAge {
			expired++
		}
	}
	switch {
	case len(entries) == 0 && len(bad) == 0:
		return doctorCheck{Name: "action queue", Status: "pass", Detail: "empty"}
	case expired > 0 || len(bad) > 0:
		return doctorCheck{Name: "action queue", Status: "warn",
			Detail: fmt.Sprintf("%d queued (%d expired, %d undecodable); a running daemon drains them at its next poll — check 'pr-manager daemon status'", len(entries), expired, len(bad))}
	default:
		return doctorCheck{Name: "action queue", Status: "warn",
			Detail: fmt.Sprintf("%d queued; the daemon drains them at its next poll", len(entries))}
	}
}

func failedCheckDetails(data doctorData) string {
	var parts []string
	for _, check := range data.Checks {
		if check.Status == "fail" {
			parts = append(parts, fmt.Sprintf("%s: %s", check.Name, check.Detail))
		}
	}
	return strings.Join(parts, "; ")
}

// doctorPlistCheck is the launchd-environment check (SPEC 6): pass when
// the installed plist PATH contains the gh directory resolved from the
// current shell; fail (config-class) when installed but wrong/missing/
// unparseable; warn when the daemon is not installed (a supported
// state) or when gh is not on the shell PATH (nothing to test against).
func doctorPlistCheck(ghPath string, ghErr error) (doctorCheck, bool) {
	const name = "daemon plist PATH"
	plistPath, perr := daemon.DefaultPlistPath()
	if perr != nil {
		return doctorCheck{Name: name, Status: "warn",
			Detail: fmt.Sprintf("cannot locate the LaunchAgents plist (%v); daemon install state unknown", perr)}, false
	}
	info, present, rerr := daemon.ReadPlist(plistPath)
	if !present {
		return doctorCheck{Name: name, Status: "warn",
			Detail: fmt.Sprintf("daemon not installed (no plist at %s); run 'pr-manager daemon install' to run the background daemon", plistPath)}, false
	}
	if rerr != nil {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("installed plist at %s is unparseable: %v; fix: run 'pr-manager daemon install' again", plistPath, rerr)}, true
	}
	if ghErr != nil || ghPath == "" {
		return doctorCheck{Name: name, Status: "warn",
			Detail: fmt.Sprintf("daemon installed (plist %s) but gh is not on the current shell PATH, so its directory cannot be checked against the plist PATH", plistPath)}, false
	}
	ghDir := filepath.Dir(ghPath)
	plistPATH := info.EnvPATH()
	if plistPATH == "" {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("installed plist at %s has no EnvironmentVariables.PATH; the launchd daemon may not find gh (in %s); fix: run 'pr-manager daemon install' again", plistPath, ghDir)}, true
	}
	if !daemon.PATHContains(plistPATH, ghDir) {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("plist PATH %q does not contain gh directory %s (gh resolved from the current shell); the launchd daemon cannot find gh; fix: run 'pr-manager daemon install' again", plistPATH, ghDir)}, true
	}
	return doctorCheck{Name: name, Status: "pass",
		Detail: fmt.Sprintf("plist %s PATH contains gh directory %s", plistPath, ghDir)}, false
}

// doctorBinaryCheck verifies the installed plist's program binary
// exists (issue #1). Classification mirrors the plist PATH check:
// fail (config-class, exit 2) when installed but the program is
// missing/unparseable/absent; warn when the daemon is not installed
// (a supported state).
func doctorBinaryCheck() (doctorCheck, bool) {
	const name = "daemon binary"
	plistPath, perr := daemon.DefaultPlistPath()
	if perr != nil {
		return doctorCheck{Name: name, Status: "warn",
			Detail: fmt.Sprintf("cannot locate the LaunchAgents plist (%v); daemon install state unknown", perr)}, false
	}
	info, present, rerr := daemon.ReadPlist(plistPath)
	if !present {
		return doctorCheck{Name: name, Status: "warn",
			Detail: fmt.Sprintf("daemon not installed (no plist at %s); run 'pr-manager daemon install' to run the background daemon", plistPath)}, false
	}
	if rerr != nil {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("installed plist at %s is unparseable: %v; fix: run 'pr-manager daemon install' again", plistPath, rerr)}, true
	}
	if len(info.ProgramArguments) == 0 || info.ProgramArguments[0] == "" {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("installed plist at %s has no ProgramArguments; fix: run 'pr-manager daemon install' again", plistPath)}, true
	}
	program := info.ProgramArguments[0]
	st, err := os.Stat(program)
	if err != nil {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("installed plist program %s does not exist (%v); the launchd daemon cannot start; fix: run 'pr-manager daemon install' again", program, err)}, true
	}
	if st.IsDir() {
		return doctorCheck{Name: name, Status: "fail",
			Detail: fmt.Sprintf("installed plist program %s is a directory, not an executable binary; fix: run 'pr-manager daemon install' again", program)}, true
	}
	return doctorCheck{Name: name, Status: "pass",
		Detail: fmt.Sprintf("plist program %s exists", program)}, false
}

// checkGhAuth runs `gh auth status` (read-only) with a short timeout and
// returns a one-line detail string.
func checkGhAuth() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "auth", "status")
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := condenseOutput(string(out))
		if detail != "" {
			return fmt.Sprintf("gh auth status failed: %s", detail), err
		}
		return fmt.Sprintf("gh auth status failed: %v", err), err
	}
	// On success report only the "Logged in" line (or the first line):
	// the full gh output also lists a masked token and its scopes, which
	// doctor reports/logs have no need to carry.
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "Logged in") {
			return line, nil
		}
	}
	if detail := condenseOutput(string(out)); detail != "" {
		return strings.Split(detail, "; ")[0], nil
	}
	return "gh auth status succeeded", nil
}

func condenseOutput(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return strings.Join(lines, "; ")
}
