package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// In-process argv behaviour (the run() adapter over daemoncmd).
func TestRunHelpVersionAndUsageErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Usage:") {
		t.Errorf("--help exit=%d stdout=%q stderr=%q, want 0 + usage", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"daemon", "run", "--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Usage:") {
		t.Errorf("daemon run --help exit=%d stdout=%q, want 0 + usage", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--version"}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "pr-manager-daemon ") {
		t.Errorf("--version exit=%d stdout=%q, want 0 + version line", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"frobnicate"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "unexpected argument") {
		t.Errorf("unexpected arg exit=%d stderr=%q, want 2 + usage error", code, stderr.String())
	}
}

// Exec smoke (issue #1): build the real lean binary and prove the
// seeded-pidfile refusal exits 2 end-to-end (argv -> daemoncmd ->
// Loop pidfile guard -> plain stderr rendering).
func TestLeanBinarySeededPidfileRefusalSmoke(t *testing.T) {
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "pr-manager-daemon")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("go build lean binary: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("config_version: 1\npoll_interval_seconds: 90\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--config-dir", dir, "daemon", "run")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatalf("lean binary exit=0 stdout=%q stderr=%q, want refusal exit 2", stdout.String(), stderr.String())
	}
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("lean binary err=%v, want exit 2 (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "already running") {
		t.Errorf("stderr=%q, want already-running refusal", stderr.String())
	}
}
