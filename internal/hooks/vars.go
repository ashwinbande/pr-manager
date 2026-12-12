package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/config"
	"pr-manager/internal/store"
)

// User-var rendering and unset-var detection (SPEC-HOOKS-V2 sections
// 3, 7 and D4/D5/D13; ticket A5). A run's resolved vars are a
// store.VarMap of verbatim yaml.Nodes (merged nearer-wins by the
// poll snapshot, or Runner.Config.Vars on the legacy path). Vars
// reach commands two ways, exactly like fixed placeholders:
//
//   - {{vars.<key>}} bare placeholders, shell-escaped like fixed ones;
//   - PR_MANAGER_VAR_<KEY> env vars (key upper-cased, '-'→'_'), raw.
//
// Referenced-var extraction lives in config.ReferencedVars (the same
// quote-state scanner as validation): placeholders count bare only,
// env refs count in expandable context only (unquoted/double-quoted,
// never single-quoted, never backslash-escaped). A referenced key
// that is missing from the run's resolved map skips that one command
// (OutcomeSkippedUnsetVar) — it never renders empty. "Set" means the
// key exists in the map: "" and null values count as set and render
// empty on purpose.
//
// Rendering is hardened against hostile var nodes (A5 review HIGH-1):
// YAML anchors can form cycles (`a: &x {self: *x}`) and anchor
// doubling (`a2: &a2 [*a1, *a1]`, a3 from a2, ...) expands
// exponentially. RenderVarValue therefore threads a visited set of
// node pointers on the current recursion PATH (a repeat is a cycle;
// sibling reuse of one anchor is fine), a depth cap, and a hard
// output-size cap enforced while streaming into the builder, so a
// cyclic or doubling value errors out after bounded work instead of
// overflowing the stack or allocating without bound.
const (
	// MaxVarRenderBytes caps one rendered var value (SPEC-HOOKS-V2
	// section 2.2: rendered var value ≤ 128 KiB).
	MaxVarRenderBytes = 128 << 10
	// maxVarRenderDepth caps var-node recursion depth.
	maxVarRenderDepth = 100
)

// Var-render refusal reasons (wrapped by Render; errors.Is-testable).
var (
	ErrVarRenderCycle    = errors.New("var value contains a cycle")
	ErrVarRenderTooDeep  = errors.New("var value exceeds max depth 100")
	ErrVarRenderTooLarge = errors.New("var value exceeds max rendered size 128 KiB")
)

// OutcomeSkippedUnsetVar is the actions.log outcome (LogEntry.Outcome
// and CommandResult.Outcome) for a command skipped because a
// referenced var is unset in its run's resolved vars (D13).
const OutcomeSkippedUnsetVar = "skipped_unset_var"

// UnsetVarError is returned by Render when a command references a var
// that is absent from the supplied vars map. The runner turns it into
// the skipped_unset_var log record; every other caller must treat it
// as a hard render refusal (no execution, nothing renders empty).
type UnsetVarError struct {
	// Var is the first missing referenced key, in command order: the
	// placeholder key exactly as written for {{vars.<key>}}, or the
	// <KEY> suffix exactly as written for $PR_MANAGER_VAR_<KEY>.
	Var string
}

func (e *UnsetVarError) Error() string {
	return fmt.Sprintf("unset var %q", e.Var)
}

// FirstMissingVar returns the first referenced var key (in command
// order) that is absent from vars, and whether one was found.
// Placeholder keys match map keys exactly; env references match by
// normalised env name (key upper-cased, '-'→'_'), so
// $PR_MANAGER_VAR_REPO_PATH sees a var stored as "repo-path".
func FirstMissingVar(command string, vars store.VarMap) (string, bool) {
	refs := config.ReferencedVars(command)
	if len(refs) == 0 {
		return "", false
	}
	var envSet map[string]bool
	for _, ref := range refs {
		if !ref.Env {
			if _, ok := vars[ref.Key]; !ok {
				return ref.Key, true
			}
			continue
		}
		if envSet == nil {
			envSet = make(map[string]bool, len(vars))
			for key := range vars {
				envSet[config.VarEnvName(key)] = true
			}
		}
		if !envSet[config.VarEnvName(ref.Key)] {
			return ref.Key, true
		}
	}
	return "", false
}

