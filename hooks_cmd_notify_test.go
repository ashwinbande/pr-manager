package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC-ACTIONS T2 CLI surface tests: hooks list/test notify shapes,
// timeout=0 pins, skip display lines, pair precedence on the
// pre-render path, and --execute against a fake PATH notifier
// (never a real notification).

const notifyHooksConfig = `config_version: 1
vars:
  empty: ""
  greeting: hello
hook_defaults:
  timeout_seconds: 7
hooks:
  ci_failed:
    - notify:
        title: "T {{pr_number}}"
        body: "B {{vars.greeting}}"
    - notify:
        body: "{{vars.missing}} body"
    - notify:
        title: "ET"
        body: "{{vars.empty}}"
    - command: "echo ok"
`

const notifyTracking = `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    hooks:
      ci_failed:
        - notify:
            title: "Feat {{pr_number}}"
            body: "feat body"
        - notify:
            body: "feat-mode body"
          mode: feature
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        hooks:
          ci_failed:
            - notify:
                title: "PRT"
                body: "pr body"
        schedules:
          daily:
            cron: "0 9 * * *"
            actions:
              - notify:
                  title: "SchedT"
                  body: "Sched {{pr_number}}"
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
`

func writeNotifyFixture(t *testing.T, dir, configYAML string) {
	t.Helper()
	writeHooksFixture(t, dir, configYAML)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), notifyTracking)
}

// installFakeNotifier puts recording osascript/notify-send fakes on
// PATH (both names, so the test is host-OS independent) and returns
// the file the fakes append argv/env records to.
func installFakeNotifier(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "fakebin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatalf("mkdir fakebin: %v", err)
	}
	script := "#!/bin/sh\n{\necho \"argv:$*\"\necho \"title=$PR_MANAGER_NOTIFY_TITLE\"\necho \"body=$PR_MANAGER_NOTIFY_BODY\"\n} >> \"$FAKE_NOTIFY_OUT\"\n"
	for _, name := range []string{"osascript", "notify-send"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatalf("write fake %s: %v", name, err)
		}
	}
	out := filepath.Join(dir, "notify-calls.txt")
	t.Setenv("FAKE_NOTIFY_OUT", out)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

func jsonCommands(t *testing.T, stdout string) []map[string]any {
	t.Helper()
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	raw, ok := data["commands"].([]any)
	if !ok {
		t.Fatalf("commands = %v, want list", data["commands"])
	}
	cmds := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		cmds = append(cmds, c.(map[string]any))
	}
	return cmds
}

func TestHooksListNotifyJSONAndText(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, notifyHooksConfig)

	stdout, _ := mustRunPinned(t, dir, "hooks", "list")
	for _, want := range []string{
		"notify: T {{pr_number}} — B {{vars.greeting}}",
		"notify: pr-manager — {{vars.missing}} body",
		"notify: ET — {{vars.empty}}",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("hooks list missing %q:\n%s", want, stdout)
		}
	}

	_, stdout, _ = runPinned(argsFor(dir, "--json", "hooks", "list")...)
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	events := data["events"].([]any)
	var ciFailed map[string]any
	for _, e := range events {
		if e.(map[string]any)["event"] == "ci_failed" {
			ciFailed = e.(map[string]any)
		}
	}
	if ciFailed == nil {
		t.Fatalf("events = %v, want ci_failed", events)
	}
	cmds := ciFailed["commands"].([]any)
	if len(cmds) != 4 {
		t.Fatalf("commands = %v, want 4", cmds)
	}
	first := cmds[0].(map[string]any)
	if first["kind"] != "notify" || first["notify_title"] != "T {{pr_number}}" || first["notify_body"] != "B {{vars.greeting}}" {
		t.Errorf("first command = %v, want notify raw templates", first)
	}
	if _, ok := first["command"]; ok {
		t.Errorf("notify command entry carries a command key: %v", first)
	}
	if first["timeout_seconds"].(float64) != 0 {
		t.Errorf("notify timeout_seconds = %v, want 0", first["timeout_seconds"])
	}
	last := cmds[3].(map[string]any)
	if last["command"] != "echo ok" {
		t.Errorf("command entry = %v, want echo ok", last)
	}
	if _, ok := last["kind"]; ok {
		t.Errorf("command entry carries kind key (must stay omitted): %v", last)
	}
}

