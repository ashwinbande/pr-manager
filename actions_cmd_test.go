package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func runActionsCLI(dir string, jsonMode bool, yes bool, sig func(int, syscall.Signal) error, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	c := &cli{
		stdout:       &stdout,
		stderr:       &stderr,
		opts:         globalOptions{configDir: dir, json: jsonMode, yes: yes},
		stdin:        strings.NewReader(""),
		daemonSignal: sig,
	}
	code := c.cmdFeature(args)
	return code, stdout.String(), stderr.String()
}

func actionsTestDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), "tracking_version: 1\nfeatures:\n  - name: Feat\n    prs:\n      - url: https://github.com/owner/my-app/pull/7002\n")
	return dir
}

func TestRunActionCLIConfirmEnvelope(t *testing.T) {
	dir := actionsTestDir(t)
	sig := func(pid int, s syscall.Signal) error { return nil }
	// Live pidfile = this test process.
	if err := os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(itoaTest(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Add a confirm:true feature action via CLI.
	code, out, errOut := runActionsCLI(dir, true, false, sig,
		"add-action", "Feat", "--name", "delete-workspace", "--on", "feature", "--confirm", "--command", "orca workspace delete {{feature}}")
	if code != 0 {
		t.Fatalf("add-action exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	// run-action without --yes: exit 4, empty stdout (--json), envelope on stderr.
	code, out, errOut = runActionsCLI(dir, true, false, sig, "run-action", "Feat", "delete-workspace")
	if code != 4 {
		t.Fatalf("run-action exit=%d stdout=%s stderr=%s, want 4", code, out, errOut)
	}
	if strings.TrimSpace(out) != "" {
		t.Errorf("stdout = %q, want empty in --json mode", out)
	}
	env := decodeJSONEnvelope(t, errOut)
	if env.Error.Code != "confirmation_required" {
		t.Errorf("code = %q, want confirmation_required", env.Error.Code)
	}
	if env.Error.Message != `action "delete-workspace" requires confirmation` {
		t.Errorf("message = %q", env.Error.Message)
	}
	if !strings.Contains(env.Error.Hint, "orca workspace delete") || !strings.Contains(env.Error.Hint, "--yes") {
		t.Errorf("hint = %q, want rendered command + --yes instruction", env.Error.Hint)
	}
	// With --yes: queued receipt.
	code, out, errOut = runActionsCLI(dir, true, true, sig, "run-action", "Feat", "delete-workspace")
	if code != 0 {
		t.Fatalf("run-action --yes exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	env = decodeJSONEnvelope(t, out)
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	if data["action"] != "delete-workspace" || data["level"] != "feature" || data["queued"] != true || data["feature"] != "Feat" {
		t.Errorf("receipt data = %+v", data)
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func TestRunActionCLIDaemonDown(t *testing.T) {
	dir := actionsTestDir(t)
	sig := func(pid int, s syscall.Signal) error { return nil }
	code, _, errOut := runActionsCLI(dir, true, false, sig, "run-action", "Feat", "nope")
	if code != 2 {
		t.Fatalf("exit=%d stderr=%s, want 2", code, errOut)
	}
	env := decodeJSONEnvelope(t, errOut)
	if env.Error.Code != "daemon_not_running" {
		t.Errorf("code = %q, want daemon_not_running (liveness runs first)", env.Error.Code)
	}
}
