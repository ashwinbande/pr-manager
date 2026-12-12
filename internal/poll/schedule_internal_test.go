package poll

import (
	"strings"
	"testing"
	"time"

	"pr-manager/internal/cronparse"
	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// White-box unit tests for the pure scheduler (D3, SPEC-HOOKS-V2
// section 6): baseline/reset rules, due-slot selection with
// expiry/superseded accounting, enumeration termination, and the
// DST fall-back double slot. Poll-level behaviour (suppression,
// state writes, event order) is covered in poll_schedule_test.go.

func mustCronD3(t *testing.T, expr, tz string) interface{ Next(time.Time) time.Time } {
	t.Helper()
	sched, err := cronparse.Parse(expr, tz)
	if err != nil {
		t.Fatalf("cronparse.Parse(%q, %q): %v", expr, tz, err)
	}
	return sched
}

func storedSlotD3(at time.Time, cron, tz string) store.ScheduleState {
	slot := at
	return store.ScheduleState{LastFiredSlot: &slot, Cron: cron, Timezone: tz}
}

func TestEvaluateScheduleBaselines(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	sched := mustCronD3(t, "* * * * *", "UTC")
	cfg := store.ScheduleConfig{Cron: "* * * * *", Timezone: "UTC"}

	cases := []struct {
		name    string
		stored  store.ScheduleState
		present bool
		reset   bool
	}{
		{"absent", store.ScheduleState{}, false, false},
		{"present nil slot", store.ScheduleState{Cron: "* * * * *", Timezone: "UTC"}, true, false},
		{"reset flag (unarchive)", storedSlotD3(now.Add(-time.Hour), "* * * * *", "UTC"), true, true},
		{"cron changed", storedSlotD3(now.Add(-time.Hour), "0 9 * * *", "UTC"), true, false},
		{"tz changed", storedSlotD3(now.Add(-time.Hour), "* * * * *", "Europe/Berlin"), true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := evaluateSchedule(cfg, tc.stored, tc.present, now, tc.reset, sched, 0)
			if !got.Baselined {
				t.Fatalf("outcome = %+v, want baseline", got)
			}
			if got.Fire {
				t.Fatalf("baseline fired (%+v), want no fire", got)
			}
			if got.State.LastFiredSlot == nil || !got.State.LastFiredSlot.Equal(now) {
				t.Errorf("baseline slot = %v, want now %v", got.State.LastFiredSlot, now)
			}
			if got.State.Cron != "* * * * *" || got.State.Timezone != "UTC" {
				t.Errorf("baseline cron/tz = %q/%q, want current cfg", got.State.Cron, got.State.Timezone)
			}
		})
	}

	// Baseline stores the trimmed compare form.
	padded := store.ScheduleConfig{Cron: "  * * * * *  ", Timezone: " UTC "}
	got := evaluateSchedule(padded, store.ScheduleState{}, false, now, false, sched, 0)
	if got.State.Cron != "* * * * *" || got.State.Timezone != "UTC" {
		t.Errorf("padded baseline cron/tz = %q/%q, want trimmed", got.State.Cron, got.State.Timezone)
	}
	// The baseline slot pointer is a fresh copy, not now aliased
	// through the caller's variable.
	*got.State.LastFiredSlot = now.Add(time.Hour)
	if !now.Equal(time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("mutating baseline slot changed caller now to %v", now)
	}
}

