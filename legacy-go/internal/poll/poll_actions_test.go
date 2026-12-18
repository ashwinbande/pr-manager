package poll_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
)

// SPEC-ACTIONS T3 poll integration: a fired slot runs ALL valid
// schedule actions in list order (contexts first under per_pr),
// the §5 all-invalid interactions (all-actions-dropped → unit
// gone + GC re-baseline; all-guard-skipped → empty-but-non-nil
// run list, no-hooks record, slot spent), with evaluation/state
// per schedule unchanged.

func TestPollScheduleNotifyAndCommandFireBothInOrder(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "multi", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		"          multi:\n" +
		"            cron: \"* * * * *\"\n            timezone: UTC\n" +
		"            actions:\n" +
		"            - command: " + strconv.Quote(appendLine("cmd")) + "\n" +
		"            - notify:\n                title: \"N {{pr_number}}\"\n                body: \"hi {{pr_number}}\"\n"
	writeTrackingD3(t, st, tracking)

	mustPoll(t, &poller) // baseline
	*now = now.Add(time.Minute)
	res := mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 1 {
		t.Fatalf("poll2 schedule events = %+v, want 1", evs)
	}
	runs := evs[0].Runs
	if len(runs) != 2 {
		t.Fatalf("runs = %+v, want 2 (command + notify)", runs)
	}
	if runs[0].Kind != "command" || runs[0].Command == "" {
		t.Errorf("run[0] = %+v, want command first", runs[0])
	}
	if runs[1].Kind != "notify" || runs[1].NotifyBody != "hi {{pr_number}}" || runs[1].Command != "" || runs[1].TimeoutSeconds != 0 {
		t.Errorf("run[1] = %+v, want notify (timeout pinned 0)", runs[1])
	}
	if runs[0].Schedule != "multi" || runs[1].Schedule != "multi" || runs[0].Scope != engine.ScopePR || runs[1].Scope != engine.ScopePR {
		t.Errorf("run identity = %+v / %+v, want pr/multi both", runs[0], runs[1])
	}

	// Execute the snapshot: command appends to order.txt, the fake
	// notifier (injected seam, never a real notification) appends
	// right after it — both fire, in list order.
	var notifyEnv []string
	r := &hooks.Runner{Store: st, Dir: st.Dir}
	r.ExecNotify = func(_ context.Context, _ []string, env []string) (int, error) {
		notifyEnv = env
		f, err := os.OpenFile(filepath.Join(st.Dir, "order.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return -1, err
		}
		defer f.Close()
		_, err = f.WriteString("notify\n")
		return 0, err
	}
	results := r.RunSnapshot(context.Background(), evs)
	if len(results) != 1 || len(results[0].Commands) != 2 {
		t.Fatalf("runner results = %+v, want 1 event with 2 commands", results)
	}
	for _, c := range results[0].Commands {
		if c.ExitCode != 0 || c.Error != "" {
			t.Errorf("command = %+v, want exit 0 no error", c)
		}
	}
	if got := readOrder(t, st); len(got) != 2 || got[0] != "cmd" || got[1] != "notify" {
		t.Fatalf("execution order = %v, want [cmd notify]", got)
	}
	joined := strings.Join(notifyEnv, "\n")
	if !strings.Contains(joined, "PR_MANAGER_NOTIFY_BODY=hi 7002") || !strings.Contains(joined, "PR_MANAGER_NOTIFY_TITLE=N 7002") {
		t.Errorf("notify env = %v, want rendered title/body in env", notifyEnv)
	}
}

func TestPollSchedulePerPRFanOutContextsTimesActions(t *testing.T) {
	open7002 := prSpec{repo: backendRepo, number: 7002, title: "one", checks: pendingCI()}
	open7005 := prSpec{repo: backendRepo, number: 7005, title: "two", checks: pendingCI()}
	payload := func() map[string]any { return chunkPayload([]prSpec{open7002, open7005}) }
	responses := writeScenario(t, payload(), payload())
	st, now, poller, _ := newEnv(t, responses, backend7002, backend7005)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    schedules:\n      fanout:\n        cron: \"* * * * *\"\n        timezone: UTC\n        mode: per_pr\n" +
		"        actions:\n        - notify:\n            body: \"n {{pr_number}}\"\n        - command: \"echo c\"\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n      - url: " + backend7005 + "\n        stack: 2\n"
	writeTrackingD3(t, st, tracking)

	mustPoll(t, &poller) // baseline
	*now = now.Add(time.Minute)
	res := mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 2 {
		t.Fatalf("poll2 schedule events = %+v, want 2 per_pr contexts", evs)
	}
	// Pinned order: PR contexts in tracking order, actions in list
	// order inside each context.
	want := []struct{ prURL, kind string }{
		{backend7002, "notify"}, {backend7002, "command"},
		{backend7005, "notify"}, {backend7005, "command"},
	}
	var got []struct{ prURL, kind string }
	for _, ev := range evs {
		if len(ev.Runs) != 2 {
			t.Fatalf("context %s runs = %+v, want 2", ev.Context.PRURL, ev.Runs)
		}
		for _, run := range ev.Runs {
			got = append(got, struct{ prURL, kind string }{run.Context.PRURL, run.Kind})
			if run.Scope != engine.ScopeFeature || run.Schedule != "fanout" {
				t.Errorf("run = %+v, want scope feature schedule fanout", run)
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("flattened runs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("run %d = %v, want %v (full sequence %v)", i, got[i], want[i], got)
		}
	}
	assertSlotD3(t, "poll2", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")
}

func TestPollScheduleAllActionsDroppedUnitGoneAndRebaselines(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "drop", checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}),
		chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	mkTracking := func(actions string) string {
		return "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
			"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
			"        schedules:\n          multi:\n            cron: \"* * * * *\"\n            timezone: UTC\n" +
			actions
	}
	good := "            actions:\n            - command: \"echo good\"\n"
	// timeout_seconds: soon fails the tolerant item decode; with
	// no surviving action the schedule unit is dropped (SPEC-ACTIONS
	// section 5).
	bad := "            actions:\n            - command: \"echo bad\"\n              timeout_seconds: soon\n"

	writeTrackingD3(t, st, mkTracking(good))
	mustPoll(t, &poller) // baseline
	assertSlotD3(t, "poll1 baseline", prScheduleStateD3(t, st, backend7002, "multi"), *now, "* * * * *", "UTC")

	writeTrackingD3(t, st, mkTracking(bad))
	*now = now.Add(5 * time.Minute)
	res := mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll2 schedule events = %+v, want none (unit dropped)", evs)
	}
	if _, ok := mustState(t, st).PRs[backend7002].Schedules["multi"]; ok {
		t.Fatalf("poll2 state kept dropped schedule: %v, want GC'd", mustState(t, st).PRs[backend7002].Schedules)
	}
	foundSkip := false
	for _, u := range res.Skipped {
		if u.Block == "schedules" && u.Item == "multi" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Errorf("poll2 skipped = %v, want a schedules/multi drop line", res.Skipped)
	}

	// Fix the file: the slot silently re-baselines (no fire on the
	// fixing poll), then fires normally on the next due slot.
	writeTrackingD3(t, st, mkTracking(good))
	*now = now.Add(time.Minute)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll3 schedule events = %+v, want none (re-baseline)", evs)
	}
	assertSlotD3(t, "poll3 re-baseline", prScheduleStateD3(t, st, backend7002, "multi"), *now, "* * * * *", "UTC")

	*now = now.Add(time.Minute)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 1 {
		t.Fatalf("poll4 schedule events = %+v, want the re-baselined schedule firing", res.Events)
	}
}

