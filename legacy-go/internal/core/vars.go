package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/config"
	"pr-manager/internal/store"
)

// Per-entry and global vars management (SPEC-HOOKS-V2 §9 vars block,
// ticket A8). Vars live in `vars:` maps at global (config.yaml),
// feature, and PR level; nearer scopes win per key (§3). Every write
// goes through the YAML node tree (updateTracking / UpdateConfig), so
// owner comments and key order inside a vars block survive; a vars
// block created on an entry without one is reordered into registry
// position by the completer on save (internal/store/schema.go
// TrackingPRFields/TrackingFeatureFields).
//
// Choices where the spec leaves room (pinned by tests):
//   - --as-list splits on "," with strings.Split and keeps EVERY
//     segment, including empty ones: "a," -> ["a", ""], "" -> [""].
//     Rendering a sequence joins with ",", so empties round-trip as
//     consecutive/trailing commas (§7 null-element rule).
//   - Secret-looking keys (§7 warn list) are allowed silently here;
//     `config validate` carries the warning. Set-var adds no warning
//     field to its output.
//   - Env-collision rejection: a new key is rejected (exit 2) when
//     the merged effective set for the target entry (including the
//     new assignments) contains a DIFFERENT literal key normalising
//     to the same PR_MANAGER_VAR_* name. Collisions not involving a
//     new key are left for validate/poll-time handling.

// VarAssignment is one key=value pair to store: a scalar string, or a
// string list when AsList is set (List holds the comma-split segments).
type VarAssignment struct {
	Key    string
	AsList bool
	Scalar string
	List   []string
}

// VarFlagInput is one raw --var / --as-list flag occurrence in
// command-line order: Raw is the "k=v" text after the flag.
type VarFlagInput struct {
	Raw    string
	AsList bool
}

// NewVarAssignment validates and builds one assignment: key charset
// [A-Za-z0-9_-]+ (§2.2), and the rendered value must fit the 128 KiB
// per-var cap (store.MaxVarRenderBytes, enforced by the shared
// renderer). For AsList the raw value is split on "," keeping every
// segment (see package comment).
func NewVarAssignment(key, rawValue string, asList bool) (VarAssignment, error) {
	if !config.IsValidVarKey(key) {
		return VarAssignment{}, usageError("invalid_var_key",
			fmt.Sprintf("invalid var key %q (want [A-Za-z0-9_-]+)", key),
			"Use letters, digits, '_' or '-' in var keys")
	}
	a := VarAssignment{Key: key, AsList: asList}
	if asList {
		a.List = strings.Split(rawValue, ",")
	} else {
		a.Scalar = rawValue
	}
	if err := a.validate(); err != nil {
		return VarAssignment{}, err
	}
	return a, nil
}

