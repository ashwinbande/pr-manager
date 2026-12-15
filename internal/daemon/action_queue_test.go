package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

func queueTestStore(t *testing.T) (*store.Store, time.Time) {
	t.Helper()
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feat\n    prs:\n      - url: https://github.com/owner/my-app/pull/7002\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(tracking), 0o644); err != nil {
		t.Fatal(err)
	}
	return s, now
}

func TestDrainExecutesSnapshotVerbatimWithEnvVars(t *testing.T) {
	s, now := queueTestStore(t)
	entry := QueuedAction{
		Type: QueueEntryRun, Action: "envform", Level: "pr", On: "pr",
		Kind: "command", Command: `printf %s "$PR_MANAGER_VAR_X" > out.txt`,
		RenderedCommand: `printf %s "$PR_MANAGER_VAR_X" > out.txt`,
		TimeoutSeconds:  5,
		PRURL:           "https://github.com/owner/my-app/pull/7002",
		Feature:         "Feat",
		EnqueuedAt:      now,
		Context:         engine.EventContext{Event: engine.EventAction, PRURL: "https://github.com/owner/my-app/pull/7002", Feature: "Feat"},
		Vars:            map[string]string{"X": "from-snapshot"},
	}
	if err := EnqueueAction(s.Dir, entry); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	var notified []string
	runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
		notified = append(notified, strings.Join(argv, " "))
		return 0, nil
	}}
	DrainActionQueue(context.Background(), s, runner, now, func(string) {})
	out, err := os.ReadFile(filepath.Join(s.Dir, "out.txt"))
	if err != nil || string(out) != "from-snapshot" {
		t.Errorf("out.txt = %q err=%v, want snapshot var value", out, err)
	}
	entries, _, _ := ListQueuedActions(s.Dir)
	if len(entries) != 0 {
		t.Errorf("queue not drained: %v", entries)
	}
	logEntries, err := hooks.ReadTail(hooks.LogPath(s.Dir), "", 10)
	if err != nil || len(logEntries) != 2 {
		t.Fatalf("log = %+v err=%v, want 2 (run + completion record, issue #29)", logEntries, err)
	}
	le := logEntries[0]
	if le.Via != "action" || le.Action != "envform" || le.Scope != "pr" || le.ExitCode != 0 {
		t.Errorf("log entry = %+v", le)
	}
	if c := logEntries[1]; c.Source != "completion" || c.Kind != "notify" {
		t.Errorf("completion entry = %+v", c)
	}
	if len(notified) != 1 {
		t.Errorf("completion notifications = %v, want 1 (command success)", notified)
	}
}

func TestDrainSkipMarkerStaleAndExpired(t *testing.T) {
	s, now := queueTestStore(t)
	mk := func(mut func(*QueuedAction)) QueuedAction {
		e := QueuedAction{
			Type: QueueEntryRun, Action: "a1", Level: "feature", On: "feature",
			Kind: "command", Command: "echo should-not-run", RenderedCommand: "echo should-not-run",
			TimeoutSeconds: 5, Feature: "Feat", EnqueuedAt: now,
			Context: engine.EventContext{Event: engine.EventAction, Feature: "Feat"},
		}
		mut(&e)
		return e
	}
	// Skip marker (unset var at enqueue).
	if err := EnqueueAction(s.Dir, mk(func(e *QueuedAction) {
		e.Type = QueueEntrySkip
		e.Outcome = "skipped_unset_var"
		e.Var = "workspace_id"
		e.Action = "skipme"
	})); err != nil {
		t.Fatal(err)
	}
	// Stale: feature gone from tracking.
	if err := EnqueueAction(s.Dir, mk(func(e *QueuedAction) {
		e.Feature = "Gone"
		e.Action = "stale"
	})); err != nil {
		t.Fatal(err)
	}
	// Expired: older than QueueMaxAge.
	if err := EnqueueAction(s.Dir, mk(func(e *QueuedAction) {
		e.EnqueuedAt = now.Add(-QueueMaxAge - time.Hour)
		e.Action = "old"
	})); err != nil {
		t.Fatal(err)
	}
	runner := &hooks.Runner{Store: s, Dir: s.Dir}
	DrainActionQueue(context.Background(), s, runner, now, func(string) {})
	logEntries, err := hooks.ReadTail(hooks.LogPath(s.Dir), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	byAction := map[string]hooks.LogEntry{}
	for _, le := range logEntries {
		byAction[le.Action] = le
	}
	if le := byAction["skipme"]; le.Outcome != "skipped_unset_var" || le.Var != "workspace_id" || le.Via != "action" {
		t.Errorf("skipme log = %+v", le)
	}
	if le := byAction["stale"]; le.Outcome != "stale_snapshot" {
		t.Errorf("stale log = %+v", le)
	}
	if le := byAction["old"]; le.Outcome != "expired" {
		t.Errorf("old log = %+v", le)
	}
	entries, _, _ := ListQueuedActions(s.Dir)
	if len(entries) != 0 {
		t.Errorf("queue not empty after drain: %d", len(entries))
	}
	// No execution happened (echo would not fail; rendered must be empty on all).
	for _, le := range logEntries {
		if le.ExitCode != hooks.ExitCodeNotRun {
			t.Errorf("executed unexpectedly: %+v", le)
		}
	}
}

func TestDrainNotifyCompletionMatrix(t *testing.T) {
	s, now := queueTestStore(t)
	var notified []string
	runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
		notified = append(notified, strings.Join(argv, " ")+strings.Join(env, " "))
		return 0, nil
	}}
	// Notify-kind success: no second completion notification.
	e := QueuedAction{
		Type: QueueEntryRun, Action: "note", Level: "feature", On: "feature",
		Kind: "notify", NotifyBody: "hi {{feature}}", RenderedTitle: "pr-manager",
		RenderedBody: "hi Feat", Feature: "Feat", EnqueuedAt: now,
		Context: engine.EventContext{Event: engine.EventAction, Feature: "Feat"},
	}
	if err := EnqueueAction(s.Dir, e); err != nil {
		t.Fatal(err)
	}
	DrainActionQueue(context.Background(), s, runner, now, func(string) {})
	if len(notified) != 1 {
		t.Fatalf("notifications = %v, want exactly the action's own notify", notified)
	}
	if !strings.Contains(notified[0], "hi Feat") {
		t.Errorf("notify payload = %q, want rendered body", notified[0])
	}
	logEntries, _ := hooks.ReadTail(hooks.LogPath(s.Dir), "", 10)
	if len(logEntries) != 1 || logEntries[0].Kind != "notify" || logEntries[0].Action != "note" {
		t.Errorf("log = %+v", logEntries)
	}
}