// FirstReferencedVarRenderError validates that every var referenced
// by command (placeholder or expandable env ref) renders cleanly,
// returning the first offending reference (placeholder key or env
// suffix, as written) and its render error. Render calls this after
// the missing-var check, so a referenced var that is cyclic, too
// deep, or too large via an env-only reference ($PR_MANAGER_VAR_X)
// is refused before execution instead of expanding empty in the
// shell. Unreferenced vars are not validated here (and are skipped
// in EnvFor) — only referenced ones gate execution.
func FirstReferencedVarRenderError(command string, vars store.VarMap) (string, error) {
	refs := config.ReferencedVars(command)
	if len(refs) == 0 {
		return "", nil
	}
	// Env name → winning key (sorted keys, later overwrites: matches
	// varEnvEntries order, where the later sorted key's entry wins
	// in the child environment on a normalised-name collision).
	var envKey map[string]string
	checked := map[string]bool{}
	for _, ref := range refs {
		actualKey := ref.Key
		var node *yaml.Node
		if ref.Env {
			if envKey == nil {
				envKey = make(map[string]string, len(vars))
				keys := make([]string, 0, len(vars))
				for key := range vars {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					envKey[config.VarEnvName(key)] = key
				}
			}
			key, ok := envKey[config.VarEnvName(ref.Key)]
			if !ok {
				continue // missing: FirstMissingVar's job, checked before this
			}
			actualKey = key
			node = vars[key]
		} else {
			n, ok := vars[ref.Key]
			if !ok {
				continue
			}
			node = n
		}
		if checked[actualKey] {
			continue
		}
		checked[actualKey] = true
		if _, err := RenderVarValue(node); err != nil {
			return ref.Key, err
		}
	}
	return "", nil
}

// VarEnvName returns the PR_MANAGER_VAR_<KEY> env var name for a var
// key (upper-cased, '-'→'_').
func VarEnvName(key string) string {
	return config.VarEnvName(key)
}

// varEnvEntries returns the PR_MANAGER_VAR_* env entries for vars
// that render cleanly, rendered exactly like placeholder rendering,
// sorted by env name then key. A var whose value fails to render
// (cycle / too deep / too large) is skipped — only that entry — so
// an unreferenced hostile var cannot crash a run or block its
// siblings' env vars. (A *referenced* hostile var never reaches
// execution: Render refuses it via FirstReferencedVarRenderError.
// Two keys that normalise to the same env name (e.g. "a-b" and
// "a_b") both appear; A6 validation rejects such collisions in
// config/tracking, and the later sorted key wins in the child env.
func varEnvEntries(vars store.VarMap) []string {
	if len(vars) == 0 {
		return nil
	}
	type pair struct{ envName, key, entry string }
	pairs := make([]pair, 0, len(vars))
	for key, node := range vars {
		rendered, err := RenderVarValue(node)
		if err != nil {
			continue
		}
		envName := config.VarEnvName(key)
		pairs = append(pairs, pair{envName: envName, key: key, entry: envName + "=" + rendered})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].envName != pairs[j].envName {
			return pairs[i].envName < pairs[j].envName
		}
		return pairs[i].key < pairs[j].key
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.entry
	}
	return out
}

// varsFromArg collapses the optional variadic vars argument shared by
// Render/EnvFor: omitted or an explicit nil map both read as the
// empty var set (any referenced var is then unset).
func varsFromArg(vars []store.VarMap) store.VarMap {
	if len(vars) == 0 {
		return nil
	}
	return vars[0]
}

// RenderVarValue renders one var value node verbatim (SPEC-HOOKS-V2
// section 7): scalar → its node string ("007", "1.0" and dates stay
// as written); sequence → comma-joined rendered elements (a null
// element renders empty, giving consecutive commas; a nested mapping
// element renders as compact JSON); mapping → compact JSON with keys
// in file order; null → empty. A nil node renders empty.
//
// It fails (error, no partial value) on a cyclic node graph, nesting
// deeper than 100, or output over 128 KiB — see the package comment.
func RenderVarValue(node *yaml.Node) (string, error) {
	r := &varRenderer{path: map[*yaml.Node]bool{}}
	var b strings.Builder
	if err := r.renderValue(&b, node, 0); err != nil {
		return "", err
	}
	return b.String(), nil
}

type varRenderer struct {
	path    map[*yaml.Node]bool // node pointers on the current recursion path
	written int                 // total bytes written across builders (cap accounting)
}

func (r *varRenderer) write(b *strings.Builder, s string) error {
	if len(s) == 0 {
		return nil
	}
	if r.written+len(s) > MaxVarRenderBytes {
		return ErrVarRenderTooLarge
	}
	r.written += len(s)
	b.WriteString(s)
	return nil
}

// enter unwraps document/alias layers (with cycle checks on the
// alias chain itself) and pushes the resulting node on the path set.
// The returned leave func pops it; sibling subtrees may then revisit
// the same anchored node.
func (r *varRenderer) enter(node *yaml.Node, depth int) (*yaml.Node, func(), error) {
	if depth > maxVarRenderDepth {
		return nil, nil, ErrVarRenderTooDeep
	}
	unwrapped, err := unwrapVarNodeChecked(node)
	if err != nil {
		return nil, nil, err
	}
	if unwrapped == nil {
		return nil, func() {}, nil
	}
	if r.path[unwrapped] {
		return nil, nil, ErrVarRenderCycle
	}
	r.path[unwrapped] = true
	return unwrapped, func() { delete(r.path, unwrapped) }, nil
}

