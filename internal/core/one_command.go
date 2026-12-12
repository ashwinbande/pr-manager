package core

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"pr-manager/internal/store"
)

// One-command add/create extras (issue #4): JSON --hook/--schedule
// specs validated up front, then applied inside the same
// updateTracking transaction as the PR/feature creation. Duplicate
// law on these new paths is strict: an identical hook/schedule
// (in-input or already present) is an error, never a noop.
// Existing commands keep their legacy identity laws.

type preparedHook struct {
	Scope  string
	Event  string
	Config store.HookConfig
}

type preparedSchedule struct {
	Scope  string
	Name   string
	Config store.ScheduleConfig
}

func resolveSpecScope(raw, defaultScope, code, what string) (string, error) {
	scope := strings.TrimSpace(raw)
	if scope == "" {
		return defaultScope, nil
	}
	if scope != "pr" && scope != "feature" {
		return "", usageError(code,
			fmt.Sprintf("invalid %s scope %q (want pr or feature)", what, scope),
			"Pass \"scope\":\"pr\" or \"scope\":\"feature\", or omit scope for the command default")
	}
	return scope, nil
}

func duplicateHookError(scope, event string) error {
	return usageError("duplicate_hook",
		fmt.Sprintf("hook for event %q already exists at %s scope (identical hooks are not stored twice on this path)", event, scope),
		"Remove the duplicate from --hook, or use 'remove-hook' first")
}

// prepareHookSpecs validates --hook specs for a command whose
// default hook scope is defaultScope ("pr" on pr add, "feature" on
// feature create). Every spec is fully validated before any write.
func prepareHookSpecs(specs []HookSpec, defaultScope string) ([]preparedHook, error) {
	var out []preparedHook
	for _, spec := range specs {
		scope, err := resolveSpecScope(spec.Scope, defaultScope, "invalid_hook_scope", "hook")
		if err != nil {
			return nil, err
		}
		in := spec.Input()
		_, storeMode, verr := validateHookInput(scope, spec.Event, in)
		if verr != nil {
			return nil, verr
		}
		cfg := hookConfigFromInput(in, storeMode)
		for _, prev := range out {
			if prev.Scope == scope && prev.Event == spec.Event && hookIdentityEqual(scope, spec.Event, prev.Config, cfg) {
				return nil, duplicateHookError(scope, spec.Event)
			}
		}
		out = append(out, preparedHook{Scope: scope, Event: spec.Event, Config: cfg})
	}
	return out, nil
}

// prepareScheduleSpecs validates --schedule specs like
// prepareHookSpecs. Duplicate names at one scope and duplicate
// actions inside one schedule are errors.
func prepareScheduleSpecs(specs []ScheduleSpec, defaultScope string) ([]preparedSchedule, error) {
	var out []preparedSchedule
	for _, spec := range specs {
		scope, err := resolveSpecScope(spec.Scope, defaultScope, "invalid_schedule_scope", "schedule")
		if err != nil {
			return nil, err
		}
		name, nerr := validateScheduleName(spec.Name)
		if nerr != nil {
			return nil, nerr
		}
		if len(spec.Actions) == 0 {
			return nil, usageError("invalid_schedule_actions",
				fmt.Sprintf("schedule %q has no actions", name),
				"Pass at least one action in the schedule's \"actions\" list")
		}
		for _, prev := range out {
			if prev.Scope == scope && prev.Name == name {
				return nil, usageError("duplicate_schedule",
					fmt.Sprintf("duplicate schedule %q at %s scope in --schedule", name, scope),
					"Pass each schedule name once per scope")
			}
		}
		in := ScheduleInput{
			Cron:     spec.Cron,
			Timezone: spec.Timezone,
			Expiry:   spec.Expiry,
		}
		if spec.Mode != nil {
			in.Mode = *spec.Mode
			in.ModeSet = true
		}
		for _, act := range spec.Actions {
			in.Actions = append(in.Actions, act.Input())
		}
		cfg, verr := validateScheduleInput(scope, in)
		if verr != nil {
			return nil, verr
		}
		out = append(out, preparedSchedule{Scope: scope, Name: name, Config: cfg})
	}
	return out, nil
}

// checkDuplicateVarKeys rejects upsert vars whose key already
// exists on the target feature (strict duplicate law, issue #4).
func checkDuplicateVarKeys(assignments []VarAssignment, existing store.VarMap) error {
	for _, a := range assignments {
		if _, ok := existing[a.Key]; ok {
			return usageError("duplicate_var",
				fmt.Sprintf("var %q already exists on this feature", a.Key),
				"Use 'feature set-var' to change it, or pick a new key")
		}
	}
	return nil
}

// checkPreparedHookDuplicates rejects prepared hooks already
// present in existing (one scope's decoded hooks map).
func checkPreparedHookDuplicates(scope string, existing map[string][]store.HookConfig, hooks []preparedHook) error {
	for _, h := range hooks {
		if h.Scope != scope {
			continue
		}
		if identityIndex(scope, h.Event, existing[h.Event], h.Config) >= 0 {
			return duplicateHookError(scope, h.Event)
		}
	}
	return nil
}

// checkPreparedScheduleDuplicates rejects prepared schedules whose
// name already exists in existing (one scope's decoded schedules).
func checkPreparedScheduleDuplicates(scope string, existing map[string]store.ScheduleConfig, schedules []preparedSchedule) error {
	for _, s := range schedules {
		if s.Scope != scope {
			continue
		}
		if _, ok := existing[s.Name]; ok {
			block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			for _, n := range sortedScheduleNames(existing) {
				block.Content = append(block.Content, store.StringNode(n), store.StringNode(""))
			}
			return scheduleExistsError(scope, s.Name, block)
		}
	}
	return nil
}

