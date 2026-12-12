package hooks

import (
	"fmt"
	"sort"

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
// The renderer itself (store.RenderVarValue, moved in A6) is
// hardened against hostile var nodes: cycle path-set, depth cap,
// and a streaming output-size cap.
const (
	// MaxVarRenderBytes caps one rendered var value; the single
	// definition lives in store (A6: shared with config validation
	// and poll snapshot dropping).
	MaxVarRenderBytes = store.MaxVarRenderBytes
)

// Var-render refusal reasons; aliases of the store sentinels.
var (
	ErrVarRenderCycle    = store.ErrVarRenderCycle
	ErrVarRenderTooDeep  = store.ErrVarRenderTooDeep
	ErrVarRenderTooLarge = store.ErrVarRenderTooLarge
)

// OutcomeSkippedUnsetVar is the actions.log outcome (LogEntry.Outcome
// and CommandResult.Outcome) for a command skipped because a
// referenced var is unset in its run's resolved vars (D13).
const OutcomeSkippedUnsetVar = "skipped_unset_var"

// OutcomeSkippedEmpty is the actions.log outcome for a notify action
// whose rendered body trims to empty (SPEC-ACTIONS A8).
const OutcomeSkippedEmpty = "skipped_empty"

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

// RenderVarValue renders one var value node verbatim (see
// store.RenderVarValue for the full contract).
func RenderVarValue(node *yaml.Node) (string, error) {
	return store.RenderVarValue(node)
}
