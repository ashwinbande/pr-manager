package core

import (
	"errors"
	"fmt"
	"io/fs"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Add/remove/list writers for named custom actions at all three
// levels (issue #26): global (config.yaml), feature and PR entries
// (tracking.yaml). Writes go through the YAML node tree under the
// file lock, like schedules; comments inside actions blocks survive.

// --- Global (config.yaml) ---------------------------------------------------

func (s *Service) AddGlobalAction(in ActionInput) (ActionMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ActionMutationResult{}, err
	}
	cfg, err := validateActionInput("global", in)
	if err != nil {
		return ActionMutationResult{}, err
	}
	result := actionMutationResult("global", "", "", cfg)
	err = s.updateConfigActions(func(root *yaml.Node) error {
		added, noop, aerr := addActionOnEntry(root, "global", cfg)
		if aerr != nil {
			return aerr
		}
		result = actionMutationResult("global", "", "", added)
		result.Noop = noop
		return nil
	})
	if err != nil {
		return ActionMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemoveGlobalAction(name string) (ActionMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ActionMutationResult{}, err
	}
	if !store.ValidActionName(name) {
		return ActionMutationResult{}, actionNotFoundError("global", name, nil)
	}
	var result ActionMutationResult
	err := s.updateConfigActions(func(root *yaml.Node) error {
		removed, rerr := removeActionOnEntry(root, "global", name)
		if rerr != nil {
			return rerr
		}
		result = actionMutationResult("global", "", "", removed)
		return nil
	})
	if err != nil {
		return ActionMutationResult{}, err
	}
	return result, nil
}

// ListGlobalActions is the global level's own list (list-actions at
// config scope shows only global definitions; feature/pr list the
// effective merged set for their row).
func (s *Service) ListGlobalActions(onRow string) (ActionsView, error) {
	if err := s.requireStore(); err != nil {
		return ActionsView{}, err
	}
	cfg, err := s.loadGlobalConfigLenient()
	if err != nil {
		return ActionsView{}, err
	}
	effective := EffectiveActions(cfg.Actions, nil, nil, onRow)
	return ActionsView{Scope: "global", Actions: actionListEntries(effective)}, nil
}

// loadGlobalConfigLenient loads config.yaml for action list/run
// paths: a missing file reads as an empty config (no global
// actions/vars), but a malformed one is an error — silently
// dropping global definitions would list/run a partial set.
func (s *Service) loadGlobalConfigLenient() (store.Config, error) {
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Config{}, nil
		}
		return store.Config{}, err
	}
	return cfg, nil
}

// updateConfigActions applies mutate to config.yaml's root mapping
// under the lock, creating a minimal config when absent (the
// config_repos.go precedent).
func (s *Service) updateConfigActions(mutate func(root *yaml.Node) error) error {
	loaded, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			nf := store.NewNodeFile(s.Store.ConfigPath())
			root, rerr := nf.RootMapping()
			if rerr != nil {
				return rerr
			}
			store.MappingSet(root, "config_version", store.IntNode(1))
			if err := mutate(root); err != nil {
				return err
			}
			return s.Store.SaveConfig(nf)
		}
		return err
	}
	return s.Store.UpdateConfig(loaded, func(doc *yaml.Node) error {
		root, err := store.DocumentRootMapping(doc)
		if err != nil {
			return usageError("config_invalid", fmt.Sprintf("config.yaml: %v", err), "Fix config.yaml; nothing was written")
		}
		return mutate(root)
	})
}

// --- Feature level ------------------------------------------------------------

