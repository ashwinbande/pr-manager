package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCapture(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestHelp(t *testing.T) {
	// Note: {} (no args) used to show help; since Task 12 it
	// launches the TUI — covered by TestNoArgsLaunchesTUI.
	for _, args := range [][]string{
		{"--help"},
		{"-h"},
		{"help"},
	} {
		code, stdout, stderr := runCapture(args...)
		if code != 0 {
			t.Errorf("args %v: exit code = %d, want 0", args, code)
		}
		if !strings.Contains(stdout, "Usage:") || !strings.Contains(stdout, "version") {
			t.Errorf("args %v: stdout missing usage/version:\n%s", args, stdout)
		}
		if stderr != "" {
			t.Errorf("args %v: stderr = %q, want empty", args, stderr)
		}
	}
}

func TestVersion(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}} {
		code, stdout, stderr := runCapture(args...)
		if code != 0 {
			t.Errorf("args %v: exit code = %d, want 0", args, code)
		}
		if !strings.Contains(stdout, "pr-manager ") {
			t.Errorf("args %v: stdout = %q, want it to contain %q", args, stdout, "pr-manager ")
		}
		if stderr != "" {
			t.Errorf("args %v: stderr = %q, want empty", args, stderr)
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	// `pr` became a real command group in Task 6 (tracking writes);
	// use a nonsense top-level command for the unknown-command path.
	code, stdout, stderr := runCapture("frobnicate")
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (usage error, SPEC section 10.5)", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, `unknown command "frobnicate"`) {
		t.Errorf("stderr = %q, want it to name the unknown command", stderr)
	}
}