func (r *varRenderer) renderValue(b *strings.Builder, node *yaml.Node, depth int) error {
	entered, leave, err := r.enter(node, depth)
	if err != nil {
		return err
	}
	defer leave()
	if entered == nil {
		return nil
	}
	return r.renderValueEntered(b, entered, depth)
}

func (r *varRenderer) renderValueEntered(b *strings.Builder, node *yaml.Node, depth int) error {
	switch node.Kind {
	case yaml.MappingNode:
		return r.renderJSONEntered(b, node, depth)
	case yaml.SequenceNode:
		for i, elem := range node.Content {
			if i > 0 {
				if err := r.write(b, ","); err != nil {
					return err
				}
			}
			if err := r.renderValue(b, elem, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		if node.Tag == "!!null" {
			return nil
		}
		return r.write(b, node.Value)
	}
}

func (r *varRenderer) renderJSON(b *strings.Builder, node *yaml.Node, depth int) error {
	entered, leave, err := r.enter(node, depth)
	if err != nil {
		return err
	}
	defer leave()
	if entered == nil {
		return r.write(b, "null")
	}
	return r.renderJSONEntered(b, entered, depth)
}

// renderJSONEntered renders a node as compact JSON. Mapping keys keep
// file order (node.Content order), never Go-map order. Scalar values
// encode as JSON strings of their verbatim node text, so the output
// is always valid JSON regardless of the scalar's own YAML tag.
func (r *varRenderer) renderJSONEntered(b *strings.Builder, node *yaml.Node, depth int) error {
	switch node.Kind {
	case yaml.MappingNode:
		if err := r.write(b, "{"); err != nil {
			return err
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			if i > 0 {
				if err := r.write(b, ","); err != nil {
					return err
				}
			}
			keyText, err := r.jsonKeyText(node.Content[i], depth+1)
			if err != nil {
				return err
			}
			keyJSON, _ := json.Marshal(keyText)
			if err := r.write(b, string(keyJSON)); err != nil {
				return err
			}
			if err := r.write(b, ":"); err != nil {
				return err
			}
			if err := r.renderJSON(b, node.Content[i+1], depth+1); err != nil {
				return err
			}
		}
		return r.write(b, "}")
	case yaml.SequenceNode:
		if err := r.write(b, "["); err != nil {
			return err
		}
		for i, elem := range node.Content {
			if i > 0 {
				if err := r.write(b, ","); err != nil {
					return err
				}
			}
			if err := r.renderJSON(b, elem, depth+1); err != nil {
				return err
			}
		}
		return r.write(b, "]")
	default:
		if node.Tag == "!!null" {
			return r.write(b, "null")
		}
		if len(node.Value) > MaxVarRenderBytes {
			return ErrVarRenderTooLarge
		}
		encoded, _ := json.Marshal(node.Value)
		return r.write(b, string(encoded))
	}
}

// jsonKeyText returns the text of a mapping key node: scalar keys use
// their verbatim value; any other key renders as a var value through
// the same capped renderer (sharing the path set, so a key that
// aliases an ancestor container is a cycle, not a hang).
func (r *varRenderer) jsonKeyText(keyNode *yaml.Node, depth int) (string, error) {
	unwrapped, err := unwrapVarNodeChecked(keyNode)
	if err != nil {
		return "", err
	}
	if unwrapped == nil {
		return "", nil
	}
	if unwrapped.Kind == yaml.ScalarNode || unwrapped.Kind == 0 {
		return unwrapped.Value, nil
	}
	var kb strings.Builder
	if err := r.renderValue(&kb, keyNode, depth); err != nil {
		return "", err
	}
	return kb.String(), nil
}

// unwrapVarNodeChecked follows document/alias layers to the real
// node. An alias chain that revisits a node (only constructible by
// hand, not from YAML text) is a cycle; a chain longer than the
// depth cap is too deep. A nil alias target stops unwrapping at the
// alias node itself (renders as its empty value, as before).
func unwrapVarNodeChecked(node *yaml.Node) (*yaml.Node, error) {
	seen := map[*yaml.Node]bool{}
	for steps := 0; node != nil; steps++ {
		if steps > maxVarRenderDepth {
			return nil, ErrVarRenderTooDeep
		}
		if seen[node] {
			return nil, ErrVarRenderCycle
		}
		seen[node] = true
		switch node.Kind {
		case yaml.DocumentNode:
			if len(node.Content) == 0 {
				return nil, nil
			}
			node = node.Content[0]
		case yaml.AliasNode:
			if node.Alias == nil {
				return node, nil
			}
			node = node.Alias
		default:
			return node, nil
		}
	}
	return nil, nil
}
