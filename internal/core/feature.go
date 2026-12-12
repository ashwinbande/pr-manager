package core

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Feature operations (SPEC sections 4.2, 10.2, 10.6).

// validateFeatureName trims and checks a feature name. Names are the
// feature identity (case-sensitive); leading/trailing whitespace is
// trimmed, embedded spaces and slashes are fine.
func validateFeatureName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", usageError("usage_error", "feature name must not be empty", "Pass a non-empty feature name, e.g. 'pr-manager feature create \"Entity resolution\"'")
	}
	if strings.ContainsAny(name, "\r\n\t") {
		return "", usageError("usage_error", fmt.Sprintf("invalid feature name %q: must not contain line breaks or tabs", name), "")
	}
	return name, nil
}

// ListFeatures returns features for `feature list`. Default hides
// archived features (the default tree does too, SPEC section 9.1);
// archivedOnly=true lists only archived features, so the union of the
// two calls covers everything. PR lists are omitted (PRCount only) —
// full reads are Task 7.
func (s *Service) ListFeatures(archivedOnly bool) ([]Feature, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return nil, err
	}
	out := []Feature{}
	for _, f := range tr.Features {
		if archivedOnly != f.Archived {
			continue
		}
		out = append(out, featureView(f, false))
	}
	return out, nil
}

// ShowFeature returns one feature (archived or not) with its PRs.
func (s *Service) ShowFeature(name string) (Feature, error) {
	if err := s.requireStore(); err != nil {
		return Feature{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return Feature{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return Feature{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return Feature{}, featureNotFoundError(name, tr)
	}
	view := featureView(f, true)
	// Additive vars/hooks views (A10, M3): vars at feature depth
	// (same shape as pr show's vars field), attached only when
	// global or feature vars exist; hooks likewise (list-hooks shape),
	// attached only when global or feature hooks exist. Var-free and
	// hook-free output is unchanged.
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return Feature{}, err
	}
	if hasAnyVars(cfg.Vars, f.Vars) {
		vv := buildVarsView("feature", "", name, cfg.Vars, f.Vars, nil)
		view.Vars = &vv
	}
	if hasAnyHooks(cfg.Hooks, f.Hooks) {
		hv := hooksView("feature", "", name, cfg.Hooks, f.Hooks, nil)
		view.Hooks = &hv
	}
	return view, nil
}

// CreateFeature creates a feature, optionally with an atomic set of
// PR URLs (SPEC section 10.2: all validate or none is added; unknown
// repos are auto-appended to config with a warning, section 4.1).
// Name uniqueness includes archived features: a colliding name is
// rejected exit 2, with an unarchive hint when the existing feature
// is archived (SPEC section 4.2).
func (s *Service) CreateFeature(name string, addURLs []string) (FeatureResult, error) {
	return s.CreateFeatureWithVars(name, addURLs, nil)
}

// CreateFeatureWithVars is CreateFeature with feature-level vars
// (SPEC-HOOKS-V2 §9, ticket A8): the assignments land on the new
// feature entry, collision-checked against the global set before
// anything is written. The URL add stays atomic as before.
// CreateFeatureOptions carries CreateFeatureWithOptions inputs.
// Stack is the explicit --stack value for --add URLs: nil =
// determine from base branches within the batch (default), 0 =
// force every added PR independent (stack 0), >=1 = insert the
// single added PR at that 1-based position (single-URL adds only;
// a new feature has no numbered PRs yet, so only 1 fits).
type CreateFeatureOptions struct {
	Vars  []VarAssignment
	Stack *int
}

func (s *Service) CreateFeatureWithOptions(name string, addURLs []string, opts CreateFeatureOptions) (FeatureResult, error) {
	return s.createFeature(name, addURLs, opts.Vars, opts.Stack)
}

func (s *Service) CreateFeatureWithVars(name string, addURLs []string, vars []VarAssignment) (FeatureResult, error) {
	return s.createFeature(name, addURLs, vars, nil)
}

func (s *Service) createFeature(name string, addURLs []string, vars []VarAssignment, stack *int) (FeatureResult, error) {
	if err := s.requireStore(); err != nil {
		return FeatureResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return FeatureResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return FeatureResult{}, err
	}
	if existing, _, ok := findFeatureDecoded(tr, name); ok {
		if existing.Archived {
			return FeatureResult{}, usageError("feature_exists",
				fmt.Sprintf("feature %q already exists and is archived", name),
				fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"' instead of creating a new one", name))
		}
		return FeatureResult{}, usageError("feature_exists",
			fmt.Sprintf("feature %q already exists", name),
			"Pick a different name, or use 'pr-manager feature show <name>'")
	}
	if err := ValidateVarAssignments(vars); err != nil {
		return FeatureResult{}, err
	}
	canonicals, repos, err := validateAddURLsAllowEmpty(tr, addURLs)
	if err != nil {
		return FeatureResult{}, err
	}
	{
		isNew := map[string]bool{}
		for _, u := range canonicals {
			isNew[u] = true
		}
		if err := validateExplicitStack(stack, canonicals, isNew, store.TrackingFeature{Name: name}); err != nil {
			return FeatureResult{}, err
		}
	}
	// Default determination within the create batch (URL order):
	// fetch each added PR's branches; sibling heads are the fetched
	// heads of PRs earlier in the batch.
	var fetched map[string]github.PR
	var heads map[string]string
	if stack == nil && len(canonicals) > 0 {
		fetched = s.fetchStackPRs(canonicals)
		heads = map[string]string{}
		for u, fp := range fetched {
			if fp.HeadRefName != "" {
				heads[u] = fp.HeadRefName
			}
		}
	}
	if len(vars) > 0 {
		global, gerr := s.loadGlobalVars()
		if gerr != nil {
			return FeatureResult{}, gerr
		}
		if err := checkVarCollisions(vars, global); err != nil {
			return FeatureResult{}, err
		}
	}
	warnings, err := func() ([]string, error) {
		if len(canonicals) == 0 {
			return nil, nil
		}
		_, warnings, err := s.ensureReposInConfig(repos)
		return warnings, err
	}()
	if err != nil {
		return FeatureResult{}, err
	}

	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		if existing, _, ok := findFeatureDecoded(fresh, name); ok {
			if existing.Archived {
				return usageError("feature_exists",
					fmt.Sprintf("feature %q already exists and is archived", name),
					fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"'", name))
			}
			return usageError("feature_exists", fmt.Sprintf("feature %q already exists", name), "")
		}
		if _, _, verr := validateAddURLsAllowEmpty(fresh, canonicals); verr != nil {
			return verr
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := newFeatureNode(name)
		for _, a := range vars {
			if err := setVarOnEntry(node, a, "tracking"); err != nil {
				return err
			}
		}
		for _, u := range canonicals {
			switch {
			case stack != nil && *stack == 0:
				if _, err := appendPRNodeAt(node, u, 0); err != nil {
					return err
				}
			case stack != nil:
				repo, _, _, rerr := ParsePRURL(u)
				if rerr != nil {
					return rerr
				}
				if _, err := insertPRNodeAtPosition(node, u, repo, *stack); err != nil {
					return err
				}
			default:
				if _, err := insertDeterminedPRNode(node, u, fetched, heads); err != nil {
					return err
				}
			}
		}
		unflow(seq)
		seq.Content = append(seq.Content, node)
		return nil
	})
	if err != nil {
		return FeatureResult{}, err
	}
	if len(canonicals) > 0 {
		s.SignalDaemon() // prompt first poll for the new PRs (see AddPRs)
	}

	tr2, err := s.loadTrackingDecoded()
	if err != nil {
		return FeatureResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr2, name)
	if !ok {
		return FeatureResult{}, usageError("feature_not_found", fmt.Sprintf("feature %q not found after create", name), "")
	}
	result := FeatureResult{Feature: featureView(f, true), Warnings: warnings}
	if len(vars) > 0 {
		result.VarsApplied = make([]string, 0, len(vars))
		for _, a := range vars {
			result.VarsApplied = append(result.VarsApplied, a.Key)
		}
	}
	return result, nil
}