func TestHooksTestNotifyDryRunJSONAndText(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, notifyHooksConfig)

	// PR form: global + feature (per_pr and mode:feature) + pr
	// notify sites all stamp timeout_seconds 0.
	_, stdout, _ := runPinned(argsFor(dir, "--json", "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")...)
	cmds := jsonCommands(t, stdout)
	notifyCount := 0
	for _, c := range cmds {
		if c["kind"] == "notify" {
			notifyCount++
			if c["timeout_seconds"].(float64) != 0 {
				t.Errorf("notify timeout_seconds = %v, want 0 (%v)", c["timeout_seconds"], c)
			}
			if c["command"] != "" {
				t.Errorf("notify command = %v, want \"\"", c["command"])
			}
		}
	}
	if notifyCount < 5 {
		t.Fatalf("notify commands = %d, want >=5 across scopes, cmds=%v", notifyCount, cmds)
	}
	first := cmds[0]
	if first["rendered_notify_title"] != "T 7002" || first["rendered_command"] != "B hello" {
		t.Errorf("first command = %v, want rendered T 7002 / B hello", first)
	}
	var unset, empty map[string]any
	for _, c := range cmds {
		switch c["outcome"] {
		case "skipped_unset_var":
			unset = c
		case "skipped_empty":
			empty = c
		}
	}
	if unset == nil || unset["var"] != "missing" || unset["rendered_command"] != "" {
		t.Errorf("unset command = %v", unset)
	}
	if empty == nil || empty["rendered_notify_title"] != "ET" || empty["rendered_command"] != "" {
		t.Errorf("skipped_empty command = %v, want rendered title ET only", empty)
	}

	// Feature form: global + feature sites also stamp 0.
	_, stdout, _ = runPinned(argsFor(dir, "--json", "hooks", "test", "ci_failed", "--feature", "Entity resolution")...)
	for _, c := range jsonCommands(t, stdout) {
		if c["kind"] == "notify" && c["timeout_seconds"].(float64) != 0 {
			t.Errorf("feature-form notify timeout = %v, want 0 (%v)", c["timeout_seconds"], c)
		}
	}

	// Dry-run text lines (pinned forms).
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	for _, want := range []string{
		"notify: T 7002 — B hello",
		"notify: pr-manager — {{vars.missing}} body (skipped_unset_var: missing)",
		"notify: ET — {{vars.empty}} (skipped_empty)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("dry-run missing %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "actions.log")); !os.IsNotExist(err) {
		t.Errorf("dry-run wrote actions.log")
	}
}

func TestHooksTestNotifyExecuteFakeNotifier(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, notifyHooksConfig)
	out := installFakeNotifier(t, dir)

	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--execute")
	for _, want := range []string{
		"notify: T 7002 — B hello",
		"timeout=0s",
		"notify: pr-manager — {{vars.missing}} body (skipped_unset_var: missing)",
		"notify: ET — {{vars.empty}} (skipped_empty)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("execute output missing %q:\n%s", want, stdout)
		}
	}
	calls, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("fake notifier calls: %v\nstdout:\n%s", err, stdout)
	}
	if !strings.Contains(string(calls), "title=T 7002") || !strings.Contains(string(calls), "body=B hello") {
		t.Errorf("fake notifier calls = %q, want T 7002 / B hello", calls)
	}
	if strings.Contains(string(calls), "missing") || strings.Contains(string(calls), "{{vars.empty}}") {
		t.Errorf("skipped notify reached the notifier: %q", calls)
	}
	// Log: executed notify carries effective title; skips carry raw.
	logData, err := os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("actions.log: %v", err)
	}
	var foundExec, foundUnset, foundEmpty bool
	for _, line := range strings.Split(strings.TrimRight(string(logData), "\n"), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line not JSON: %v", err)
		}
		if entry["kind"] == "notify" && entry["rendered_notify_title"] == "T 7002" && entry["rendered_command"] == "B hello" {
			foundExec = true
		}
		if entry["outcome"] == "skipped_unset_var" && entry["kind"] == "notify" && entry["notify_body"] == "{{vars.missing}} body" {
			foundUnset = true
		}
		if entry["outcome"] == "skipped_empty" && entry["kind"] == "notify" && entry["rendered_notify_title"] == "ET" {
			foundEmpty = true
		}
	}
	if !foundExec || !foundUnset || !foundEmpty {
		t.Errorf("log missing executed/unset/empty notify records (exec=%v unset=%v empty=%v):\n%s", foundExec, foundUnset, foundEmpty, logData)
	}
}

