package poll_test

import (
	"context"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// D3 poll-integration tests (SPEC-HOOKS-V2 section 6): the scheduler
// inside PollOnce baselines from now, fires the latest due slot
// (expired dropped, older superseded), suppresses on repo failure /
// archive / terminal, resets on cron/tz change and unarchive, and
// returns schedule_due events (with ResolvedRuns) + dropped-slot
// summaries in Result.

func writeTrackingD3(t *testing.T, st *store.Store, content string) {
	t.Helper()
	if err := os.WriteFile(st.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write tracking.yaml: %v", err)
	}
}

// scheduleYAML renders one schedules entry at the given indent
// (spaces before the schedule name) in actions: form (SPEC-ACTIONS
// A5). extra lines are schedule-level fields (mode/expiry) rendered
// before actions:, except a timeout_seconds line, which lands on
// the single command action.
func scheduleYAML(indent, name, cron, tz, command, extra string) string {
	var b strings.Builder
	b.WriteString(indent + name + ":\n")
	b.WriteString(indent + "  cron: " + strconv.Quote(cron) + "\n")
	if tz != "" {
		b.WriteString(indent + "  timezone: " + tz + "\n")
	}
	timeout := ""
	for _, line := range strings.SplitAfter(extra, "\n") {
		if strings.Contains(line, "timeout_seconds:") {
			timeout = strings.TrimSpace(line)
		} else if line != "" {
			b.WriteString(line)
		}
	}
	b.WriteString(indent + "  actions:\n")
	b.WriteString(indent + "    - command: " + strconv.Quote(command) + "\n")
	if timeout != "" {
		b.WriteString(indent + "      " + timeout + "\n")
	}
	return b.String()
}

func firedSchedules(resEvents []engine.Event) []engine.Event {
	var out []engine.Event
	for _, ev := range resEvents {
		if ev.Name == engine.EventScheduleDue {
			out = append(out, ev)
		}
	}
	return out
}

func prScheduleStateD3(t *testing.T, st *store.Store, url, name string) store.ScheduleState {
	t.Helper()
	entry, ok := mustState(t, st).PRs[url].Schedules[name]
	if !ok {
		t.Fatalf("state PR %s schedules missing %q (have %v)", url, name, mustState(t, st).PRs[url].Schedules)
	}
	return entry
}

func featureScheduleStateD3(t *testing.T, st *store.Store, feature, name string) store.ScheduleState {
	t.Helper()
	entry, ok := mustState(t, st).Features[feature].Schedules[name]
	if !ok {
		t.Fatalf("state feature %q schedules missing %q (have %v)", feature, name, mustState(t, st).Features[feature].Schedules)
	}
	return entry
}

func assertSlotD3(t *testing.T, label string, got store.ScheduleState, wantSlot time.Time, wantCron, wantTZ string) {
	t.Helper()
	if got.LastFiredSlot == nil || !got.LastFiredSlot.Equal(wantSlot) {
		t.Errorf("%s last_fired_slot = %v, want %v", label, got.LastFiredSlot, wantSlot)
	}
	if got.Cron != wantCron || got.Timezone != wantTZ {
		t.Errorf("%s cron/tz = %q/%q, want %q/%q", label, got.Cron, got.Timezone, wantCron, wantTZ)
	}
}

const pendingD3Config = "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n  - name: " + frontendRepo + "\n"

func TestPollScheduleBaselineThenFiresLatestSuperseded(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "sched pr", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	// Override config to add global vars + hook_defaults absent=default 30s.
	if err := os.WriteFile(st.ConfigPath(), []byte(pendingD3Config+"vars:\n  shared: G\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    vars:\n      shared: F\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        vars:\n          shared: P\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "minutely", "* * * * *", "UTC", "echo minutely", "")
	writeTrackingD3(t, st, tracking)
	t0 := *now

	// Poll 1: baseline only — no schedule event, slot = now.
	res := mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll1 schedule events = %+v, want none (baseline)", evs)
	}
	assertSlotD3(t, "poll1", prScheduleStateD3(t, st, backend7002, "minutely"), t0, "* * * * *", "UTC")

	// Poll 2 at +5m: due 12:01..12:05 — latest fires, 4 superseded.
	*now = now.Add(5 * time.Minute)
	res = mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 1 || len(res.Events) != 1 {
		t.Fatalf("poll2 events = %v, want only the schedule_due", pollEventNames(res.Events))
	}
	ev := evs[0]
	if len(ev.Runs) != 1 {
		t.Fatalf("schedule event runs = %+v, want 1", ev.Runs)
	}
	run := ev.Runs[0]
	if run.Scope != engine.ScopePR || run.Schedule != "minutely" || run.Command != "echo minutely" || run.TimeoutSeconds != 30 {
		t.Errorf("run = %+v, want pr/minutely/echo minutely/30s", run)
	}
	if run.Feature != "Feature" {
		t.Errorf("run feature = %q, want Feature", run.Feature)
	}
	ctx := run.Context
	if ctx.Event != engine.EventScheduleDue || ctx.Schedule != "minutely" || ctx.PRURL != backend7002 ||
		ctx.Number != 7002 || ctx.Title != "sched pr" || ctx.Repo != backendRepo || ctx.Feature != "Feature" ||
		ctx.Status != engine.StatusCIPending || ctx.StackPosition != 1 {
		t.Errorf("run context = %+v, want PR context for 7002 ci_pending", ctx)
	}
	if ctx.FeaturePRCount != 1 || ctx.FeatureOpenCount != 1 || ctx.FeatureMergedCount != 0 ||
		!reflect.DeepEqual(ctx.Prs, []string{backend7002}) {
		t.Errorf("run context counts/prs = %+v, want stamped 1/1/0 [7002]", ctx)
	}
	if got := varValue(t, run, "shared"); got != "P" {
		t.Errorf("run vars.shared = %q, want P (G+F+P nearer wins)", got)
	}
	assertSlotD3(t, "poll2", prScheduleStateD3(t, st, backend7002, "minutely"), *now, "* * * * *", "UTC")
	wantDropped := []struct {
		expired, superseded int
	}{{0, 4}}
	if len(res.ScheduleDropped) != 1 || res.ScheduleDropped[0].Expired != wantDropped[0].expired ||
		res.ScheduleDropped[0].Superseded != wantDropped[0].superseded ||
		res.ScheduleDropped[0].Schedule != "minutely" || res.ScheduleDropped[0].PRURL != backend7002 ||
		res.ScheduleDropped[0].Scope != engine.ScopePR || res.ScheduleDropped[0].Feature != "Feature" {
		t.Errorf("poll2 ScheduleDropped = %+v, want minutely expired=0 superseded=4", res.ScheduleDropped)
	}
}

func TestPollScheduleExpiryDropsAllThenFiresFresh(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "exp", checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "hourly", "0 * * * *", "UTC", "echo hourly", "            expiry: 30m\n")
	writeTrackingD3(t, st, tracking)

	res := mustPoll(t, &poller) // 12:00 baseline (slot = 12:00)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll1 schedule events = %+v, want baseline only", evs)
	}

	// Poll 2 at 14:31: slots 13:00 (91m) and 14:00 (31m) both age
	// past the 30m expiry → expired=2, nothing fires, slot spent.
	*now = time.Date(2026, 12, 11, 14, 31, 0, 0, time.UTC)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll2 schedule events = %+v, want none (all expired)", evs)
	}
	assertSlotD3(t, "poll2", prScheduleStateD3(t, st, backend7002, "hourly"),
		time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC), "0 * * * *", "UTC")
	if len(res.ScheduleDropped) != 1 || res.ScheduleDropped[0].Expired != 2 || res.ScheduleDropped[0].Superseded != 0 {
		t.Errorf("poll2 ScheduleDropped = %+v, want expired=2 superseded=0", res.ScheduleDropped)
	}

	// Poll 3 at 15:00: the 15:00 slot is due and fresh → fires.
	*now = time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 1 {
		t.Fatalf("poll3 schedule events = %+v, want the 15:00 fire", res.Events)
	}
	if len(res.ScheduleDropped) != 0 {
		t.Errorf("poll3 ScheduleDropped = %+v, want none", res.ScheduleDropped)
	}
	assertSlotD3(t, "poll3", prScheduleStateD3(t, st, backend7002, "hourly"), *now, "0 * * * *", "UTC")
}