func TestPollScheduleAllGuardSkippedNoHooksRecordSlotSpent(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "guard", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	// Both kind keys: the item survives tolerant decode, then the
	// section 4 kind guard drops the only action at snapshot time.
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n          multi:\n            cron: \"* * * * *\"\n            timezone: UTC\n" +
		"            actions:\n            - command: \"echo both\"\n              notify:\n                body: \"x\"\n"
	writeTrackingD3(t, st, tracking)

	mustPoll(t, &poller) // baseline
	*now = now.Add(time.Minute)
	res := mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 1 {
		t.Fatalf("poll2 schedule events = %+v, want 1 fired event", evs)
	}
	if evs[0].Runs == nil || len(evs[0].Runs) != 0 {
		t.Fatalf("runs = %#v, want empty-but-non-nil (all guard-skipped)", evs[0].Runs)
	}
	// Slot spent even though nothing ran.
	assertSlotD3(t, "poll2 slot spent", prScheduleStateD3(t, st, backend7002, "multi"), *now, "* * * * *", "UTC")
	if n := countSkipsContaining(res.Skipped, "both command and notify"); n != 1 {
		t.Errorf("poll2 kind-guard skips = %d, want 1 (skips=%v)", n, res.Skipped)
	}

	// The runner synthesizes the no-hooks record for the
	// empty-but-non-nil run list.
	r := &hooks.Runner{Store: st, Dir: st.Dir}
	results := r.RunSnapshot(context.Background(), evs)
	if len(results) != 1 || !results[0].NoHooks || len(results[0].Commands) != 0 {
		t.Fatalf("runner results = %+v, want synthesised no-hooks", results)
	}
	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 5)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	found := false
	for _, e := range entries {
		if e.Event == "schedule_due" && e.Schedule == "multi" && e.Scope == "none" && e.RenderedCommand == hooks.NoHooksRenderedCommand {
			found = true
		}
	}
	if !found {
		t.Errorf("actions.log entries = %+v, want the no-hooks record for multi", entries)
	}
}
