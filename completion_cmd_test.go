package main

import (
	"os/exec"
	"strings"
	"testing"
)

func TestCompletionShells(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		code, stdout, stderr := runCapture("completion", shell)
		if code != 0 {
			t.Fatalf("completion %s: exit %d want 0 (stderr %q)", shell, code, stderr)
		}
		for _, want := range []string{
			"pr-manager", "feature", "pr", "daemon", "config", "hooks",
			"doctor", "completion", "archive", "untrack", "snooze",
			"json", "config-dir", "yes", "override-stack",
			"commands", "skills", "agent", "setup", "search",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("completion %s output missing %q:\n%s", shell, want, stdout)
			}
		}
		if shell != "fish" {
			// bash/zsh spell flags with dashes; fish uses `complete -l <name>`.
			for _, want := range []string{"--json", "--config-dir", "--yes", "--override-stack", "--dir", "--file", "--dry-run", "--force"} {
				if !strings.Contains(stdout, want) {
					t.Errorf("completion %s output missing %q", shell, want)
				}
			}
		}
		if stderr != "" {
			t.Errorf("completion %s stderr = %q, want empty", shell, stderr)
		}
		// Syntax-check when the shell exists on this machine.
		var flag string
		switch shell {
		case "bash":
			flag = "-n"
		case "zsh":
			flag = "-n"
		case "fish":
			flag = "-n"
		}
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("skipping %s -n syntax check: %s not on PATH", shell, shell)
			continue
		}
		cmd := exec.Command(path, flag)
		cmd.Stdin = strings.NewReader(stdout)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s %s rejected generated script: %v\n%s\nscript:\n%s", shell, flag, err, out, stdout)
		}
	}
}

func TestCompletionUnknownShell(t *testing.T) {
	code, stdout, stderr := runCapture("completion", "powershell")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "powershell") {
		t.Errorf("stderr = %q, want it to name the unknown shell", stderr)
	}
}

func TestCompletionHelpAndMissing(t *testing.T) {
	code, stdout, _ := runCapture("completion", "--help")
	if code != 0 || !strings.Contains(stdout, "Usage: pr-manager completion") {
		t.Errorf("completion --help: exit %d stdout %q", code, stdout)
	}
	if code, _, stderr := runCapture("completion"); code != 2 {
		t.Errorf("completion (no shell): exit %d want 2 (stderr %q)", code, stderr)
	}
}
