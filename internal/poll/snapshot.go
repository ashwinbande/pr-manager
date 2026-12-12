package poll

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/config"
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
// placeholders and {{vars.*}} (plus the unset-var skip) stays in
// the runner at execution time; the snapshot carries the raw
// template, the resolved vars nodes, and the per-run context.
//
// Feature events (stage (c)) ride the same list via
// resolveFeature below: global and feature scopes only, always
// once per feature, G+F vars, and the pure feature context
// DetectFeatures built (SPEC-HOOKS-V2 section 3, D21; per_pr on a
// feature-event hook is rejected at validate/add-hook and
// skipped+recorded here for hand-written entries). Schedules
// (stage (d)) extend this same list without a new mechanism.

// snapshotBuilder carries the per-poll dedup state for
// mode: feature runs across all PRs/features of one poll.
type snapshotBuilder struct {
	cfg   store.Config
	fired map[string]bool // (feature, event, ordinal) already included
	// counts is the action's per-feature FeatureCounts for this
	// poll (FIX-A, SPEC section 7): poll.go computes it from the
	// next-state snapshots before resolution; resolve stamps it
	// onto every PR-event context (Detect builds contexts without
	// counts) and onto mode:feature feature contexts. Feature
	// events arrive stamped by DetectFeatures (same helper).
	counts map[string]engine.FeatureCounts
	// skipped collects semantic-validation drops (A6: invalid vars
	// dropped from merged sets, invalid feature-hook modes) as
	// SkippedUnits for Result.Skipped (daemon.log). reported dedupes
	// identical units across events within one poll.
	skipped  []store.SkippedUnit
	reported map[string]bool
}

// newSnapshotBuilder starts one poll's snapshot resolution.
func newSnapshotBuilder(cfg store.Config, counts map[string]engine.FeatureCounts) *snapshotBuilder {
	return &snapshotBuilder{cfg: cfg, counts: counts, fired: map[string]bool{}, reported: map[string]bool{}}
}

// countsFor returns the poll's counts for one feature (zero when
// the builder was constructed without counts, e.g. legacy tests).
func (b *snapshotBuilder) countsFor(featureName string) engine.FeatureCounts {
	if b.counts == nil {
		return engine.FeatureCounts{Prs: []string{}}
	}
	return b.counts[featureName]
}

// addSkip records one skipped unit once per poll.
func (b *snapshotBuilder) addSkip(unit store.SkippedUnit) {
	key := unit.String()
	if b.reported[key] {
		return
	}
	b.reported[key] = true
	b.skipped = append(b.skipped, unit)
}

// hookKindSkipReason is the SPEC-ACTIONS section 4 kind guard: an
// item with both or neither kind is invalid and is checked before
// any mode guard. It returns the pinned skip reason and whether
// the item is kind-invalid.
func hookKindSkipReason(hook store.HookConfig, ordinal int) (string, bool) {
	switch {
	case strings.TrimSpace(hook.Command) != "" && hook.Notify != nil:
		return fmt.Sprintf("hook action at ordinal %d has both command and notify: skipped", ordinal), true
	case strings.TrimSpace(hook.Command) == "" && hook.Notify == nil:
		return fmt.Sprintf("hook action at ordinal %d has neither command nor notify: skipped", ordinal), true
	}
	return "", false
}

// resolvedRunForAction translates one validated action item into its
// snapshot run (SPEC-ACTIONS section 4): kind + payload copied raw,
// notify timeout pinned to 0 (EffectiveTimeoutSeconds never runs
// for notify), command timeout resolved like a hook's.
func resolvedRunForAction(scope engine.HookScope, feature, schedule string, hook store.HookConfig, cfg store.Config, ctx engine.EventContext, vars store.VarMap) engine.ResolvedRun {
	run := engine.ResolvedRun{
		Scope:    scope,
		Feature:  feature,
		Vars:     cloneVars(vars),
		Context:  ctx,
		Schedule: schedule,
	}
	if hook.Notify != nil {
		run.Kind = "notify"
		run.NotifyTitle = hook.Notify.Title
		run.NotifyBody = hook.Notify.Body
		run.TimeoutSeconds = 0
		return run
	}
	run.Kind = "command"
	run.Command = hook.Command
	run.TimeoutSeconds = store.EffectiveTimeoutSeconds(hook, cfg)
	return run
}

