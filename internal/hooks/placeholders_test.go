package hooks

import (
	"context"
	"os"
	"path/filepath"
	"pr-manager/internal/engine"
	"pr-manager/internal/store"
	"strings"
	"testing"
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

// C3 (SPEC-HOOKS-V2 section 7): {{feature_pr_count}},
// {{feature_open_count}}, {{feature_merged_count}} and {{prs}}
// render from the feature context DetectFeatures built, with
// PR_MANAGER_* env mirrors; outside feature events the counts
// render 0 and prs empty.

func featureContext(dir string) engine.EventContext {
	ectx := testContext(dir)
	ectx.Event = engine.EventAllCIPassed
	ectx.PRURL = ""
	ectx.FeaturePRCount = 3
	ectx.FeatureOpenCount = 2
	ectx.FeatureMergedCount = 1
	ectx.Prs = []string{"https://github.com/o/backend/pull/2", "https://github.com/o/backend/pull/3"}
	return ectx
}

func TestC3FeatureCountAndPrsPlaceholdersRender(t *testing.T) {
	dir := t.TempDir()
	ectx := featureContext(dir)

	got, err := Render("echo {{feature}} {{feature_pr_count}} {{feature_open_count}} {{feature_merged_count}} {{prs}}", ectx)
	if err != nil {
		t.Fatalf("Render feature placeholders: %v", err)
	}
	want := "echo 'Entity resolution' '3' '2' '1' 'https://github.com/o/backend/pull/2,https://github.com/o/backend/pull/3'"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	values := PlaceholderValues(ectx)
	for key, wantVal := range map[string]string{
		"feature_pr_count":     "3",
		"feature_open_count":   "2",
		"feature_merged_count": "1",
		"prs":                  "https://github.com/o/backend/pull/2,https://github.com/o/backend/pull/3",
	} {
		if values[key] != wantVal {
			t.Errorf("PlaceholderValues[%q] = %q, want %q", key, values[key], wantVal)
		}
	}

	joined := "\n" + strings.Join(EnvFor(ectx), "\n") + "\n"
	for _, pair := range []string{
		"\nPR_MANAGER_FEATURE_PR_COUNT=3\n",
		"\nPR_MANAGER_FEATURE_OPEN_COUNT=2\n",
		"\nPR_MANAGER_FEATURE_MERGED_COUNT=1\n",
		"\nPR_MANAGER_PRS=https://github.com/o/backend/pull/2,https://github.com/o/backend/pull/3\n",
	} {
		if !strings.Contains(joined, pair) {
			t.Errorf("EnvFor missing %q:\n%s", pair, joined)
		}
	}
}

func TestC3FeaturePlaceholdersRenderOnStampedPREventContext(t *testing.T) {
	// FIX-A (SPEC section 7 unconditional): PR-event contexts are
	// stamped with the same shared counts as feature events, so
	// the placeholders render real values there too (poll snapshot
	// + core test contexts stamp via engine.FeatureCountsFor).
	dir := t.TempDir()
	counts := engine.FeatureCountsFor([]engine.FeaturePRSnapshot{
		{URL: "https://github.com/o/backend/pull/2", State: "OPEN"},
		{URL: "https://github.com/o/backend/pull/3", State: "OPEN", IsDraft: true},
		{URL: "https://github.com/o/backend/pull/4", State: "MERGED"},
	})
	ectx := counts.Stamp(testContext(dir)) // PR event context (ci_failed)

	got, err := Render("echo {{feature_pr_count}} {{feature_open_count}} {{feature_merged_count}} {{prs}}", ectx)
	if err != nil {
		t.Fatalf("Render on stamped PR context: %v", err)
	}
	want := "echo '3' '2' '1' 'https://github.com/o/backend/pull/2'"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	// An unstamped legacy/hand-built context still renders zero.
	unstamped := testContext(dir)
	got, err = Render("echo {{feature_pr_count}} {{prs}}", unstamped)
	if err != nil {
		t.Fatalf("Render on unstamped context: %v", err)
	}
	if want := "echo '0' ''"; got != want {
		t.Errorf("unstamped Render = %q, want %q", got, want)
	}
}

func TestC3QuotedFeaturePlaceholderRejected(t *testing.T) {
	// LOW-3: the new placeholders obey the same bare-token rule
	// as every fixed placeholder (scanner via Render).
	dir := t.TempDir()
	ectx := featureContext(dir)
	for _, cmd := range []string{
		`echo "{{feature_pr_count}}"`,
		`echo "{{prs}}"`,
		`echo '{{feature_open_count}}'`,
	} {
		if _, err := Render(cmd, ectx); err == nil {
			t.Errorf("Render(%q) succeeded, want quoted-placeholder rejection", cmd)
		}
	}
}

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
