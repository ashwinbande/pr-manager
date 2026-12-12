package core

import (
	"fmt"
	"pr-manager/internal/config"
	"pr-manager/internal/engine"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// --- hooks test run resolution ---------------------------------------------------

// HookTestRun is one resolved command for `hooks test`: the scope it
// came from, its template hook, the resolved timeout, the rendering
// context for that scope's run kind, and the resolved vars for that
// context (D4: PR-context runs carry G+F+P, feature-context runs
// G+F — mirrored from poll snapshot resolution).
type HookTestRun struct {
	Scope          string
	Feature        string
	Hook           store.HookConfig
	TimeoutSeconds int
	Context        engine.EventContext
	Vars           store.VarMap
}

// HookTestRuns is the scope-aware result behind `hooks test
// [--scope] [--feature]`: the resolved runs in global, feature, pr
// order, the primary context for the output header, degraded
// reporting, and the feature counts (from state snapshots; a
// never-polled PR counts in the total but in neither open nor
// merged, and marks the feature form degraded). The feature form
// also puts the counts and universe-A {{prs}} into the run
// context, so {{feature_pr_count}} etc. render in test runs.
// HookTestSkipped is one hook dropped during test resolution
// (LOW-2): the daemon poll snapshot skips the same hooks silently
// (daemon.log via SkippedUnits there); `hooks test` reports them
// so the owner sees why a configured command will not run.
type HookTestSkipped struct {
	Scope   string `json:"scope"`
	Event   string `json:"event"`
	Command string `json:"command,omitempty"`
	// Kind/NotifyTitle/NotifyBody carry the notify payload of a
	// skipped notify hook (SPEC-ACTIONS section 4) so it never
	// shows an empty command; omitted for command hooks.
	Kind        string `json:"kind,omitempty"`
	NotifyTitle string `json:"notify_title,omitempty"`
	NotifyBody  string `json:"notify_body,omitempty"`
	Reason      string `json:"reason"`
}

// hookTestTimeout resolves one test run's timeout with the notify
// pin (SPEC-ACTIONS section 4): notify items always stamp 0.
func hookTestTimeout(hook store.HookConfig, cfg store.Config) int {
	if hook.Notify != nil {
		return 0
	}
	return store.EffectiveTimeoutSeconds(hook, cfg)
}

// hookTestSkipped builds the skipped record for one dropped hook:
// notify hooks carry kind + raw templates, command hooks the command.
func hookTestSkipped(scope, event string, hook store.HookConfig, reason string) HookTestSkipped {
	sk := HookTestSkipped{Scope: scope, Event: event, Reason: reason}
	if hook.Notify != nil {
		sk.Kind = "notify"
		sk.NotifyTitle = hook.Notify.Title
		sk.NotifyBody = hook.Notify.Body
	} else {
		sk.Command = hook.Command
	}
	return sk
}

type HookTestRuns struct {
	Runs               []HookTestRun
	Skipped            []HookTestSkipped
	Context            engine.EventContext
	Degraded           bool
	EmptyFields        []string
	FeaturePRCount     int
	FeatureOpenCount   int
	FeatureMergedCount int
	// FeatureCountsDegraded reports whether any PR in the feature
	// has no snapshot, so the counts above are incomplete. The PR
	// form omits the counts from output then (LOW-1); the feature
	// form keeps them alongside Degraded.
	FeatureCountsDegraded bool
}

func mergedTestVars(scopes ...store.VarMap) store.VarMap {
	kept, _ := config.DropInvalidVars(config.MergeVars(scopes...))
	return kept
}

// featureCounts computes the shared engine.FeatureCounts for a
// tracking feature from stored snapshots (FIX-A): a PR with no
// usable snapshot contributes an empty-state entry (counts toward
// the total only) and marks the result degraded.
func (s *Service) featureCounts(f store.TrackingFeature) (engine.FeatureCounts, bool) {
	snaps := make([]engine.FeaturePRSnapshot, 0, len(f.PRs))
	degraded := false
	for _, pr := range f.PRs {
		snapState := engine.FeaturePRSnapshot{URL: pr.URL}
		snap, present, err := s.loadSnapshotForURL(pr.URL)
		if err != nil || !present {
			degraded = true
		} else {
			snapState.State = snap.State
			snapState.IsDraft = snap.IsDraft
		}
		snaps = append(snaps, snapState)
	}
	return engine.FeatureCountsFor(snaps), degraded
}

// featureCountsForName is featureCounts by tracking feature name
// (zero counts when the feature is not tracked).
func (s *Service) featureCountsForName(name string) engine.FeatureCounts {
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return engine.FeatureCounts{Prs: []string{}}
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return engine.FeatureCounts{Prs: []string{}}
	}
	counts, _ := s.featureCounts(f)
	return counts
}

