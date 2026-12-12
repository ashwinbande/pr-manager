package core

import (
	"errors"
	"io/fs"
	"pr-manager/internal/cronparse"
	"pr-manager/internal/store"
	"sort"
	"time"
)

// prURLMatches reports whether a stored tracked URL and a resolved
// PR URL name the same PR, comparing canonically (ParsePRURL) with
// an exact-string fallback for unparseable stored URLs (LOW-3: a
// hand-edited non-canonical stored URL must not lose its PR vars).
func prURLMatches(storedURL, url string) bool {
	if storedURL == url {
		return true
	}
	_, _, canonStored, err1 := ParsePRURL(storedURL)
	_, _, canonURL, err2 := ParsePRURL(url)
	return err1 == nil && err2 == nil && canonStored == canonURL
}

func trackedEntrySchedules(tr store.Tracking, featureName, canonicalURL string) (featureSchedules, prSchedules map[string]store.ScheduleConfig, ok bool) {
	f, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return nil, nil, false
	}
	for _, pr := range f.PRs {
		if prURLMatches(pr.URL, canonicalURL) {
			return f.Schedules, pr.Schedules, true
		}
	}
	return f.Schedules, nil, false
}

// loadTrackingTolerantForSchedules is the list-schedules decode
// (MED-1): tolerant per-unit decode with skips deliberately ignored
// — a bad-shaped schedule unit is omitted (see package comment),
// siblings decode. Missing file reads empty, like the strict loader;
// structural errors are returned. Scoped to the two list paths;
// all other core readers keep strict loadTrackingDecoded.
func (s *Service) loadTrackingTolerantForSchedules() (store.Tracking, error) {
	f, err := s.Store.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Tracking{TrackingVersion: 1, Features: []store.TrackingFeature{}}, nil
		}
		return store.Tracking{}, err
	}
	tr, _, err := store.DecodeTrackingTolerant(f)
	return tr, err
}

func sortedScheduleNames(schedules map[string]store.ScheduleConfig) []string {
	names := make([]string, 0, len(schedules))
	for name := range schedules {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// scheduleListEntries builds the sorted list view for one entry's
// schedules, joining state slots and computing next-due per entry.
// slots maps schedule name to its state (nil-safe; missing = never
// baselined, shown as null last slot).
func (s *Service) scheduleListEntries(scope string, schedules map[string]store.ScheduleConfig, slots map[string]store.ScheduleState) []ScheduleListEntry {
	now := s.now()
	out := make([]ScheduleListEntry, 0, len(schedules))
	for _, name := range sortedScheduleNames(schedules) {
		cfg := schedules[name]
		if len(cfg.Actions) == 0 {
			// Actions-less (old-shape) units are omitted (SPEC-
			// ACTIONS section 6); the tolerant list decode already
			// drops them, this keeps the listing omission pinned
			// at the view builder too.
			continue
		}
		entry := ScheduleListEntry{
			Name:     name,
			Cron:     cfg.Cron,
			Timezone: cfg.Timezone,
			Expiry:   cfg.Expiry,
			Actions:  make([]ScheduleActionEntry, 0, len(cfg.Actions)),
		}
		for _, act := range cfg.Actions {
			entry.Actions = append(entry.Actions, scheduleActionListEntry(act))
		}
		if scope == "feature" {
			entry.Mode = effectiveScheduleMode(cfg.Mode)
		}
		var lastSlot *time.Time
		if st, present := slots[name]; present && st.LastFiredSlot != nil {
			slot := st.LastFiredSlot.UTC().Truncate(time.Second)
			lastSlot = &slot
		}
		entry.LastFiredSlot = lastSlot
		if next, err := cronparse.NextDue(cfg.Cron, cfg.Timezone, lastSlot, now); err != nil {
			entry.Error = err.Error()
		} else {
			next = next.UTC().Truncate(time.Second)
			entry.NextDue = &next
		}
		out = append(out, entry)
	}
	return out
}

func (s *Service) loadState() (*store.State, error) {
	return s.Store.LoadState()
}

func prScheduleSlots(st *store.State, url string) map[string]store.ScheduleState {
	if st == nil {
		return nil
	}
	entry, ok := st.PRs[url]
	if !ok {
		if _, _, canonical, cerr := ParsePRURL(url); cerr == nil && canonical != url {
			entry, ok = st.PRs[canonical]
		}
	}
	if !ok {
		return nil
	}
	return entry.Schedules
}

func featureScheduleSlots(st *store.State, name string) map[string]store.ScheduleState {
	if st == nil {
		return nil
	}
	fs, ok := st.Features[name]
	if !ok {
		return nil
	}
	return fs.Schedules
}

func scheduleMutationResult(scope, feature, url, name string, cfg store.ScheduleConfig, affected store.HookConfig) ScheduleMutationResult {
	result := ScheduleMutationResult{
		Scope: scope, Feature: feature, URL: url, Name: name,
		Cron: cfg.Cron, Timezone: cfg.Timezone, Expiry: cfg.Expiry, Mode: cfg.Mode,
	}
	setScheduleMutationAction(&result, affected)
	return result
}