func TestEnqueueFilePermissions(t *testing.T) {
	s, now := queueTestStore(t)
	e := QueuedAction{Type: QueueEntryRun, Action: "x", Level: "global", On: "pr", Kind: "command",
		RenderedCommand: "true", EnqueuedAt: now,
		Context: engine.EventContext{Event: engine.EventAction}}
	if err := EnqueueAction(s.Dir, e); err != nil {
		t.Fatal(err)
	}
	entries, _, _ := ListQueuedActions(s.Dir)
	if len(entries) != 1 {
		t.Fatalf("entries=%d", len(entries))
	}
	info, err := os.Stat(entries[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 0600", info.Mode().Perm())
	}
}

func drainOne(t *testing.T, s *store.Store, now time.Time, runner *hooks.Runner) {
	t.Helper()
	DrainActionQueue(context.Background(), s, runner, now, func(string) {})
}

func cmdEntry(now time.Time, name, rendered string, timeout int) QueuedAction {
	return QueuedAction{
		Type: QueueEntryRun, Action: name, Level: "pr", On: "pr",
		Kind: "command", Command: rendered, RenderedCommand: rendered,
		TimeoutSeconds: timeout,
		PRURL:          "https://github.com/owner/my-app/pull/7002",
		Feature:        "Feat", EnqueuedAt: now,
		Context: engine.EventContext{Event: engine.EventAction, PRURL: "https://github.com/owner/my-app/pull/7002", Feature: "Feat", Title: "My Title"},
	}
}

func TestDrainNotifyMatrixFailures(t *testing.T) {
	s, now := queueTestStore(t)
	var notified []string
	runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
		notified = append(notified, strings.Join(argv, " ")+" "+strings.Join(env, " "))
		return 0, nil
	}}
	// Command failure (exit 3) -> completion notify.
	if err := EnqueueAction(s.Dir, cmdEntry(now, "failcmd", "exit 3", 5)); err != nil {
		t.Fatal(err)
	}
	// Command timeout -> completion notify (timed out).
	if err := EnqueueAction(s.Dir, cmdEntry(now, "slowcmd", "sleep 5", 1)); err != nil {
		t.Fatal(err)
	}
	drainOne(t, s, now, runner)
	joined := strings.Join(notified, "\n")
	if !strings.Contains(joined, "failcmd") || !strings.Contains(joined, "exit 3") {
		t.Errorf("notifications = %v, want failcmd exit 3", notified)
	}
	if !strings.Contains(joined, "slowcmd") || !strings.Contains(joined, "timed out") {
		t.Errorf("notifications = %v, want slowcmd timed out", notified)
	}
}

func TestDrainNotifyKindFailureNotifies(t *testing.T) {
	s, now := queueTestStore(t)
	calls := 0
	runner := &hooks.Runner{Store: s, Dir: s.Dir, ExecNotify: func(ctx context.Context, argv []string, env []string) (int, error) {
		calls++
		if calls == 1 {
			return 0, os.ErrDeadlineExceeded // first (the action's own) fails to spawn
		}
		return 0, nil
	}}
	e := QueuedAction{
		Type: QueueEntryRun, Action: "note", Level: "feature", On: "feature",
		Kind: "notify", NotifyBody: "hi", RenderedTitle: "pr-manager", RenderedBody: "hi",
		Feature: "Feat", EnqueuedAt: now,
		Context: engine.EventContext{Event: engine.EventAction, Feature: "Feat"},
	}
	if err := EnqueueAction(s.Dir, e); err != nil {
		t.Fatal(err)
	}
	drainOne(t, s, now, runner)
	if calls != 2 {
		t.Errorf("ExecNotify calls = %d, want 2 (action + failure completion)", calls)
	}
}

