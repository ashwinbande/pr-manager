package core

import (
	"gopkg.in/yaml.v3"
)

// --- Feature hooks ---------------------------------------------------------------

func (s *Service) AddFeatureHook(name, event string, in HookInput) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	_, storeMode, verr := validateHookInput("feature", event, in)
	if verr != nil {
		return HookMutationResult{}, verr
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HookMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookMutationResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return HookMutationResult{}, featureNotFoundError(name, tr)
	}
	hook := hookConfigFromInput(in, storeMode)
	result := HookMutationResult{Scope: "feature", Feature: name, Event: event, TimeoutSeconds: hook.TimeoutSeconds, Mode: storeMode}
	setHookMutationPayload(&result, hook)
	if idx := identityIndex("feature", event, f.Hooks[event], hook); idx >= 0 {
		result.Index = idx
		result.Noop = true
		result.Mode = effectiveHookMode("feature", event, hook.Mode)
		if result.Mode == "per_pr" {
			// JSON reports the stored mode; per_pr stores none.
			result.Mode = ""
		}
		return result, nil
	}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, name)
		if node == nil {
			return featureNotFoundError(name, tr)
		}
		idx, _, aerr := addHookOnEntry(node, "feature", event, hook)
		if aerr != nil {
			return aerr
		}
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemoveFeatureHook(name, event string, index *int) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HookMutationResult{}, err
	}
	result := HookMutationResult{Scope: "feature", Feature: name, Event: event}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, name)
		if node == nil {
			// Re-decode for the known-features message.
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(name, fresh)
		}
		removed, idx, rerr := removeHookOnEntry(node, event, index)
		if rerr != nil {
			return rerr
		}
		setHookMutationPayload(&result, removed)
		result.TimeoutSeconds = removed.TimeoutSeconds
		// Report the effective mode in stored form: an absent mode
		// on a feature-event hook reads "feature"; per_pr (the
		// stored default) reports "".
		if m := effectiveHookMode("feature", event, removed.Mode); m == "feature" {
			result.Mode = "feature"
		}
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListFeatureHooks(name string) (HooksView, error) {
	if err := s.requireStore(); err != nil {
		return HooksView{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HooksView{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HooksView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HooksView{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return HooksView{}, featureNotFoundError(name, tr)
	}
	return hooksView("feature", "", name, cfg.Hooks, f.Hooks, nil), nil
}