func TestPollScheduleCronAndTZChangeResetsBaseline(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "chg", checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	mkTracking := func(cron, tz string) string {
		return "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
			"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
			"        schedules:\n" +
			scheduleYAML("          ", "s", cron, tz, "echo s", "")
	}
	writeTrackingD3(t, st, mkTracking("* * * * *", "UTC"))
	res := mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll1 schedule events = %+v, want baseline", evs)
	}
	t1 := *now

	// Cron change: reset to now, no fire even though minutely
	// slots were due under the old expression.
	writeTrackingD3(t, st, mkTracking("0 9 * * *", "UTC"))
	*now = now.Add(5 * time.Minute)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll2 schedule events = %+v, want none (cron-change reset)", evs)
	}
	assertSlotD3(t, "poll2", prScheduleStateD3(t, st, backend7002, "s"), *now, "0 9 * * *", "UTC")
	_ = t1

	// TZ-only change: also resets (slot = this poll's now).
	writeTrackingD3(t, st, mkTracking("0 9 * * *", "Europe/Berlin"))
	*now = now.Add(5 * time.Minute)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll3 schedule events = %+v, want none (tz-change reset)", evs)
	}
	assertSlotD3(t, "poll3", prScheduleStateD3(t, st, backend7002, "s"), *now, "0 9 * * *", "Europe/Berlin")
}

