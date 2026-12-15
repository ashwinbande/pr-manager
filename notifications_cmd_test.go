package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func writeNotificationsFixture(t *testing.T, dir, config string) {
	t.Helper()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), config)
	lines := `{"ts":"2026-12-11T11:00:00Z","event":"ci_failed","pr_url":"https://github.com/owner/my-app/pull/7002","rendered_command":"CI failed body","exit_code":0,"timed_out":false,"duration_ms":1,"stdout_tail":"","stderr_tail":"","via":"daemon","scope":"pr","feature":"F","kind":"notify","rendered_notify_title":"Title"}` + "\n"
	lines += `{"ts":"2026-12-01T11:00:00Z","event":"ci_failed","pr_url":"","rendered_command":"old body","exit_code":0,"timed_out":false,"duration_ms":1,"stdout_tail":"","stderr_tail":"","via":"daemon","kind":"notify","rendered_notify_title":"Old"}` + "\n"
	lines += `{"ts":"2026-12-11T11:30:00Z","event":"action","pr_url":"https://github.com/owner/my-app/pull/7002","rendered_command":"action \"okcmd\" finished (exit 0)","exit_code":0,"timed_out":false,"duration_ms":0,"stdout_tail":"","stderr_tail":"","via":"action","scope":"pr","kind":"notify","rendered_notify_title":"pr-manager action okcmd","action":"okcmd","source":"completion"}` + "\n"
	writeTextFile(t, filepath.Join(dir, "actions.log"), lines)
}

func TestNotificationsListTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	writeNotificationsFixture(t, dir, "config_version: 1\n")

	stdout, _ := mustRunPinned(t, dir, "notifications", "list")
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "pr-manager action okcmd") || !strings.Contains(lines[1], "Title — CI failed body") {
		t.Fatalf("text lines = %q, want completion then Title newest-first", stdout)
	}
	if !strings.Contains(lines[1], "https://github.com/owner/my-app/pull/7002") {
		t.Errorf("row lacks pr_url: %q", lines[1])
	}

	code, stdout, stderr := runPinned(argsFor(dir, "--json", "notifications", "list")...)
	if code != 0 {
		t.Fatalf("json exit=%d stderr=%q", code, stderr)
	}
	var env struct {
		SchemaVersion int  `json:"schema_version"`
		OK            bool `json:"ok"`
		Data          struct {
			Notifications []map[string]any `json:"notifications"`
			HistoryDays   int              `json:"history_days"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatal(err)
	}
	if env.SchemaVersion != 1 || !env.OK || env.Data.HistoryDays != 3 || len(env.Data.Notifications) != 2 {
		t.Fatalf("envelope = %+v", env)
	}
	c := env.Data.Notifications[0]
	if c["source"] != "completion" || c["action"] != "okcmd" || c["title"] != "pr-manager action okcmd" || c["timestamp"] != "2026-12-11T11:30:00Z" {
		t.Errorf("completion row = %v", c)
	}
}

func TestHooksLogCompletionRecordJSON(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	line := `{"ts":"2026-12-11T11:30:00Z","event":"action","pr_url":"https://github.com/owner/my-app/pull/7002","rendered_command":"action \"okcmd\" finished (exit 0)","exit_code":0,"timed_out":false,"duration_ms":0,"stdout_tail":"","stderr_tail":"","via":"action","scope":"pr","kind":"notify","notify_title":"pr-manager action okcmd","notify_body":"action \"okcmd\" finished (exit 0)","rendered_notify_title":"pr-manager action okcmd","action":"okcmd","source":"completion"}` + "\n"
	writeTextFile(t, filepath.Join(dir, "actions.log"), line)
	stdout, _ := mustRunPinned(t, dir, "hooks", "log", "--json")
	if !strings.Contains(stdout, `"source":"completion"`) {
		t.Fatalf("hooks log --json lacks source: %s", stdout)
	}
	if strings.Contains(stdout, `"command":`) {
		t.Errorf("completion record carries command key (must be omitted): %s", stdout)
	}
	// Text form renders like any notify record.
	stdout, _ = mustRunPinned(t, dir, "hooks", "log")
	if !strings.Contains(stdout, "notify: pr-manager action okcmd — ") {
		t.Errorf("hooks log text = %q, want notify form", stdout)
	}
}

func TestNotificationsListEmptyAndBadConfig(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	stdout, _ := mustRunPinned(t, dir, "notifications", "list")
	if !strings.Contains(stdout, "no notifications in the last 3 days") {
		t.Fatalf("empty text = %q", stdout)
	}
	code, stdout, _ := runPinned(argsFor(dir, "--json", "notifications", "list")...)
	if code != 0 || !strings.Contains(stdout, `"notifications":[]`) {
		t.Fatalf("empty json code=%d stdout=%q", code, stdout)
	}

	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\nnotifications_history_days: 0\n")
	code, _, stderr := runPinned(argsFor(dir, "--json", "notifications", "list")...)
	if code != 2 || !strings.Contains(stderr, "notifications_history_days") {
		t.Fatalf("bad config code=%d stderr=%q, want 2 + config_invalid", code, stderr)
	}
	code, _, _ = runPinned(argsFor(dir, "notifications", "bogus")...)
	if code != 2 {
		t.Fatalf("unknown subcommand exit=%d, want 2", code)
	}
}
