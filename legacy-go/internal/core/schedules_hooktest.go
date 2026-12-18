package core

import (
	"fmt"
	"pr-manager/internal/engine"
	"pr-manager/internal/store"
	"strings"
)

// --- hooks test schedule resolution ---------------------------------------------

// scheduleTestRuns builds one HookTestRun per schedule action
// (SPEC-ACTIONS section 5): actions expand in list order inside
// the one context the caller built; notify timeouts pin to 0 via
// hookTestTimeout.
func scheduleTestRuns(scope, feature, name string, cfg store.ScheduleConfig, global store.Config, ctx engine.EventContext, vars store.VarMap) []HookTestRun {
	runs := make([]HookTestRun, 0, len(cfg.Actions))
	for _, hook := range cfg.Actions {
		runs = append(runs, HookTestRun{
			Scope: scope, Feature: feature, Hook: hook,
			TimeoutSeconds: hookTestTimeout(hook, global),
			Context:        ctx, Vars: vars,
		})
	}
	return runs
}

func scheduleNotFoundFor(prURL, feature, name string, schedules map[string]store.ScheduleConfig) error {
	names := sortedScheduleNames(schedules)
	msg := fmt.Sprintf("schedule %q not found", name)
	if prURL != "" {
		msg += fmt.Sprintf(" on %s", prURL)
	} else if feature != "" {
		msg += fmt.Sprintf(" on feature %q", feature)
	}
	if len(names) > 0 {
		msg += fmt.Sprintf("; known schedules: %s", strings.Join(names, ", "))
	} else {
		msg += "; no schedules configured"
	}
	return usageError("schedule_not_found", msg, "Run list-schedules on this entry to see its schedule names")
}

// HookTestScheduleForPR resolves the one run `hooks test schedule
// <name> --pr` renders/executes: the PR schedule's own command in
// PR context (core HookContextForTest base, event schedule_due,
// Schedule=name, vars G+F+P via mergedTestVars). Degraded /
// EmptyFields come from that base context unchanged — schedule_name
// is always set here, so it never appears in EmptyFields (D5).
func (s *Service) HookTestScheduleForPR(ref PRRef, name string) (HookTestRuns, string, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, "", err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	_, prSchedules, ok := trackedEntrySchedules(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return HookTestRuns{}, "", usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	cfg, present := prSchedules[name]
	if !present {
		return HookTestRuns{}, "", scheduleNotFoundFor(resolved.PR.URL, resolved.Feature, name, prSchedules)
	}
	if cfg.Mode != "" {
		return HookTestRuns{}, "", usageError("invalid_schedule_mode",
			fmt.Sprintf("PR schedule %q carries mode %q: mode is only valid on feature schedules; schedule skipped", name, cfg.Mode),
			"Remove the mode field from the PR schedule in tracking.yaml")
	}
	built, err := s.HookContextForTest(ref, string(engine.EventScheduleDue))
	if err != nil {
		return HookTestRuns{}, "", err
	}
	cfgGlobal, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	f, _, fok := findFeatureDecoded(tr, resolved.Feature)
	var prEntry store.TrackedPR
	if fok {
		// Canonical match (LOW-3), same helper trackedEntrySchedules
		// uses: an exact-URL match would miss a hand-edited
		// non-canonical stored URL and silently lose its PR vars.
		for _, pr := range f.PRs {
			if prURLMatches(pr.URL, resolved.PR.URL) {
				prEntry = pr
				break
			}
		}
	}
	ctx := built.Context
	ctx.Event = engine.EventScheduleDue
	ctx.Schedule = name
	out := HookTestRuns{
		Context: ctx, Degraded: built.Degraded, EmptyFields: built.EmptyFields,
		Runs:               scheduleTestRuns("pr", resolved.Feature, name, cfg, cfgGlobal, ctx, mergedTestVars(cfgGlobal.Vars, f.Vars, prEntry.Vars)),
		FeaturePRCount:     ctx.FeaturePRCount,
		FeatureOpenCount:   ctx.FeatureOpenCount,
		FeatureMergedCount: ctx.FeatureMergedCount,
	}
	// FeatureCountsDegraded mirrors the PR-form hooks-test rule:
	// counts were stamped from snapshots (possibly incomplete).
	_, countsDegraded := s.featureCounts(f)
	out.FeatureCountsDegraded = countsDegraded
	return out, name, nil
}

// HookTestScheduleForFeature resolves `hooks test schedule <name>
// --feature`: mode feature (default) = one feature-context run
// (counts+prs stamped, Schedule=name, G+F vars, scope feature);
// mode per_pr = one run per universe-A PR (state snapshot OPEN
// non-draft; never-polled PRs excluded) in that PR's test context
// with G+F+P vars, scope feature (owning entry, as in poll D4).
// The returned HookTestRuns.Context is the feature context in both
// modes (header identity); per-PR contexts live on the runs.
func (s *Service) HookTestScheduleForFeature(featureName, name string) (HookTestRuns, string, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, "", err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	cfgGlobal, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return HookTestRuns{}, "", featureNotFoundError(featureName, tr)
	}
	cfg, present := f.Schedules[name]
	if !present {
		return HookTestRuns{}, "", scheduleNotFoundFor("", featureName, name, f.Schedules)
	}
	mode := effectiveScheduleMode(cfg.Mode)
	if cfg.Mode != "" && cfg.Mode != "feature" && cfg.Mode != "per_pr" {
		return HookTestRuns{}, "", usageError("invalid_schedule_mode",
			fmt.Sprintf("feature schedule %q carries invalid mode %q (want feature or per_pr); schedule skipped", name, cfg.Mode),
			"Fix the mode field in tracking.yaml")
	}
	counts, countsDegraded := s.featureCounts(f)
	featureCtx := counts.Stamp(engine.EventContext{
		Event:     engine.EventScheduleDue,
		Feature:   featureName,
		Schedule:  name,
		ConfigDir: s.Store.Dir,
	})
	out := HookTestRuns{
		Context: featureCtx, EmptyFields: []string{}, Degraded: countsDegraded,
		FeaturePRCount: counts.PRCount, FeatureOpenCount: counts.OpenCount, FeatureMergedCount: counts.MergedCount,
		FeatureCountsDegraded: countsDegraded,
		Runs:                  []HookTestRun{},
	}
	if mode == "feature" {
		out.Runs = append(out.Runs, scheduleTestRuns("feature", featureName, name, cfg, cfgGlobal, featureCtx, mergedTestVars(cfgGlobal.Vars, f.Vars))...)
		return out, name, nil
	}
	// per_pr fan-out over universe A from stored snapshots.
	for _, pr := range f.PRs {
		snap, snapPresent, serr := s.loadSnapshotForURL(pr.URL)
		if serr != nil || !snapPresent || snap.State != "OPEN" || snap.IsDraft {
			continue
		}
		built, berr := s.HookContextForTest(PRRef{Raw: pr.URL}, string(engine.EventScheduleDue))
		if berr != nil {
			continue
		}
		ctx := built.Context
		ctx.Event = engine.EventScheduleDue
		ctx.Schedule = name
		out.Runs = append(out.Runs, scheduleTestRuns("feature", featureName, name, cfg, cfgGlobal, ctx, mergedTestVars(cfgGlobal.Vars, f.Vars, pr.Vars))...)
	}
	return out, name, nil
}