func TestPollScheduleBadCronAndTZSkipSiblingFires(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "bad", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "badcron", "not-a-cron", "UTC", "echo bad", "") +
		scheduleYAML("          ", "badtz", "0 9 * * *", "Nowhere/Nope", "echo bad", "") +
		scheduleYAML("          ", "good", "* * * * *", "UTC", "echo good", "")
	writeTrackingD3(t, st, tracking)

	for poll := 1; poll <= 2; poll++ {
		if poll == 2 {
			*now = now.Add(2 * time.Minute)
		}
		res := mustPoll(t, &poller)
		for _, item := range []string{"badcron", "badtz"} {
			n := 0
			for _, u := range res.Skipped {
				if u.Block == "schedules" && u.Item == item && u.PRURL == backend7002 && u.Feature == "Feature" {
					n++
					if !strings.Contains(u.Reason, "bad cron/timezone") {
						t.Errorf("poll%d %s reason = %q, want bad cron/timezone", poll, item, u.Reason)
					}
				}
			}
			if n != 1 {
				t.Errorf("poll%d skips for %s = %d, want exactly 1 (skips=%v)", poll, item, n, res.Skipped)
			}
			if _, ok := mustState(t, st).PRs[backend7002].Schedules[item]; ok {
				t.Errorf("poll%d bad schedule %s got stored state, want none (no baseline)", poll, item)
			}
		}
		evs := firedSchedules(res.Events)
		if poll == 1 && len(evs) != 0 {
			t.Fatalf("poll1 schedule events = %+v, want baseline only", evs)
		}
		if poll == 2 && (len(evs) != 1 || evs[0].Runs[0].Schedule != "good") {
			t.Fatalf("poll2 schedule events = %+v, want only good firing", evs)
		}
	}
}

