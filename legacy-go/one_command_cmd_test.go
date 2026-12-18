package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #4 one-command tests: JSON --hook/--schedule on pr add and
// feature create (upsert), --self-reviewed/--snooze on add paths,
// multi-action --actions on add-schedule, fail-all atomicity, and
// strict duplicates on the new paths. Legacy laws (existing commands,
// --var noop-apply) are pinned by the older suites.

func trackingAndConfigBytes(t *testing.T, dir string) (string, string) {
	t.Helper()
	tr, err := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	return string(tr), string(cfg)
}

func assertUnchanged(t *testing.T, dir, wantTr, wantCfg string) {
	t.Helper()
	tr, cfg := trackingAndConfigBytes(t, dir)
	if tr != wantTr {
		t.Errorf("tracking.yaml changed on failed one-command add\nbefore:\n%s\nafter:\n%s", wantTr, tr)
	}
	if cfg != wantCfg {
		t.Errorf("config.yaml changed on failed one-command add\nbefore:\n%s\nafter:\n%s", wantCfg, cfg)
	}
}

func TestPRAddJSONHooksSchedulesMarksOneCommand(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")

	hooks := `[{"event":"draft_entered","scope":"feature","notify":{"body":"#{{pr_number}} went draft — {{pr_url}}"}},` +
		`{"event":"ci_failed","command":"echo failed {{pr_number}}","timeout_seconds":5}]`
	scheds := `[{"name":"daily","cron":"0 9 * * *","timezone":"UTC","actions":[{"notify":{"body":"standup {{pr_number}}"}}]}]`
	data := runVarsJSON(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha",
		"--hook", hooks, "--schedule", scheds, "--self-reviewed", "--snooze", "24h")

	applied, _ := data["hooks_applied"].([]any)
	if len(applied) != 2 {
		t.Fatalf("hooks_applied = %v, want 2 (feature draft_entered + pr ci_failed)", data["hooks_applied"])
	}
	schedApplied, _ := data["schedules_applied"].([]any)
	if len(schedApplied) != 1 {
		t.Fatalf("schedules_applied = %v, want 1", data["schedules_applied"])
	}

	// Feature-scope hook landed on the feature, PR-scope on the PR.
	fHooks := runVarsJSON(t, dir, "feature", "list-hooks", "Alpha")
	if !strings.Contains(readTrackingText(t, dir), "went draft") {
		t.Errorf("tracking missing feature notify body:\n%s", readTrackingText(t, dir))
	}
	_ = fHooks
	pHooks := runVarsJSON(t, dir, "pr", "list-hooks", cliBackend7002)
	scopes := pHooks["scopes"].([]any)
	foundFeature, foundPR := false, false
	for _, s := range scopes {
		scope := s.(map[string]any)
		for _, ev := range scope["events"].([]any) {
			name := ev.(map[string]any)["event"]
			if scope["scope"] == "feature" && name == "draft_entered" {
				foundFeature = true
			}
			if scope["scope"] == "pr" && name == "ci_failed" {
				foundPR = true
			}
		}
	}
	if !foundFeature || !foundPR {
		t.Errorf("pr list-hooks scopes missing draft_entered@feature=%v ci_failed@pr=%v: %v", foundFeature, foundPR, pHooks)
	}

	// Schedule is feature-scope by explicit default? No: pr add default
	// scope is pr, so it sits on the PR.
	pScheds := runVarsJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	if got := pScheds["schedules"].([]any); len(got) != 1 {
		t.Errorf("pr schedules = %v, want 1 daily", pScheds)
	}

	// Marks landed in the same transaction.
	tr := readTrackingText(t, dir)
	for _, want := range []string{"self_reviewed_at:", "snoozed_until:"} {
		if !strings.Contains(tr, want) {
			t.Errorf("tracking missing %s after one-command add:\n%s", want, tr)
		}
	}
}

