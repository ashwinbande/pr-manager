package config

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Var validation helpers (SPEC-HOOKS-V2 sections 2.2, 7; ticket A6).
// These are the reusable checks behind the validation bar table:
// config validate (config bar and tracking bar), and — via
// DropInvalidVars — the poll snapshot's runtime drop rule. A9's CLI
// write path (set-var / add-hook) reuses ValidateVars and the matrix
// predicates (IsFeatureEvent, IsKnownHookEvent) to reject bad writes.
//
// Size caps: one rendered var value ≤ 128 KiB (store.MaxVarRenderBytes,
// enforced by the shared renderer) and the total of all rendered
// PR_MANAGER_VAR_* values in an effective set ≤ 256 KiB. A var whose
// value cannot render at all (cycle / too deep / over the per-var
// cap) reports as an oversize-class error here.
const (
	// MaxTotalVarRenderBytes caps the summed rendered sizes of one
	// effective var set (SPEC-HOOKS-V2 section 2.2).
	MaxTotalVarRenderBytes = 256 << 10
)

// SecretLikeVarKeySubstrings are the widened secret-looking key
// substrings of SPEC-HOOKS-V2 section 7 (D10): a var key containing
// any of them (case-insensitive) draws a warning only — vars are not
// secrets, and false positives like "author" are accepted.
var SecretLikeVarKeySubstrings = []string{
	"token", "password", "secret", "api_key", "apikey", "auth",
	"session", "webhook", "bearer", "credential", "private",
}

// IsSecretLookingVarKey reports whether key looks secret-bearing per
// SecretLikeVarKeySubstrings (substring, case-insensitive).
func IsSecretLookingVarKey(key string) bool {
	lower := strings.ToLower(key)
	for _, sub := range SecretLikeVarKeySubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

// varEntry is one vars-block pair being validated: the literal key,
// its verbatim value node, and where it was written (for issues).
type varEntry struct {
	key  string
	node *yaml.Node
	path string // e.g. "vars.repo_path" or "features[0].vars.x"
	line int
}

// entriesFromVarsNode collects the pairs of a vars mapping node in
// file order. Duplicate literal keys and non-scalar keys are reported
// as issues (first value wins, matching the tolerant decode); the
// returned entries hold first occurrences only.
func entriesFromVarsNode(node *yaml.Node, path string, dupIssues *[]Issue) []varEntry {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	var out []varEntry
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			if dupIssues != nil {
				*dupIssues = append(*dupIssues, Issue{Path: path, Line: keyNode.Line, Message: "vars block has a non-scalar key"})
			}
			continue
		}
		key := keyNode.Value
		if seen[key] {
			if dupIssues != nil {
				*dupIssues = append(*dupIssues, Issue{Path: path + "." + key, Line: keyNode.Line, Message: fmt.Sprintf("duplicate var key %q in vars block", key)})
			}
			continue
		}
		seen[key] = true
		out = append(out, varEntry{key: key, node: valueNode, path: path + "." + key, line: keyNode.Line})
	}
	return out
}

// checkVarBasics applies the per-entry key rules: charset is an
// error, secret-looking keys warn.
func checkVarBasics(entries []varEntry, errs *[]Issue, warns *[]Issue) {
	for _, e := range entries {
		if !IsValidVarKey(e.key) {
			*errs = append(*errs, Issue{Path: e.path, Line: e.line, Message: fmt.Sprintf("invalid var key %q (want [A-Za-z0-9_-]+)", e.key)})
		}
		if IsSecretLookingVarKey(e.key) {
			*warns = append(*warns, Issue{Path: e.path, Line: e.line, Message: fmt.Sprintf("var key %q looks secret-like: vars are not secrets and are recorded in plain text (SPEC-HOOKS-V2 D10)", e.key)})
		}
	}
}

// checkVarSizes renders every entry value once (shared store
// renderer) and reports render failures and per-var oversize as
// errors. It returns rendered sizes by key (0 for unrenderable).
func checkVarSizes(entries []varEntry, errs *[]Issue) map[string]int {
	sizes := make(map[string]int, len(entries))
	for _, e := range entries {
		rendered, err := store.RenderVarValue(e.node)
		if err != nil {
			*errs = append(*errs, Issue{Path: e.path, Line: e.line, Message: fmt.Sprintf("var %q cannot be rendered within the size cap: %v", e.key, err)})
			continue
		}
		sizes[e.key] = len(rendered)
	}
	return sizes
}