func TestPollScheduleBadExpirySkips(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "badexp", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "badexp", "* * * * *", "UTC", "echo x", "            expiry: \"bogus!!\"\n") +
		scheduleYAML("          ", "negexp", "* * * * *", "UTC", "echo x", "            expiry: \"-1h\"\n") +
		scheduleYAML("          ", "good", "* * * * *", "UTC", "echo good", "            expiry: \"0\"\n")
	writeTrackingD3(t, st, tracking)

	res := mustPoll(t, &poller)
	for _, item := range []string{"badexp", "negexp"} {
		n := 0
		for _, u := range res.Skipped {
			if u.Block == "schedules" && u.Item == item && strings.Contains(u.Reason, "bad expiry") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("poll1 bad-expiry skips for %s = %d, want 1 (skips=%v)", item, n, res.Skipped)
		}
		if _, ok := mustState(t, st).PRs[backend7002].Schedules[item]; ok {
			t.Errorf("bad-expiry schedule %s got stored state, want none", item)
		}
	}
	// "0" expiry = no expiry (valid): good baselined on poll 1.
	assertSlotD3(t, "good poll1", prScheduleStateD3(t, st, backend7002, "good"), *now, "* * * * *", "UTC")

	*now = now.Add(time.Minute)
	res = mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 1 || evs[0].Runs[0].Schedule != "good" {
		t.Fatalf("poll2 schedule events = %+v, want only good (expiry 0) firing", evs)
	}
}

func TestPollScheduleArchivedSkipAndUnarchiveReset(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "arch", checks: pendingCI()}
	// Fetches: poll1, unarchive poll3, poll4. Archived poll2 fetches nothing.
	responses := writeScenario(t,
		chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	mkTracking := func(archived bool) string {
		arch := ""
		if archived {
			arch = "    archived: true\n"
		}
		return "tracking_version: 1\nfeatures:\n  - name: Feature\n" + arch +
			"    schedules:\n" +
			scheduleYAML("      ", "featmin", "* * * * *", "UTC", "echo feat", "") +
			"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
			"        schedules:\n" +
			scheduleYAML("          ", "prmin", "* * * * *", "UTC", "echo pr", "")
	}
	writeTrackingD3(t, st, mkTracking(false))
	t0 := *now

	res := mustPoll(t, &poller) // poll1: baselines both
	assertSlotD3(t, "poll1 feat", featureScheduleStateD3(t, st, "Feature", "featmin"), t0, "* * * * *", "UTC")
	assertSlotD3(t, "poll1 pr", prScheduleStateD3(t, st, backend7002, "prmin"), t0, "* * * * *", "UTC")

	writeTrackingD3(t, st, mkTracking(true))
	*now = now.Add(10 * time.Minute)
	res = mustPoll(t, &poller) // poll2 archived: nothing evaluates
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("archived poll schedule events = %+v, want none", evs)
	}
	assertSlotD3(t, "archived feat", featureScheduleStateD3(t, st, "Feature", "featmin"), t0, "* * * * *", "UTC")
	assertSlotD3(t, "archived pr", prScheduleStateD3(t, st, backend7002, "prmin"), t0, "* * * * *", "UTC")

	writeTrackingD3(t, st, mkTracking(false))
	*now = now.Add(10 * time.Minute)
	tUnarchive := *now
	res = mustPoll(t, &poller) // poll3 unarchive: reset both, no fire
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("unarchive poll schedule events = %+v, want none (baseline reset)", evs)
	}
	assertSlotD3(t, "unarchive feat", featureScheduleStateD3(t, st, "Feature", "featmin"), tUnarchive, "* * * * *", "UTC")
	assertSlotD3(t, "unarchive pr", prScheduleStateD3(t, st, backend7002, "prmin"), tUnarchive, "* * * * *", "UTC")

	*now = now.Add(2 * time.Minute)
	res = mustPoll(t, &poller) // poll4: both fire, feature entry first
	evs := firedSchedules(res.Events)
	if len(evs) != 2 || evs[0].Runs[0].Schedule != "featmin" || evs[1].Runs[0].Schedule != "prmin" {
		t.Fatalf("poll4 schedule events = %+v, want [featmin prmin]", evs)
	}
	if evs[0].Runs[0].Scope != engine.ScopeFeature || evs[1].Runs[0].Scope != engine.ScopePR {
		t.Errorf("poll4 scopes = %q/%q, want feature/pr", evs[0].Runs[0].Scope, evs[1].Runs[0].Scope)
	}
	if evs[0].Context.PRURL != "" || evs[0].Context.FeaturePRCount != 1 {
		t.Errorf("feature schedule context = %+v, want pure feature context with counts", evs[0].Context)
	}
	if len(res.ScheduleDropped) != 2 {
		t.Errorf("poll4 ScheduleDropped = %+v, want one summary per schedule (superseded=1 each)", res.ScheduleDropped)
	}
}

