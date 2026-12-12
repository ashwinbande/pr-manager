package core

import (
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"pr-manager/internal/store"
)

// --- PR schedules --------------------------------------------------------------

func (s *Service) AddPRSchedule(ref PRRef, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	cfg, verr := validateScheduleInput("pr", in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	_, prSchedules, ok := trackedEntrySchedules(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return ScheduleMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	if _, exists := prSchedules[name]; exists {
		// Name-only error context: build a fake block listing for the message.
		block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, n := range sortedScheduleNames(prSchedules) {
			block.Content = append(block.Content, store.StringNode(n), store.StringNode(""))
		}
		return ScheduleMutationResult{}, scheduleExistsError("pr", name, block)
	}
	result := scheduleMutationResult("pr", resolved.Feature, resolved.PR.URL, name, cfg, cfg.Actions[0])
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		block, err := ensureSchedulesBlock(prNode)
		if err != nil {
			return err
		}
		if store.MappingGet(block, name) != nil {
			return scheduleExistsError("pr", name, block)
		}
		store.MappingSet(block, name, scheduleEntryNode(cfg))
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemovePRSchedule(ref PRRef, name string) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		removed, rerr := removeScheduleOnEntry(prNode, "pr", name)
		if rerr != nil {
			return rerr
		}
		result.Cron = removed.Cron
		result.Timezone = removed.Timezone
		result.Expiry = removed.Expiry
		if len(removed.Actions) > 0 {
			setScheduleMutationAction(&result, removed.Actions[0])
		}
		result.Mode = removed.Mode
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// AddPRScheduleAction appends one action to a PR schedule
// (SPEC-ACTIONS section 6): matrix flags validated first, unknown
// schedule and old-shape/malformed nodes exit 2 with nothing
// written, and an identical action already present is a noop
// (exit 0, file untouched). The result reports the added action.
func (s *Service) AddPRScheduleAction(ref PRRef, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	action, verr := scheduleActionFromInput(in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Name: name}
	setScheduleMutationAction(&result, action)
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		cfg, noop, aerr := addScheduleActionOnEntry(prNode, "pr", name, action)
		if aerr != nil {
			return aerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		if noop {
			result.Noop = true
			return errScheduleActionNoop
		}
		return nil
	})
	if errors.Is(err, errScheduleActionNoop) {
		return result, nil
	}
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// RemovePRScheduleAction removes one action from a PR schedule
// (mirrors remove-hook's --index rules; the last remaining action
// cannot be removed this way). The result reports the removed
// action.
func (s *Service) RemovePRScheduleAction(ref PRRef, name string, index *int) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		cfg, removed, rerr := removeScheduleActionOnEntry(prNode, "pr", name, index)
		if rerr != nil {
			return rerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		setScheduleMutationAction(&result, removed)
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListPRSchedules(ref PRRef) (SchedulesView, error) {
	if err := s.requireStore(); err != nil {
		return SchedulesView{}, err
	}
	// Tolerant load + resolve against it (MED-1): strict Resolve
	// would fail the whole listing on one bad-shaped schedule unit.
	tr, err := s.loadTrackingTolerantForSchedules()
	if err != nil {
		return SchedulesView{}, err
	}
	resolved, err := ResolvePRRef(tr, ref)
	if err != nil {
		return SchedulesView{}, err
	}
	_, prSchedules, ok := trackedEntrySchedules(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return SchedulesView{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	st, err := s.loadState()
	if err != nil {
		return SchedulesView{}, err
	}
	return SchedulesView{
		Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL,
		Schedules: s.scheduleListEntries("pr", prSchedules, prScheduleSlots(st, resolved.PR.URL)),
	}, nil
}
