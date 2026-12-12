package store

import (
	"strings"
	"testing"
	"time"
)

// B1: EventValues round-trip — multiple events, and present-with-
// empty-values distinct from absent.
func TestEventValuesRoundTrip(t *testing.T) {
	s := newTestStore(t)
	lastPoll := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	entry := StatePR{
		Snapshot: map[string]any{"number": 7002, "state": "OPEN"},
		// Legacy kept alongside (B1: engine still writes it).
		Fired: map[string]string{"review_approved": "legacy:bob"},
		EventValues: map[string]EventValue{
			"ci_failed":            {Observed: "failed", Fired: "passed"},
			"became_stack_blocked": {Observed: "", Fired: ""},
			"review_approved":      {Observed: "bob:2026-12-11T10:22:00Z", Fired: "bob:2026-12-11T10:22:00Z"},
		},
		LastPollAt: &lastPoll,
	}
	st := &State{StateVersion: 1, PRs: map[string]StatePR{pr7002URL: entry}}
	if err := s.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	raw := readTestFile(t, s.StatePath())
	for _, want := range []string{"event_values:", "last_poll_at:"} {
		if !strings.Contains(raw, want) {
			t.Errorf("saved state missing %q:\n%s", want, raw)
		}
	}
	// Empty values must serialize explicitly, not vanish.
	if !strings.Contains(raw, `observed: ""`) || !strings.Contains(raw, `fired: ""`) {
		t.Errorf("empty event values not emitted explicitly:\n%s", raw)
	}

	got, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	ge := got.PRs[pr7002URL]
	if ge.Fired["review_approved"] != "legacy:bob" {
		t.Errorf("legacy fired = %v, want preserved alongside", ge.Fired)
	}
	if ge.LastPollAt == nil || !ge.LastPollAt.Equal(lastPoll) {
		t.Errorf("last_poll_at = %v, want %v", ge.LastPollAt, lastPoll)
	}
	// Present, empty: ok=true via helper (value-copy semantics: take
	// address of a copy, as poll does with map entries).
	ev, ok := ge.GetEventValue("became_stack_blocked")
	if !ok || ev != (EventValue{}) {
		t.Errorf("became_stack_blocked = %+v, ok=%v, want present zero value", ev, ok)
	}
	if ev, ok := ge.GetEventValue("ci_failed"); !ok || ev != (EventValue{Observed: "failed", Fired: "passed"}) {
		t.Errorf("ci_failed = %+v, ok=%v", ev, ok)
	}
	if _, ok := ge.GetEventValue("never_seen"); ok {
		t.Error("never_seen reported present, want absent")
	}
	if len(ge.EventValues) != 3 {
		t.Errorf("event_values = %v, want 3 events", ge.EventValues)
	}
}

// B1: legacy state file (only v1 `fired` strings, no event_values /
// last_poll_at) decodes with EventValues empty; the seed helper
// then seeds both values from current (legacy strings ignored).
func TestLegacyStateDecodesAndSeeds(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.StatePath(), `state_version: 1
generated_at: 2026-12-11T12:00:00Z
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      state: OPEN
    unresolved_epoch: 1
    fired:
      ci_failed: "head7002:failed"
      review_approved: "alice:2026-12-11T09:00:00Z"
`)
	st, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState(legacy): %v", err)
	}
	entry, ok := st.PRs[pr7002URL]
	if !ok {
		t.Fatalf("legacy PR missing: %+v", st.PRs)
	}
	if entry.Fired["ci_failed"] != "head7002:failed" {
		t.Errorf("legacy fired = %v", entry.Fired)
	}
	if len(entry.EventValues) != 0 {
		t.Errorf("legacy EventValues = %v, want empty", entry.EventValues)
	}
	if entry.LastPollAt != nil {
		t.Errorf("legacy LastPollAt = %v, want nil", entry.LastPollAt)
	}
	if _, present := entry.GetEventValue("ci_failed"); present {
		t.Fatal("legacy ci_failed present in EventValues, want absent (seed trigger)")
	}
	// Seed-on-absent: both fields = current, NOT the legacy string.
	if !entry.SeedEventValue("ci_failed", "head7003:failed") {
		t.Fatal("SeedEventValue on absent event = false, want true")
	}
	ev, _ := entry.GetEventValue("ci_failed")
	if ev != (EventValue{Observed: "head7003:failed", Fired: "head7003:failed"}) {
		t.Errorf("seeded = %+v, want both=current (legacy ignored)", ev)
	}
	if entry.SeedEventValue("ci_failed", "something-else") {
		t.Error("second SeedEventValue = true, want false (idempotent)")
	}
	if ev, _ := entry.GetEventValue("ci_failed"); ev.Observed != "head7003:failed" {
		t.Errorf("after re-seed attempt = %+v, want unchanged", ev)
	}
	// Seeding must not touch the legacy map in B1.
	if entry.Fired["ci_failed"] != "head7002:failed" {
		t.Errorf("seed mutated legacy fired = %v", entry.Fired)
	}
}

