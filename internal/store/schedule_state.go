package store

import (
	"strings"
	"time"
)

// ScheduleState is one per-entry schedule's daemon state
// (SPEC-HOOKS-V2 sections 6/8, D2): the last fired slot watermark
// plus the cron/timezone the slot was baselined under. Presence of
// the schedule name in the owning Schedules map is what marks a
// baselined schedule; LastFiredSlot nil means baselined but never
// fired (or a fresh baseline D3 has not stamped a slot into yet).
// Cron/Timezone are the stored strings D3 compares against the
// current tracking config: a change resets the baseline to now
// (no retroactive flood), while command/expiry changes do not.
//
// GC (poll, D2): poll prunes entries whose schedule name is absent
// from the current tracking entry, so a removed or renamed schedule
// drops its state (a rename's new name simply has no entry until D3
// baselines it). Untracked PRs and deleted/renamed features lose
// their whole state entry via the existing PR/feature GC.
type ScheduleState struct {
	LastFiredSlot *time.Time `yaml:"last_fired_slot,omitempty"`
	Cron          string     `yaml:"cron,omitempty"`
	Timezone      string     `yaml:"timezone,omitempty"`
}

// NeedsReset reports whether this stored state was baselined under
// a different cron or timezone than cfg (SPEC-HOOKS-V2 section 6):
// D3 resets the baseline to now in that case. Comparison trims
// surrounding space on both sides, matching cronparse.Parse's
// normalization (blank timezone = unset); command, mode, timeout
// and expiry changes never reset.
func (s ScheduleState) NeedsReset(cfg ScheduleConfig) bool {
	return strings.TrimSpace(s.Cron) != strings.TrimSpace(cfg.Cron) ||
		strings.TrimSpace(s.Timezone) != strings.TrimSpace(cfg.Timezone)
}

// GetScheduleState returns the stored state for schedule name on a
// PR entry and whether an entry is present at all (present with a
// nil LastFiredSlot is distinct from absent; callers such as D3's
// baselining key on absence).
func (pr *StatePR) GetScheduleState(name string) (ScheduleState, bool) {
	if pr == nil || pr.Schedules == nil {
		return ScheduleState{}, false
	}
	s, ok := pr.Schedules[name]
	return s, ok
}

// GetScheduleState returns the stored state for schedule name on a
// feature entry and whether an entry is present at all. See
// (*StatePR).GetScheduleState.
func (f *StateFeature) GetScheduleState(name string) (ScheduleState, bool) {
	if f == nil || f.Schedules == nil {
		return ScheduleState{}, false
	}
	s, ok := f.Schedules[name]
	return s, ok
}