func TestDrainEnvTitleAndVars(t *testing.T) {
	s, now := queueTestStore(t)
	e := cmdEntry(now, "envtitle", `printf %s "$PR_MANAGER_TITLE/$PR_MANAGER_VAR_X" > out2.txt`, 5)
	e.Vars = map[string]string{"X": "xv"}
	if err := EnqueueAction(s.Dir, e); err != nil {
		t.Fatal(err)
	}
	drainOne(t, s, now, &hooks.Runner{Store: s, Dir: s.Dir})
	out, err := os.ReadFile(filepath.Join(s.Dir, "out2.txt"))
	if err != nil || string(out) != "My Title/xv" {
		t.Errorf("out2 = %q err=%v, want enqueue-time title/vars", out, err)
	}
}

func TestDrainStaleVariantsAndPrecedence(t *testing.T) {
	s, now := queueTestStore(t)
	// Archived feature: rewrite tracking archived.
	tr := "tracking_version: 1\nfeatures:\n  - name: Feat\n    archived: true\n    prs:\n      - url: https://github.com/owner/my-app/pull/7002\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(tr), 0o644); err != nil {
		t.Fatal(err)
	}
	arch := cmdEntry(now, "arch", "echo no", 5)
	if err := EnqueueAction(s.Dir, arch); err != nil {
		t.Fatal(err)
	}
	// Expired AND stale: stale wins (precedence).
	old := cmdEntry(now.Add(-2*QueueMaxAge), "oldstale", "echo no", 5)
	if err := EnqueueAction(s.Dir, old); err != nil {
		t.Fatal(err)
	}
	drainOne(t, s, now, &hooks.Runner{Store: s, Dir: s.Dir})
	logEntries, _ := hooks.ReadTail(hooks.LogPath(s.Dir), "", 10)
	byAction := map[string]string{}
	for _, le := range logEntries {
		byAction[le.Action] = le.Outcome
	}
	if byAction["arch"] != "stale_snapshot" {
		t.Errorf("arch outcome=%q want stale_snapshot", byAction["arch"])
	}
	if byAction["oldstale"] != "stale_snapshot" {
		t.Errorf("oldstale outcome=%q want stale_snapshot (stale > expired)", byAction["oldstale"])
	}
}

func TestDrainSweepsGarbageAndStaleTemps(t *testing.T) {
	s, now := queueTestStore(t)
	dir := QueueDir(s.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	garbage := filepath.Join(dir, "20260101T000000.000000Z-junk-deadbeef.json")
	if err := os.WriteFile(garbage, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "20260101T000000.000000Z-x-cafe.json.tmp")
	if err := os.WriteFile(tmp, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(tmp, old, old); err != nil {
		t.Fatal(err)
	}
	e := cmdEntry(now, "real", "true", 5)
	if err := EnqueueAction(s.Dir, e); err != nil {
		t.Fatal(err)
	}
	drainOne(t, s, now, &hooks.Runner{Store: s, Dir: s.Dir})
	if _, err := os.Stat(garbage); !os.IsNotExist(err) {
		t.Errorf("garbage entry still present (stat err=%v)", err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("stale tmp still present (stat err=%v)", err)
	}
	entries, _, _ := ListQueuedActions(s.Dir)
	if len(entries) != 0 {
		t.Errorf("queue not empty: %v", entries)
	}
}

func TestRunCycleDrainsQueueBeforePoll(t *testing.T) {
	s, now := queueTestStore(t)
	e := cmdEntry(now, "cycle", "printf cyc > cyc.txt", 5)
	if err := EnqueueAction(s.Dir, e); err != nil {
		t.Fatal(err)
	}
	l := &Loop{Store: s, Now: func() time.Time { return now }}
	queuedAtPoll := -1
	l.pollOnce = func(ctx context.Context) (poll.Result, error) {
		entries, _, _ := ListQueuedActions(s.Dir)
		queuedAtPoll = len(entries)
		return poll.Result{}, nil
	}
	_ = l.runCycle(context.Background())
	if queuedAtPoll != 0 {
		t.Errorf("entries queued at poll = %d, want 0 (drain runs before poll)", queuedAtPoll)
	}
	out, err := os.ReadFile(filepath.Join(s.Dir, "cyc.txt"))
	if err != nil || string(out) != "cyc" {
		t.Errorf("cyc.txt = %q err=%v", out, err)
	}
}

func TestDrainSweepsOrphanTmpOnlyQueue(t *testing.T) {
	s, now := queueTestStore(t)
	dir := QueueDir(s.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "20260101T000000.000000Z-x-cafe.json.tmp")
	if err := os.WriteFile(tmp, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(tmp, old, old); err != nil {
		t.Fatal(err)
	}
	// Queue holds ONLY the orphan: sweep must still run.
	DrainActionQueue(context.Background(), s, &hooks.Runner{Store: s, Dir: s.Dir}, now, func(string) {})
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("orphan tmp still present (stat err=%v)", err)
	}
}