func TestEvaluateScheduleDueSelectionAndExpiry(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	sched := mustCronD3(t, "* * * * *", "UTC")
	cfg := store.ScheduleConfig{Cron: "* * * * *", Timezone: "UTC"}
	stored := storedSlotD3(base, "* * * * *", "UTC")

	cases := []struct {
		name        string
		now         time.Time
		expiry      time.Duration
		wantFire    bool
		wantSlot    time.Time
		wantExpired int
		wantSuper   int
	}{
		{"no due at watermark", base, 0, false, base, 0, 0},
		{"one due fires", base.Add(time.Minute), 0, true, base.Add(time.Minute), 0, 0},
		{"five due latest fires", base.Add(5 * time.Minute), 0, true, base.Add(5 * time.Minute), 0, 4},
		// expiry 2m at +5m: 12:01/12:02 expired (age 4m/3m),
		// 12:03 age == 2m is NOT > expiry → remaining, latest fires,
		// 12:03+12:04 superseded.
		{"expiry boundary keeps age==expiry", base.Add(5 * time.Minute), 2 * time.Minute, true, base.Add(5 * time.Minute), 2, 2},
		{"expiry 1m", base.Add(5 * time.Minute), time.Minute, true, base.Add(5 * time.Minute), 3, 1},
		// now 31s past the 12:05 slot with 30s expiry: every due
		// slot (12:01..12:05) is older than expiry → all expired.
		{"all expired no fire slot advances", base.Add(5*time.Minute + 31*time.Second), 30 * time.Second, false, base.Add(5 * time.Minute), 5, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := evaluateSchedule(cfg, stored, true, tc.now, false, sched, tc.expiry)
			if got.Baselined {
				t.Fatalf("outcome = %+v, want non-baseline evaluation", got)
			}
			if got.Fire != tc.wantFire {
				t.Fatalf("fire = %v (%+v), want %v", got.Fire, got, tc.wantFire)
			}
			if got.Fire && !got.FiredSlot.Equal(tc.wantSlot) {
				t.Errorf("fired slot = %v, want %v", got.FiredSlot, tc.wantSlot)
			}
			if got.Expired != tc.wantExpired || got.Superseded != tc.wantSuper {
				t.Errorf("expired/superseded = %d/%d, want %d/%d", got.Expired, got.Superseded, tc.wantExpired, tc.wantSuper)
			}
			if got.State.LastFiredSlot == nil || !got.State.LastFiredSlot.Equal(tc.wantSlot) {
				t.Errorf("stored slot after = %v, want %v", got.State.LastFiredSlot, tc.wantSlot)
			}
			if got.State.Cron != "* * * * *" || got.State.Timezone != "UTC" {
				t.Errorf("stored cron/tz = %q/%q, want unchanged", got.State.Cron, got.State.Timezone)
			}
		})
	}
	// The stored watermark's pointed time is never mutated.
	if !stored.LastFiredSlot.Equal(base) {
		t.Errorf("stored watermark mutated to %v, want %v", stored.LastFiredSlot, base)
	}
}

type fixedStepper struct{ next func(time.Time) time.Time }

func (s fixedStepper) Next(t time.Time) time.Time { return s.next(t) }

func TestEvaluateScheduleEnumerationTerminates(t *testing.T) {
	cfg := store.ScheduleConfig{Cron: "* * * * *", Timezone: "UTC"}
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	stored := storedSlotD3(base, "* * * * *", "UTC")
	now := base.Add(5 * time.Minute)

	// Zero Next (robfig gives up years out): no due, terminates.
	got := evaluateSchedule(cfg, stored, true, now, false,
		fixedStepper{next: func(time.Time) time.Time { return time.Time{} }}, 0)
	if got.Fire || got.Expired != 0 || got.Superseded != 0 {
		t.Errorf("zero-next outcome = %+v, want quiet no-fire", got)
	}
	// Non-advancing Next: defensive break, no due counted twice.
	got = evaluateSchedule(cfg, stored, true, now, false,
		fixedStepper{next: func(t time.Time) time.Time { return t }}, 0)
	if got.Fire {
		t.Errorf("stuck-next outcome = %+v, want no fire", got)
	}
}

func TestEvaluateScheduleLongGapTerminates(t *testing.T) {
	// A year of every-minute slots: ~525k Next calls, counted not
	// stored. Spec section 6 accepts this enumeration cost.
	sched := mustCronD3(t, "* * * * *", "UTC")
	cfg := store.ScheduleConfig{Cron: "* * * * *", Timezone: "UTC"}
	start := time.Date(2025, 12, 11, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) // 365 days = 525600 minutes
	got := evaluateSchedule(cfg, storedSlotD3(start, "* * * * *", "UTC"), true, now, false, sched, 0)
	if !got.Fire || !got.FiredSlot.Equal(now) {
		t.Fatalf("long-gap outcome fire=%v slot=%v, want fire at now", got.Fire, got.FiredSlot)
	}
	if got.Expired != 0 || got.Superseded != 525599 {
		t.Errorf("long-gap expired/superseded = %d/%d, want 0/525599", got.Expired, got.Superseded)
	}
}