// snapshotState is retained for tests/callers that hold a raw
// decoded snapshot value: it extracts the GitHub state via the
// poll snapshot decoder (the single decode path).
func snapshotState(snap any) string {
	pr, ok := poll.SnapshotPR(snap)
	if !ok {
		return ""
	}
	return pr.State
}

func validTestScope(scope string) bool {
	switch scope {
	case "", "all", "global", "feature", "pr":
		return true
	}
	return false
}

func invalidTestScopeError(scope string) error {
	return usageError("invalid_scope",
		fmt.Sprintf("invalid --scope %q (want global, feature, pr or all)", scope),
		"Pass --scope global|feature|pr|all")
}

// HookTestRunsForPR resolves the scoped runs `hooks test --pr`
// renders/executes for one PR event, mirroring poll snapshot
// resolution: global hooks carrying a mode and PR hooks carrying a
// mode are skipped (mode exists only on feature hooks), invalid
// feature modes are skipped, a mode: feature feature hook renders
// with the pure feature context and G+F vars, and every other run
// renders with the PR context and G+F+P vars (D4).
func (s *Service) HookTestRunsForPR(ref PRRef, eventName, scope string) (HookTestRuns, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, err
	}
	if !validTestScope(scope) {
		return HookTestRuns{}, invalidTestScopeError(scope)
	}
	built, err := s.HookContextForTest(ref, eventName)
	if err != nil {
		return HookTestRuns{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, err
	}
	featureName := built.Context.Feature
	f, _, fok := findFeatureDecoded(tr, featureName)
	_, prHooks, pok := trackedEntryHooks(tr, featureName, built.Context.PRURL)
	if !fok || !pok {
		return HookTestRuns{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	var prEntry store.TrackedPR
	for _, pr := range f.PRs {
		if pr.URL == built.Context.PRURL {
			prEntry = pr
		}
	}
	varsPR := mergedTestVars(cfg.Vars, f.Vars, prEntry.Vars)
	varsFeature := mergedTestVars(cfg.Vars, f.Vars)
	prCtx := built.Context
	counts, countsDegraded := s.featureCounts(f)
	// FIX-A parity with poll: built.Context is stamped by
	// HookContextForTest; stamp the mode:feature context too.
	featureCtx := counts.Stamp(engine.EventContext{Event: engine.EventName(eventName), Feature: featureName, ConfigDir: s.Store.Dir})

	out := HookTestRuns{Context: prCtx, Degraded: built.Degraded, EmptyFields: built.EmptyFields}
	out.FeaturePRCount, out.FeatureOpenCount, out.FeatureMergedCount, out.FeatureCountsDegraded = counts.PRCount, counts.OpenCount, counts.MergedCount, countsDegraded

	want := func(sc string) bool { return scope == "" || scope == "all" || scope == sc }
	if want("global") {
		for _, hook := range cfg.Hooks[eventName] {
			if hook.Mode != "" {
				out.Skipped = append(out.Skipped, hookTestSkipped("global", eventName, hook, fmt.Sprintf("global hook with mode %q: mode is only valid on feature hooks; hook skipped", hook.Mode)))
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "global", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: prCtx, Vars: varsPR})
		}
	}
	if want("feature") {
		for ordinal, hook := range f.Hooks[eventName] {
			if hook.Mode != "" && hook.Mode != "per_pr" && hook.Mode != "feature" {
				out.Skipped = append(out.Skipped, hookTestSkipped("feature", eventName, hook, fmt.Sprintf("invalid hook mode %q at ordinal %d: hook skipped", hook.Mode, ordinal)))
				continue
			}
			if effectiveHookMode("feature", eventName, hook.Mode) == "feature" {
				out.Runs = append(out.Runs, HookTestRun{Scope: "feature", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: featureCtx, Vars: varsFeature})
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "feature", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: prCtx, Vars: varsPR})
		}
	}
	if want("pr") {
		for ordinal, hook := range prHooks[eventName] {
			if hook.Mode != "" {
				out.Skipped = append(out.Skipped, hookTestSkipped("pr", eventName, hook, fmt.Sprintf("PR hook with mode %q at ordinal %d: mode is only valid on feature hooks; hook skipped", hook.Mode, ordinal)))
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "pr", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: prCtx, Vars: varsPR})
		}
	}
	if out.Runs == nil {
		out.Runs = []HookTestRun{}
	}
	return out, nil
}

