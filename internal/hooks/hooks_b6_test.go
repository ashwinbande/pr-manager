package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// B6 (SPEC-HOOKS-V2 section 7): {{from_status}}/{{to_status}} and
// PR_MANAGER_FROM_STATUS/PR_MANAGER_TO_STATUS are populated only
// for status_changed events and empty otherwise.

func statusChangedContext(dir string) engine.EventContext {
	ectx := testContext(dir)
	ectx.Event = engine.EventStatusChanged
	ectx.Status = engine.StatusReadyToMerge
	ectx.FromStatus = engine.StatusCIFailed
	ectx.ToStatus = engine.StatusReadyToMerge
	return ectx
}

func TestB6FromToStatusPlaceholdersRenderBare(t *testing.T) {
	dir := t.TempDir()
	ectx := statusChangedContext(dir)

	got, err := Render("echo {{from_status}} {{to_status}}", ectx)
	if err != nil {
		t.Fatalf("Render bare from/to: %v", err)
	}
	if want := "echo 'ci_failed' 'ready_to_merge'"; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	// PlaceholderValues carries both raw values.
	values := PlaceholderValues(ectx)
	if values["from_status"] != "ci_failed" || values["to_status"] != "ready_to_merge" {
		t.Errorf("PlaceholderValues from/to = %q/%q, want ci_failed/ready_to_merge", values["from_status"], values["to_status"])
	}
}

func TestB6FromToStatusEnvInDoubleQuotes(t *testing.T) {
	dir := t.TempDir()
	ectx := statusChangedContext(dir)

	// Env mirrors are accepted inside double quotes by the scanner
	// (Render re-checks with config.ScanCommand, so a success here
	// proves PR_MANAGER_FROM_STATUS/PR_MANAGER_TO_STATUS joined
	// the known-env list) and pass through verbatim for the shell
	// to expand.
	cmd := `printf '%s|%s' "$PR_MANAGER_FROM_STATUS" "$PR_MANAGER_TO_STATUS"`
	got, err := Render(cmd, ectx)
	if err != nil {
		t.Fatalf("Render env in double quotes: %v", err)
	}
	if got != cmd {
		t.Errorf("Render = %q, want unchanged %q", got, cmd)
	}

	// And the env actually reaches the executed command.
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"status_changed": {{Command: "printf '%s|%s' \"$PR_MANAGER_FROM_STATUS\" \"$PR_MANAGER_TO_STATUS\" > status.txt"}},
	}}
	r := testRunner(t, dir, cfg)
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventStatusChanged, Context: ectx}})
	if len(results) != 1 || len(results[0].Commands) != 1 {
		t.Fatalf("results = %+v, want one command", results)
	}
	if cmd := results[0].Commands[0]; cmd.Error != "" || cmd.ExitCode != 0 {
		t.Fatalf("command error=%q exit=%d stderr=%q", cmd.Error, cmd.ExitCode, cmd.StderrTail)
	}
	data, err := os.ReadFile(filepath.Join(dir, "status.txt"))
	if err != nil {
		t.Fatalf("read status.txt: %v", err)
	}
	if string(data) != "ci_failed|ready_to_merge" {
		t.Errorf("env values in shell = %q, want ci_failed|ready_to_merge", data)
	}

	// EnvFor carries the raw pair too.
	env := EnvFor(ectx)
	joined := "\n" + strings.Join(env, "\n") + "\n"
	if !strings.Contains(joined, "\nPR_MANAGER_FROM_STATUS=ci_failed\n") || !strings.Contains(joined, "\nPR_MANAGER_TO_STATUS=ready_to_merge\n") {
		t.Errorf("EnvFor missing from/to pairs:\n%s", joined)
	}
}

func TestB6FromToStatusEmptyForNonStatusEvents(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir) // ci_failed event, no From/To populated

	got, err := Render("echo {{from_status}} {{to_status}}", ectx)
	if err != nil {
		t.Fatalf("Render bare from/to on ci_failed: %v", err)
	}
	if want := "echo '' ''"; got != want {
		t.Errorf("Render = %q, want %q (empty shell tokens)", got, want)
	}

	values := PlaceholderValues(ectx)
	if values["from_status"] != "" || values["to_status"] != "" {
		t.Errorf("PlaceholderValues from/to = %q/%q, want empty", values["from_status"], values["to_status"])
	}

	joined := "\n" + strings.Join(EnvFor(ectx), "\n") + "\n"
	if !strings.Contains(joined, "\nPR_MANAGER_FROM_STATUS=\n") || !strings.Contains(joined, "\nPR_MANAGER_TO_STATUS=\n") {
		t.Errorf("EnvFor from/to not set-but-empty:\n%s", joined)
	}
}