// mergedChecked merges var scopes nearer-wins, then applies the A6
// runtime drop rule (config.DropInvalidVars): bad-charset,
// unrenderable/oversize, env-colliding and over-total-cap vars are
// dropped — only the offending keys — and each drop is recorded once
// per poll per entry context as a vars SkippedUnit. Commands
// referencing a dropped var then skip via the runner's unset-var
// rule (D13).
func (b *snapshotBuilder) mergedChecked(featureName, prURL string, scopes ...store.VarMap) store.VarMap {
	kept, dropped := config.DropInvalidVars(mergedVars(scopes...))
	for _, d := range dropped {
		b.addSkip(store.SkippedUnit{
			Feature: featureName,
			PRURL:   prURL,
			Block:   "vars",
			Item:    d.Key,
			Reason:  "dropped invalid var: " + d.Reason,
		})
	}
	return kept
}

// scanBindable is the static poll-side bindable-matrix scan (A6
// review MED-2): once per poll, every global/feature/PR hook event
// key that can never bind at its scope — schedule_due anywhere, an
// unknown event name, or a feature event on a PR hook — gets one
// SkippedUnit (deduped by addSkip). Feature events at global/feature
// scope are valid and are not skipped here.
func (b *snapshotBuilder) scanBindable(cfg store.Config, tracking store.Tracking) {
	scan := func(scope string, featureName, prURL string, hooks map[string][]store.HookConfig) {
		events := make([]string, 0, len(hooks))
		for event := range hooks {
			events = append(events, event)
		}
		sort.Strings(events)
		for _, event := range events {
			var reason string
			switch {
			case event == config.ScheduleDueEvent:
				reason = fmt.Sprintf("%s is not a hook-bindable event at %s scope: hook skipped", config.ScheduleDueEvent, scope)
			case scope == "pr" && config.IsFeatureEvent(event):
				reason = fmt.Sprintf("feature event %q cannot be bound on a PR hook: hook skipped", event)
			case !config.IsKnownHookEvent(event):
				reason = fmt.Sprintf("unknown hook event %q at %s scope: hook skipped", event, scope)
			default:
				continue
			}
			b.addSkip(store.SkippedUnit{Feature: featureName, PRURL: prURL, Block: "hooks", Item: event, Reason: reason})
		}
	}
	scan("global", "", "", cfg.Hooks)
	for _, feature := range tracking.Features {
		scan("feature", feature.Name, "", feature.Hooks)
		for _, pr := range feature.PRs {
			scan("pr", feature.Name, pr.URL, pr.Hooks)
		}
	}
}