// ParseVarAssignments validates an ordered set of --var/--as-list
// occurrences. A repeated literal key in one invocation is exit 2.
func ParseVarAssignments(inputs []VarFlagInput) ([]VarAssignment, error) {
	out := make([]VarAssignment, 0, len(inputs))
	seen := map[string]bool{}
	for _, in := range inputs {
		key, value, ok := strings.Cut(in.Raw, "=")
		if !ok {
			return nil, usageError("invalid_var",
				fmt.Sprintf("var %q is not in k=v form", in.Raw),
				"Pass --var k=v (or --as-list k=a,b)")
		}
		if seen[key] {
			return nil, usageError("invalid_var",
				fmt.Sprintf("var %q given more than once", key),
				"Pass each var key once per invocation")
		}
		seen[key] = true
		a, err := NewVarAssignment(key, value, in.AsList)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// validate checks one assignment built directly (not via
// NewVarAssignment): charset plus the rendered size cap.
func (a VarAssignment) validate() error {
	if !config.IsValidVarKey(a.Key) {
		return usageError("invalid_var_key",
			fmt.Sprintf("invalid var key %q (want [A-Za-z0-9_-]+)", a.Key),
			"Use letters, digits, '_' or '-' in var keys")
	}
	rendered, err := store.RenderVarValue(a.Node())
	if err != nil {
		return usageError("invalid_var",
			fmt.Sprintf("var %q: %v", a.Key, err),
			"Keep each rendered var value at or under 128 KiB")
	}
	if len(rendered) > store.MaxVarRenderBytes {
		return usageError("invalid_var",
			fmt.Sprintf("var %q rendered value is %d bytes, over the 128 KiB cap", a.Key, len(rendered)),
			"Keep each rendered var value at or under 128 KiB")
	}
	return nil
}

// ValidateVarAssignments rejects duplicate literal keys and any
// assignment failing validate. Used by the AddPRs/CreateFeature
// WithVars entry points so direct core callers get the same bars as
// the CLI flag parser.
func ValidateVarAssignments(assignments []VarAssignment) error {
	seen := map[string]bool{}
	for _, a := range assignments {
		if seen[a.Key] {
			return usageError("invalid_var",
				fmt.Sprintf("var %q given more than once", a.Key),
				"Pass each var key once per invocation")
		}
		seen[a.Key] = true
		if err := a.validate(); err != nil {
			return err
		}
	}
	return nil
}

// Node builds a fresh YAML value node for the assignment: a !!str
// scalar (yaml encodes ambiguous text like "007" quoted, so the
// value stays a string), or a sequence of !!str element nodes for
// --as-list. A fresh node per call: one node's comments/identity
// must never be shared between two entries.
func (a VarAssignment) Node() *yaml.Node {
	if a.AsList {
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, elem := range a.List {
			seq.Content = append(seq.Content, store.StringNode(elem))
		}
		return seq
	}
	return store.StringNode(a.Scalar)
}

// ValueAny is the assignment as a JSON value: the scalar string, or
// []string for a list.
func (a VarAssignment) ValueAny() any {
	if a.AsList {
		out := make([]string, len(a.List))
		copy(out, a.List)
		return out
	}
	return a.Scalar
}

// assignmentsMap builds the VarMap of a set of assignments (fresh
// nodes suitable for collision checks / merging).
func assignmentsMap(assignments []VarAssignment) store.VarMap {
	if len(assignments) == 0 {
		return nil
	}
	out := make(store.VarMap, len(assignments))
	for _, a := range assignments {
		out[a.Key] = a.Node()
	}
	return out
}

// checkVarCollisions rejects any new key whose normalised env name
// collides with a different literal key in the merged effective set
// (existing scopes merged with the new assignments). See the package
// comment for the exact rule.
func checkVarCollisions(assignments []VarAssignment, scopes ...store.VarMap) error {
	if len(assignments) == 0 {
		return nil
	}
	merged := config.MergeVars(append(append([]store.VarMap{}, scopes...), assignmentsMap(assignments))...)
	for _, a := range assignments {
		env := config.VarEnvName(a.Key)
		for key := range merged {
			if key != a.Key && config.VarEnvName(key) == env {
				return usageError("var_env_collision",
					fmt.Sprintf("var key %q collides with %q: both normalise to env name %s", a.Key, key, env),
					"Rename one key so each var has a unique env name in the effective set")
			}
		}
	}
	return nil
}

// varNodeToAny converts a verbatim var value node to a JSON value:
// scalars keep their verbatim text as a string (null -> nil),
// sequences become []any, mappings map[string]any. Aliases unwrap to
// their target. A cyclic alias chain (a var node that contains an
// alias to itself) converts the revisited branch to nil instead of
// recursing forever (SPEC-ACTIONS T2: the hooks-test precedence
// path reaches this view builder via ShowPR).
func varNodeToAny(node *yaml.Node) any {
	return varNodeToAnySeen(node, map[*yaml.Node]bool{})
}

func varNodeToAnySeen(node *yaml.Node, seen map[*yaml.Node]bool) any {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if node == nil {
		return nil
	}
	if seen[node] {
		return nil
	}
	seen[node] = true
	defer delete(seen, node)
	switch node.Kind {
	case yaml.MappingNode:
		out := make(map[string]any, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			out[node.Content[i].Value] = varNodeToAnySeen(node.Content[i+1], seen)
		}
		return out
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, elem := range node.Content {
			out = append(out, varNodeToAnySeen(elem, seen))
		}
		return out
	default:
		if node.Tag == "!!null" {
			return nil
		}
		return node.Value
	}
}

func varMapToAny(vars store.VarMap) map[string]any {
	out := make(map[string]any, len(vars))
	for key, node := range vars {
		out[key] = varNodeToAny(node)
	}
	return out
}

// varNodesEqual reports whether two var value nodes carry the same
// value for same-value noop purposes: sequences compare element-wise,
// scalars compare verbatim text (a hand-written int 007 and a stored
// string "007" render identically, so they are the same value here).
func varNodesEqual(a, b *yaml.Node) bool {
	for a != nil && a.Kind == yaml.AliasNode && a.Alias != nil {
		a = a.Alias
	}
	for b != nil && b.Kind == yaml.AliasNode && b.Alias != nil {
		b = b.Alias
	}
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind == yaml.SequenceNode || b.Kind == yaml.SequenceNode {
		if a.Kind != yaml.SequenceNode || b.Kind != yaml.SequenceNode || len(a.Content) != len(b.Content) {
			return false
		}
		for i := range a.Content {
			if !varNodesEqual(a.Content[i], b.Content[i]) {
				return false
			}
		}
		return true
	}
	if a.Kind == yaml.MappingNode || b.Kind == yaml.MappingNode {
		ra, ea := store.RenderVarValue(a)
		rb, eb := store.RenderVarValue(b)
		return ea == nil && eb == nil && ra == rb
	}
	aNull, bNull := a.Tag == "!!null", b.Tag == "!!null"
	if aNull || bNull {
		return aNull && bNull
	}
	return a.Value == b.Value
}

// --- Views --------------------------------------------------------------------

// VarsView is the list-vars output (and the additive `vars` field of
// pr show): per-scope maps plus the cumulative effective columns
// (G, G+F, G+F+P per §3) and, per key in the broadest effective set,
// the winning scope. MarshalJSON emits every column at or above the
// view's scope depth ({} when empty) and omits deeper columns, so
// the shape is stable per command.
type VarsView struct {
	Scope            string            `json:"scope,omitempty"` // global|feature|pr
	URL              string            `json:"url,omitempty"`
	Feature          string            `json:"feature,omitempty"`
	Global           map[string]any    `json:"global"`
	FeatureVars      map[string]any    `json:"feature_vars,omitempty"`
	PRVars           map[string]any    `json:"pr_vars,omitempty"`
	EffectiveGlobal  map[string]any    `json:"effective_global"`
	EffectiveFeature map[string]any    `json:"effective_feature,omitempty"`
	EffectivePR      map[string]any    `json:"effective_pr,omitempty"`
	Sources          map[string]string `json:"sources,omitempty"`
}

// MarshalJSON renders the per-scope columns for this view's depth:
// global always; feature columns for feature/pr scopes; pr columns
// for pr scope. Relevant empty maps emit {} (never omitted/null).
func (v VarsView) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	if v.Scope != "" {
		out["scope"] = v.Scope
	}
	if v.URL != "" {
		out["url"] = v.URL
	}
	if v.Feature != "" {
		out["feature"] = v.Feature
	}
	orEmpty := func(m map[string]any) map[string]any {
		if m == nil {
			return map[string]any{}
		}
		return m
	}
	out["global"] = orEmpty(v.Global)
	out["effective_global"] = orEmpty(v.EffectiveGlobal)
	if v.Scope == "feature" || v.Scope == "pr" {
		out["feature_vars"] = orEmpty(v.FeatureVars)
		out["effective_feature"] = orEmpty(v.EffectiveFeature)
	}
	if v.Scope == "pr" {
		out["pr_vars"] = orEmpty(v.PRVars)
		out["effective_pr"] = orEmpty(v.EffectivePR)
	}
	if v.Sources != nil {
		out["sources"] = v.Sources
	}
	return json.Marshal(out)
}

// VarMutationResult is the outcome of one set-var / unset-var.
type VarMutationResult struct {
	Scope   string `json:"scope"` // global|feature|pr
	Feature string `json:"feature,omitempty"`
	URL     string `json:"url,omitempty"`
	Key     string `json:"key"`
	Value   any    `json:"value"` // always present: null on unset, "" for an empty scalar set
	Noop    bool   `json:"noop,omitempty"`
}

func buildVarsView(scope, url, feature string, global, featureVars, prVars store.VarMap) VarsView {
	view := VarsView{
		Scope:           scope,
		URL:             url,
		Feature:         feature,
		Global:          varMapToAny(global),
		EffectiveGlobal: varMapToAny(global),
	}
	sources := map[string]string{}
	for key := range global {
		sources[key] = "global"
	}
	if scope == "feature" || scope == "pr" {
		view.FeatureVars = varMapToAny(featureVars)
		merged := config.MergeVars(global, featureVars)
		view.EffectiveFeature = varMapToAny(merged)
		for key := range featureVars {
			sources[key] = "feature"
		}
	}
	if scope == "pr" {
		view.PRVars = varMapToAny(prVars)
		merged := config.MergeVars(global, featureVars, prVars)
		view.EffectivePR = varMapToAny(merged)
		for key := range prVars {
			sources[key] = "pr"
		}
	}
	view.Sources = sources
	return view
}

// hasAnyVars reports whether any scope map is non-empty.
func hasAnyVars(maps ...store.VarMap) bool {
	for _, m := range maps {
		if len(m) > 0 {
			return true
		}
	}
	return false
}

// --- Node-tree vars-block helpers ----------------------------------------------

// varsBlockOf returns the entry's vars mapping node, or nil when the
// entry has no usable block (absent or null). A non-mapping block is
// an exit-2 tracking/config-invalid error naming the file kind.
func varsBlockOf(entry *yaml.Node, fileKind string) (*yaml.Node, error) {
	node := store.MappingGet(entry, "vars")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: vars must be a mapping", fileKind),
			fmt.Sprintf("Fix the vars block in %s.yaml; nothing was written", fileKind))
	}
	return node, nil
}