func TestEvaluateScheduleDSTFallBothSlotsFire(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	sched := mustCronD3(t, "30 1 * * *", "America/New_York")
	cfg := store.ScheduleConfig{Cron: "30 1 * * *", Timezone: "America/New_York"}
	// Watermark 01:00 EDT on fall-back day (2026-11-01T05:00Z);
	// 01:30 occurs twice: 05:30Z (EDT, -0400) and 06:30Z (EST, -0500).
	stored := storedSlotD3(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC), "30 1 * * *", "America/New_York")

	// Poll in the first 01:30 hour: fires the EDT instant.
	now1 := time.Date(2026, 11, 1, 5, 35, 0, 0, time.UTC)
	got1 := evaluateSchedule(cfg, stored, true, now1, false, sched, 0)
	if !got1.Fire || !got1.FiredSlot.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Fatalf("first fall slot outcome = %+v, want fire 2026-11-01T05:30Z", got1)
	}
	if off := got1.FiredSlot.In(ny).Format("-0700"); off != "-0400" {
		t.Errorf("first slot offset = %s, want -0400 (EDT)", off)
	}

	// Next poll in the repeated hour: fires the EST instant — a
	// distinct slot identity, not the same fire twice.
	now2 := time.Date(2026, 11, 1, 6, 35, 0, 0, time.UTC)
	got2 := evaluateSchedule(cfg, got1.State, true, now2, false, sched, 0)
	if !got2.Fire || !got2.FiredSlot.Equal(time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)) {
		t.Fatalf("second fall slot outcome = %+v, want fire 2026-11-01T06:30Z", got2)
	}
	if off := got2.FiredSlot.In(ny).Format("-0700"); off != "-0500" {
		t.Errorf("second slot offset = %s, want -0500 (EST)", off)
	}
	if got1.FiredSlot.Equal(got2.FiredSlot) {
		t.Fatal("fall-back slots are the same instant; want distinct EDT/EST slots")
	}
	if got1.Superseded != 0 || got2.Superseded != 0 {
		t.Errorf("superseded = %d/%d, want 0/0 (one slot per poll)", got1.Superseded, got2.Superseded)
	}
}