// resolve attaches the snapshot run list to one detected PR event.
// feature and tracked are the tracking entries the event came from
// (the same decode detection used); ev is the event Detect built.
func (b *snapshotBuilder) resolve(ev engine.Event, feature store.TrackingFeature, tracked store.TrackedPR) engine.Event {
	eventName := string(ev.Name)
	// FIX-A (SPEC section 7 unconditional): stamp the feature
	// counts/prs onto the PR-event context — every run below and
	// the returned event carry them, so PR-context hooks render
	// {{feature_pr_count}}/{{prs}} with real values.
	ev.Context = b.countsFor(feature.Name).Stamp(ev.Context)
	mergedPR := b.mergedChecked(feature.Name, tracked.URL, b.cfg.Vars, feature.Vars, tracked.Vars)
	runs := []engine.ResolvedRun{}
	appendRun := func(scope engine.HookScope, hook store.HookConfig, ctx engine.EventContext, vars store.VarMap) {
		runs = append(runs, resolvedRunForAction(scope, feature.Name, "", hook, b.cfg, ctx, vars))
	}
	for ordinal, hook := range b.cfg.Hooks[eventName] {
		if reason, bad := hookKindSkipReason(hook, ordinal); bad {
			b.addSkip(store.SkippedUnit{Feature: feature.Name, Block: "hooks", Item: eventName, Reason: reason})
			continue
		}
		if hook.Mode != "" {
			// MED-1: mode exists only on feature hooks. A global
			// hook carrying one can never be a deliberate run;
			// skip it (once per poll via addSkip dedup).
			b.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				Block:   "hooks",
				Item:    eventName,
				Reason:  fmt.Sprintf("global hook with mode %q at ordinal %d: mode is only valid on feature hooks; hook skipped", hook.Mode, ordinal),
			})
			continue
		}
		appendRun(engine.ScopeGlobal, hook, ev.Context, mergedPR)
	}
	for ordinal, hook := range feature.Hooks[eventName] {
		if reason, bad := hookKindSkipReason(hook, ordinal); bad {
			b.addSkip(store.SkippedUnit{Feature: feature.Name, Block: "hooks", Item: eventName, Reason: reason})
			continue
		}
		if hook.Mode != "" && hook.Mode != "per_pr" && hook.Mode != "feature" {
			// A6 semantic validation: an invalid mode value can
			// never be a deliberate run; skip this one hook and
			// log it (config validate reports the same class).
			b.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				Block:   "hooks",
				Item:    eventName,
				Reason:  fmt.Sprintf("invalid hook mode %q at ordinal %d: hook skipped", hook.Mode, ordinal),
			})
			continue
		}
		if hook.Mode == "feature" {
			key := feature.Name + "\x00" + eventName + "\x00" + strconv.Itoa(ordinal)
			if b.fired[key] {
				continue
			}
			b.fired[key] = true
			// Pure feature context: no single PR identity
			// (SPEC-HOOKS-V2 section 3); PR placeholders render
			// empty from the zero fields, feature counts/prs are
			// still stamped (FIX-A, section 7 unconditional).
			fctx := b.countsFor(feature.Name).Stamp(engine.EventContext{Event: ev.Name, Feature: feature.Name})
			appendRun(engine.ScopeFeature, hook, fctx, b.mergedChecked(feature.Name, "", b.cfg.Vars, feature.Vars))
			continue
		}
		appendRun(engine.ScopeFeature, hook, ev.Context, mergedPR)
	}
	for ordinal, hook := range tracked.Hooks[eventName] {
		if reason, bad := hookKindSkipReason(hook, ordinal); bad {
			b.addSkip(store.SkippedUnit{Feature: feature.Name, PRURL: tracked.URL, Block: "hooks", Item: eventName, Reason: reason})
			continue
		}
		if hook.Mode != "" {
			// MED-1: PR hooks carry no mode field (schedule scope
			// table, SPEC-HOOKS-V2 section 2.2); skip + record.
			b.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				PRURL:   tracked.URL,
				Block:   "hooks",
				Item:    eventName,
				Reason:  fmt.Sprintf("PR hook with mode %q at ordinal %d: mode is only valid on feature hooks; hook skipped", hook.Mode, ordinal),
			})
			continue
		}
		appendRun(engine.ScopePR, hook, ev.Context, mergedPR)
	}
	ev.Runs = runs
	return ev
}

