package core

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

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
	if av := actionsViewForRow("feature", name, "", cfg.Actions, f.Actions, nil, "feature"); av != nil {
		view.Actions = av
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
	// One-command extras (issue #4): JSON hooks/schedules and
	// manual marks for --add PRs, applied in the same transaction.
	// On an existing feature these merge as an upsert (new items
	// only; strict duplicates per one_command.go).
	Hooks        []HookSpec
	Schedules    []ScheduleSpec
	SelfReviewed bool
	SnoozeFor    *time.Duration
	SnoozeUntil  *time.Time
	// OnMerged is the issue #9 merged-PR handling: "" = leave
	// unchanged (new feature: keep default), else keep|remove.
	// On an existing feature it sets/changes the value.
	OnMerged string
	// Icon/Color are the issue #17 decorations; issue #28 adds
	// random assignment on NEW-feature create only: "" on a new
	// feature picks a random pool icon / preset color (color
	// excluding the top two features' colors), while "" on an
	// upsert leaves the stored values unchanged. Explicit values
	// always win and are never randomized. Icon must be one emoji
	// grapheme; Color a preset name from store.FeatureColorNames.
	// Creation-time only: a value that differs from an existing
	// feature's stored value is rejected (change by hand edit).
	Icon  string
	Color string
	// WithDefaults opts into the issue #11 defaults-template
	// copy onto each --add PR (pr scope; see AddPRsOptions).
	// Only the CLI layer sets it.
	WithDefaults bool
}

func (s *Service) CreateFeatureWithOptions(name string, addURLs []string, opts CreateFeatureOptions) (FeatureResult, error) {
	return s.createFeature(name, addURLs, opts)
}

func (s *Service) CreateFeatureWithVars(name string, addURLs []string, vars []VarAssignment) (FeatureResult, error) {
	return s.createFeature(name, addURLs, CreateFeatureOptions{Vars: vars})
}