// TestScheduleDegradedGuardsMultiAction pins the SPEC-ACTIONS
// section 4 degraded never-polled cases (a fetched PR with no
// derived result this poll) with multi-action schedules, driving
// the scheduler inputs directly (PollOnce always derives fetched
// PRs, so the guard is only reachable white-box):
//   - PR schedule: guard before evaluation — slot NOT spent,
//     reconsidered (and fired) on the next poll;
//   - feature mode:feature: no PR-derived guard — fires normally;
//   - feature mode:per_pr: shared slot already advanced — only
//     the degraded PR's actions are skipped, others run.
func TestScheduleDegradedGuardsMultiAction(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	url1 := "https://github.com/o/r/pull/1"
	url2 := "https://github.com/o/r/pull/2"
	multi := store.ScheduleConfig{Cron: "* * * * *", Timezone: "UTC", Actions: []store.HookConfig{
		{Command: "echo cmd"},
		{Notify: &store.NotifyConfig{Body: "hi"}},
	}}

	newInputs := func(tracking store.Tracking, next, prior *store.State, now time.Time, derived map[string]engine.Derived, fetched map[string]github.PR) (schedulePollInputs, *[]engine.Event, *snapshotBuilder) {
		t.Helper()
		events := []engine.Event{}
		dropped := []ScheduleDropped{}
		b := newSnapshotBuilder(store.Config{}, nil)
		return schedulePollInputs{
			tracking: tracking, next: next, prior: prior, now: now,
			fetchedPRs:          fetched,
			derivedByURL:        derived,
			unarchivingPRs:      map[string]bool{},
			unarchivingFeatures: map[string]bool{},
			snapshot:            b,
			events:              &events,
			dropped:             &dropped,
		}, &events, b
	}
	open := github.PR{State: "OPEN"}
	stored := func() store.ScheduleState { return storedSlotD3(base, "* * * * *", "UTC") }
	wantKinds := func(t *testing.T, ev engine.Event) {
		t.Helper()
		if len(ev.Runs) != 2 || ev.Runs[0].Kind != "command" || ev.Runs[1].Kind != "notify" {
			t.Fatalf("runs = %+v, want command+notify in list order", ev.Runs)
		}
	}
	countDegraded := func(b *snapshotBuilder, prURL string) int {
		n := 0
		for _, s := range b.skipped {
			if s.PRURL == prURL && s.Block == "schedules" && strings.Contains(s.Reason, "degraded never-polled") {
				n++
			}
		}
		return n
	}

	t.Run("PR schedule guard before evaluation slot unspent", func(t *testing.T) {
		cfg := multi
		tracked := store.TrackedPR{URL: url1, Schedules: map[string]store.ScheduleConfig{"multi": cfg}}
		feature := store.TrackingFeature{Name: "Feature", PRs: []store.TrackedPR{tracked}}
		tracking := store.Tracking{Features: []store.TrackingFeature{feature}}
		next := &store.State{PRs: map[string]store.StatePR{url1: {Schedules: map[string]store.ScheduleState{"multi": stored()}}}, Features: map[string]store.StateFeature{}}
		prior := &store.State{PRs: map[string]store.StatePR{url1: {}}, Features: map[string]store.StateFeature{}}

		in, events, b := newInputs(tracking, next, prior, base.Add(5*time.Minute), map[string]engine.Derived{}, map[string]github.PR{url1: open})
		in.evaluatePRSchedules(feature, tracked)
		if len(*events) != 0 {
			t.Fatalf("degraded PR schedule events = %+v, want none", *events)
		}
		if got := next.PRs[url1].Schedules["multi"]; got.LastFiredSlot == nil || !got.LastFiredSlot.Equal(base) {
			t.Fatalf("slot after degraded poll = %v, want unspent %v", got.LastFiredSlot, base)
		}
		if n := countDegraded(b, url1); n != 1 {
			t.Fatalf("degraded skips = %d, want 1 (%v)", n, b.skipped)
		}

		// Reconsidered next poll: with a derived result the same
		// due slot fires all actions.
		in2, events2, _ := newInputs(tracking, next, prior, base.Add(6*time.Minute), map[string]engine.Derived{url1: {}}, map[string]github.PR{url1: open})
		in2.evaluatePRSchedules(feature, tracked)
		if len(*events2) != 1 {
			t.Fatalf("reconsidered events = %+v, want 1 fire", *events2)
		}
		wantKinds(t, (*events2)[0])
		if got := next.PRs[url1].Schedules["multi"]; got.LastFiredSlot == nil || !got.LastFiredSlot.Equal(base.Add(6*time.Minute)) {
			t.Fatalf("slot after reconsidered poll = %v, want %v", got.LastFiredSlot, base.Add(6*time.Minute))
		}
	})

	t.Run("feature mode fire unaffected by degraded PR", func(t *testing.T) {
		cfg := multi // mode "" = feature
		tracked := store.TrackedPR{URL: url1}
		feature := store.TrackingFeature{Name: "Feature", Schedules: map[string]store.ScheduleConfig{"multi": cfg}, PRs: []store.TrackedPR{tracked}}
		tracking := store.Tracking{Features: []store.TrackingFeature{feature}}
		st := stored()
		next := &store.State{PRs: map[string]store.StatePR{url1: {}}, Features: map[string]store.StateFeature{"Feature": {Schedules: map[string]store.ScheduleState{"multi": st}}}}
		prior := &store.State{PRs: map[string]store.StatePR{}, Features: map[string]store.StateFeature{}}

		in, events, b := newInputs(tracking, next, prior, base.Add(5*time.Minute), map[string]engine.Derived{}, map[string]github.PR{url1: open})
		in.evaluateFeatureSchedules(feature)
		if len(*events) != 1 {
			t.Fatalf("feature-mode events = %+v, want 1 (degraded PR must not guard)", *events)
		}
		wantKinds(t, (*events)[0])
		if (*events)[0].Context.PRURL != "" {
			t.Errorf("feature context PRURL = %q, want pure feature context", (*events)[0].Context.PRURL)
		}
		if got := next.Features["Feature"].Schedules["multi"]; got.LastFiredSlot == nil || !got.LastFiredSlot.Equal(base.Add(5*time.Minute)) {
			t.Fatalf("slot = %v, want spent at %v", got.LastFiredSlot, base.Add(5*time.Minute))
		}
		if n := countDegraded(b, url1); n != 0 {
			t.Errorf("degraded skips = %d, want 0 (%v)", n, b.skipped)
		}
	})

	t.Run("per_pr slot spent only degraded PR skipped", func(t *testing.T) {
		cfg := multi
		cfg.Mode = "per_pr"
		tracked1 := store.TrackedPR{URL: url1}
		tracked2 := store.TrackedPR{URL: url2}
		feature := store.TrackingFeature{Name: "Feature", Schedules: map[string]store.ScheduleConfig{"multi": cfg}, PRs: []store.TrackedPR{tracked1, tracked2}}
		tracking := store.Tracking{Features: []store.TrackingFeature{feature}}
		st := stored()
		next := &store.State{
			PRs:      map[string]store.StatePR{url1: {}, url2: {}},
			Features: map[string]store.StateFeature{"Feature": {Schedules: map[string]store.ScheduleState{"multi": st}}},
		}
		prior := &store.State{PRs: map[string]store.StatePR{}, Features: map[string]store.StateFeature{}}

		in, events, b := newInputs(tracking, next, prior, base.Add(5*time.Minute),
			map[string]engine.Derived{url2: {}}, // url1 degraded
			map[string]github.PR{url1: open, url2: open})
		in.evaluateFeatureSchedules(feature)
		if len(*events) != 1 {
			t.Fatalf("per_pr events = %+v, want only the derived PR", *events)
		}
		if (*events)[0].Context.PRURL != url2 {
			t.Errorf("event PRURL = %q, want %s (degraded PR skipped)", (*events)[0].Context.PRURL, url2)
		}
		wantKinds(t, (*events)[0])
		if got := next.Features["Feature"].Schedules["multi"]; got.LastFiredSlot == nil || !got.LastFiredSlot.Equal(base.Add(5*time.Minute)) {
			t.Fatalf("shared slot = %v, want spent at %v despite degraded PR", got.LastFiredSlot, base.Add(5*time.Minute))
		}
		if n := countDegraded(b, url1); n != 1 {
			t.Errorf("degraded skips for url1 = %d, want 1 (%v)", n, b.skipped)
		}
		if n := countDegraded(b, url2); n != 0 {
			t.Errorf("degraded skips for url2 = %d, want 0", n)
		}
	})
}

func TestParseScheduleExpiry(t *testing.T) {
	cases := []struct {
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{"", 0, false},
		{"0", 0, false},
		{"  ", 0, false},
		{"1h", time.Hour, false},
		{"30m", 30 * time.Minute, false},
		{"bogus!!", 0, true},
		{"-1h", 0, true},
		{" 90s ", 90 * time.Second, false},
	}
	for _, tc := range cases {
		got, err := parseScheduleExpiry(tc.raw)
		if tc.wantErr && err == nil {
			t.Errorf("parseScheduleExpiry(%q) = %v nil, want error", tc.raw, got)
		}
		if !tc.wantErr && (err != nil || got != tc.want) {
			t.Errorf("parseScheduleExpiry(%q) = %v, %v, want %v", tc.raw, got, err, tc.want)
		}
	}
}