// resolveFeature attaches the snapshot run list to one feature
// event (SPEC-HOOKS-V2 section 3, D21): global and feature scopes
// only (never a PR scope — the event has no PR; the builder is
// dispatched by call site in PollOnce), G+F vars (D4 feature
// context), and the feature context DetectFeatures built (empty
// PRURL/status, counts, universe-A Prs) carried into every run's
// Context unchanged. Global hooks fire once per feature event and
// carry no mode (any mode on a global hook is skip+recorded);
// feature hooks fire once per feature whether mode is absent
// (effective mode feature on feature events) or explicit
// mode: feature; mode: per_pr and invalid modes are
// skip+recorded (one SkippedUnit per poll via addSkip). Runs is
// always non-nil, so the runner's no-hooks record applies when
// no hook is bound, exactly as for PR events.
func (b *snapshotBuilder) resolveFeature(ev engine.Event, feature store.TrackingFeature) engine.Event {
	eventName := string(ev.Name)
	// Drop invalid G+F vars silently here (dedupe contract):
	// mergedChecked would record a second SkippedUnit for the same
	// var (PRURL "" differs from the PR-context unit a PR event
	// this poll already recorded — exactly one drop record per bad
	// var per poll, pinned by TestSnapshotDropsInvalidVars in
	// poll_snapshot_test.go). Feature-context drops stay silent;
	// PR-context drops record. If the feature event is the only
	// event for the feature this poll, a bad feature var therefore
	// drops with no SkippedUnit — acceptable per contract: the
	// runner's unset-var skip still logs at execution time (D13).
	mergedFeature, _ := config.DropInvalidVars(mergedVars(b.cfg.Vars, feature.Vars))
	runs := []engine.ResolvedRun{}
	appendRun := func(scope engine.HookScope, hook store.HookConfig) {
		runs = append(runs, resolvedRunForAction(scope, feature.Name, "", hook, b.cfg, ev.Context, mergedFeature))
	}
	for ordinal, hook := range b.cfg.Hooks[eventName] {
		if reason, bad := hookKindSkipReason(hook, ordinal); bad {
			b.addSkip(store.SkippedUnit{Feature: feature.Name, Block: "hooks", Item: eventName, Reason: reason})
			continue
		}
		if hook.Mode != "" {
			b.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				Block:   "hooks",
				Item:    eventName,
				Reason:  fmt.Sprintf("global hook with mode %q at ordinal %d: mode is only valid on feature hooks; hook skipped", hook.Mode, ordinal),
			})
			continue
		}
		appendRun(engine.ScopeGlobal, hook)
	}
	for ordinal, hook := range feature.Hooks[eventName] {
		if reason, bad := hookKindSkipReason(hook, ordinal); bad {
			b.addSkip(store.SkippedUnit{Feature: feature.Name, Block: "hooks", Item: eventName, Reason: reason})
			continue
		}
		switch hook.Mode {
		case "", "feature":
			appendRun(engine.ScopeFeature, hook)
		case "per_pr":
			b.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				Block:   "hooks",
				Item:    eventName,
				Reason:  fmt.Sprintf("feature hook with mode %q at ordinal %d on a feature event: per_pr is not valid on feature-event hooks; hook skipped", hook.Mode, ordinal),
			})
		default:
			b.addSkip(store.SkippedUnit{
				Feature: feature.Name,
				Block:   "hooks",
				Item:    eventName,
				Reason:  fmt.Sprintf("invalid hook mode %q at ordinal %d: hook skipped", hook.Mode, ordinal),
			})
		}
	}
	ev.Runs = runs
	return ev
}

// scheduleRuns expands one schedule's actions into snapshot runs
// for one context (SPEC-ACTIONS section 4): contexts first (the
// callers here are per-context), then actions in list order. The
// kind guard runs per action with the schedule unit identity
// (Feature + Block "schedules" + Item schedule name, no PRURL), so
// a kind-invalid action logs once per poll per
// (feature, schedule, ordinal) even under per_pr fan-out.
func (b *snapshotBuilder) scheduleRuns(scope engine.HookScope, featureName, name string, cfg store.ScheduleConfig, ctx engine.EventContext, vars store.VarMap) []engine.ResolvedRun {
	runs := []engine.ResolvedRun{}
	for ordinal, action := range cfg.Actions {
		if reason, bad := hookKindSkipReason(action, ordinal); bad {
			b.addSkip(store.SkippedUnit{Feature: featureName, Block: "schedules", Item: name, Reason: reason})
			continue
		}
		runs = append(runs, resolvedRunForAction(scope, featureName, name, action, b.cfg, ctx, vars))
	}
	return runs
}

