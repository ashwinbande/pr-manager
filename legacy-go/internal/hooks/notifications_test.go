package hooks

import (
	"path/filepath"
	"testing"
	"time"
)

func TestIsFiredNotificationPredicate(t *testing.T) {
	base := LogEntry{Kind: "notify", ExitCode: 0, Via: ViaDaemon}
	cases := []struct {
		name   string
		mutate func(*LogEntry)
		want   bool
	}{
		{"success", func(e *LogEntry) {}, true},
		{"command kind", func(e *LogEntry) { e.Kind = "command" }, false},
		{"missing kind reads command", func(e *LogEntry) { e.Kind = "" }, false},
		{"not run", func(e *LogEntry) { e.ExitCode = ExitCodeNotRun }, false},
		{"non-zero notifier exit", func(e *LogEntry) { e.ExitCode = 3 }, false},
		{"skipped unset var", func(e *LogEntry) { e.Outcome = OutcomeSkippedUnsetVar; e.ExitCode = ExitCodeNotRun }, false},
		{"skipped empty", func(e *LogEntry) { e.Outcome = OutcomeSkippedEmpty; e.ExitCode = ExitCodeNotRun }, false},
		{"stale outcome", func(e *LogEntry) { e.Outcome = "stale_snapshot"; e.ExitCode = ExitCodeNotRun }, false},
		{"expired outcome", func(e *LogEntry) { e.Outcome = "expired"; e.ExitCode = ExitCodeNotRun }, false},
		{"hooks-test excluded", func(e *LogEntry) { e.Via = ViaHooksTest }, false},
		{"timed out", func(e *LogEntry) { e.TimedOut = true }, false},
		{"completion source included", func(e *LogEntry) { e.Source = "completion"; e.Via = ViaAction }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := base
			tc.mutate(&e)
			if got := IsFiredNotification(e); got != tc.want {
				t.Fatalf("IsFiredNotification(%+v) = %v, want %v", e, got, tc.want)
			}
		})
	}
}

func TestReadTailFilteredAllWithSinceAndKind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "actions.log")
	w := &LogWriter{Path: path}
	cutoff := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	entries := []LogEntry{
		{Ts: cutoff.Add(-time.Second), Kind: "notify", ExitCode: 0, RenderedCommand: "too old"},
		{Ts: cutoff, Kind: "notify", ExitCode: 0, RenderedCommand: "boundary"},
		{Ts: cutoff.Add(time.Hour), Kind: "command", ExitCode: 0, RenderedCommand: "cmd"},
		{Ts: cutoff.Add(2 * time.Hour), Kind: "notify", ExitCode: 0, RenderedCommand: "new"},
		{Ts: cutoff.Add(3 * time.Hour), Kind: "notify", ExitCode: 0, RenderedCommand: "future"},
	}
	for _, e := range entries {
		if err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadTailFiltered(path, LogFilter{Kind: "notify", Since: cutoff}, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].RenderedCommand != "boundary" || got[1].RenderedCommand != "new" || got[2].RenderedCommand != "future" {
		t.Fatalf("got %+v, want boundary/new/future chronological", got)
	}
	if _, err := ReadTailFiltered(path, LogFilter{}, 0); err == nil {
		t.Fatal("n=0 succeeded, want error")
	}
}
