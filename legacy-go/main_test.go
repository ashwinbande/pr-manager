package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCapture(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestIsInteractiveModeJSONNeverPromptsInPTY(t *testing.T) {
	// /dev/null is a character device, so *os.File handles to it
	// satisfy isTerminalFile as stand-in TTY files.
	tty1, err := os.Open("/dev/null")
	if err != nil {
		t.Fatalf("open /dev/null: %v", err)
	}
	defer tty1.Close()
	tty2, err := os.Open("/dev/null")
	if err != nil {
		t.Fatalf("open /dev/null: %v", err)
	}
	defer tty2.Close()

	// A regular file is not a character device.
	regular, err := os.OpenFile(filepath.Join(t.TempDir(), "regular"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open regular file: %v", err)
	}
	defer regular.Close()

	cases := []struct {
		name       string
		jsonMode   bool
		stdout     any
		stdin      any
		wantActive bool
	}{
		{"json+TTY+TTY (PTY agent shell)", true, tty1, tty2, false},
		{"text+TTY+TTY", false, tty1, tty2, true},
		{"text+non-TTY stdin", false, tty1, regular, false},
		{"text+non-TTY stdout", false, regular, tty2, false},
		{"text+buffer stdout", false, &bytes.Buffer{}, tty2, false},
	}
	for _, tc := range cases {
		if got := isInteractiveMode(tc.jsonMode, tc.stdout, tc.stdin); got != tc.wantActive {
			t.Errorf("%s: isInteractiveMode = %v, want %v", tc.name, got, tc.wantActive)
		}
	}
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