func TestPRAddJSONInvalidWritesNothing(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)

	cases := []struct {
		name string
		args []string
		code string
	}{
		{"malformed json", []string{"--hook", `[{`}, "usage_error"},
		{"unknown field", []string{"--hook", `[{"event":"ci_failed","bogus":1,"command":"echo x"}]`}, "usage_error"},
		{"unknown event", []string{"--hook", `[{"event":"bogus_event","command":"echo x"}]`}, "unknown_event"},
		{"feature event at pr scope", []string{"--hook", `[{"event":"all_ci_passed","command":"echo x"}]`}, "event_not_bindable"},
		{"both kinds", []string{"--hook", `[{"event":"ci_failed","command":"echo x","notify":{"body":"hi"}}]`}, "conflicting_hook_kinds"},
		{"duplicate in array", []string{"--hook", `[{"event":"ci_failed","notify":{"body":"hi"}},{"event":"ci_failed","notify":{"title":"pr-manager","body":"hi"}}]`}, "duplicate_hook"},
		{"bad scope", []string{"--hook", `[{"event":"ci_failed","scope":"global","command":"echo x"}]`}, "invalid_hook_scope"},
		{"dup schedule name", []string{"--schedule", `[{"name":"d","cron":"0 9 * * *","actions":[{"command":"echo 1"}]},{"name":"d","cron":"0 9 * * *","actions":[{"command":"echo 2"}]}]`}, "duplicate_schedule"},
		{"bad cron", []string{"--schedule", `[{"name":"d","cron":"bogus","actions":[{"command":"echo 1"}]}]`}, "invalid_schedule_cron"},
		{"past snooze-until", []string{"--snooze-until", "2020-01-01T00:00:00Z"}, "invalid_snooze"},
		{"snooze and until", []string{"--snooze", "1h", "--snooze-until", "2999-01-01T00:00:00Z"}, "usage_error"},
	}
	for _, tc := range cases {
		env := runVarsExpect2(t, dir, append([]string{"pr", "add", cliBackend7002, "--feature", "Alpha"}, tc.args...)...)
		if env.Error.Code != tc.code {
			t.Errorf("%s: code = %q, want %q (msg %q)", tc.name, env.Error.Code, tc.code, env.Error.Message)
		}
		assertUnchanged(t, dir, wantTr, wantCfg)
	}
	runVarsExpect2(t, dir, "pr", "list-vars", cliBackend7002) // never tracked
}

func TestPRAddJSONStrictDuplicatesWriteNothing(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "feature", "add-hook", "Alpha", "draft_entered", "--notify-body", "feat draft")
	mustRun(t, dir, "feature", "add-schedule", "Alpha", "daily", "--cron", "0 9 * * *", "--notify-body", "feat daily")
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)

	env := runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha",
		"--hook", `[{"event":"draft_entered","scope":"feature","notify":{"body":"feat draft"}}]`)
	if env.Error.Code != "duplicate_hook" {
		t.Errorf("already-present hook code = %q, want duplicate_hook", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)

	env = runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha",
		"--schedule", `[{"name":"daily","scope":"feature","cron":"0 10 * * *","actions":[{"notify":{"body":"other"}}]}]`)
	if env.Error.Code != "schedule_exists" {
		t.Errorf("already-present schedule code = %q, want schedule_exists", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)
}

