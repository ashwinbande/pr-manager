package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"
	"time"

	"prtui/internal/config"
	"prtui/internal/store"
)

// `prtui doctor` subset (Task 2): gh present + authed, config validates,
// config-dir paths reported. The launchd-plist PATH check lands in Task 10.

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "pass" or "fail"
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
		fmt.Fprint(c.stdout, "Usage: prtui doctor [--config-dir <path>] [--json]\n\nCheck gh presence/auth, config validity, and report config-dir paths.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("prtui doctor: %v", err), "Run 'prtui doctor --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("prtui doctor: unexpected argument %q", positional[0]), "Run 'prtui doctor --help' for usage")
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
		status := "PASS"
		if check.Status != "pass" {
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
	var configFailed, ghFailed bool
	var configHint, ghHint string

	// Config check: exists and validates (warnings do not fail doctor).
	f, err := s.LoadConfig()
	switch {
	case err != nil:
		configFailed = true
		configHint = "Run 'prtui config init' to create a starter config.yaml, then 'prtui config validate'"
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
			configHint = "Fix the config errors above (see 'prtui config validate') and re-run 'prtui doctor'"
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

	outcome := doctorOutcome{data: data}
	switch {
	case configFailed:
		outcome.exitCode = 2
		outcome.failCode = "config_invalid"
		outcome.hint = configHint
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

func failedCheckDetails(data doctorData) string {
	var parts []string
	for _, check := range data.Checks {
		if check.Status != "pass" {
			parts = append(parts, fmt.Sprintf("%s: %s", check.Name, check.Detail))
		}
	}
	return strings.Join(parts, "; ")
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
