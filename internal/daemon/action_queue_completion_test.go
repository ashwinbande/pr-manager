package daemon

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"pr-manager/internal/hooks"
)

func completionHistory(t *testing.T, dir string) []hooks.LogEntry {
	t.Helper()
	entries, err := hooks.ReadTail(hooks.LogPath(dir), "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []hooks.LogEntry
	for _, e := range entries {
		if hooks.IsFiredNotification(e) {
			out = append(out, e)
		}
	}
	return out
}

func TestDrainCompletionRecordMatrix(t *testing.T) {
	t.Run("command success one completion record", func(t *testing.T) {
		s, now := queueTestStore(t)
		runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
			return 0, nil
		}}
		if err := EnqueueAction(s.Dir, cmdEntry(now, "okcmd", "true", 5)); err != nil {
			t.Fatal(err)
		}
		drainOne(t, s, now, runner)
		hist := completionHistory(t, s.Dir)
		if len(hist) != 1 {
			t.Fatalf("history = %+v, want exactly 1 completion", hist)
		}
		e := hist[0]
		if e.Source != "completion" || e.Kind != "notify" || e.Via != "action" || e.Action != "okcmd" {
			t.Errorf("completion record = %+v", e)
		}
		if e.RenderedNotifyTitle != "pr-manager action okcmd" || !strings.Contains(e.RenderedCommand, `action "okcmd" finished (exit 0)`) {
			t.Errorf("title/body = %q / %q", e.RenderedNotifyTitle, e.RenderedCommand)
		}
		if e.PRURL != "https://github.com/owner/my-app/pull/7002" || e.Feature != "Feat" || e.Scope != "pr" || e.Event != "action" {
			t.Errorf("identity = %+v", e)
		}
		if e.Ts.Equal(now) {
			t.Errorf("completion Ts = drain now %v, want real fire time (MINOR-1)", e.Ts)
		}
	})

	t.Run("notifier non-zero exit no record and daemon log line", func(t *testing.T) {
		s, now := queueTestStore(t)
		runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
			return 3, nil
		}}
		if err := EnqueueAction(s.Dir, cmdEntry(now, "okcmd", "true", 5)); err != nil {
			t.Fatal(err)
		}
		var logs []string
		DrainActionQueue(context.Background(), s, runner, now, func(msg string) { logs = append(logs, msg) })
		if hist := completionHistory(t, s.Dir); len(hist) != 0 {
			t.Fatalf("history = %+v, want none", hist)
		}
		if !strings.Contains(strings.Join(logs, "\n"), "completion notification") {
			t.Errorf("daemon logs = %v, want completion failure line", logs)
		}
	})

	t.Run("notifier spawn error no record", func(t *testing.T) {
		s, now := queueTestStore(t)
		runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
			return 0, errors.New("boom")
		}}
		if err := EnqueueAction(s.Dir, cmdEntry(now, "okcmd", "true", 5)); err != nil {
			t.Fatal(err)
		}
		drainOne(t, s, now, runner)
		if hist := completionHistory(t, s.Dir); len(hist) != 0 {
			t.Fatalf("history = %+v, want none", hist)
		}
	})

	t.Run("notify-kind failure completion is the one history entry", func(t *testing.T) {
		s, now := queueTestStore(t)
		calls := 0
		runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
			calls++
			if calls == 1 {
				return 0, os.ErrDeadlineExceeded
			}
			return 0, nil
		}}
		e := cmdEntry(now, "note2", "true", 5)
		e.Kind = "notify"
		e.Command = ""
		e.RenderedCommand = ""
		e.NotifyTitle = "T"
		e.NotifyBody = "hi"
		e.RenderedTitle = "T"
		e.RenderedBody = "hi"
		if err := EnqueueAction(s.Dir, e); err != nil {
			t.Fatal(err)
		}
		drainOne(t, s, now, runner)
		hist := completionHistory(t, s.Dir)
		if len(hist) != 1 || hist[0].Source != "completion" {
			t.Fatalf("history = %+v, want exactly 1 completion", hist)
		}
	})
}
