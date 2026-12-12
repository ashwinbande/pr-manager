package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 9 CLI tests: hooks list/test/log (SPEC sections 8.4, 8.5,
// 10.2). Dry-run executes nothing; --execute runs in a temp config
// dir against a harmless echo-to-tempfile hook only and logs
// via=hooks-test; degraded (never-polled) context is explicit.

func writeHooksFixture(t *testing.T, dir, configYAML string) {
	t.Helper()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), configYAML)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
  - name: Never polled
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7200
        stack: 1
`)
	writeTextFile(t, filepath.Join(dir, "state.yaml"), `state_version: 1
generated_at: 2026-12-11T11:59:00Z
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      title: "email/meeting APIs v2"
      url: "https://github.com/delightiq/diq-backend/pull/7002"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      headRefOid: head7002
      baseRefOid: base7002
      baseRefName: main
      headRefName: feat/email-v2
      updatedAt: 2026-12-11T08:30:00Z
      additions: 10
      deletions: 2
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: FAILURE
          completedAt: 2026-12-11T08:00:00Z
      latestReviews: []
      reviewRequests:
        - kind: User
          login: carol
      unresolvedThreadCount: 0
`)
}

func writeTextFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

const hooksTestConfig = `config_version: 1
repos:
  - name: delightiq/diq-backend
hook_defaults:
  timeout_seconds: 7
hooks:
  reminder_due:
    - command: "echo reminder $PR_MANAGER_PR_NUMBER"
  ci_failed:
    - command: "printf %s {{pr_url}} > ran.txt"
      timeout_seconds: 9
    - command: "echo second"
`

func TestHooksListTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, hooksTestConfig)

	stdout, _ := mustRunPinned(t, dir, "hooks", "list")
	for _, want := range []string{"ci_failed:", "printf %s {{pr_url}} > ran.txt (timeout 9s)", "echo second", "reminder_due:", "echo reminder $PR_MANAGER_PR_NUMBER"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("hooks list missing %q:\n%s", want, stdout)
		}
	}

	_, stdout, _ = runPinned(argsFor(dir, "--json", "hooks", "list")...)
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	events, ok := data["events"].([]any)
	if !ok || len(events) != 2 {
		t.Fatalf("events = %v, want 2", data["events"])
	}
	// Deterministic SPEC table order (ci_failed before reminder_due),
	// not config-file order.
	first := events[0].(map[string]any)
	if first["event"] != "ci_failed" {
		t.Errorf("first event = %v, want ci_failed", first["event"])
	}
	cmds := first["commands"].([]any)
	if len(cmds) != 2 || cmds[0].(map[string]any)["command"] != "printf %s {{pr_url}} > ran.txt" {
		t.Errorf("ci_failed commands = %v", cmds)
	}
	if data["hook_defaults_timeout_seconds"].(float64) != 7 {
		t.Errorf("hook_defaults = %v, want 7", data["hook_defaults_timeout_seconds"])
	}
}

func TestHooksListEmptyWhenNoConfig(t *testing.T) {
	dir := t.TempDir()
	stdout, _ := mustRunPinned(t, dir, "hooks", "list")
	if !strings.Contains(stdout, "(no hooks configured)") {
		t.Errorf("stdout = %q, want no-hooks line", stdout)
	}
}

func TestHooksTestDryRunExecutesNothingThenExecuteRuns(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, hooksTestConfig)

	// Dry-run: renders, runs nothing, no log, exit 0.
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "printf %s 'https://github.com/delightiq/diq-backend/pull/7002' > ran.txt") {
		t.Errorf("dry-run missing rendered command:\n%s", stdout)
	}
	if !strings.Contains(stdout, "dry-run") {
		t.Errorf("dry-run output missing mode line:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran.txt")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created ran.txt (executed!)")
	}
	if _, err := os.Stat(filepath.Join(dir, "actions.log")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote actions.log")
	}

	// --execute: runs exactly like the daemon would, logs via=hooks-test.
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--execute")
	ran, err := os.ReadFile(filepath.Join(dir, "ran.txt"))
	if err != nil {
		t.Fatalf("read ran.txt after --execute: %v\nstdout:\n%s", err, stdout)
	}
	if string(ran) != "https://github.com/delightiq/diq-backend/pull/7002" {
		t.Errorf("ran.txt = %q, want the PR URL rendered as one token", ran)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("read actions.log: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(logData), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("actions.log lines = %d, want 2\n%s", len(lines), logData)
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("log line not JSON: %v", err)
	}
	if first["via"] != "hooks-test" || first["event"] != "ci_failed" || first["exit_code"].(float64) != 0 {
		t.Errorf("log entry = %v, want via=hooks-test ci_failed exit 0", first)
	}
}

func TestHooksTestDegradedContextForNeverPolledPR(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, `config_version: 1
hooks:
  ci_failed:
    - command: "printf %s {{title}} > ran.txt"