func TestPollScheduleRepoFailureSuppressionAndRecovery(t *testing.T) {
	bPend := prSpec{repo: backendRepo, number: 7002, title: "b", checks: pendingCI()}
	fPend := prSpec{repo: frontendRepo, number: 8001, title: "f", checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{bPend}), chunkPayload([]prSpec{fPend}), // poll1
		chunkPayload([]prSpec{bPend}), chunkPayload([]prSpec{fPend}), // poll2 (backend fails)
		chunkPayload([]prSpec{bPend}), chunkPayload([]prSpec{fPend}), // poll3
	)
	st, now, poller, _ := newEnv(t, responses, backend7002, frontend8001)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    schedules:\n" +
		scheduleYAML("      ", "featmin", "* * * * *", "UTC", "echo feat", "") +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "prmin", "* * * * *", "UTC", "echo pr", "") +
		"      - url: " + frontend8001 + "\n        stack: 2\n"
	writeTrackingD3(t, st, tracking)
	t0 := *now

	res := mustPoll(t, &poller) // poll1 baselines
	if !res.OK() {
		t.Fatalf("poll1 result = %+v, want success", res)
	}

	if err := os.Setenv("FAKEGH_FAIL_ON", "3"); err != nil {
		t.Fatalf("set FAKEGH_FAIL_ON: %v", err)
	}
	*now = now.Add(10 * time.Minute)
	res = mustPoll(t, &poller) // poll2: backend fails
	if err := os.Unsetenv("FAKEGH_FAIL_ON"); err != nil {
		t.Fatalf("unset FAKEGH_FAIL_ON: %v", err)
	}
	if res.OK() {
		t.Fatalf("poll2 result = %+v, want backend failure", res)
	}
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll2 schedule events = %+v, want suppressed (backend repo failed)", evs)
	}
	assertSlotD3(t, "poll2 feat", featureScheduleStateD3(t, st, "Feature", "featmin"), t0, "* * * * *", "UTC")
	assertSlotD3(t, "poll2 pr", prScheduleStateD3(t, st, backend7002, "prmin"), t0, "* * * * *", "UTC")
	if len(res.ScheduleDropped) != 0 {
		t.Errorf("poll2 ScheduleDropped = %+v, want none (suppressed polls drop nothing)", res.ScheduleDropped)
	}

	*now = now.Add(2 * time.Minute) // 12:12 recovery
	res = mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 2 {
		t.Fatalf("poll3 schedule events = %+v, want featmin+prmin firing latest due", evs)
	}
	for _, d := range res.ScheduleDropped {
		if d.Superseded != 11 || d.Expired != 0 {
			t.Errorf("poll3 dropped = %+v, want superseded=11 expired=0 (12 due slots 12:01..12:12)", d)
		}
	}
	if len(res.ScheduleDropped) != 2 {
		t.Errorf("poll3 ScheduleDropped = %+v, want 2 summaries", res.ScheduleDropped)
	}
	assertSlotD3(t, "poll3 feat", featureScheduleStateD3(t, st, "Feature", "featmin"), *now, "* * * * *", "UTC")
	assertSlotD3(t, "poll3 pr", prScheduleStateD3(t, st, backend7002, "prmin"), *now, "* * * * *", "UTC")
}