// checkVarCollisionsAndTotal reports env-name collisions (every key
// in a colliding group gets an issue) and the total-size cap for one
// effective set. basePath is where the total-cap issue points.
func checkVarCollisionsAndTotal(entries []varEntry, sizes map[string]int, basePath string, errs *[]Issue) {
	byEnv := map[string][]varEntry{}
	for _, e := range entries {
		env := VarEnvName(e.key)
		byEnv[env] = append(byEnv[env], e)
	}
	envNames := make([]string, 0, len(byEnv))
	for env := range byEnv {
		envNames = append(envNames, env)
	}
	sort.Strings(envNames)
	for _, env := range envNames {
		group := byEnv[env]
		if len(group) < 2 {
			continue
		}
		keys := make([]string, len(group))
		for i, e := range group {
			keys[i] = e.key
		}
		sort.Strings(keys)
		for _, e := range group {
			*errs = append(*errs, Issue{Path: e.path, Line: e.line, Message: fmt.Sprintf("var key %q collides with %s: all normalise to env name %s (env names must be unique in an effective var set)", e.key, strings.Join(keys, ", "), env)})
		}
	}
	total := 0
	for _, size := range sizes {
		total += size
	}
	if total > MaxTotalVarRenderBytes {
		*errs = append(*errs, Issue{Path: basePath, Message: fmt.Sprintf("total rendered var values %d bytes exceed the 256 KiB cap (%d bytes)", total, MaxTotalVarRenderBytes)})
	}
}