// ensureVarsBlock returns the entry's vars mapping, creating and
// attaching an empty one (at the end of the entry; the completer
// reorders it to registry position on tracking saves) when absent.
func ensureVarsBlock(entry *yaml.Node, fileKind string) (*yaml.Node, error) {
	block, err := varsBlockOf(entry, fileKind)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(entry, "vars", block)
	return block, nil
}

// setVarOnEntry stores one assignment in entry's vars block via
// MappingSet: an existing key keeps its position and comments
// (MappingSet preserves them), a new key appends at the block end.
func setVarOnEntry(entry *yaml.Node, a VarAssignment, fileKind string) error {
	block, err := ensureVarsBlock(entry, fileKind)
	if err != nil {
		return err
	}
	store.MappingSet(block, a.Key, a.Node())
	return nil
}

// unsetVarOnEntry removes key from entry's vars block. Removing the
// last var deletes the whole `vars:` key (never an empty block).
// Reports whether the key was present.
func unsetVarOnEntry(entry *yaml.Node, key, fileKind string) (bool, error) {
	block, err := varsBlockOf(entry, fileKind)
	if err != nil {
		return false, err
	}
	if block == nil || store.MappingGet(block, key) == nil {
		return false, nil
	}
	store.MappingDelete(block, key)
	if len(block.Content) == 0 {
		store.MappingDelete(entry, "vars")
	}
	return true, nil
}

