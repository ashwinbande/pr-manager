package tui

import (
	"strings"
	"testing"
	"time"

	"pr-manager/internal/core"
	"pr-manager/internal/hooks"
)

func TestNotificationsLinesTableShape(t *testing.T) {
	m := Model{
		notifDays: 3,
		notifEntries: []core.Notification{
			{Timestamp: time.Date(2026, 12, 12, 12, 44, 0, 0, time.Local), Title: "T1", Body: "B1", PRURL: "https://github.com/o/r/pull/1"},
			{Timestamp: time.Date(2026, 12, 5, 9, 5, 0, 0, time.Local), Title: "T2", Body: "B2", Feature: "F"},
		},
	}
	lines := m.notificationsLines(40, 24)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "TIME") || !strings.Contains(joined, "TEXT") {
		t.Fatalf("no column header: %q", joined)
	}
	if !strings.Contains(joined, "12 Dec 12:44") || !strings.Contains(joined, "05 Dec 09:05") {
		t.Fatalf("no human times: %q", joined)
	}
	if !strings.Contains(joined, strings.Repeat("─", 40)) {
		t.Fatalf("no separator row: %q", joined)
	}
	if strings.Contains(joined, "2026-12") {
		t.Fatalf("RFC3339 leaked: %q", joined)
	}
}

func TestNotificationsPaneGlobalAndEnterUntracked(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "config_version: 1\nrepos:\n  - name: owner/my-app\n")
	now := time.Now().UTC().Truncate(time.Second)
	w := &hooks.LogWriter{Path: st.ActionsLogPath()}
	entries := []hooks.LogEntry{
		{Ts: now.Add(-time.Hour), Kind: "notify", ExitCode: 0, Via: "daemon", Event: "ci_failed", PRURL: "https://github.com/owner/my-app/pull/7002", RenderedNotifyTitle: "TrackedTitle", RenderedCommand: "tracked body"},
		{Ts: now.Add(-time.Minute), Kind: "notify", ExitCode: 0, Via: "daemon", Event: "ci_failed", PRURL: "https://github.com/owner/my-app/pull/9999", RenderedNotifyTitle: "UntrackedTitle", RenderedCommand: "untracked body"},
		{Ts: now.Add(-time.Minute), Kind: "command", ExitCode: 0, Via: "daemon", RenderedCommand: "shell notifier should not show"},
	}
	for _, e := range entries {
		if err := w.Append(e); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	// No row selection needed: N is global.
	sendKey(tm, "N")
	waitForText(t, tm, "notifications", "UntrackedTitle", "TrackedTitle")
	// Cursor starts on newest (untracked PR); Enter opens by URL.
	sendKey(tm, "enter")
	waitForText(t, tm, "opened")
	_, openCalls, _, _, _, _, _ := fake.counts()
	if openCalls != 1 {
		t.Fatalf("openCalls = %d, want 1 for untracked PR by URL", openCalls)
	}
	sendKey(tm, "esc")
	m := finalModel(t, tm)
	if m.overlay != overlayNone {
		t.Fatalf("overlay = %v after enter+esc, want none", m.overlay)
	}
	// Both PRs' titles were visible above (global list); closeOverlay
	// clears entries on close, so no count assertion here.
}

func TestNotificationsPaneEmptyNamesWindow(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "config_version: 1\n")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	sendKey(tm, "N")
	waitForText(t, tm, "no notifications in the last 3 days")
}