func TestHooksTestNotifyPairPrecedenceDryRunAndExecute(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, `config_version: 1
vars:
  self: &x
    self: *x
hooks:
  ci_failed:
    - notify:
        title: "{{vars.self}}"
        body: "{{vars.missing}}"
`)
	// The cyclic title var is dropped as invalid by the test-var
	// merge, so it is the first missing var; either way the pair
	// check yields skipped_unset_var, never a whole-test render
	// failure (the runner-level test pins the body-var identity
	// when the cyclic var is present in the run vars).
	wantLine := "notify: {{vars.self}} — {{vars.missing}} (skipped_unset_var: self)"
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, wantLine) {
		t.Errorf("dry-run = %q, want %q (cyclic title must not fail the whole test)", stdout, wantLine)
	}
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--execute")
	if !strings.Contains(stdout, wantLine) {
		t.Errorf("execute = %q, want %q", stdout, wantLine)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("actions.log: %v", err)
	}
	if !strings.Contains(string(logData), `"outcome":"skipped_unset_var"`) || !strings.Contains(string(logData), `"var":"self"`) {
		t.Errorf("log = %s, want skipped_unset_var/self", logData)
	}
}

func TestHooksTestSkippedNotifyFieldsAndText(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, `config_version: 1
hooks:
  ci_failed:
    - notify:
        title: "GT"
        body: "gbody"
      mode: feature
    - command: "echo ok"
`)
	_, stdout, _ := runPinned(argsFor(dir, "--json", "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")...)
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	skipped := data["skipped"].([]any)
	if len(skipped) != 1 {
		t.Fatalf("skipped = %v, want 1", data["skipped"])
	}
	sk := skipped[0].(map[string]any)
	if sk["kind"] != "notify" || sk["notify_title"] != "GT" || sk["notify_body"] != "gbody" {
		t.Errorf("skipped = %v, want notify fields", sk)
	}
	if _, ok := sk["command"]; ok {
		t.Errorf("skipped notify carries command key: %v", sk)
	}
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	want := "- [global] notify: GT — gbody (global hook with mode \"feature\": mode is only valid on feature hooks; hook skipped)"
	if !strings.Contains(stdout, want) {
		t.Errorf("text = %q, want skipped line %q", stdout, want)
	}
}

func TestHooksTestScheduleNotifyTimeoutZero(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, notifyHooksConfig)

	_, stdout, _ := runPinned(argsFor(dir, "--json", "hooks", "test", "schedule", "daily", "--pr", "delightiq/diq-backend#7002")...)
	cmds := jsonCommands(t, stdout)
	if len(cmds) != 1 {
		t.Fatalf("schedule commands = %v, want 1 (the fixture schedule's only action)", cmds)
	}
	if cmds[0]["kind"] != "notify" || cmds[0]["timeout_seconds"].(float64) != 0 {
		t.Errorf("schedule command = %v, want notify timeout 0", cmds[0])
	}
	if cmds[0]["rendered_command"] != "Sched 7002" || cmds[0]["rendered_notify_title"] != "SchedT" {
		t.Errorf("schedule rendered = %v", cmds[0])
	}

	out := installFakeNotifier(t, dir)
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "schedule", "daily", "--pr", "delightiq/diq-backend#7002", "--execute")
	if !strings.Contains(stdout, "timeout=0s") || !strings.Contains(stdout, "notify: SchedT — Sched 7002") {
		t.Errorf("execute = %q, want notify line with timeout=0s", stdout)
	}
	calls, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(calls), "body=Sched 7002") {
		t.Errorf("fake notifier calls = %q err=%v, want Sched 7002", calls, err)
	}
}

func TestHooksLogNotifyTextForm(t *testing.T) {
	dir := t.TempDir()
	writeNotifyFixture(t, dir, notifyHooksConfig)
	line := `{"ts":"2026-12-11T12:00:00Z","event":"ci_failed","pr_url":"","rendered_command":"B hello","exit_code":0,"timed_out":false,"duration_ms":3,"stdout_tail":"","stderr_tail":"","via":"daemon","kind":"notify","notify_title":"T","notify_body":"B","rendered_notify_title":"T 7002"}` + "\n"
	writeTextFile(t, filepath.Join(dir, "actions.log"), line)
	stdout, _ := mustRunPinned(t, dir, "hooks", "log", "--tail", "1")
	if !strings.Contains(stdout, "notify: T 7002 — B hello") {
		t.Errorf("hooks log text = %q, want notify form", stdout)
	}
}