// HookTestRunsForFeature resolves the scoped runs `hooks test
// --feature` renders/executes: global and feature scopes only,
// with the pure feature context (PR placeholders empty; event and
// feature set) and G+F vars. Counts come from state snapshots and
// Degraded reports any never-polled PR in the feature.
func (s *Service) HookTestRunsForFeature(name, eventName, scope string) (HookTestRuns, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, err
	}
	if !validTestScope(scope) {
		return HookTestRuns{}, invalidTestScopeError(scope)
	}
	if scope == "pr" {
		return HookTestRuns{}, usageError("invalid_scope",
			"--scope pr does not apply with --feature (a feature test has no PR scope)",
			"Pass --scope global, --scope feature or --scope all with --feature")
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HookTestRuns{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return HookTestRuns{}, featureNotFoundError(name, tr)
	}
	counts, countsDegraded := s.featureCounts(f)
	ctx := counts.Stamp(engine.EventContext{
		Event:     engine.EventName(eventName),
		Feature:   name,
		ConfigDir: s.Store.Dir,
	})
	vars := mergedTestVars(cfg.Vars, f.Vars)
	out := HookTestRuns{Context: ctx, EmptyFields: []string{}}
	out.FeaturePRCount, out.FeatureOpenCount, out.FeatureMergedCount, out.FeatureCountsDegraded = counts.PRCount, counts.OpenCount, counts.MergedCount, countsDegraded
	out.Degraded = out.FeatureCountsDegraded
	want := func(sc string) bool { return scope == "" || scope == "all" || scope == sc }
	if want("global") {
		for _, hook := range cfg.Hooks[eventName] {
			if hook.Mode != "" {
				out.Skipped = append(out.Skipped, hookTestSkipped("global", eventName, hook, fmt.Sprintf("global hook with mode %q: mode is only valid on feature hooks; hook skipped", hook.Mode)))
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "global", Feature: name, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: ctx, Vars: vars})
		}
	}
	if want("feature") {
		for ordinal, hook := range f.Hooks[eventName] {
			if hook.Mode != "" && hook.Mode != "per_pr" && hook.Mode != "feature" {
				out.Skipped = append(out.Skipped, hookTestSkipped("feature", eventName, hook, fmt.Sprintf("invalid hook mode %q at ordinal %d: hook skipped", hook.Mode, ordinal)))
				continue
			}
			if hook.Mode == "per_pr" && config.IsFeatureEvent(eventName) {
				// Parity with poll snapshot resolution
				// (resolveFeature): per_pr on a feature-event
				// hook never runs (SPEC section 3 cut);
				// hand-written entries skip+record here.
				out.Skipped = append(out.Skipped, hookTestSkipped("feature", eventName, hook, fmt.Sprintf("feature hook with mode %q at ordinal %d on a feature event: per_pr is not valid on feature-event hooks; hook skipped", hook.Mode, ordinal)))
				continue
			}
			// Absent mode on a feature-event hook resolves (and
			// renders) as effective mode feature — the same pure
			// feature context every run in this form carries.
			out.Runs = append(out.Runs, HookTestRun{Scope: "feature", Feature: name, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: ctx, Vars: vars})
		}
	}
	if out.Runs == nil {
		out.Runs = []HookTestRun{}
	}
	return out, nil
}
