package core

import (
	"fmt"
	"gopkg.in/yaml.v3"
)

// --- PR hooks ------------------------------------------------------------------

func (s *Service) AddPRHook(ref PRRef, event string, in HookInput) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	_, _, verr := validateHookInput("pr", event, in)
	if verr != nil {
		return HookMutationResult{}, verr
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HookMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookMutationResult{}, err
	}
	_, prHooks, ok := trackedEntryHooks(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return HookMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	hook := hookConfigFromInput(in, "")
	result := HookMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Event: event, TimeoutSeconds: hook.TimeoutSeconds}
	setHookMutationPayload(&result, hook)
	if idx := identityIndex("pr", event, prHooks[event], hook); idx >= 0 {
		result.Index = idx
		result.Noop = true
		return result, nil
	}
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
		idx, _, aerr := addHookOnEntry(prNode, "pr", event, hook)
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

func (s *Service) RemovePRHook(ref PRRef, event string, index *int) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HookMutationResult{}, err
	}
	result := HookMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Event: event}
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
		removed, idx, rerr := removeHookOnEntry(prNode, event, index)
		if rerr != nil {
			return rerr
		}
		setHookMutationPayload(&result, removed)
		result.TimeoutSeconds = removed.TimeoutSeconds
		result.Mode = removed.Mode
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListPRHooks(ref PRRef) (HooksView, error) {
	if err := s.requireStore(); err != nil {
		return HooksView{}, err
	}
	resolved, err := s.Resolve(ref)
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
	featureHooks, prHooks, ok := trackedEntryHooks(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return HooksView{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	return hooksView("pr", resolved.PR.URL, resolved.Feature, cfg.Hooks, featureHooks, prHooks), nil
}
