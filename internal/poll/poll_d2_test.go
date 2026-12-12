package poll_test

import (
	"os"
	"testing"
	"time"

	"pr-manager/internal/store"
)

func ptrTo(t time.Time) *time.Time { return &t }

// D2: per-entry schedule state is garbage-collected each poll to
// the schedule names in current tracking. A still-tracked schedule
// carries over untouched; a removed schedule drops; a renamed
// schedule's old name drops and D3 baselines the new name on the
// same poll (slot = poll now); untracking a PR drops its
// whole entry (existing PR GC), and deleting a feature drops its
// whole entry incl. schedule state (C1 feature GC).
func TestPollOnceScheduleStateGC(t *testing.T) {
	slot := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	daily := store.ScheduleState{LastFiredSlot: &slot, Cron: "0 9 * * *", Timezone: "UTC"}
	weekly := store.ScheduleState{LastFiredSlot: &slot, Cron: "0 9 * * 1", Timezone: "UTC"}
	monthly := store.ScheduleState{LastFiredSlot: &slot, Cron: "0 0 1 * *", Timezone: "Europe/Berlin"}

	writeTrackingRaw := func(t *testing.T, st *store.Store, content string) {
		t.Helper()
		if err := os.WriteFile(st.TrackingPath(), []byte(content), 0o644); err != nil {
			t.Fatalf("write tracking.yaml: %v", err)
		}
	}
	openResponses := func(t *testing.T) string {
		t.Helper()
		return writeScenario(t,
			chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		)
	}
	seedPR := func(t *testing.T, st *store.Store, schedules map[string]store.ScheduleState) {
		t.Helper()
		state := mustState(t, st)
		if state.PRs == nil {
			state.PRs = map[string]store.StatePR{}
		}
		state.PRs[backend7002] = store.StatePR{Schedules: schedules}
		if err := st.SaveState(state); err != nil {
			t.Fatalf("seed PR schedule state: %v", err)
		}
	}
	seedFeatures := func(t *testing.T, st *store.Store, features map[string]store.StateFeature) {
		t.Helper()
		state := mustState(t, st)
		state.Features = features
		if err := st.SaveState(state); err != nil {
			t.Fatalf("seed feature schedule state: %v", err)
		}
	}
	assertSchedule := func(t *testing.T, got map[string]store.ScheduleState, name string, want store.ScheduleState) {
		t.Helper()
		entry, ok := got[name]
		if !ok {
			t.Fatalf("schedules missing %q (have %v)", name, got)
		}
		if entry.Cron != want.Cron || entry.Timezone != want.Timezone {
			t.Errorf("schedule %q = %+v, want cron %q tz %q", name, entry, want.Cron, want.Timezone)
		}
		if (entry.LastFiredSlot == nil) != (want.LastFiredSlot == nil) {
			t.Errorf("schedule %q last_fired_slot = %v, want %v", name, entry.LastFiredSlot, want.LastFiredSlot)
		} else if entry.LastFiredSlot != nil && !entry.LastFiredSlot.Equal(*want.LastFiredSlot) {
			t.Errorf("schedule %q last_fired_slot = %v, want %v", name, entry.LastFiredSlot, want.LastFiredSlot)
		}
	}

	t.Run("removed PR schedule pruned, kept schedule untouched", func(t *testing.T) {
		st, _, poller, _ := newEnv(t, openResponses(t), backend7002)
		seedPR(t, st, map[string]store.ScheduleState{"daily": daily, "weekly": weekly})
		writeTrackingRaw(t, st, "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n      - url: "+backend7002+"\n        stack: 1\n        schedules:\n          daily:\n            cron: \"0 9 * * *\"\n            timezone: UTC\n            actions:\n            - command: \"echo daily\"\n")

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 1 {
			t.Fatalf("poll result = %+v, want Fetched=1 success", res)
		}
		got := mustState(t, st).PRs[backend7002].Schedules
		if _, ok := got["weekly"]; ok {
			t.Errorf("removed schedule state kept: %v", got)
		}
		assertSchedule(t, got, "daily", daily)
	})

	t.Run("renamed PR schedule: old pruned, new baselined by D3", func(t *testing.T) {
		st, _, poller, _ := newEnv(t, openResponses(t), backend7002)
		seedPR(t, st, map[string]store.ScheduleState{"daily": daily})
		writeTrackingRaw(t, st, "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n      - url: "+backend7002+"\n        stack: 1\n        schedules:\n          daytime:\n            cron: \"0 9 * * *\"\n            timezone: UTC\n            actions:\n            - command: \"echo daily\"\n")

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 1 {
			t.Fatalf("poll result = %+v, want Fetched=1 success", res)
		}
		got := mustState(t, st).PRs[backend7002].Schedules
		// D3 baselines the renamed schedule on this same poll:
		// slot = poll now (2026-12-11 12:00 UTC, the harness
		// clock), cron/tz from current tracking, no fire.
		if len(got) != 1 {
			t.Fatalf("schedules after rename poll = %v, want only baselined daytime", got)
		}
		assertSchedule(t, got, "daytime", store.ScheduleState{
			LastFiredSlot: ptrTo(time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)),
			Cron:          "0 9 * * *",
			Timezone:      "UTC",
		})
	})

	t.Run("removed feature schedule pruned, kept schedule untouched", func(t *testing.T) {
		responses := writeScenario(t)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedFeatures(t, st, map[string]store.StateFeature{
			"Feature": {Schedules: map[string]store.ScheduleState{"monthly": monthly, "yearly": weekly}},
		})
		writeTrackingRaw(t, st, "tracking_version: 1\nfeatures:\n  - name: Feature\n    schedules:\n      monthly:\n        cron: \"0 0 1 * *\"\n        timezone: Europe/Berlin\n        actions:\n        - command: \"echo monthly\"\n    prs: []\n")

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 0 {
			t.Fatalf("poll result = %+v, want Fetched=0 success", res)
		}
		feat, ok := mustState(t, st).Features["Feature"]
		if !ok {
			t.Fatalf("state missing feature: %v", mustState(t, st).Features)
		}
		if _, ok := feat.Schedules["yearly"]; ok {
			t.Errorf("removed feature schedule state kept: %v", feat.Schedules)
		}
		assertSchedule(t, feat.Schedules, "monthly", monthly)
	})

	t.Run("untracked PR drops whole state entry incl schedules", func(t *testing.T) {
		responses := writeScenario(t)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedPR(t, st, map[string]store.ScheduleState{"daily": daily})
		writeTracking(t, st) // only "Feature", no PRs: no fetch this poll

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 0 {
			t.Fatalf("poll result = %+v, want Fetched=0 success", res)
		}
		if _, ok := mustState(t, st).PRs[backend7002]; ok {
			t.Errorf("untracked PR state kept: %v", mustState(t, st).PRs)
		}
	})

	t.Run("deleted feature drops schedule state with whole entry (C1 GC)", func(t *testing.T) {
		responses := writeScenario(t)
		st, _, poller, _ := newEnv(t, responses, backend7002)
		seedFeatures(t, st, map[string]store.StateFeature{
			"Feature": {Schedules: map[string]store.ScheduleState{"monthly": monthly}},
			"Gone":    {Schedules: map[string]store.ScheduleState{"monthly": monthly}},
		})
		writeTrackingRaw(t, st, "tracking_version: 1\nfeatures:\n  - name: Feature\n    schedules:\n      monthly:\n        cron: \"0 0 1 * *\"\n        timezone: Europe/Berlin\n        actions:\n        - command: \"echo monthly\"\n    prs: []\n")

		res := mustPoll(t, &poller)
		if !res.OK() || res.Fetched != 0 {
			t.Fatalf("poll result = %+v, want Fetched=0 success", res)
		}
		got := mustState(t, st).Features
		if _, ok := got["Gone"]; ok {
			t.Errorf("deleted feature state kept: %v", got)
		}
		assertSchedule(t, got["Feature"].Schedules, "monthly", monthly)
	})
}
