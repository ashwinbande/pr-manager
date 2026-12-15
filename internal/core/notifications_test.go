package core

import (
	"context"
	"testing"
	"time"

	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

func seedNotifications(t *testing.T, svc *Service, now time.Time) {
	t.Helper()
	w := &hooks.LogWriter{Path: svc.Store.ActionsLogPath()}
	entries := []hooks.LogEntry{
		{Ts: now.Add(-72*time.Hour - time.Second), Kind: "notify", ExitCode: 0, Via: "daemon", RenderedNotifyTitle: "old", RenderedCommand: "too old"},
		{Ts: now.Add(-72 * time.Hour), Kind: "notify", ExitCode: 0, Via: "daemon", Event: "ci_failed", PRURL: "https://github.com/owner/my-app/pull/7002", Feature: "F", Scope: "pr", RenderedNotifyTitle: "boundary", RenderedCommand: "at cutoff"},
		{Ts: now.Add(-time.Hour), Kind: "command", ExitCode: 0, Via: "daemon", RenderedCommand: "terminal-notifier hi"},
		{Ts: now.Add(-30 * time.Minute), Kind: "notify", ExitCode: 0, Via: "hooks-test", RenderedNotifyTitle: "test", RenderedCommand: "test shot"},
		{Ts: now.Add(-10 * time.Minute), Kind: "notify", ExitCode: -1, Via: "daemon", RenderedNotifyTitle: "fail", RenderedCommand: "spawn fail"},
		{Ts: now.Add(-5 * time.Minute), Kind: "notify", ExitCode: 0, Via: "action", Source: "completion", Action: "okcmd", RenderedNotifyTitle: "pr-manager action okcmd", RenderedCommand: `action "okcmd" finished (exit 0)`},
	}
	for _, e := range entries {
		if err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNotificationHistoryGlobalWindow(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	svc, s := newWriteService(t, &fakeGitHubOps{}, "config_version: 1\n")
	svc.Now = func() time.Time { return now }
	seedNotifications(t, svc, now)

	view, err := svc.NotificationHistory()
	if err != nil {
		t.Fatal(err)
	}
	if view.HistoryDays != 3 || len(view.Notifications) != 2 {
		t.Fatalf("view = %+v, want days=3 and 2 rows (boundary+completion)", view)
	}
	// newest first
	if view.Notifications[0].Title != "pr-manager action okcmd" || view.Notifications[0].Source != "completion" || view.Notifications[0].Action != "okcmd" {
		t.Errorf("row0 = %+v", view.Notifications[0])
	}
	if view.Notifications[1].Title != "boundary" || view.Notifications[1].PRURL == "" || view.Notifications[1].Source != "notify" {
		t.Errorf("row1 = %+v", view.Notifications[1])
	}
	_ = s
}

func TestNotificationHistoryDaysConfig(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	svc, _ := newWriteService(t, &fakeGitHubOps{}, "config_version: 1\nnotifications_history_days: 1\n")
	svc.Now = func() time.Time { return now }
	seedNotifications(t, svc, now)
	view, err := svc.NotificationHistory()
	if err != nil || view.HistoryDays != 1 || len(view.Notifications) != 1 {
		t.Fatalf("1-day view = %+v err=%v, want days=1, 1 row", view, err)
	}

	svc2, _ := newWriteService(t, &fakeGitHubOps{}, "config_version: 1\nnotifications_history_days: 0\n")
	svc2.Now = func() time.Time { return now }
	if _, err := svc2.NotificationHistory(); err == nil {
		t.Fatal("days=0: want error, got nil (no silent fallback)")
	}
}

func TestNotificationHistoryMissingConfigDefaults(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return now }
	seedNotifications(t, svc, now)
	view, err := svc.NotificationHistory()
	if err != nil || view.HistoryDays != 3 || len(view.Notifications) != 2 {
		t.Fatalf("missing-config view = %+v err=%v, want default 3 days / 2 rows", view, err)
	}
}

func TestNotificationHistoryHugeDaysNoOverflow(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	svc, _ := newWriteService(t, &fakeGitHubOps{}, "config_version: 1\nnotifications_history_days: 1000000\n")
	svc.Now = func() time.Time { return now }
	seedNotifications(t, svc, now)
	view, err := svc.NotificationHistory()
	if err != nil {
		t.Fatal(err)
	}
	// 1e6 days * 24h overflows time.Duration; a wrapped cutoff would
	// drop every entry. All fired seeds (incl. the -72h-1s one) count.
	if len(view.Notifications) != 3 {
		t.Fatalf("rows = %d, want 3 (all fired seeds, no overflow)", len(view.Notifications))
	}
}

func TestOpenPRByURLUntracked(t *testing.T) {
	fake := &fakeGitHubOps{}
	svc, _ := newWriteService(t, fake, "")
	// tracking only has 7002/7003; open an untracked URL directly.
	got, err := svc.OpenPRByURL(context.Background(), "https://github.com/owner/elsewhere/pull/42")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://github.com/owner/elsewhere/pull/42" || fake.openCalls != 1 {
		t.Fatalf("got=%+v calls=%d", got, fake.openCalls)
	}
	if _, err := svc.OpenPRByURL(context.Background(), "not a url"); err == nil {
		t.Fatal("bad url: want error")
	}
}
