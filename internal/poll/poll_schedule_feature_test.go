package poll_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
)

// D4 poll-integration tests (SPEC-HOOKS-V2 sections 6/7): feature
// schedule mode: per_pr fans out the fired latest slot over
// universe A (one shared slot), repo failure suppresses it, and a
// zero-universe fire consumes the slot with zero runs.

const backend7005 = "https://github.com/delightiq/diq-backend/pull/7005"

func TestPollFeatureSchedulePerPRFanOut(t *testing.T) {
	open7002 := prSpec{repo: backendRepo, number: 7002, title: "one", checks: pendingCI()}
	draft7003 := prSpec{repo: backendRepo, number: 7003, title: "draft", isDraft: true, checks: pendingCI()}
	merged7004 := prSpec{repo: backendRepo, number: 7004, title: "done", state: "MERGED", checks: []checkSpec{
		{name: "ci", status: "COMPLETED", conclusion: "SUCCESS", completedAt: "2026-12-11T15:30:00Z"}}}
	open7005 := prSpec{repo: backendRepo, number: 7005, title: "two", checks: pendingCI()}
	payload := func() map[string]any {
		return chunkPayload([]prSpec{open7002, draft7003, merged7004, open7005})
	}
	responses := writeScenario(t, payload(), payload(), payload())
	st, now, poller, _ := newEnv(t, responses, backend7002, backend7003, backend7004, backend7005)
	if err := os.WriteFile(st.ConfigPath(), []byte(pendingD3Config+"vars:\n  shared: G\n  who: G\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    vars:\n      shared: F\n      who: F\n" +
		"    schedules:\n" +
		scheduleYAML("      ", "fanout", "* * * * *", "UTC", "echo {{schedule_name}}", "        mode: per_pr\n") +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n        vars:\n          who: P7002\n" +
		"      - url: " + backend7003 + "\n        stack: 2\n" +
		"      - url: " + backend7004 + "\n        stack: 3\n" +
		"      - url: " + backend7005 + "\n        stack: 4\n        vars:\n          who: P7005\n"
	writeTrackingD3(t, st, tracking)
	t0 := *now

	res := mustPoll(t, &poller) // poll1: baseline only
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll1 schedule events = %+v, want baseline only", evs)
	}
	assertSlotD3(t, "poll1", featureScheduleStateD3(t, st, "Feature", "fanout"), t0, "* * * * *", "UTC")

	// Poll 2 at +5m: 5 due slots, latest fires one fan-out run per
	// universe-A PR in tracking order (7002, 7005); draft 7003 and
	// merged 7004 excluded. Superseded counted once (shared slot).
	*now = now.Add(5 * time.Minute)
	res = mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 2 {
		t.Fatalf("poll2 schedule events = %+v, want 2 fan-out runs", evs)
	}
	wantURLs := []string{backend7002, backend7005}
	wantWho := []string{"P7002", "P7005"}
	wantTitles := []string{"one", "two"}
	for i, ev := range evs {
		if len(ev.Runs) != 1 {
			t.Fatalf("run %d events runs = %+v, want 1", i, ev.Runs)
		}
		run := ev.Runs[0]
		// Scope decision (D4): owning entry scope, not context kind.
		if run.Scope != engine.ScopeFeature || run.Schedule != "fanout" || run.Feature != "Feature" {
			t.Errorf("run %d = %+v, want scope feature schedule fanout", i, run)
		}
		ctx := run.Context
		if ctx.PRURL != wantURLs[i] || ctx.Title != wantTitles[i] || ctx.Number != 7002+i*3 ||
			ctx.Schedule != "fanout" || ctx.Event != engine.EventScheduleDue || ctx.Repo != backendRepo {
			t.Errorf("run %d context = %+v, want PR context %s", i, ctx, wantURLs[i])
		}
		if ctx.FeaturePRCount != 4 || ctx.FeatureOpenCount != 3 || ctx.FeatureMergedCount != 1 ||
			!reflect.DeepEqual(ctx.Prs, []string{backend7002, backend7005}) {
			t.Errorf("run %d context counts/prs = %+v, want 4/3/1 [7002 7005]", i, ctx)
		}
		if got := varValue(t, run, "who"); got != wantWho[i] {
			t.Errorf("run %d vars.who = %q, want %q (own PR var wins)", i, got, wantWho[i])
		}
		if got := varValue(t, run, "shared"); got != "F" {
			t.Errorf("run %d vars.shared = %q, want F (feature beats global)", i, got)
		}
	}
	if len(res.ScheduleDropped) != 1 || res.ScheduleDropped[0].Superseded != 4 || res.ScheduleDropped[0].Expired != 0 ||
		res.ScheduleDropped[0].Schedule != "fanout" || res.ScheduleDropped[0].Scope != engine.ScopeFeature ||
		res.ScheduleDropped[0].PRURL != "" {
		t.Errorf("poll2 ScheduleDropped = %+v, want one fanout summary superseded=4", res.ScheduleDropped)
	}
	assertSlotD3(t, "poll2", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")

	// Log scope pinned end-to-end: fan-out runs log scope=feature
	// (owner), schedule=fanout, per-PR pr_url in tracking order.
	r := &hooks.Runner{Store: st, Dir: st.Dir}
	results := r.RunSnapshot(context.Background(), evs)
	if len(results) != 2 {
		t.Fatalf("runner results = %+v, want 2 fan-out events", results)
	}
	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 10)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("actions.log entries = %+v, want 2 fan-out runs", entries)
	}
	for i, e := range entries {
		if e.Event != "schedule_due" || e.Schedule != "fanout" || e.Scope != "feature" ||
			e.Feature != "Feature" || e.PRURL != wantURLs[i] {
			t.Errorf("entry %d = %+v, want schedule_due/fanout scope feature %s", i, e, wantURLs[i])
		}
	}

	// Poll 3 at the same instant: shared slot spent, no refire.
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll3 schedule events = %+v, want none (slot shared/consumed)", evs)
	}
	assertSlotD3(t, "poll3", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")
}

