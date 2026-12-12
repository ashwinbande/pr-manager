package store

import (
	"strings"
	"testing"
	"time"
)

// D2: per-entry schedule state round-trips through state.yaml on
// both PR and feature entries — a fired slot (LastFiredSlot set)
// and a baselined-never-fired entry (slot nil) both survive, and
// the stored cron/timezone ride along for D3's reset compare.
func TestStateSchedulesRoundTrip(t *testing.T) {
	s := newTestStore(t)
	fired := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	kolkata := time.FixedZone("IST", 5*3600+1800)
	offsetSlot := time.Date(2026, 12, 11, 9, 0, 0, 0, kolkata)
	const prURL = "https://github.com/delightiq/diq-backend/pull/7002"
	st := &State{
		StateVersion: 1,
		PRs: map[string]StatePR{
			prURL: {
				Schedules: map[string]ScheduleState{
					"daily":  {LastFiredSlot: &fired, Cron: "0 9 * * *", Timezone: "UTC"},
					"never":  {Cron: "0 10 * * *"},
					"offset": {LastFiredSlot: &offsetSlot, Cron: "0 9 * * *", Timezone: "Asia/Kolkata"},
				},
			},
		},
		Features: map[string]StateFeature{
			"Entity resolution": {
				Schedules: map[string]ScheduleState{
					"monthly": {LastFiredSlot: &fired, Cron: "0 0 1 * *", Timezone: "Europe/Berlin"},
				},
			},
		},
	}
	if err := s.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	raw := readTestFile(t, s.StatePath())
	for _, want := range []string{"schedules:", "last_fired_slot:", "cron: 0 9 * * *", "timezone: UTC", "timezone: Europe/Berlin"} {
		if !strings.Contains(raw, want) {
			t.Errorf("saved state missing %q:\n%s", want, raw)
		}
	}

	got, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	prEntry, ok := got.PRs[prURL]
	if !ok {
		t.Fatalf("state missing PR %s (have %v)", prURL, got.PRs)
	}
	daily, ok := prEntry.GetScheduleState("daily")
	if !ok {
		t.Fatalf("PR schedules missing daily: %v", prEntry.Schedules)
	}
	if daily.LastFiredSlot == nil || !daily.LastFiredSlot.Equal(fired) {
		t.Errorf("daily last_fired_slot = %v, want %v", daily.LastFiredSlot, fired)
	}
	if daily.Cron != "0 9 * * *" || daily.Timezone != "UTC" {
		t.Errorf("daily = %+v, want cron %q tz %q", daily, "0 9 * * *", "UTC")
	}
	never, ok := prEntry.GetScheduleState("never")
	if !ok {
		t.Fatalf("PR schedules missing never: %v", prEntry.Schedules)
	}
	if never.LastFiredSlot != nil {
		t.Errorf("never last_fired_slot = %v, want nil (baselined, never fired)", *never.LastFiredSlot)
	}
	if _, ok := prEntry.GetScheduleState("absent"); ok {
		t.Error("absent schedule reported present")
	}
	offset, ok := prEntry.GetScheduleState("offset")
	if !ok {
		t.Fatalf("PR schedules missing offset: %v", prEntry.Schedules)
	}
	if offset.LastFiredSlot == nil || !offset.LastFiredSlot.Equal(offsetSlot) {
		t.Errorf("offset last_fired_slot = %v, want %v", offset.LastFiredSlot, offsetSlot)
	} else if _, off := offset.LastFiredSlot.Zone(); off != 5*3600+1800 {
		t.Errorf("offset zone = %d, want +05:30 preserved (%d)", off, 5*3600+1800)
	}

	feat, ok := got.Features["Entity resolution"]
	if !ok {
		t.Fatalf("state missing feature entry: %v", got.Features)
	}
	monthly, ok := feat.GetScheduleState("monthly")
	if !ok {
		t.Fatalf("feature schedules missing monthly: %v", feat.Schedules)
	}
	if monthly.LastFiredSlot == nil || !monthly.LastFiredSlot.Equal(fired) {
		t.Errorf("monthly last_fired_slot = %v, want %v", monthly.LastFiredSlot, fired)
	}
	if monthly.Cron != "0 0 1 * *" || monthly.Timezone != "Europe/Berlin" {
		t.Errorf("monthly = %+v, want cron %q tz %q", monthly, "0 0 1 * *", "Europe/Berlin")
	}
	// Getters are nil-safe (legacy entries).
	var nilPR *StatePR
	if _, ok := nilPR.GetScheduleState("daily"); ok {
		t.Error("nil StatePR GetScheduleState present, want absent")
	}
	var nilFeature *StateFeature
	if _, ok := nilFeature.GetScheduleState("monthly"); ok {
		t.Error("nil StateFeature GetScheduleState present, want absent")
	}
}