// validateAddURLsAllowEmpty is validateAddURLs without the non-empty
// requirement (feature create may omit --add entirely).
func validateAddURLsAllowEmpty(tr store.Tracking, rawURLs []string) ([]string, []string, error) {
	if len(rawURLs) == 0 {
		return nil, nil, nil
	}
	return validateAddURLs(tr, rawURLs)
}

// ArchiveFeature archives a feature (SPEC section 10.6 confirm-gated).
// Idempotency choice: archiving an already-archived feature is a
// no-op (exit 0, noop) and needs no confirmation, since nothing
// changes; confirmation is only required to actually archive.
func (s *Service) ArchiveFeature(name string, confirmed bool) (FeatureResult, error) {
	if err := s.requireStore(); err != nil {
		return FeatureResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return FeatureResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return FeatureResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return FeatureResult{}, featureNotFoundError(name, tr)
	}
	if f.Archived {
		return FeatureResult{Feature: featureView(f, true), Noop: true}, nil
	}
	if !confirmed {
		return FeatureResult{}, confirmationError(
			fmt.Sprintf("archiving feature %q requires confirmation", name),
			"Pass --yes to archive it (non-interactive runs never prompt)")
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
		store.MappingSet(node, "archived", store.BoolNode(true))
		return nil
	})
	if err != nil {
		return FeatureResult{}, err
	}
	return s.showFeatureResult(name, false)
}

// UnarchiveFeature unarchives a feature. Idempotency choice:
// unarchiving a feature that is not archived is a no-op (exit 0).
// Unarchive is not confirm-gated (SPEC section 10.6).
func (s *Service) UnarchiveFeature(name string) (FeatureResult, error) {
	if err := s.requireStore(); err != nil {
		return FeatureResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return FeatureResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return FeatureResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return FeatureResult{}, featureNotFoundError(name, tr)
	}
	if !f.Archived {
		return FeatureResult{Feature: featureView(f, true), Noop: true}, nil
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
		store.MappingSet(node, "archived", store.BoolNode(false))
		return nil
	})
	if err != nil {
		return FeatureResult{}, err
	}
	return s.showFeatureResult(name, false)
}

func (s *Service) showFeatureResult(name string, noop bool) (FeatureResult, error) {
	view, err := s.ShowFeature(name)
	if err != nil {
		return FeatureResult{}, err
	}
	return FeatureResult{Feature: view, Noop: noop}, nil
}