func TestFeatureCreateUpsertOneCommand(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha", "--var", "ws=one")

	// Plain re-create is an upsert no-op now.
	data := runVarsJSON(t, dir, "feature", "create", "Alpha")
	if data["noop"] != true {
		t.Errorf("plain upsert data.noop = %v, want true (%v)", data["noop"], data)
	}

	// Upsert merge: new PR + feature var + default-scope feature hook + snooze.
	data = runVarsJSON(t, dir, "feature", "create", "Alpha",
		"--add", cliBackend7002, "--var", "extra=yes",
		"--hook", `[{"event":"review_approved","notify":{"body":"approved {{pr_number}}"}}]`,
		"--snooze", "1h")
	if data["noop"] == true {
		t.Errorf("upsert merge noop = true, want additions applied (%v)", data)
	}
	tr := readTrackingText(t, dir)
	for _, want := range []string{"extra: yes", "approved {{pr_number}}", "snoozed_until:"} {
		if !strings.Contains(tr, want) {
			t.Errorf("tracking missing %q after upsert:\n%s", want, tr)
		}
	}

	// Duplicate var key on upsert = exit 2, nothing written.
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)
	env := runVarsExpect2(t, dir, "feature", "create", "Alpha", "--var", "ws=two")
	if env.Error.Code != "duplicate_var" {
		t.Errorf("duplicate var code = %q, want duplicate_var", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)

	// Identical hook re-run via upsert = strict duplicate.
	env = runVarsExpect2(t, dir, "feature", "create", "Alpha",
		"--hook", `[{"event":"review_approved","notify":{"body":"approved {{pr_number}}"}}]`)
	if env.Error.Code != "duplicate_hook" {
		t.Errorf("upsert identical hook code = %q, want duplicate_hook", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)

	// Archived feature still rejects create/upsert.
	mustRun(t, dir, "feature", "create", "Beta")
	mustRun(t, dir, "feature", "archive", "Beta", "--yes")
	env = runVarsExpect2(t, dir, "feature", "create", "Beta", "--add", cliBackend7003)
	if env.Error.Code != "feature_exists" {
		t.Errorf("archived upsert code = %q, want feature_exists", env.Error.Code)
	}
}

func TestFeatureCreateNewWithPRScopeHook(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	data := runVarsJSON(t, dir, "feature", "create", "Gamma",
		"--add", cliBackend7003,
		"--hook", `[{"event":"ci_failed","scope":"pr","command":"echo gamma fail"}]`,
		"--self-reviewed")
	applied, _ := data["hooks_applied"].([]any)
	if len(applied) != 1 {
		t.Fatalf("hooks_applied = %v, want 1 pr-scope", data["hooks_applied"])
	}
	pHooks := runVarsJSON(t, dir, "pr", "list-hooks", cliBackend7003)
	found := false
	for _, s := range pHooks["scopes"].([]any) {
		scope := s.(map[string]any)
		if scope["scope"] != "pr" {
			continue
		}
		for _, ev := range scope["events"].([]any) {
			if ev.(map[string]any)["event"] == "ci_failed" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("pr-scope hook missing on created PR: %v", pHooks)
	}
	if !strings.Contains(readTrackingText(t, dir), "self_reviewed_at:") {
		t.Errorf("self-reviewed missing on created PR:\n%s", readTrackingText(t, dir))
	}
}

func TestFeatureCreateNoAddRejectsPRScopeAndMarks(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)
	cases := []struct {
		name string
		args []string
	}{
		{"pr-scope hook no add", []string{"feature", "create", "Gamma", "--hook", `[{"event":"ci_failed","scope":"pr","command":"echo x"}]`}},
		{"pr-scope schedule no add", []string{"feature", "create", "Gamma", "--schedule", `[{"name":"d","scope":"pr","cron":"0 9 * * *","actions":[{"command":"echo x"}]}]`}},
		{"self-reviewed no add", []string{"feature", "create", "Gamma", "--self-reviewed"}},
		{"snooze no add", []string{"feature", "create", "Gamma", "--snooze", "1h"}},
	}
	for _, tc := range cases {
		runVarsExpect2(t, dir, tc.args...)
		assertUnchanged(t, dir, wantTr, wantCfg)
	}
}

func TestPRAddReviewEdgeCases(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// Empty --hook array still counts as a new-path flag: strict
	// duplicate URL (no legacy vars noop-apply).
	env := runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha", "--var", "x=1", "--hook", `[]`)
	if env.Error.Code != "duplicate_pr_url" {
		t.Errorf("empty --hook array code = %q, want duplicate_pr_url", env.Error.Code)
	}
	// Marks alone are also a strict trigger.
	env = runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha", "--var", "x=1", "--self-reviewed")
	if env.Error.Code != "duplicate_pr_url" {
		t.Errorf("marks-only strict code = %q, want duplicate_pr_url", env.Error.Code)
	}
	// null is not a JSON array.
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)
	env = runVarsExpect2(t, dir, "pr", "add", cliBackend7003, "--feature", "Alpha", "--hook", `null`)
	if env.Error.Code != "usage_error" {
		t.Errorf("null --hook code = %q, want usage_error", env.Error.Code)
	}
	// Duplicate JSON object keys are rejected.
	env = runVarsExpect2(t, dir, "pr", "add", cliBackend7003, "--feature", "Alpha",
		"--hook", `[{"event":"ci_failed","event":"review_approved","command":"echo x"}]`)
	if env.Error.Code != "usage_error" {
		t.Errorf("duplicate JSON key code = %q, want usage_error", env.Error.Code)
	}
	// Empty --snooze value is an error, not silently absent.
	env = runVarsExpect2(t, dir, "pr", "add", cliBackend7003, "--feature", "Alpha", "--snooze", "")
	if env.Error.Code != "invalid_duration" {
		t.Errorf("empty --snooze code = %q, want invalid_duration", env.Error.Code)
	}
	// Unknown repo + invalid hook: config.yaml must not gain the repo.
	env = runVarsExpect2(t, dir, "pr", "add", "https://github.com/acme/widgets/pull/1", "--feature", "Alpha",
		"--hook", `[{"event":"bogus_event","command":"echo x"}]`)
	if env.Error.Code != "unknown_event" {
		t.Errorf("unknown-repo invalid hook code = %q, want unknown_event", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)

	// Multi-URL: feature-scope hook lands once, pr-scope per PR.
	data := runVarsJSON(t, dir, "pr", "add", cliBackend7003, "https://github.com/acme/widgets/pull/1", "--feature", "Alpha",
		"--hook", `[{"event":"draft_entered","scope":"feature","notify":{"body":"feat draft"}},{"event":"ci_failed","command":"echo fail"}]`)
	applied, _ := data["hooks_applied"].([]any)
	if len(applied) != 3 {
		t.Fatalf("multi-url hooks_applied = %v, want 3 (1 feature + 2 pr)", data["hooks_applied"])
	}
}

func TestFeatureCreateUpsertTextAndTrackedURL(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha", "--add", cliBackend7002)
	// Already-tracked URL on upsert = error, nothing changes.
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)
	runVarsExpect2(t, dir, "feature", "create", "Alpha", "--add", cliBackend7002)
	assertUnchanged(t, dir, wantTr, wantCfg)
	// Text upsert lists only the newly added PR.
	stdout, _ := mustRun(t, dir, "feature", "create", "Alpha", "--add", cliBackend7003)
	if n := strings.Count(stdout, "\nadded "); n != 1 {
		t.Errorf("text upsert 'added' lines = %d, want 1:\n%s", n, stdout)
	}
}