// B1 helpers: seed both, observed/fired independence, empty-value
// presence, nil-map init, SetEventValue.
func TestEventValueHelpers(t *testing.T) {
	var pr StatePR // nil map
	if _, ok := pr.GetEventValue("x"); ok {
		t.Fatal("zero StatePR reports present event")
	}
	if !pr.SeedEventValue("stack", "") {
		t.Fatal("seed empty current on absent = false, want true")
	}
	if ev, ok := pr.GetEventValue("stack"); !ok || ev != (EventValue{}) {
		t.Errorf("seeded empty = %+v ok=%v, want present zero (absent != empty)", ev, ok)
	}
	if pr.SeedEventValue("stack", "7002") {
		t.Error("re-seed of present-empty = true, want false")
	}

	pr.SetEventObserved("stack", "7003")
	if ev, _ := pr.GetEventValue("stack"); ev != (EventValue{Observed: "7003", Fired: ""}) {
		t.Errorf("after SetEventObserved = %+v, want Fired preserved empty", ev)
	}
	pr.SetEventFired("stack", "7003")
	if ev, _ := pr.GetEventValue("stack"); ev != (EventValue{Observed: "7003", Fired: "7003"}) {
		t.Errorf("after SetEventFired = %+v, want Observed preserved", ev)
	}
	// Setters on other events do not disturb this one.
	pr.SetEventValue("ci_failed", "failed", "passed")
	pr.SetEventObserved("ci_failed", "passed")
	if ev, _ := pr.GetEventValue("ci_failed"); ev != (EventValue{Observed: "passed", Fired: "passed"}) {
		t.Errorf("ci_failed = %+v", ev)
	}
	if ev, _ := pr.GetEventValue("stack"); ev != (EventValue{Observed: "7003", Fired: "7003"}) {
		t.Errorf("stack disturbed = %+v", ev)
	}
	// B2 helper contract: setters on an absent event are no-ops
	// returning false — they must not silently create a partial
	// entry (that would defeat D15 seed-on-absent). Callers seed
	// first (SeedEventValue) or use SetEventValue (explicit full
	// write, which does create).
	if pr.SetEventFired("fresh", "v") {
		t.Error("SetEventFired on absent event = true, want false (no-op)")
	}
	if _, ok := pr.GetEventValue("fresh"); ok {
		t.Error("SetEventFired on absent event created an entry, want absent")
	}
	if pr.SetEventObserved("fresh", "v") {
		t.Error("SetEventObserved on absent event = true, want false (no-op)")
	}
	if _, ok := pr.GetEventValue("fresh"); ok {
		t.Error("SetEventObserved on absent event created an entry, want absent")
	}
	pr.SetEventValue("fresh", "obs", "fir")
	if ev, ok := pr.GetEventValue("fresh"); !ok || ev != (EventValue{Observed: "obs", Fired: "fir"}) {
		t.Errorf("SetEventValue on absent = %+v ok=%v, want explicit full write", ev, ok)
	}
	// Nil receiver is a safe no-op.
	var nilPR *StatePR
	if nilPR.SetEventObserved("x", "y") {
		t.Error("nil receiver SetEventObserved = true, want false")
	}
	if nilPR.SetEventFired("x", "y") {
		t.Error("nil receiver SetEventFired = true, want false")
	}
	if nilPR.SeedEventValue("x", "y") {
		t.Error("nil receiver SeedEventValue = true, want false")
	}
	if _, ok := nilPR.GetEventValue("x"); ok {
		t.Error("nil receiver GetEventValue present, want absent")
	}
}

// B1 schema: event_values keys dynamic (event names), sub-keys
// observed/fired known, anything else unknown; last_poll_at known.
func TestStateSchemaEventValues(t *testing.T) {
	clean := parseDoc(t, `state_version: 1
prs:
  "https://github.com/a/b/pull/1":
    last_poll_at: 2026-12-11T12:00:00Z
    event_values:
      ci_failed:
        observed: failed
        fired: ""
      any_new_event:
        observed: ""
        fired: x
`)
	if got := FindUnknownKeys(clean, StateSchema); len(got) != 0 {
		t.Errorf("clean event_values state reported unknown keys: %v", got)
	}

	dirty := parseDoc(t, `state_version: 1
prs:
  "https://github.com/a/b/pull/1":
    last_poll_att: 2026-12-11T12:00:00Z
    event_values:
      ci_failed:
        observed: failed
        firedd: passed
`)
	got := unknownPaths(FindUnknownKeys(dirty, StateSchema))
	for _, want := range []string{
		"prs.https://github.com/a/b/pull/1.last_poll_att",
		"prs.https://github.com/a/b/pull/1.event_values.ci_failed.firedd",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("unknown keys %v missing %q", got, want)
		}
	}
	for _, unwanted := range []string{
		"prs.https://github.com/a/b/pull/1.event_values",
		"prs.https://github.com/a/b/pull/1.event_values.ci_failed",
		"prs.https://github.com/a/b/pull/1.event_values.ci_failed.observed",
	} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("known key %q wrongly reported unknown (%v)", unwanted, got)
		}
	}
}