// D2 upgrade: a legacy state.yaml with no schedules keys decodes
// with nil Schedules maps on both PR and feature entries.
func TestLegacyStateWithoutSchedulesDecodesNil(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.StatePath(), `state_version: 1
generated_at: 2026-12-11T12:00:00Z
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      state: OPEN
    unresolved_epoch: 1
features:
  Entity resolution:
    aggregates:
      all_ci_passed: true
`)
	st, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState(legacy): %v", err)
	}
	pr, ok := st.PRs["https://github.com/delightiq/diq-backend/pull/7002"]
	if !ok {
		t.Fatalf("legacy PR entry missing: %v", st.PRs)
	}
	if pr.Schedules != nil {
		t.Errorf("legacy PR Schedules = %v, want nil (no schedules key in file)", pr.Schedules)
	}
	feat, ok := st.Features["Entity resolution"]
	if !ok {
		t.Fatalf("legacy feature entry missing: %v", st.Features)
	}
	if feat.Schedules != nil {
		t.Errorf("legacy feature Schedules = %v, want nil (no schedules key in file)", feat.Schedules)
	}
}

// D3 helper contract (D2): cron/tz change (trimmed compare) needs
// a reset; identical or action/expiry-only changes do not.
func TestScheduleStateNeedsReset(t *testing.T) {
	stored := ScheduleState{Cron: "0 9 * * *", Timezone: "UTC"}
	cases := []struct {
		name string
		cfg  ScheduleConfig
		want bool
	}{
		{"same", ScheduleConfig{Cron: "0 9 * * *", Timezone: "UTC", Actions: []HookConfig{{Command: "echo a"}}}, false},
		{"action only", ScheduleConfig{Cron: "0 9 * * *", Timezone: "UTC", Actions: []HookConfig{{Command: "echo b"}}}, false},
		{"expiry only", ScheduleConfig{Cron: "0 9 * * *", Timezone: "UTC", Actions: []HookConfig{{Command: "echo a"}}, Expiry: "1h"}, false},
		{"cron changed", ScheduleConfig{Cron: "0 10 * * *", Timezone: "UTC", Actions: []HookConfig{{Command: "echo a"}}}, true},
		{"tz changed", ScheduleConfig{Cron: "0 9 * * *", Timezone: "Europe/Berlin", Actions: []HookConfig{{Command: "echo a"}}}, true},
		{"tz cleared", ScheduleConfig{Cron: "0 9 * * *", Actions: []HookConfig{{Command: "echo a"}}}, true},
		{"surrounding space", ScheduleConfig{Cron: " 0 9 * * * ", Timezone: " UTC ", Actions: []HookConfig{{Command: "echo a"}}}, false},
	}
	for _, tc := range cases {
		if got := stored.NeedsReset(tc.cfg); got != tc.want {
			t.Errorf("%s: NeedsReset = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// D2 schema: schedules keys dynamic (schedule names) in both PR
// and feature entries, sub-keys last_fired_slot/cron/timezone
// known, anything else unknown.
func TestStateSchemaSchedules(t *testing.T) {
	clean := parseDoc(t, `state_version: 1
prs:
  "https://github.com/a/b/pull/1":
    schedules:
      daily:
        last_fired_slot: 2026-12-11T09:00:00Z
        cron: "0 9 * * *"
        timezone: UTC
      never:
        cron: "0 10 * * *"
features:
  Entity resolution:
    schedules:
      monthly:
        last_fired_slot: 2026-12-01T00:00:00Z
        cron: "0 0 1 * *"
        timezone: Europe/Berlin
`)
	if got := FindUnknownKeys(clean, StateSchema); len(got) != 0 {
		t.Errorf("clean schedules state reported unknown keys: %v", got)
	}

	dirty := parseDoc(t, `state_version: 1
prs:
  "https://github.com/a/b/pull/1":
    schedules:
      daily:
        crn: "0 9 * * *"
        evaluated_at: 2026-12-11T09:00:00Z
features:
  Entity resolution:
    schedules:
      monthly:
        time_zone: UTC
`)
	got := unknownPaths(FindUnknownKeys(dirty, StateSchema))
	for _, want := range []string{
		"prs.https://github.com/a/b/pull/1.schedules.daily.crn",
		"prs.https://github.com/a/b/pull/1.schedules.daily.evaluated_at",
		"features.Entity resolution.schedules.monthly.time_zone",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("unknown keys %v missing %q", got, want)
		}
	}
	for _, unwanted := range []string{
		"prs.https://github.com/a/b/pull/1.schedules",
		"prs.https://github.com/a/b/pull/1.schedules.daily",
		"features.Entity resolution.schedules",
		"features.Entity resolution.schedules.monthly",
	} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("known key %q wrongly reported unknown (%v)", unwanted, got)
		}
	}
}
