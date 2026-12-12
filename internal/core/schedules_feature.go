package core

import (
	"errors"
	"gopkg.in/yaml.v3"
	"pr-manager/internal/store"
)

// --- Feature schedules -----------------------------------------------------------

func (s *Service) AddFeatureSchedule(featureName, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	cfg, verr := validateScheduleInput("feature", in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return ScheduleMutationResult{}, featureNotFoundError(featureName, tr)
	}
	if _, exists := f.Schedules[name]; exists {
		block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, n := range sortedScheduleNames(f.Schedules) {
			block.Content = append(block.Content, store.StringNode(n), store.StringNode(""))
		}
		return ScheduleMutationResult{}, scheduleExistsError("feature", name, block)
	}
	result := scheduleMutationResult("feature", featureName, "", name, cfg, cfg.Actions[0])
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		block, err := ensureSchedulesBlock(node)
		if err != nil {
			return err
		}
		if store.MappingGet(block, name) != nil {
			return scheduleExistsError("feature", name, block)
		}
		store.MappingSet(block, name, scheduleEntryNode(cfg))
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemoveFeatureSchedule(featureName, name string) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "feature", Feature: featureName, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		removed, rerr := removeScheduleOnEntry(node, "feature", name)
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

// AddFeatureScheduleAction appends one action to a feature
// schedule (see AddPRScheduleAction for the contract).
func (s *Service) AddFeatureScheduleAction(featureName, name string, in ScheduleInput) (ScheduleMutationResult, error) {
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
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "feature", Feature: featureName, Name: name}
	setScheduleMutationAction(&result, action)
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		cfg, noop, aerr := addScheduleActionOnEntry(node, "feature", name, action)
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

// RemoveFeatureScheduleAction removes one action from a feature
// schedule (see RemovePRScheduleAction for the contract).
func (s *Service) RemoveFeatureScheduleAction(featureName, name string, index *int) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "feature", Feature: featureName, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		cfg, removed, rerr := removeScheduleActionOnEntry(node, "feature", name, index)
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

func (s *Service) ListFeatureSchedules(featureName string) (SchedulesView, error) {
	if err := s.requireStore(); err != nil {
		return SchedulesView{}, err
	}
	featureName, err := validateFeatureName(featureName)
	if err != nil {
		return SchedulesView{}, err
	}
	// Tolerant load (MED-1): see ListPRSchedules.
	tr, err := s.loadTrackingTolerantForSchedules()
	if err != nil {
		return SchedulesView{}, err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return SchedulesView{}, featureNotFoundError(featureName, tr)
	}
	st, err := s.loadState()
	if err != nil {
		return SchedulesView{}, err
	}
	return SchedulesView{
		Scope: "feature", Feature: featureName,
		Schedules: s.scheduleListEntries("feature", f.Schedules, featureScheduleSlots(st, featureName)),
	}, nil
}
