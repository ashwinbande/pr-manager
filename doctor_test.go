package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeGH installs a stub `gh` script dir and points PATH at it.
// mode: "authed" (auth status exits 0), "unauthed" (exits 1), "missing"
// (empty dir, no gh at all).
func writeFakeGH(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	if mode == "missing" {
		t.Setenv("PATH", dir)
		return
	}
	exitCode := 0
	if mode == "unauthed" {
		exitCode = 1
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" +
		"  echo \"Logged in to github.com as fakeuser (stub)\"\n" +
		"  exit " + itoa(exitCode) + "\n" +
		"fi\n" +
		"echo \"unexpected gh args: $@\" >&2\n" +
		"exit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	return "1"
}

func TestDoctorPassesWithFakeGhAndStockConfig(t *testing.T) {
	writeFakeGH(t, "authed")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, stderr := runCapture("--config-dir", dir, "doctor")
	if code != 0 {
		t.Fatalf("doctor exit=%d stdout=%q stderr=%q, want 0", code, stdout, stderr)
	}
	for _, want := range []string{
		"config dir: " + dir,
		"config file: " + filepath.Join(dir, "config.yaml"),
		"tracking file: " + filepath.Join(dir, "tracking.yaml"),
		"state file: " + filepath.Join(dir, "state.yaml"),
		"ui file: " + filepath.Join(dir, "ui.yaml"),
		"PASS config:",
		"PASS gh present:",
		"PASS gh authed:",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor stdout missing %q\n--- stdout ---\n%s", want, stdout)
		}
	}
	if stderr != "" {
		t.Errorf("doctor stderr = %q, want empty on pass", stderr)
	}

	// JSON success envelope with structured checks.
	code, stdout, _ = runCapture("--config-dir", dir, "--json", "doctor")
	if code != 0 {
		t.Fatalf("doctor --json exit=%d stdout=%q", code, stdout)
	}
	var env struct {
		SchemaVersion int  `json:"schema_version"`
		OK            bool `json:"ok"`
		Data          struct {
			ConfigPath string `json:"config_path"`
			Checks     []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
				Detail string `json:"detail"`
			} `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("decode doctor JSON: %v (%s)", err, stdout)
	}
	if env.SchemaVersion != 1 || !env.OK || env.Data.ConfigPath != filepath.Join(dir, "config.yaml") {
		t.Fatalf("doctor envelope = %+v", env)
	}
	if len(env.Data.Checks) != 3 {
		t.Fatalf("doctor checks = %+v, want 3", env.Data.Checks)
	}
	for _, check := range env.Data.Checks {
		if check.Status != "pass" {
			t.Errorf("check %q status = %q, want pass", check.Name, check.Status)
		}
	}
}

func TestDoctorUnauthedGhExits3(t *testing.T) {
	writeFakeGH(t, "unauthed")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 3 {
		t.Fatalf("doctor exit=%d, want 3 (gh failure); stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "PASS gh present:") || !strings.Contains(stdout, "FAIL gh authed:") {
		t.Errorf("doctor stdout = %q, want gh authed FAIL", stdout)
	}

	code, stdout, stderr := runCapture("--config-dir", dir, "--json", "doctor")
	if code != 3 || stdout != "" {
		t.Fatalf("doctor --json exit=%d stdout=%q, want 3 with empty stdout", code, stdout)
	}
	env := decodeEnvelope(t, stderr)
	if env.OK || env.Error.Code != "gh_auth_failed" {
		t.Fatalf("doctor --json envelope = %+v", env)
	}
}

func TestDoctorMissingGhExits3(t *testing.T) {
	writeFakeGH(t, "missing")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 3 {
		t.Fatalf("doctor exit=%d, want 3; stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL gh present:") {
		t.Errorf("doctor stdout = %q, want gh present FAIL", stdout)
	}
}

func TestDoctorConfigProblemsExit2(t *testing.T) {
	writeFakeGH(t, "authed")

	// Missing config.
	dir := t.TempDir()
	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (no config) exit=%d, want 2; stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL config:") || !strings.Contains(stdout, "not found") {
		t.Errorf("doctor stdout = %q, want config not-found FAIL", stdout)
	}
	// Paths are still reported.
	if !strings.Contains(stdout, "tracking file: "+filepath.Join(dir, "tracking.yaml")) {
		t.Errorf("doctor stdout does not report paths:\n%s", stdout)
	}

	// Invalid config (quoted placeholder).
	writeConfigFile(t, dir, "config_version: 1\nhooks:\n  ci_failed:\n    - command: 'echo \"{{title}}\"'\n")
	code, stdout, _ = runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (invalid config) exit=%d, want 2; stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL config:") || !strings.Contains(stdout, "must not be quoted") {
		t.Errorf("doctor stdout = %q, want the config validation failure", stdout)
	}
}