func TestAddScheduleActionsJSONMultiAction(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	data := runVarsJSON(t, dir, "pr", "add-schedule", cliBackend7002, "daily",
		"--cron", "0 9 * * *", "--tz", "UTC",
		"--actions", `[{"command":"echo one","timeout_seconds":5},{"notify":{"title":"T","body":"hi {{pr_number}}"}}]`)
	if data["name"] != "daily" {
		t.Fatalf("add-schedule data = %v, want name daily", data)
	}
	view := runVarsJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	scheds := view["schedules"].([]any)
	if len(scheds) != 1 || len(scheds[0].(map[string]any)["actions"].([]any)) != 2 {
		t.Fatalf("schedules = %v, want 1 schedule with 2 actions", view)
	}

	// --actions plus legacy action flag = exit 2, nothing written.
	wantTr, wantCfg := trackingAndConfigBytes(t, dir)
	env := runVarsExpect2(t, dir, "pr", "add-schedule", cliBackend7002, "other",
		"--cron", "0 9 * * *", "--command", "echo x", "--actions", `[{"command":"echo y"}]`)
	if env.Error.Code != "usage_error" {
		t.Errorf("flags+actions code = %q, want usage_error", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)

	// Bad second action (both kinds) writes nothing.
	env = runVarsExpect2(t, dir, "feature", "add-schedule", "Alpha", "bad",
		"--cron", "0 9 * * *",
		"--actions", `[{"command":"echo ok"},{"command":"echo x","notify":{"body":"hi"}}]`)
	if env.Error.Code != "conflicting_hook_kinds" {
		t.Errorf("bad 2nd action code = %q, want conflicting_hook_kinds", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)

	// Duplicate action inside one --actions array = exit 2.
	env = runVarsExpect2(t, dir, "feature", "add-schedule", "Alpha", "dup",
		"--cron", "0 9 * * *",
		"--actions", `[{"notify":{"body":"same"}},{"notify":{"title":"pr-manager","body":"same"}}]`)
	if env.Error.Code != "duplicate_schedule_action" {
		t.Errorf("duplicate action code = %q, want duplicate_schedule_action", env.Error.Code)
	}
	assertUnchanged(t, dir, wantTr, wantCfg)
}