func TestPollScheduleTerminalPRNoFireSlotFrozen(t *testing.T) {
	open := prSpec{repo: backendRepo, number: 7002, title: "t", checks: pendingCI()}
	merged := prSpec{repo: backendRepo, number: 7002, title: "t", state: "MERGED", checks: []checkSpec{
		{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T15:30:00Z"}}}
	responses := writeScenario(t, chunkPayload([]prSpec{open}), chunkPayload([]prSpec{merged}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "minutely", "* * * * *", "UTC", "echo m", "")
	writeTrackingD3(t, st, tracking)
	t0 := *now

	mustPoll(t, &poller) // poll1 baseline OPEN
	*now = now.Add(5 * time.Minute)
	res := mustPoll(t, &poller) // poll2 merges: schedule skips (terminal)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("merge poll schedule events = %+v, want none (terminal skip)", evs)
	}
	assertSlotD3(t, "merged", prScheduleStateD3(t, st, backend7002, "minutely"), t0, "* * * * *", "UTC")

	*now = now.Add(5 * time.Minute)
	res = mustPoll(t, &poller) // poll3: terminal never refetched
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("post-merge schedule events = %+v, want none", evs)
	}
	assertSlotD3(t, "post-merge", prScheduleStateD3(t, st, backend7002, "minutely"), t0, "* * * * *", "UTC")
}

func TestPollScheduleRunExecutesEndToEnd(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "run", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	if err := os.WriteFile(st.ConfigPath(), []byte(pendingD3Config+"hook_defaults:\n  timeout_seconds: 12\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "quick", "* * * * *", "UTC", appendLine("quick"), "            timeout_seconds: 7\n") +
		scheduleYAML("          ", "slow", "* * * * *", "UTC", appendLine("slow"), "")
	writeTrackingD3(t, st, tracking)

	mustPoll(t, &poller) // baseline both
	*now = now.Add(time.Minute)
	res := mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 2 || len(res.Events) != 2 {
		t.Fatalf("poll2 events = %v, want quick+slow schedule_due only", pollEventNames(res.Events))
	}
	if evs[0].Runs[0].Schedule != "quick" || evs[0].Runs[0].TimeoutSeconds != 7 {
		t.Errorf("quick run = %+v, want schedule quick timeout 7", evs[0].Runs[0])
	}
	if evs[1].Runs[0].Schedule != "slow" || evs[1].Runs[0].TimeoutSeconds != 12 {
		t.Errorf("slow run = %+v, want schedule slow timeout 12 (hook_defaults)", evs[1].Runs[0])
	}

	r := &hooks.Runner{Store: st, Dir: st.Dir}
	results := r.RunSnapshot(context.Background(), res.Events)
	if len(results) != 2 {
		t.Fatalf("runner results = %+v, want 2 schedule events", results)
	}
	for _, er := range results {
		if er.Event != "schedule_due" || len(er.Commands) != 1 || er.Commands[0].ExitCode != 0 {
			t.Errorf("result = %+v, want one exited-0 schedule_due command", er)
		}
	}
	if got := readOrder(t, st); !reflect.DeepEqual(got, []string{"quick", "slow"}) {
		t.Fatalf("executed order = %v, want [quick slow] (name-sorted)", got)
	}
	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 10)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("actions.log entries = %+v, want 2 schedule runs", entries)
	}
	for i, want := range []string{"quick", "slow"} {
		e := entries[i]
		if e.Event != "schedule_due" || e.Schedule != want || e.Scope != "pr" || e.Feature != "Feature" || e.PRURL != backend7002 {
			t.Errorf("entry %d = %+v, want schedule_due/%s scope pr Feature backend7002", i, e, want)
		}
	}
}

func TestPollFeatureScheduleZeroPRsFires(t *testing.T) {
	st, now, poller, _ := newEnv(t, writeScenario(t))
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    schedules:\n" +
		scheduleYAML("      ", "digest", "* * * * *", "UTC", "echo digest", "        mode: feature\n") +
		"    prs: []\n"
	writeTrackingD3(t, st, tracking)
	t0 := *now

	res := mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll1 schedule events = %+v, want baseline", evs)
	}
	assertSlotD3(t, "poll1", featureScheduleStateD3(t, st, "Feature", "digest"), t0, "* * * * *", "UTC")

	*now = now.Add(2 * time.Minute)
	res = mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 1 {
		t.Fatalf("poll2 schedule events = %+v, want digest firing with zero PRs", res.Events)
	}
	ctx := evs[0].Runs[0].Context
	if ctx.Feature != "Feature" || ctx.Schedule != "digest" || ctx.PRURL != "" ||
		ctx.FeaturePRCount != 0 || ctx.FeatureOpenCount != 0 || ctx.FeatureMergedCount != 0 || len(ctx.Prs) != 0 {
		t.Errorf("zero-PR feature context = %+v, want Feature/digest with zero counts", ctx)
	}
	if evs[0].Runs[0].Scope != engine.ScopeFeature {
		t.Errorf("run scope = %q, want feature", evs[0].Runs[0].Scope)
	}
}

func TestPollScheduleInvalidModesSkipRecord(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "modes", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    schedules:\n" +
		scheduleYAML("      ", "fanout", "* * * * *", "UTC", "echo fan", "        mode: per_pr\n") +
		scheduleYAML("      ", "badmode", "* * * * *", "UTC", "echo bad", "        mode: weekly\n") +
		scheduleYAML("      ", "goodmin", "* * * * *", "UTC", "echo good", "        mode: feature\n") +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "prmode", "* * * * *", "UTC", "echo pr", "            mode: feature\n")
	writeTrackingD3(t, st, tracking)

	for pollN := 1; pollN <= 2; pollN++ {
		if pollN == 2 {
			*now = now.Add(time.Minute)
		}
		res := mustPoll(t, &poller)
		for _, want := range []string{
			`PR schedule with mode "feature"`,
			`invalid schedule mode "weekly"`,
		} {
			if n := countSkipsContaining(res.Skipped, want); n != 1 {
				t.Errorf("poll%d skips containing %q = %d, want 1 (skips=%v)", pollN, want, n, res.Skipped)
			}
		}
		if n := countSkipsContaining(res.Skipped, "per_pr"); n != 0 {
			t.Errorf("poll%d per_pr skips = %d, want 0 (D4 fans out; skips=%v)", pollN, n, res.Skipped)
		}
		// Poll 1 baselines; poll 2 fires fanout (one run for the
		// single universe-A PR, D4) + goodmin, name-sorted.
		evs := firedSchedules(res.Events)
		if pollN == 1 {
			if len(evs) != 0 {
				t.Fatalf("poll1 schedule events = %+v, want baselines only", evs)
			}
		} else {
			if len(evs) != 2 || evs[0].Runs[0].Schedule != "fanout" || evs[1].Runs[0].Schedule != "goodmin" {
				t.Fatalf("poll2 schedule events = %+v, want [fanout goodmin]", evs)
			}
			run := evs[0].Runs[0]
			if run.Scope != engine.ScopeFeature || run.Context.PRURL != backend7002 || run.Context.Schedule != "fanout" {
				t.Errorf("fanout run = %+v, want scope feature owner with 7002 PR context", run)
			}
		}
		if _, ok := mustState(t, st).PRs[backend7002].Schedules["prmode"]; ok {
			t.Errorf("poll%d prmode got stored state, want none", pollN)
		}
	}
	featSchedules := mustState(t, st).Features["Feature"].Schedules
	if _, ok := featSchedules["badmode"]; ok {
		t.Errorf("badmode got stored state, want none")
	}
	assertSlotD3(t, "fanout", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")
	assertSlotD3(t, "goodmin", featureScheduleStateD3(t, st, "Feature", "goodmin"), *now, "* * * * *", "UTC")
}

func TestPollScheduleSnoozeDoesNotSuppress(t *testing.T) {
	pending := prSpec{repo: backendRepo, number: 7002, title: "snooze", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{pending}), chunkPayload([]prSpec{pending}))
	st, now, poller, _ := newEnv(t, responses, backend7002)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    prs:\n      - url: " + backend7002 + "\n        stack: 1\n" +
		"        snoozed_until: 2027-01-01T00:00:00Z\n" +
		"        schedules:\n" +
		scheduleYAML("          ", "minutely", "* * * * *", "UTC", "echo m", "")
	writeTrackingD3(t, st, tracking)

	mustPoll(t, &poller)
	*now = now.Add(2 * time.Minute)
	res := mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 1 {
		t.Fatalf("snoozed PR schedule events = %+v, want fire (snooze does not suppress)", res.Events)
	}
}