// ValidateVars checks one complete var set at basePath: key charset,
// secret-looking keys (warnings), per-var and total size caps, and
// env-name collisions. It is the reusable check for the config bar
// (global vars) and A9's set-var write path.
func ValidateVars(vars store.VarMap, basePath string) (errs []Issue, warns []Issue) {
	entries := make([]varEntry, 0, len(vars))
	for key, node := range vars {
		entries = append(entries, varEntry{key: key, node: node, path: basePath + "." + key})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
	checkVarBasics(entries, &errs, &warns)
	sizes := checkVarSizes(entries, &errs)
	checkVarCollisionsAndTotal(entries, sizes, basePath, &errs)
	return errs, warns
}

// MergeVars merges var maps left-to-right, nearer (later) scopes
// winning per key (SPEC-HOOKS-V2 D4). The result is a fresh map
// holding the winning nodes verbatim (shared with the poll snapshot
// merge, ticket A7: keybinding rows resolve G+F(+P) through this one
// merge, then DropInvalidVars).
func MergeVars(scopes ...store.VarMap) store.VarMap {
	var out store.VarMap
	for _, scope := range scopes {
		for key, node := range scope {
			if out == nil {
				out = store.VarMap{}
			}
			out[key] = node
		}
	}
	return out
}

// DroppedVar is one var dropped by DropInvalidVars at poll time.
type DroppedVar struct {
	Key    string
	Reason string
}

// DropInvalidVars applies the runtime drop rule for tracking vars
// (SPEC-HOOKS-V2 section 7, ticket A6) to one already-merged
// effective set, returning the surviving vars and the drops:
//
//   - a key with an invalid charset is dropped;
//   - a var whose value cannot render within the 128 KiB per-var
//     cap (render error or oversize) is dropped;
//   - after nearer-wins merging, if more than one surviving key maps
//     to the same env name, ALL colliding keys are dropped (no
//     silent winner: drop-all is the predictable rule);
//   - if the surviving rendered total still exceeds 256 KiB, the
//     largest vars are dropped first (rendered size descending, key
//     ascending as tie-break) until the total fits.
//
// Commands referencing a dropped var then skip via the runner's
// unset-var rule (D13). Drops are returned sorted by key.
func DropInvalidVars(vars store.VarMap) (store.VarMap, []DroppedVar) {
	if len(vars) == 0 {
		return vars, nil
	}
	keys := make([]string, 0, len(vars))
	for key := range vars {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var dropped []DroppedVar
	sizes := map[string]int{}
	survivors := map[string]bool{}
	for _, key := range keys {
		if !IsValidVarKey(key) {
			dropped = append(dropped, DroppedVar{Key: key, Reason: fmt.Sprintf("invalid var key %q (want [A-Za-z0-9_-]+)", key)})
			continue
		}
		rendered, err := store.RenderVarValue(vars[key])
		if err != nil {
			dropped = append(dropped, DroppedVar{Key: key, Reason: fmt.Sprintf("var %q cannot be rendered within the size cap: %v", key, err)})
			continue
		}
		sizes[key] = len(rendered)
		survivors[key] = true
	}

	// Env-name collisions: drop every key in a colliding group.
	byEnv := map[string][]string{}
	sortedSurvivors := make([]string, 0, len(survivors))
	for key := range survivors {
		sortedSurvivors = append(sortedSurvivors, key)
	}
	sort.Strings(sortedSurvivors)
	for _, key := range sortedSurvivors {
		env := VarEnvName(key)
		byEnv[env] = append(byEnv[env], key)
	}
	for _, env := range sortedEnvNames(byEnv) {
		group := byEnv[env]
		if len(group) < 2 {
			continue
		}
		for _, key := range group {
			dropped = append(dropped, DroppedVar{Key: key, Reason: fmt.Sprintf("var key %q collides on env name %s with %s; all colliding keys dropped", key, env, strings.Join(group, ", "))})
			delete(survivors, key)
			delete(sizes, key)
		}
	}

	// Total cap: drop largest first (size desc, key asc tie-break).
	total := 0
	for _, size := range sizes {
		total += size
	}
	for total > MaxTotalVarRenderBytes {
		var victim string
		for key, size := range sizes {
			if victim == "" || size > sizes[victim] || (size == sizes[victim] && key < victim) {
				victim = key
			}
		}
		if victim == "" {
			break
		}
		dropped = append(dropped, DroppedVar{Key: victim, Reason: fmt.Sprintf("var %q dropped to meet the 256 KiB total cap (largest first)", victim)})
		total -= sizes[victim]
		delete(survivors, victim)
		delete(sizes, victim)
	}

	out := make(store.VarMap, len(survivors))
	for key, node := range vars {
		if survivors[key] {
			out[key] = node
		}
	}
	sort.Slice(dropped, func(i, j int) bool { return dropped[i].Key < dropped[j].Key })
	return out, dropped
}

func sortedEnvNames(byEnv map[string][]string) []string {
	names := make([]string, 0, len(byEnv))
	for env := range byEnv {
		names = append(names, env)
	}
	sort.Strings(names)
	return names
}

// UnknownVarRefs returns the unique (per Env flag + key, in command
// order) var references in command that are absent from the literal
// key set: placeholders match keys exactly, env references match by
// normalised env name.
func UnknownVarRefs(command string, literalKeys map[string]bool) []VarReference {
	if len(literalKeys) == 0 && command == "" {
		return nil
	}
	envNames := make(map[string]bool, len(literalKeys))
	for key := range literalKeys {
		envNames[VarEnvName(key)] = true
	}
	var out []VarReference
	seen := map[string]bool{}
	for _, ref := range ReferencedVars(command) {
		missing := false
		if ref.Env {
			missing = !envNames[VarEnvName(ref.Key)]
		} else {
			missing = !literalKeys[ref.Key]
		}
		if !missing {
			continue
		}
		id := fmt.Sprintf("%t:%s", ref.Env, ref.Key)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, ref)
	}
	return out
}

// varKeySetOf returns the literal key set of an entry slice.
func varKeySetOf(entries []varEntry) map[string]bool {
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		out[e.key] = true
	}
	return out
}

// mergeVarEntries merges entry slices left-to-right with nearer
// (later) slices winning per literal key. The result is sorted by
// key for deterministic issue order; winning entries keep their own
// path/line.
func mergeVarEntries(scopes ...[]varEntry) []varEntry {
	byKey := map[string]varEntry{}
	for _, scope := range scopes {
		for _, e := range scope {
			byKey[e.key] = e
		}
	}
	out := make([]varEntry, 0, len(byKey))
	for _, e := range byKey {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}
