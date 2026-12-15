package main

// Issue #17: feature create --icon/--color CLI parsing.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeatureCreateIconColorCLI(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Rocket", "--icon", "🚀", "--color", "blue")

	content, err := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if !strings.Contains(string(content), "color: blue") {
		t.Fatalf("tracking.yaml missing color: blue:\n%s", content)
	}
	// JSON view carries both.
	stdout, _ := mustRun(t, dir, "--json", "feature", "show", "Rocket")
	if !strings.Contains(stdout, `"icon":"🚀"`) || !strings.Contains(stdout, `"color":"blue"`) {
		t.Fatalf("feature show JSON missing icon/color: %q", stdout)
	}

	// Issue #28: no flags on a new feature assigns a random icon
	// and a preset color (Rocket/blue is the top feature, so the
	// picked color must not be blue). JSON carries both.
	mustRun(t, dir, "feature", "create", "Randomized")
	stdout, _ = mustRun(t, dir, "--json", "feature", "show", "Randomized")
	if strings.Contains(stdout, `"icon":""`) || strings.Contains(stdout, `"color":""`) || strings.Contains(stdout, `"color":"blue"`) {
		t.Fatalf("randomized feature JSON icon/color wrong: %q", stdout)
	}

	// Bad color: exit 2, error lists presets, nothing created.
	code, _, stderr := runCapture(argsFor(dir, "feature", "create", "Bad", "--color", "pink")...)
	if code != 2 || !strings.Contains(stderr, "red") {
		t.Fatalf("bad color exit=%d stderr=%q, want 2 listing presets", code, stderr)
	}
	// Bad icon: exit 2.
	code, _, stderr = runCapture(argsFor(dir, "feature", "create", "Bad2", "--icon", "ab")...)
	if code != 2 || !strings.Contains(stderr, "single emoji") {
		t.Fatalf("bad icon exit=%d stderr=%q, want 2 single-emoji error", code, stderr)
	}
	// Changing icon on an existing feature via create: exit 2
	// (creation-time only; hand edit in tracking.yaml).
	code, _, stderr = runCapture(argsFor(dir, "feature", "create", "Rocket", "--icon", "🐢")...)
	if code != 2 {
		t.Fatalf("icon change on existing exit=%d stderr=%q, want 2", code, stderr)
	}
	// Same-value upsert stays a noop (exit 0).
	mustRun(t, dir, "feature", "create", "Rocket", "--icon", "🚀", "--color", "blue")

	// --help lists the flags and preset names.
	code, stdout, _ = runCapture(argsFor(dir, "feature", "create", "--help")...)
	if code != 0 {
		t.Fatalf("feature create --help exit=%d, want 0", code)
	}
	for _, want := range []string{"--icon", "--color", "red", "gray"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("feature create --help missing %q:\n%s", want, stdout)
		}
	}
}