func TestPollFeatureSchedulePerPRRepoFailureSuppressed(t *testing.T) {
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
		scheduleYAML("      ", "fanout", "* * * * *", "UTC", "echo fan", "        mode: per_pr\n") +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"      - url: " + frontend8001 + "\n        stack: 2\n"
	writeTrackingD3(t, st, tracking)
	t0 := *now

	mustPoll(t, &poller) // poll1 baselines
	if err := os.Setenv("FAKEGH_FAIL_ON", "3"); err != nil {
		t.Fatalf("set FAKEGH_FAIL_ON: %v", err)
	}
	*now = now.Add(10 * time.Minute)
	res := mustPoll(t, &poller) // poll2: backend fails → suppressed
	if err := os.Unsetenv("FAKEGH_FAIL_ON"); err != nil {
		t.Fatalf("unset FAKEGH_FAIL_ON: %v", err)
	}
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll2 schedule events = %+v, want suppressed (backend repo failed)", evs)
	}
	assertSlotD3(t, "poll2", featureScheduleStateD3(t, st, "Feature", "fanout"), t0, "* * * * *", "UTC")
	if len(res.ScheduleDropped) != 0 {
		t.Errorf("poll2 ScheduleDropped = %+v, want none (suppressed polls drop nothing)", res.ScheduleDropped)
	}

	*now = now.Add(2 * time.Minute) // 12:12 recovery: fan-out fires
	res = mustPoll(t, &poller)
	evs := firedSchedules(res.Events)
	if len(evs) != 2 || evs[0].Context.PRURL != backend7002 || evs[1].Context.PRURL != frontend8001 {
		t.Fatalf("poll3 schedule events = %+v, want fan-out [backend7002 frontend8001]", evs)
	}
	if len(res.ScheduleDropped) != 1 || res.ScheduleDropped[0].Superseded != 11 || res.ScheduleDropped[0].Expired != 0 {
		t.Errorf("poll3 ScheduleDropped = %+v, want one summary superseded=11", res.ScheduleDropped)
	}
	assertSlotD3(t, "poll3", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")
}

func TestPollFeatureSchedulePerPRZeroUniverseConsumesSlot(t *testing.T) {
	draft := prSpec{repo: backendRepo, number: 7003, title: "draft only", isDraft: true, checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{draft}), chunkPayload([]prSpec{draft}), chunkPayload([]prSpec{draft}))
	st, now, poller, _ := newEnv(t, responses, backend7003)
	tracking := "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    schedules:\n" +
		scheduleYAML("      ", "fanout", "* * * * *", "UTC", "echo fan", "        mode: per_pr\n") +
		"    prs:\n" +
		"      - url: " + backend7003 + "\n        stack: 1\n"
	writeTrackingD3(t, st, tracking)
	t0 := *now

	mustPoll(t, &poller) // poll1 baseline
	assertSlotD3(t, "poll1", featureScheduleStateD3(t, st, "Feature", "fanout"), t0, "* * * * *", "UTC")

	// Poll 2 at +3m: latest due slot fires into an empty universe
	// A — zero runs, slot consumed (12:03), superseded summary
	// still recorded from slot selection (12:01, 12:02).
	*now = now.Add(3 * time.Minute)
	res := mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll2 schedule events = %+v, want zero runs (empty universe A)", evs)
	}
	assertSlotD3(t, "poll2", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")
	if len(res.ScheduleDropped) != 1 || res.ScheduleDropped[0].Superseded != 2 || res.ScheduleDropped[0].Expired != 0 ||
		res.ScheduleDropped[0].Schedule != "fanout" || res.ScheduleDropped[0].Scope != engine.ScopeFeature {
		t.Errorf("poll2 ScheduleDropped = %+v, want fanout superseded=2", res.ScheduleDropped)
	}
	for _, u := range res.Skipped {
		if u.Block == "schedules" && u.Item == "fanout" {
			t.Errorf("poll2 schedule skip = %+v, want none (empty universe is not a skip)", u)
		}
	}

	// Poll 3 at +1m: consumed again with zero runs, no summary
	// (single due slot, nothing superseded/expired).
	*now = now.Add(time.Minute)
	res = mustPoll(t, &poller)
	if evs := firedSchedules(res.Events); len(evs) != 0 {
		t.Fatalf("poll3 schedule events = %+v, want zero runs", evs)
	}
	assertSlotD3(t, "poll3", featureScheduleStateD3(t, st, "Feature", "fanout"), *now, "* * * * *", "UTC")
	if len(res.ScheduleDropped) != 0 {
		t.Errorf("poll3 ScheduleDropped = %+v, want none", res.ScheduleDropped)
	}
}