// --- Loading -------------------------------------------------------------------

// loadGlobalVars reads config.yaml's global vars. A missing config
// reads as no global vars.
func (s *Service) loadGlobalVars() (store.VarMap, error) {
	f, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	cfg, err := store.DecodeConfig(f)
	if err != nil {
		return nil, err
	}
	return cfg.Vars, nil
}

func trackedPRVars(tr store.Tracking, featureName, canonicalURL string) (store.VarMap, store.VarMap, bool) {
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return nil, nil, false
	}
	for _, pr := range f.PRs {
		if _, _, canon, err := ParsePRURL(pr.URL); err == nil && canon == canonicalURL {
			return f.Vars, pr.Vars, true
		}
		if pr.URL == canonicalURL {
			return f.Vars, pr.Vars, true
		}
	}
	return f.Vars, nil, false
}

// --- PR vars -------------------------------------------------------------------
//
// SetPRVar stores one var on a tracked PR (set-var semantics: an
// existing key is replaced in place; the same value again is a noop
// exit 0 with no write — checked before collisions, §9). A changed
// value is collision-checked against the merged G+F+P effective set
// including the new value.
func (s *Service) SetPRVar(ref PRRef, a VarAssignment) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	if err := a.validate(); err != nil {
		return VarMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return VarMutationResult{}, err
	}
	global, err := s.loadGlobalVars()
	if err != nil {
		return VarMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return VarMutationResult{}, err
	}
	featureVars, prVars, ok := trackedPRVars(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return VarMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	result := VarMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Key: a.Key, Value: a.ValueAny()}
	// Same-value noop (§9) precedes the collision check: re-setting
	// the identical value is exit 0 even if a hand-written neighbour
	// key collides on env name.
	if existing, present := prVars[a.Key]; present && varNodesEqual(existing, a.Node()) {
		result.Noop = true
		return result, nil
	}
	if err := checkVarCollisions([]VarAssignment{a}, global, featureVars, prVars); err != nil {
		return VarMutationResult{}, err
	}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		ff, pp, found := trackedPRVars(fresh, resolved.Feature, resolved.PR.URL)
		if !found {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		if err := checkVarCollisions([]VarAssignment{a}, global, ff, pp); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		return setVarOnEntry(prNode, a, "tracking")
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// UnsetPRVar removes one var from a tracked PR. A missing key (or no
// vars block) is a noop exit 0 with no write.
func (s *Service) UnsetPRVar(ref PRRef, key string) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return VarMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return VarMutationResult{}, err
	}
	_, prVars, ok := trackedPRVars(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return VarMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	result := VarMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Key: key}
	if _, present := prVars[key]; !present {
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
		_, err = unsetVarOnEntry(prNode, key, "tracking")
		return err
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// ListPRVars returns the per-scope vars view for one tracked PR:
// separate G / F / P maps, the cumulative G, G+F, G+F+P effective
// columns, and the winning scope per key.
func (s *Service) ListPRVars(ref PRRef) (VarsView, error) {
	if err := s.requireStore(); err != nil {
		return VarsView{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return VarsView{}, err
	}
	global, err := s.loadGlobalVars()
	if err != nil {
		return VarsView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return VarsView{}, err
	}
	featureVars, prVars, ok := trackedPRVars(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return VarsView{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	return buildVarsView("pr", resolved.PR.URL, resolved.Feature, global, featureVars, prVars), nil
}

// --- Feature vars ---------------------------------------------------------------

// SetFeatureVar stores one var on a feature. Same rules as SetPRVar
// against the G+F effective set.
func (s *Service) SetFeatureVar(name string, a VarAssignment) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	if err := a.validate(); err != nil {
		return VarMutationResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return VarMutationResult{}, err
	}
	global, err := s.loadGlobalVars()
	if err != nil {
		return VarMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return VarMutationResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return VarMutationResult{}, featureNotFoundError(name, tr)
	}
	result := VarMutationResult{Scope: "feature", Feature: name, Key: a.Key, Value: a.ValueAny()}
	// Same-value noop (§9) precedes the collision check (see SetPRVar).
	if existing, present := f.Vars[a.Key]; present && varNodesEqual(existing, a.Node()) {
		result.Noop = true
		return result, nil
	}
	if err := checkVarCollisions([]VarAssignment{a}, global, f.Vars); err != nil {
		return VarMutationResult{}, err
	}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		ff, _, found := findFeatureDecoded(fresh, name)
		if !found {
			return featureNotFoundError(name, fresh)
		}
		if err := checkVarCollisions([]VarAssignment{a}, global, ff.Vars); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, name)
		if node == nil {
			return featureNotFoundError(name, fresh)
		}
		return setVarOnEntry(node, a, "tracking")
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// UnsetFeatureVar removes one var from a feature. Missing key is a
// noop exit 0.
func (s *Service) UnsetFeatureVar(name, key string) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return VarMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return VarMutationResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return VarMutationResult{}, featureNotFoundError(name, tr)
	}
	result := VarMutationResult{Scope: "feature", Feature: name, Key: key}
	if _, present := f.Vars[key]; !present {
		result.Noop = true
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
		_, err = unsetVarOnEntry(node, key, "tracking")
		return err
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// ListFeatureVars returns the per-scope vars view for one feature:
// G and F maps, the G and G+F effective columns, and winning scopes.
func (s *Service) ListFeatureVars(name string) (VarsView, error) {
	if err := s.requireStore(); err != nil {
		return VarsView{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return VarsView{}, err
	}
	global, err := s.loadGlobalVars()
	if err != nil {
		return VarsView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return VarsView{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return VarsView{}, featureNotFoundError(name, tr)
	}
	return buildVarsView("feature", "", name, global, f.Vars, nil), nil
}

// --- Config (global) vars --------------------------------------------------------

// SetConfigVar stores one global var in config.yaml (node edit under
// lock; comments preserved). A missing config.yaml is created minimal
// (config_version + vars). Same-value is a noop exit 0; collision is
// checked against the existing global set.
func (s *Service) SetConfigVar(a VarAssignment) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	if err := a.validate(); err != nil {
		return VarMutationResult{}, err
	}
	result := VarMutationResult{Scope: "global", Key: a.Key, Value: a.ValueAny()}
	loaded, err := s.Store.LoadConfig()
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return VarMutationResult{}, err
		}
		nf := store.NewNodeFile(s.Store.ConfigPath())
		root, rerr := nf.RootMapping()
		if rerr != nil {
			return VarMutationResult{}, rerr
		}
		store.MappingSet(root, "config_version", store.IntNode(1))
		if err := setVarOnEntry(root, a, "config"); err != nil {
			return VarMutationResult{}, err
		}
		if err := s.Store.SaveConfig(nf); err != nil {
			return VarMutationResult{}, err
		}
		return result, nil
	}
	cfg, err := store.DecodeConfig(loaded)
	if err != nil {
		return VarMutationResult{}, err
	}
	// Same-value noop (§9) precedes the collision check (see SetPRVar).
	if existing, present := cfg.Vars[a.Key]; present && varNodesEqual(existing, a.Node()) {
		result.Noop = true
		return result, nil
	}
	if err := checkVarCollisions([]VarAssignment{a}, cfg.Vars); err != nil {
		return VarMutationResult{}, err
	}
	err = s.Store.UpdateConfig(loaded, func(doc *yaml.Node) error {
		var fresh store.Config
		if err := doc.Decode(&fresh); err != nil {
			return usageError("config_invalid", fmt.Sprintf("config.yaml: %v", err), "Fix config.yaml; nothing was written")
		}
		if err := checkVarCollisions([]VarAssignment{a}, fresh.Vars); err != nil {
			return err
		}
		root, err := store.DocumentRootMapping(doc)
		if err != nil {
			return usageError("config_invalid", err.Error(), "Fix config.yaml; nothing was written")
		}
		return setVarOnEntry(root, a, "config")
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// UnsetConfigVar removes one global var. Missing key (or a missing
// config.yaml) is a noop exit 0. Removing the last var deletes the
// `vars:` key entirely (§2.1).
func (s *Service) UnsetConfigVar(key string) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	result := VarMutationResult{Scope: "global", Key: key}
	loaded, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			result.Noop = true
			return result, nil
		}
		return VarMutationResult{}, err
	}
	cfg, err := store.DecodeConfig(loaded)
	if err != nil {
		return VarMutationResult{}, err
	}
	if _, present := cfg.Vars[key]; !present {
		result.Noop = true
		return result, nil
	}
	err = s.Store.UpdateConfig(loaded, func(doc *yaml.Node) error {
		root, err := store.DocumentRootMapping(doc)
		if err != nil {
			return usageError("config_invalid", err.Error(), "Fix config.yaml; nothing was written")
		}
		_, err = unsetVarOnEntry(root, key, "config")
		return err
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// ListConfigVars returns the global vars view. A missing config.yaml
// reads as empty.
func (s *Service) ListConfigVars() (VarsView, error) {
	if err := s.requireStore(); err != nil {
		return VarsView{}, err
	}
	global, err := s.loadGlobalVars()
	if err != nil {
		return VarsView{}, err
	}
	return buildVarsView("global", "", "", global, nil, nil), nil
}

// sortedVarKeys is a small deterministic helper shared with the
// read views' vars rendering.
func sortedVarKeys(vars store.VarMap) []string {
	keys := make([]string, 0, len(vars))
	for key := range vars {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
