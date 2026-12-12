package store

// EventValue is one event's D17 two-value dedup state (SPEC-HOOKS-V2
// D17/section 8, ticket B1): Observed is the dimension value seen at
// the last poll, Fired is the dimension value at the last fire (or
// silent reset, B2).
//
// Both fields are plain strings with no omitempty: "" is a legit
// value (e.g. an empty blocker set / empty observed string), so
// presence is map-key presence in StatePR.EventValues, never a
// non-empty field. Marshaling always emits both keys (possibly
// `observed: ""` / `fired: ""`), so save/load preserves the
// present-vs-absent distinction.
//
// `reminder_due` is excluded from D17 (time-based, no dimension
// value): it keeps StatePR.LastRemindedAt and must not be stored in
// EventValues by callers.
type EventValue struct {
	Observed string `yaml:"observed"`
	Fired    string `yaml:"fired"`
}

// GetEventValue returns the stored two-value state for event and
// whether an entry is present at all. Present with empty strings
// (zero EventValue, ok=true) is distinct from absent (ok=false) —
// callers must branch on ok, not on the values (D15 seeding keys on
// absence, B2).
func (pr *StatePR) GetEventValue(event string) (EventValue, bool) {
	if pr == nil || pr.EventValues == nil {
		return EventValue{}, false
	}
	v, ok := pr.EventValues[event]
	return v, ok
}

func (pr *StatePR) ensureEventValues() {
	if pr.EventValues == nil {
		pr.EventValues = map[string]EventValue{}
	}
}

// SeedEventValue records current as both Observed and Fired when
// event is absent (D15 seed-silently: fires nothing). It returns
// true when it seeded. When an entry already exists — including one
// with empty values — it changes nothing and returns false, so
// seeding is idempotent and never overwrites a stored value.
// Legacy v1 Fired strings are not consulted or converted (D17
// migration: v1 `fired` ignored, both values seed on first v2 poll).
func (pr *StatePR) SeedEventValue(event, current string) bool {
	if pr == nil {
		return false
	}
	if _, ok := pr.GetEventValue(event); ok {
		return false
	}
	pr.ensureEventValues()
	pr.EventValues[event] = EventValue{Observed: current, Fired: current}
	return true
}

// SetEventValue writes both values for event in one step (B2's
// post-poll update uses SetEventObserved/SetEventFired separately;
// this is the atomic form for seeds and tests).
func (pr *StatePR) SetEventValue(event, observed, fired string) {
	if pr == nil {
		return
	}
	pr.ensureEventValues()
	pr.EventValues[event] = EventValue{Observed: observed, Fired: fired}
}

// SetEventObserved sets only Observed, preserving Fired, and
// reports whether it applied. On an absent event (or nil receiver)
// it is a no-op returning false: it must never silently create a
// partial {observed: cur, fired: ""} entry — that would defeat D15
// seeding, which keys on absence. Engine detection paths must call
// SeedEventValue first (B2); SetEventValue remains the explicit
// full write that creates an entry.
func (pr *StatePR) SetEventObserved(event, observed string) bool {
	v, ok := pr.GetEventValue(event)
	if !ok {
		return false
	}
	v.Observed = observed
	pr.EventValues[event] = v
	return true
}

// SetEventFired sets only Fired, preserving Observed, with the
// same absent-event contract as SetEventObserved: no-op returning
// false on absent/nil, never a partial {observed: "", fired: cur}.
func (pr *StatePR) SetEventFired(event, fired string) bool {
	v, ok := pr.GetEventValue(event)
	if !ok {
		return false
	}
	v.Fired = fired
	pr.EventValues[event] = v
	return true
}