func (s *Service) AddFeatureAction(featureName string, in ActionInput) (ActionMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ActionMutationResult{}, err
	}
	cfg, err := validateActionInput("feature", in)
	if err != nil {
		return ActionMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ActionMutationResult{}, err
	}
	feat, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return ActionMutationResult{}, featureNotFoundError(featureName, tr)
	}
	for _, have := range feat.Actions {
		if have.Name == cfg.Name {
			if actionIdentityEqual(have, cfg) {
				r := actionMutationResult("feature", featureName, "", cfg)
				r.Noop = true
				return r, nil
			}
			return ActionMutationResult{}, actionExistsError("feature", cfg.Name, sortedActionNames(feat.Actions))
		}
	}
	result := actionMutationResult("feature", featureName, "", cfg)
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, serr := featuresSeq(doc)
		if serr != nil {
			return serr
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			return featureNotFoundError(featureName, tr)
		}
		added, noop, aerr := addActionOnEntry(node, "feature", cfg)
		if aerr != nil {
			return aerr
		}
		result = actionMutationResult("feature", featureName, "", added)
		result.Noop = noop
		return nil
	})
	if err != nil {
		return ActionMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemoveFeatureAction(featureName, name string) (ActionMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ActionMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ActionMutationResult{}, err
	}
	if _, _, found := findFeatureDecoded(tr, featureName); !found {
		return ActionMutationResult{}, featureNotFoundError(featureName, tr)
	}
	var result ActionMutationResult
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, serr := featuresSeq(doc)
		if serr != nil {
			return serr
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			return featureNotFoundError(featureName, tr)
		}
		removed, rerr := removeActionOnEntry(node, "feature", name)
		if rerr != nil {
			return rerr
		}
		result = actionMutationResult("feature", featureName, "", removed)
		return nil
	})
	if err != nil {
		return ActionMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListFeatureActions(featureName string) (ActionsView, error) {
	if err := s.requireStore(); err != nil {
		return ActionsView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ActionsView{}, err
	}
	feat, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return ActionsView{}, featureNotFoundError(featureName, tr)
	}
	cfg, err := s.loadGlobalConfigLenient()
	if err != nil {
		return ActionsView{}, err
	}
	effective := EffectiveActions(cfg.Actions, feat.Actions, nil, "feature")
	return ActionsView{Scope: "feature", Feature: featureName, Actions: actionListEntries(effective)}, nil
}

// --- PR level -----------------------------------------------------------------

func (s *Service) AddPRAction(ref PRRef, in ActionInput) (ActionMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ActionMutationResult{}, err
	}
	cfg, err := validateActionInput("pr", in)
	if err != nil {
		return ActionMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ActionMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ActionMutationResult{}, err
	}
	feat, _, found := findFeatureDecoded(tr, resolved.Feature)
	if !found {
		return ActionMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	var prActions []store.ActionConfig
	prFound := false
	for _, pr := range feat.PRs {
		if pr.URL == resolved.PR.URL {
			prActions, prFound = pr.Actions, true
			break
		}
	}
	if !prFound {
		return ActionMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	for _, have := range prActions {
		if have.Name == cfg.Name {
			if actionIdentityEqual(have, cfg) {
				r := actionMutationResult("pr", resolved.Feature, resolved.PR.URL, cfg)
				r.Noop = true
				return r, nil
			}
			return ActionMutationResult{}, actionExistsError("pr", cfg.Name, sortedActionNames(prActions))
		}
	}
	result := actionMutationResult("pr", resolved.Feature, resolved.PR.URL, cfg)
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
		added, noop, aerr := addActionOnEntry(prNode, "pr", cfg)
		if aerr != nil {
			return aerr
		}
		result = actionMutationResult("pr", resolved.Feature, resolved.PR.URL, added)
		result.Noop = noop
		return nil
	})
	if err != nil {
		return ActionMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemovePRAction(ref PRRef, name string) (ActionMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ActionMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ActionMutationResult{}, err
	}
	var result ActionMutationResult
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
		removed, rerr := removeActionOnEntry(prNode, "pr", name)
		if rerr != nil {
			return rerr
		}
		result = actionMutationResult("pr", resolved.Feature, resolved.PR.URL, removed)
		return nil
	})
	if err != nil {
		return ActionMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListPRActions(ref PRRef) (ActionsView, error) {
	// Effective set for the PR's row (on=pr actions, nearest wins).
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ActionsView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ActionsView{}, err
	}
	feat, _, found := findFeatureDecoded(tr, resolved.Feature)
	if !found {
		return ActionsView{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	var prActions []store.ActionConfig
	for _, pr := range feat.PRs {
		if pr.URL == resolved.PR.URL {
			prActions = pr.Actions
			break
		}
	}
	cfg, err := s.loadGlobalConfigLenient()
	if err != nil {
		return ActionsView{}, err
	}
	effective := EffectiveActions(cfg.Actions, feat.Actions, prActions, "pr")
	return ActionsView{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Actions: actionListEntries(effective)}, nil
}
