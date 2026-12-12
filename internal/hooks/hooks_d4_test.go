package hooks

import (
	"strings"
	"testing"

	"pr-manager/internal/engine"
)

// D4 (SPEC-HOOKS-V2 section 7): {{schedule_name}} renders the
// owning schedule's name on schedule_due contexts (bare token),
// PR_MANAGER_SCHEDULE_NAME mirrors it for use inside quotes, and
// both render empty on ordinary PR-event contexts.

func TestScheduleNamePlaceholderAndEnv(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ectx.Event = engine.EventScheduleDue
	ectx.Schedule = "minutely"

	got, err := Render(`echo {{schedule_name}} "$PR_MANAGER_SCHEDULE_NAME"`, ectx)
	if err != nil {
		t.Fatalf("Render schedule_name: %v", err)
	}
	if want := `echo 'minutely' "$PR_MANAGER_SCHEDULE_NAME"`; got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	if v := PlaceholderValues(ectx)["schedule_name"]; v != "minutely" {
		t.Errorf("PlaceholderValues[schedule_name] = %q, want minutely", v)
	}
	joined := "\n" + strings.Join(EnvFor(ectx), "\n") + "\n"
	if !strings.Contains(joined, "\nPR_MANAGER_SCHEDULE_NAME=minutely\n") {
		t.Errorf("EnvFor missing PR_MANAGER_SCHEDULE_NAME=minutely:\n%s", joined)
	}

	// Quoted placeholder still rejected (bare-token rule).
	if _, err := Render(`echo "{{schedule_name}}"`, ectx); err == nil {
		t.Errorf("Render quoted schedule_name succeeded, want rejection")
	}
}

func TestScheduleNameEmptyOnPREvent(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir) // ci_failed PR event, Schedule ""

	got, err := Render("echo {{schedule_name}}", ectx)
	if err != nil {
		t.Fatalf("Render schedule_name on PR event: %v", err)
	}
	if want := "echo ''"; got != want {
		t.Errorf("Render = %q, want %q (empty outside schedules)", got, want)
	}
	if v := PlaceholderValues(ectx)["schedule_name"]; v != "" {
		t.Errorf("PlaceholderValues[schedule_name] = %q, want empty", v)
	}
	joined := "\n" + strings.Join(EnvFor(ectx), "\n") + "\n"
	if !strings.Contains(joined, "\nPR_MANAGER_SCHEDULE_NAME=\n") {
		t.Errorf("EnvFor missing empty PR_MANAGER_SCHEDULE_NAME:\n%s", joined)
	}
}
