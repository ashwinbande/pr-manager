package poll

import (
	"strconv"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// Poll-time hook snapshot (SPEC-HOOKS-V2 section 4, ticket A4):
// PollOnce resolves, from the same config/tracking decode that drove
// detection, the immutable ordered run list for every event it
// returns. The daemon executes that snapshot verbatim — a
// tracking/config edit landing after PollOnce cannot change what
// fires for already-spent events (at-most-once semantics; an
// untracked-mid-poll PR still fires from its snapshot).
//
// Run order (section 3): global, then feature, then PR, each scope
// in file order. A feature hook with mode: feature fires once per
// poll per (feature, event, hook ordinal), triggered by the first
// matching PR event in tracking order, with a pure feature context
// (PR placeholders empty) attached to that triggering event's list;
// later PR events in the same poll skip it. Vars resolve per context
// kind (D4): PR-context runs carry G+F+P, the feature-mode run
// carries G+F, nearer scopes winning per key. Rendering of fixed
// placeholders (and, from A5, {{vars.*}} / unset-var skip) stays in
// the runner at execution time; the snapshot carries the raw
// template, the resolved vars nodes, and the per-run context.
//
// A4 scope: PR events only (feature events are stage (c), schedules
// stage (d)). The ResolvedRun shape already carries Scope, Feature,
// and Schedule fields, so stage (c)/(d) runs — global+feature runs
// for a feature event, schedule runs from PollOnce's scheduler —
// extend this same list without a new mechanism.

// snapshotBuilder carries the per-poll dedup state for
// mode: feature runs across all PRs/features of one poll.
type snapshotBuilder struct {
	cfg   store.Config
	fired map[string]bool // (feature, event, ordinal) already included
}

// newSnapshotBuilder starts one poll's snapshot resolution.
func newSnapshotBuilder(cfg store.Config) *snapshotBuilder {
	return &snapshotBuilder{cfg: cfg, fired: map[string]bool{}}
}

// resolve attaches the snapshot run list to one detected PR event.
// feature and tracked are the tracking entries the event came from
// (the same decode detection used); ev is the event Detect built.
func (b *snapshotBuilder) resolve(ev engine.Event, feature store.TrackingFeature, tracked store.TrackedPR) engine.Event {
	eventName := string(ev.Name)
	mergedPR := mergedVars(b.cfg.Vars, feature.Vars, tracked.Vars)
	runs := []engine.ResolvedRun{}
	appendRun := func(scope engine.HookScope, hook store.HookConfig, ctx engine.EventContext, vars store.VarMap) {
		runs = append(runs, engine.ResolvedRun{
			Scope:          scope,
			Feature:        feature.Name,
			Command:        hook.Command,
			TimeoutSeconds: store.EffectiveTimeoutSeconds(hook, b.cfg),
			Vars:           cloneVars(vars),
			Context:        ctx,
		})
	}
	for _, hook := range b.cfg.Hooks[eventName] {
		appendRun(engine.ScopeGlobal, hook, ev.Context, mergedPR)
	}
	for ordinal, hook := range feature.Hooks[eventName] {
		if hook.Mode == "feature" {
			key := feature.Name + "\x00" + eventName + "\x00" + strconv.Itoa(ordinal)
			if b.fired[key] {
				continue
			}
			b.fired[key] = true
			// Pure feature context: no single PR identity
			// (SPEC-HOOKS-V2 section 3); PR placeholders render
			// empty from the zero fields.
			fctx := engine.EventContext{Event: ev.Name, Feature: feature.Name}
			appendRun(engine.ScopeFeature, hook, fctx, mergedVars(b.cfg.Vars, feature.Vars))
			continue
		}
		appendRun(engine.ScopeFeature, hook, ev.Context, mergedPR)
	}
	for _, hook := range tracked.Hooks[eventName] {
		appendRun(engine.ScopePR, hook, ev.Context, mergedPR)
	}
	ev.Runs = runs
	return ev
}

// mergedVars merges var maps left-to-right, nearer (later) scopes
// winning per key (D4). The result is a fresh map holding the
// winning nodes verbatim; callers clone per run via cloneVars.
func mergedVars(scopes ...store.VarMap) store.VarMap {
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

// cloneVars deep-copies a var map (nodes included) so each snapshot
// run's vars are immutable against later mutation of the poll's
// decode or of a sibling run.
func cloneVars(vars store.VarMap) store.VarMap {
	if vars == nil {
		return nil
	}
	out := make(store.VarMap, len(vars))
	for key, node := range vars {
		out[key] = cloneYAMLNode(node)
	}
	return out
}

func cloneYAMLNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return store.NullNode()
	}
	copied := *node
	copied.Content = nil
	for _, child := range node.Content {
		copied.Content = append(copied.Content, cloneYAMLNode(child))
	}
	if node.Alias != nil {
		copied.Alias = cloneYAMLNode(node.Alias)
	}
	return &copied
}