func (s *Service) createFeature(name string, addURLs []string, opts CreateFeatureOptions) (FeatureResult, error) {
	vars := opts.Vars
	stack := opts.Stack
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
	// Upsert (issue #4): an existing, non-archived feature merges
	// the requested vars/hooks/schedules/PRs instead of erroring.
	// Archived features still reject, exactly as before.
	existingFeature, _, foundExisting := findFeatureDecoded(tr, name)
	if foundExisting && existingFeature.Archived {
		return FeatureResult{}, usageError("feature_exists",
			fmt.Sprintf("feature %q already exists and is archived", name),
			fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"' instead of creating a new one", name))
	}
	if err := ValidateVarAssignments(vars); err != nil {
		return FeatureResult{}, err
	}
	if !store.ValidOnMerged(opts.OnMerged) {
		return FeatureResult{}, usageError("usage_error",
			fmt.Sprintf("invalid on_merged %q (want keep or remove)", opts.OnMerged),
			"Pass --on-merged keep or --on-merged remove")
	}
	if !store.ValidIcon(opts.Icon) {
		return FeatureResult{}, usageError("usage_error",
			fmt.Sprintf("invalid icon %q: want a single emoji grapheme (e.g. \"🚀\")", opts.Icon),
			"Pass one emoji, e.g. --icon \"🚀\" (no preset list; edit tracking.yaml to remove it)")
	}
	if !store.ValidColor(opts.Color) {
		return FeatureResult{}, usageError("usage_error",
			fmt.Sprintf("invalid color %q (want one of: %s; no hex)", opts.Color, strings.Join(store.FeatureColorNames, ", ")),
			"Pass --color with a preset name")
	}
	// Issue #17: icon/color are set at creation only; changing them
	// afterwards is a tracking.yaml hand edit (no CLI update path).
	// Re-passing the stored value on an upsert stays a noop.
	if foundExisting {
		if opts.Icon != "" && strings.TrimSpace(opts.Icon) != strings.TrimSpace(existingFeature.Icon) {
			return FeatureResult{}, usageError("usage_error",
				fmt.Sprintf("feature %q already exists with a different icon (want %q or a hand edit)", name, strings.TrimSpace(existingFeature.Icon)),
				"Edit the icon: line in tracking.yaml to change it")
		}
		if opts.Color != "" && opts.Color != existingFeature.Color {
			return FeatureResult{}, usageError("usage_error",
				fmt.Sprintf("feature %q already exists with a different color (want %q or a hand edit)", name, existingFeature.Color),
				"Edit the color: line in tracking.yaml to change it")
		}
	}
	preparedHooks, err := prepareHookSpecs(opts.Hooks, "feature")
	if err != nil {
		return FeatureResult{}, err
	}
	preparedSchedules, err := prepareScheduleSpecs(opts.Schedules, "feature")
	if err != nil {
		return FeatureResult{}, err
	}
	nowMark := s.now()
	snoozeUntil, err := resolveSnoozeUntil(opts.SnoozeFor, opts.SnoozeUntil, nowMark)
	if err != nil {
		return FeatureResult{}, err
	}
	canonicals, repos, err := validateAddURLsAllowEmpty(tr, addURLs)
	if err != nil {
		return FeatureResult{}, err
	}
	// Issue #11 defaults copy (CLI opt-in only): with --add PRs,
	// load and strictly validate the template before any write.
	var tmpl *defaultsTemplate
	if opts.WithDefaults && len(canonicals) > 0 {
		tmpl, err = s.loadDefaultsTemplate()
		if err != nil {
			return FeatureResult{}, err
		}
	}
	defaultsActive := tmpl.active()
	// PR-scope extras and marks stamp --add PRs; with no --add
	// there is nothing to apply them to (review M1: never drop
	// them silently behind exit 0).
	if len(canonicals) == 0 {
		for _, h := range preparedHooks {
			if h.Scope == "pr" {
				return FeatureResult{}, usageError("usage_error",
					"pr-scope hooks on feature create need --add PRs",
					"Pass --add <url>... or use \"scope\":\"feature\"")
			}
		}
		for _, s := range preparedSchedules {
			if s.Scope == "pr" {
				return FeatureResult{}, usageError("usage_error",
					"pr-scope schedules on feature create need --add PRs",
					"Pass --add <url>... or use \"scope\":\"feature\"")
			}
		}
		if opts.SelfReviewed || snoozeUntil != nil {
			return FeatureResult{}, usageError("usage_error",
				"--self-reviewed/--snooze on feature create need --add PRs",
				"Pass --add <url>... to stamp the marks on")
		}
	}
	{
		isNew := map[string]bool{}
		for _, u := range canonicals {
			isNew[u] = true
		}
		stackTarget := store.TrackingFeature{Name: name}
		if foundExisting {
			stackTarget = existingFeature
		}
		if err := validateExplicitStack(stack, canonicals, isNew, stackTarget); err != nil {
			return FeatureResult{}, err
		}
	}
	// Default determination within the create batch (URL order):
	// fetch each added PR's branches; sibling heads are the fetched
	// heads of PRs earlier in the batch, plus (upsert) the existing
	// feature PRs' snapshot heads.
	var fetched map[string]github.PR
	var heads map[string]string
	if stack == nil && len(canonicals) > 0 {
		fetched = s.fetchStackPRs(canonicals)
		heads = map[string]string{}
		if foundExisting {
			for u, h := range s.siblingHeads(existingFeature.PRs) {
				heads[u] = h
			}
		}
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
		if foundExisting {
			if err := checkDuplicateVarKeys(vars, existingFeature.Vars); err != nil {
				return FeatureResult{}, err
			}
			if err := checkVarCollisions(vars, global, existingFeature.Vars); err != nil {
				return FeatureResult{}, err
			}
		} else if err := checkVarCollisions(vars, global); err != nil {
			return FeatureResult{}, err
		}
	}
	if foundExisting {
		if err := checkPreparedHookDuplicates("feature", existingFeature.Hooks, preparedHooks); err != nil {
			return FeatureResult{}, err
		}
		if err := checkPreparedScheduleDuplicates("feature", existingFeature.Schedules, preparedSchedules); err != nil {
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

	explicitVarKeys := map[string]bool{}
	for _, a := range vars {
		explicitVarKeys[a.Key] = true
	}
	var defaultsReport map[string]*DefaultsApplied
	err = s.updateTracking(func(doc *yaml.Node) error {
		defaultsReport = nil
		if defaultsActive {
			defaultsReport = map[string]*DefaultsApplied{}
		}
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		// Fresh-decode upsert decision: an existing feature node is
		// merged into; a missing one is created below. Archived
		// features reject either way. All duplicate checks re-run
		// against the fresh decode (hand-edit race).
		freshFeature, _, freshFound := findFeatureDecoded(fresh, name)
		if freshFound && freshFeature.Archived {
			return usageError("feature_exists",
				fmt.Sprintf("feature %q already exists and is archived", name),
				fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"'", name))
		}
		if _, _, verr := validateAddURLsAllowEmpty(fresh, canonicals); verr != nil {
			return verr
		}
		if freshFound {
			if opts.Icon != "" && strings.TrimSpace(opts.Icon) != strings.TrimSpace(freshFeature.Icon) {
				return usageError("usage_error",
					fmt.Sprintf("feature %q already exists with a different icon (want %q or a hand edit)", name, strings.TrimSpace(freshFeature.Icon)),
					"Edit the icon: line in tracking.yaml to change it")
			}
			if opts.Color != "" && opts.Color != freshFeature.Color {
				return usageError("usage_error",
					fmt.Sprintf("feature %q already exists with a different color (want %q or a hand edit)", name, freshFeature.Color),
					"Edit the color: line in tracking.yaml to change it")
			}
			if err := checkDuplicateVarKeys(vars, freshFeature.Vars); err != nil {
				return err
			}
			if err := checkPreparedHookDuplicates("feature", freshFeature.Hooks, preparedHooks); err != nil {
				return err
			}
			if err := checkPreparedScheduleDuplicates("feature", freshFeature.Schedules, preparedSchedules); err != nil {
				return err
			}
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		var node *yaml.Node
		if freshFound {
			node = findFeatureNode(seq, name)
			if node == nil {
				return featureNotFoundError(name, fresh)
			}
		} else {
			node = newFeatureNode(name)
		}
		if opts.OnMerged != "" {
			store.MappingSet(node, "on_merged", store.StringNode(opts.OnMerged))
		}
		// Issue #28: a NEW feature (fresh decode, inside the lock)
		// with an omitted flag gets a random icon/color in this
		// same transaction; an upsert never randomizes ("" = keep
		// stored). The color pick sees the fresh feature order.
		effectiveIcon, effectiveColor := opts.Icon, opts.Color
		if !freshFound {
			if effectiveIcon == "" {
				effectiveIcon = store.RandomFeatureIcon(rand.IntN)
			}
			if effectiveColor == "" {
				effectiveColor = store.RandomFeatureColor(store.TopTwoFeatureColors(fresh.Features), rand.IntN)
			}
		}
		if effectiveIcon != "" {
			store.MappingSet(node, "icon", store.StringNode(strings.TrimSpace(effectiveIcon)))
		}
		if effectiveColor != "" {
			store.MappingSet(node, "color", store.StringNode(effectiveColor))
		}
		for _, a := range vars {
			if err := setVarOnEntry(node, a, "tracking"); err != nil {
				return err
			}
		}
		if err := applyPreparedHooks(node, "feature", preparedHooks); err != nil {
			return err
		}
		if err := applyPreparedSchedules(node, "feature", preparedSchedules); err != nil {
			return err
		}
		for _, u := range canonicals {
			var prNode *yaml.Node
			switch {
			case stack != nil && *stack == 0:
				prNode, err = appendPRNodeAt(node, u, 0)
			case stack != nil:
				var repo string
				repo, _, _, rerr := ParsePRURL(u)
				if rerr != nil {
					return rerr
				}
				prNode, err = insertPRNodeAtPosition(node, u, repo, *stack)
			default:
				prNode, err = insertDeterminedPRNode(node, u, fetched, heads)
			}
			if err != nil {
				return err
			}
			if err := applyPreparedHooks(prNode, "pr", preparedHooks); err != nil {
				return err
			}
			if err := applyPreparedSchedules(prNode, "pr", preparedSchedules); err != nil {
				return err
			}
			applyPRMarks(prNode, opts.SelfReviewed, snoozeUntil, nowMark)
			// Issue #11 defaults copy at pr scope on each added
			// PR (never the feature entry), explicit feature
			// vars suppress same-key defaults vars.
			if defaultsActive {
				applied, derr := applyDefaultsToPRNode(prNode, tmpl, preparedHooks, preparedSchedules, explicitVarKeys, []store.VarMap{tmpl.cfg.Vars, freshFeature.Vars, assignmentsMap(vars)}, opts.SelfReviewed, opts.SnoozeFor != nil || opts.SnoozeUntil != nil, nowMark)
				if derr != nil {
					return derr
				}
				defaultsReport[u] = applied
			}
		}
		if !freshFound {
			unflow(seq)
			seq.Content = append(seq.Content, node)
		}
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
	result := FeatureResult{Feature: featureView(f, true), Warnings: warnings, DefaultsApplied: defaultsReport}
	// Upsert no-op: feature already existed and nothing was asked
	// to be added or stored.
	onMergedChanged := opts.OnMerged != "" && (!foundExisting || (existingFeature.OnMerged != opts.OnMerged && !(opts.OnMerged == store.OnMergedKeep && existingFeature.OnMerged == "")))
	iconChanged := opts.Icon != "" && (!foundExisting || strings.TrimSpace(opts.Icon) != strings.TrimSpace(existingFeature.Icon))
	colorChanged := opts.Color != "" && (!foundExisting || opts.Color != existingFeature.Color)
	if foundExisting && len(canonicals) == 0 && len(vars) == 0 && len(preparedHooks) == 0 && len(preparedSchedules) == 0 && !opts.SelfReviewed && snoozeUntil == nil && !onMergedChanged && !iconChanged && !colorChanged {
		result.Noop = true
	}
	if len(preparedHooks) > 0 {
		result.HooksApplied = hookAppliedList(tr2, name, canonicals, preparedHooks)
	}
	if len(preparedSchedules) > 0 {
		result.SchedulesApplied = scheduleAppliedList(tr2, name, canonicals, preparedSchedules)
	}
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

// SetOnMerged sets a feature's merged-PR handling (issue #9):
// keep (default) or remove. Setting the current effective value
// is a no-op. Archived features reject, like other mutations.
func (s *Service) SetOnMerged(name, value string) (FeatureResult, error) {
	if err := s.requireStore(); err != nil {
		return FeatureResult{}, err
	}
	if value != store.OnMergedKeep && value != store.OnMergedRemove {
		return FeatureResult{}, usageError("usage_error",
			fmt.Sprintf("invalid on_merged %q (want keep or remove)", value),
			"Pass keep or remove, e.g. 'pr-manager feature set-on-merged \"X\" remove'")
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
		return FeatureResult{}, usageError("feature_archived",
			fmt.Sprintf("feature %q is archived", name),
			fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"' first", name))
	}
	// Noop only when the raw stored value already means `value`
	// (absent = keep). A hand-edited invalid value resolves to
	// keep but must be repaired by an explicit keep write, not
	// reported noop while the file stays invalid.
	if f.OnMerged == value || (value == store.OnMergedKeep && f.OnMerged == "") {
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
		store.MappingSet(node, "on_merged", store.StringNode(value))
		return nil
	})
	if err != nil {
		return FeatureResult{}, err
	}
	return s.showFeatureResult(name, false)
}

// errMoveAtEdge aborts a MoveFeature mutation that raced to the
// visible edge after the pre-lock check (review round 2, m4): the
// store writes nothing on a mutate error, so the result is an
// honest Noop with the file untouched.
var errMoveAtEdge = errors.New("move at visible edge: nothing to swap")

// moveTargetIndex is the nearest neighbour of features[idx] in the
// delta direction with the same archived flag (issue #17 review):
// the TUI sees only non-archived features, so a move must swap with
// the nearest VISIBLE neighbour — archived entries between them
// stay put. -1 = edge (no visible neighbour).
func moveTargetIndex(features []store.TrackingFeature, idx, delta int) int {
	for i := idx + delta; i >= 0 && i < len(features); i += delta {
		if features[i].Archived == features[idx].Archived {
			return i
		}
	}
	return -1
}

// MoveFeature swaps a feature one visible step up (-1) or down (+1)
// in the persisted tracking sequence (issue #17) and saves
// immediately — the features list order in tracking.yaml IS the
// sequence, so `feature list` and the TUI read the same order. No
// absolute order numbers. At either visible edge the move is a
// no-op (exit 0, Noop).
func (s *Service) MoveFeature(name string, delta int) (FeatureResult, error) {
	if delta != -1 && delta != 1 {
		return FeatureResult{}, usageError("usage_error",
			fmt.Sprintf("invalid move delta %d (want -1 or 1)", delta), "")
	}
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
	f, idx, ok := findFeatureDecoded(tr, name)
	if !ok {
		return FeatureResult{}, featureNotFoundError(name, tr)
	}
	if moveTargetIndex(tr.Features, idx, delta) < 0 {
		return FeatureResult{Feature: featureView(f, true), Noop: true}, nil
	}
	swapped := false
	err = s.updateTracking(func(doc *yaml.Node) error {
		swapped = false
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		// Fresh decode inside the lock (hand-edit race): recompute
		// the visible neighbour there, then swap the two feature
		// NODES in the sequence (archived nodes between stay put).
		// Positions are DECODED INDICES, not names (review round 2
		// M1): strict decode yields features in sequence order, so
		// seq.Content[i] is fresh.Features[i] — name-keyed lookup
		// breaks on duplicate names (last-wins self-swap) and on
		// alias name nodes (raw .Value is the anchor name).
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		_, freshIdx, freshFound := findFeatureDecoded(fresh, name)
		if !freshFound {
			return featureNotFoundError(name, fresh)
		}
		target := moveTargetIndex(fresh.Features, freshIdx, delta)
		if target < 0 {
			// Raced to the visible edge: abort the mutation so
			// NOTHING is written (no completion-only save).
			return errMoveAtEdge
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		if len(seq.Content) != len(fresh.Features) {
			return usageError("tracking_invalid",
				fmt.Sprintf("tracking.yaml: %d feature entries in the list but %d decoded; nothing was written", len(seq.Content), len(fresh.Features)),
				"Fix the YAML in tracking.yaml")
		}
		// An alias name node (`name: *nm`) can only encode AFTER
		// its anchor entry; swapping it above the anchor would
		// produce an unencodable document. Materialize alias name
		// nodes on the two swapped entries to plain scalars first
		// (same decoded value).
		for _, pos := range []int{freshIdx, target} {
			item := seq.Content[pos]
			if nn := store.MappingGet(item, "name"); nn != nil && nn.Kind == yaml.AliasNode && nn.Alias != nil {
				store.MappingSet(item, "name", store.StringNode(nn.Alias.Value))
			}
		}
		seq.Content[freshIdx], seq.Content[target] = seq.Content[target], seq.Content[freshIdx]
		swapped = true
		return nil
	})
	if errors.Is(err, errMoveAtEdge) {
		return FeatureResult{Feature: featureView(f, true), Noop: true}, nil
	}
	if err != nil {
		return FeatureResult{}, err
	}
	if !swapped {
		return FeatureResult{Feature: featureView(f, true), Noop: true}, nil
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