`)

	_, stdout, _ := runPinned(argsFor(dir, "--json", "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7200")...)
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	if data["degraded"] != true {
		t.Fatalf("degraded = %v, want true", data["degraded"])
	}
	emptyFields, _ := data["empty_fields"].([]any)
	foundTitle := false
	for _, f := range emptyFields {
		if f == "title" {
			foundTitle = true
		}
	}
	if !foundTitle {
		t.Errorf("empty_fields = %v, want title listed", emptyFields)
	}
	cmds := data["commands"].([]any)
	rendered := cmds[0].(map[string]any)["rendered_command"].(string)
	// The never-polled title renders as the empty token ''.
	if rendered != "printf %s '' > ran.txt" {
		t.Errorf("degraded rendered = %q, want %q", rendered, "printf %s '' > ran.txt")
	}
}

func TestHooksTestUnknownEventAndBadPRRef(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, hooksTestConfig)

	code, _, stderr := runCapture(argsFor(dir, "hooks", "test", "bogus_event", "--pr", "delightiq/diq-backend#7002")...)
	if code != 2 || !strings.Contains(stderr, "unknown hook event") {
		t.Errorf("unknown event: exit=%d stderr=%q, want 2 naming known events", code, stderr)
	}
	code, _, stderr = runCapture(argsFor(dir, "hooks", "test", "ci_failed")...)
	if code != 2 || !strings.Contains(stderr, "--pr") {
		t.Errorf("missing --pr: exit=%d stderr=%q, want 2", code, stderr)
	}
	code, _, _ = runCapture(argsFor(dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#9999")...)
	if code != 2 {
		t.Errorf("untracked PR: exit=%d, want 2", code)
	}
}

func TestHooksTestRenderFailureExecutesNothing(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, `config_version: 1
hooks:
  ci_failed:
    - command: "printf %s '{{title}}' > ran.txt"
`)
	code, _, stderr := runCapture(argsFor(dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--execute")...)
	if code != 2 {
		t.Fatalf("quoted placeholder --execute: exit=%d stderr=%q, want 2", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran.txt")); !os.IsNotExist(err) {
		t.Errorf("ran.txt exists: unrenderable command executed")
	}
	if _, err := os.Stat(filepath.Join(dir, "actions.log")); !os.IsNotExist(err) {
		t.Errorf("actions.log written for a run that executed nothing")
	}
}

func TestHooksTestVarsLegacyRenderAndUnsetSkip(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, `config_version: 1
vars:
  greeting: hello
hooks:
  ci_failed:
    - command: "printf %s {{vars.greeting}} > greet.txt"
    - command: "touch {{vars.missing}}/marker"
`)

	// Dry-run: set var renders, unset var is reported, nothing runs.
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "printf %s 'hello' > greet.txt") {
		t.Errorf("dry-run missing vars-rendered command:\n%s", stdout)
	}
	if !strings.Contains(stdout, "unset var: missing") {
		t.Errorf("dry-run missing unset-var report:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "greet.txt")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created greet.txt (executed!)")
	}
	if _, err := os.Stat(filepath.Join(dir, "actions.log")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote actions.log")
	}

	// --execute: set var runs, unset var skips+logs via=hooks-test.
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--execute")
	if !strings.Contains(stdout, "unset_var=missing") {
		t.Errorf("execute output missing skip status:\n%s", stdout)
	}
	got, err := os.ReadFile(filepath.Join(dir, "greet.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("greet.txt = %q err=%v, want hello\nstdout:\n%s", got, err, stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
		t.Errorf("marker exists: unset-var command executed via CLI (err=%v)", err)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("read actions.log: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(logData), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("actions.log lines = %d, want 2 (ran + skipped)\n%s", len(lines), logData)
	}
	var skip map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &skip); err != nil {
		t.Fatalf("skip log line not JSON: %v", err)
	}
	if skip["outcome"] != "skipped_unset_var" || skip["var"] != "missing" || skip["via"] != "hooks-test" || skip["command"] != "touch {{vars.missing}}/marker" || skip["rendered_command"] != "" {
		t.Errorf("skip log entry = %v, want skipped_unset_var/missing via hooks-test with empty rendered_command", skip)
	}
}

func TestHooksLogTailFilterAndMissing(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, hooksTestConfig)
	mkLine := func(event, prURL, cmd string) string {
		return `{"ts":"2026-12-11T12:00:00Z","event":"` + event + `","pr_url":"` + prURL + `","rendered_command":"` + cmd + `","exit_code":0,"timed_out":false,"duration_ms":3,"stdout_tail":"","stderr_tail":"","via":"daemon"}`
	}
	lines := []string{
		mkLine("ci_failed", cliBackend7002, "cmd-a"),
		mkLine("ci_failed", cliBackend7003, "cmd-b"),
		mkLine("review_approved", cliBackend7002, "cmd-c"),
		mkLine("ci_failed", cliBackend7002, "cmd-d"),
	}
	writeTextFile(t, filepath.Join(dir, "actions.log"), strings.Join(lines, "\n")+"\n")

	// --json filtered tail: last 2 entries for 7002, chronological.
	_, stdout, _ := runPinned(argsFor(dir, "--json", "hooks", "log", "--pr", "delightiq/diq-backend#7002", "--tail", "2")...)
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	entries := data["entries"].([]any)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if entries[0].(map[string]any)["rendered_command"] != "cmd-c" || entries[1].(map[string]any)["rendered_command"] != "cmd-d" {
		t.Errorf("entries = %v, want cmd-c then cmd-d", entries)
	}

	// Text mode unfiltered.
	stdout, _ = mustRunPinned(t, dir, "hooks", "log", "--tail", "1")
	if !strings.Contains(stdout, "cmd-d") || strings.Contains(stdout, "cmd-a") {
		t.Errorf("tail 1 text = %q, want only cmd-d", stdout)
	}

	// Missing log file: empty, exit 0.
	dir2 := t.TempDir()
	writeHooksFixture(t, dir2, hooksTestConfig)
	_, stdout, _ = runPinned(argsFor(dir2, "--json", "hooks", "log")...)
	env = decodeJSONEnvelope(t, stdout)
	data = dataMap(t, env)
	if entries := data["entries"].([]any); len(entries) != 0 {
		t.Errorf("missing log entries = %v, want []", entries)
	}

	// Bad --tail exits 2.
	code, _, _ := runCapture(argsFor(dir, "hooks", "log", "--tail", "0")...)
	if code != 2 {
		t.Errorf("--tail 0 exit=%d, want 2", code)
	}
}