// resolveSchedulePR attaches the schedule's runs to one fired PR
// schedule_due event (SPEC-HOOKS-V2 section 6, D3): every action is
// a run (schedule_due binds no hooks at any scope, D21), in PR
// context with G+F+P vars (nearer wins, invalid vars dropped via
// mergedChecked exactly like PR events), scope "pr" (the entry
// owning the schedule), and per-action timeouts resolved like
// hooks' (notify pinned to 0). ctx is the PR context the scheduler
// built via engine.PRContextForSchedule; the poll's per-feature
// counts are stamped here (section 7 unconditional), as on PR
// events. Runs carry Schedule=name so the runner's actions.log
// records name it.
func (b *snapshotBuilder) resolveSchedulePR(ctx engine.EventContext, feature store.TrackingFeature, tracked store.TrackedPR, name string, cfg store.ScheduleConfig) engine.Event {
	ctx = b.countsFor(feature.Name).Stamp(ctx)
	vars := b.mergedChecked(feature.Name, tracked.URL, b.cfg.Vars, feature.Vars, tracked.Vars)
	return engine.Event{
		Name:    engine.EventScheduleDue,
		Context: ctx,
		Runs:    b.scheduleRuns(engine.ScopePR, feature.Name, name, cfg, ctx, vars),
	}
}

// resolveSchedulePerPR attaches the schedule's runs for one PR to
// one fired mode: per_pr feature schedule_due event (D4): every
// action in that PR's PR context (ctx built by the scheduler via
// engine.PRContextForSchedule, counts stamped here) with G+F+P
// vars mergedChecked per PR (invalid-var drops recorded with that
// PR's URL, like PR events) — contexts first, then actions in list
// order inside each. Scope is "feature" — the OWNING entry's scope
// (D4 decision, consistent with D3: a schedule run's scope names
// its owning entry, while its context names the PR). LogEntry.Scope
// therefore reads "feature" and LogEntry.Schedule the schedule
// name on every fan-out run.
func (b *snapshotBuilder) resolveSchedulePerPR(ctx engine.EventContext, feature store.TrackingFeature, tracked store.TrackedPR, name string, cfg store.ScheduleConfig) engine.Event {
	ctx = b.countsFor(feature.Name).Stamp(ctx)
	vars := b.mergedChecked(feature.Name, tracked.URL, b.cfg.Vars, feature.Vars, tracked.Vars)
	return engine.Event{
		Name:    engine.EventScheduleDue,
		Context: ctx,
		Runs:    b.scheduleRuns(engine.ScopeFeature, feature.Name, name, cfg, ctx, vars),
	}
}

// resolveScheduleFeature attaches the schedule's runs to one fired
// feature-mode schedule_due event (D3): every action in pure
// feature context (counts stamped, PR fields empty), G+F vars,
// scope "feature". Invalid-var drops are silent here, mirroring
// resolveFeature's dedupe contract (one drop record per bad var
// per poll comes from PR-context resolution; the runner's
// unset-var skip still logs at execution time, D13). mode per_pr
// fan-out is D4 (resolveSchedulePerPR above).
func (b *snapshotBuilder) resolveScheduleFeature(ctx engine.EventContext, feature store.TrackingFeature, name string, cfg store.ScheduleConfig) engine.Event {
	ctx = b.countsFor(feature.Name).Stamp(ctx)
	mergedFeature, _ := config.DropInvalidVars(mergedVars(b.cfg.Vars, feature.Vars))
	return engine.Event{
		Name:    engine.EventScheduleDue,
		Context: ctx,
		Runs:    b.scheduleRuns(engine.ScopeFeature, feature.Name, name, cfg, ctx, mergedFeature),
	}
}

// mergedVars merges var maps left-to-right, nearer (later) scopes
// winning per key (D4). The merge itself lives in config.MergeVars
// (shared with keybinding row resolution, A7); callers clone per run
// via cloneVars.
func mergedVars(scopes ...store.VarMap) store.VarMap {
	return config.MergeVars(scopes...)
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