// applyPreparedHooks appends prepared hooks of one scope to an
// entry node inside the caller's transaction. An identity already
// present (race with the pre-check) is a duplicate error.
func applyPreparedHooks(entry *yaml.Node, scope string, hooks []preparedHook) error {
	for _, h := range hooks {
		if h.Scope != scope {
			continue
		}
		_, noop, err := addHookOnEntry(entry, scope, h.Event, h.Config)
		if err != nil {
			return err
		}
		if noop {
			return duplicateHookError(scope, h.Event)
		}
	}
	return nil
}

// applyPreparedSchedules writes prepared schedules of one scope to
// an entry node inside the caller's transaction.
func applyPreparedSchedules(entry *yaml.Node, scope string, schedules []preparedSchedule) error {
	for _, s := range schedules {
		if s.Scope != scope {
			continue
		}
		block, err := ensureSchedulesBlock(entry)
		if err != nil {
			return err
		}
		if store.MappingGet(block, s.Name) != nil {
			return scheduleExistsError(scope, s.Name, block)
		}
		store.MappingSet(block, s.Name, scheduleEntryNode(s.Config))
	}
	return nil
}

// resolveSnoozeUntil applies the SnoozeFor/SnoozeUntil bars and
// returns the instant to store (nil = no snooze requested). Both
// inputs set is a CLI usage error before this point.
func resolveSnoozeUntil(forDur *time.Duration, until *time.Time, now time.Time) (*time.Time, error) {
	if forDur != nil && until != nil {
		return nil, usageError("usage_error",
			"pass exactly one of snooze duration or snooze until",
			"Use --snooze <duration> or --snooze-until <RFC3339>, not both")
	}
	if forDur != nil {
		if *forDur <= 0 {
			return nil, usageError("invalid_duration",
				fmt.Sprintf("invalid snooze duration %v: must be positive", *forDur),
				"Use e.g. --snooze 24h")
		}
		t := now.Add(*forDur).UTC().Truncate(time.Second)
		return &t, nil
	}
	if until != nil {
		if until.IsZero() {
			return nil, usageError("invalid_snooze",
				"snooze --snooze-until must be a valid RFC3339 timestamp",
				"Example: --snooze-until 2026-12-13T09:00:00Z")
		}
		u := until.UTC().Truncate(time.Second)
		if !u.After(now) {
			return nil, usageError("invalid_snooze",
				fmt.Sprintf("snooze until %s is not in the future", u.Format(time.RFC3339)),
				"Pick a future time, or use --snooze <duration>")
		}
		return &u, nil
	}
	return nil, nil
}

// applyPRMarks stamps self_reviewed_at / snoozed_until on a PR
// node being created, inside the caller's transaction.
func applyPRMarks(prNode *yaml.Node, selfReviewed bool, snoozeUntil *time.Time, now time.Time) {
	if selfReviewed {
		store.MappingSet(prNode, "self_reviewed_at", store.TimestampNode(now))
	}
	if snoozeUntil != nil {
		store.MappingSet(prNode, "snoozed_until", store.TimestampNode(*snoozeUntil))
	}
}

// hookAppliedList reports where prepared hooks landed, read back
// from the decoded post-write tracking state (indexes are the
// stored positions).
func hookAppliedList(tr store.Tracking, featureName string, canonicals []string, hooks []preparedHook) []HookApplied {
	var out []HookApplied
	for _, h := range hooks {
		if h.Scope == "feature" {
			f, _, ok := findFeatureDecoded(tr, featureName)
			if !ok {
				continue
			}
			idx := identityIndex("feature", h.Event, f.Hooks[h.Event], h.Config)
			if idx < 0 {
				continue // removed by a concurrent edit after commit
			}
			out = append(out, HookApplied{Scope: "feature", Event: h.Event, Index: idx})
			continue
		}
		for _, u := range canonicals {
			_, prHooks, ok := trackedEntryHooks(tr, featureName, u)
			if !ok {
				continue
			}
			idx := identityIndex("pr", h.Event, prHooks[h.Event], h.Config)
			if idx < 0 {
				continue // removed by a concurrent edit after commit
			}
			out = append(out, HookApplied{Scope: "pr", URL: u, Event: h.Event, Index: idx})
		}
	}
	return out
}

// scheduleAppliedList reports where prepared schedules landed.
func scheduleAppliedList(tr store.Tracking, featureName string, canonicals []string, schedules []preparedSchedule) []ScheduleApplied {
	var out []ScheduleApplied
	for _, s := range schedules {
		if s.Scope == "feature" {
			f, _, ok := findFeatureDecoded(tr, featureName)
			if !ok {
				continue
			}
			if _, exists := f.Schedules[s.Name]; exists {
				out = append(out, ScheduleApplied{Scope: "feature", Name: s.Name})
			}
			continue
		}
		for _, u := range canonicals {
			_, prSchedules, ok := trackedEntrySchedules(tr, featureName, u)
			if !ok {
				continue
			}
			if _, exists := prSchedules[s.Name]; exists {
				out = append(out, ScheduleApplied{Scope: "pr", URL: u, Name: s.Name})
			}
		}
	}
	return out
}
