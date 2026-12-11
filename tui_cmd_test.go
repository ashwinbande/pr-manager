package main

import "testing"

// Task 12 launch wiring: `pr-manager` with no subcommand launches the
// TUI (through the launchTUI seam — no TTY in tests), and a
// global --config-dir with no subcommand is honoured.
func TestNoArgsLaunchesTUI(t *testing.T) {
	orig := launchTUI
	defer func() { launchTUI = orig }()

	var launches []string
	launchTUI = func(c *cli) int {
		launches = append(launches, c.opts.configDir)
		return 0
	}

	code, _, _ := runCapture()
	if code != 0 {
		t.Fatalf("no-args exit code = %d, want 0", code)
	}
	code, _, _ = runCapture("--config-dir", "/tmp/pr-manager-tui-test")
	if code != 0 {
		t.Fatalf("--config-dir no-subcommand exit code = %d, want 0", code)
	}
	if len(launches) != 2 {
		t.Fatalf("launches = %v, want 2 (bare + --config-dir)", launches)
	}
	if launches[0] != "" || launches[1] != "/tmp/pr-manager-tui-test" {
		t.Fatalf("launch config dirs = %v, want [\"\" \"/tmp/pr-manager-tui-test\"]", launches)
	}

	// Explicit help must still show help, not launch.
	launches = nil
	code, stdout, _ := runCapture("--help")
	if code != 0 || len(launches) != 0 {
		t.Fatalf("--help code=%d launches=%v, want help without launch", code, launches)
	}
	if stdout == "" {
		t.Fatalf("--help produced no output")
	}
}
