package core

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/config"
	"pr-manager/internal/store"
)

// Issue #11 defaults template copy: the `defaults:` block of
// config.yaml is a template that never fires by itself (poll reads
// only live global/feature/PR hooks). The CLI layer opts in per
// add/create (AddPRsOptions.WithDefaults /
// CreateFeatureOptions.WithDefaults, set from pr add / feature
// create unless --skip-global-defaults); the TUI never sets the
// flag, so TUI adds copy nothing by construction (SPEC section
// 10.4 CLI-only exception). Copies land at pr scope only, are
// snapshot-frozen (later template edits never retune existing
// PRs), materialize command-hook timeouts at copy time, and
// never fail the add over a collision: explicit flags win
// (coarse (event, kind, payload) for hooks, name for schedules,
// literal key / normalised env name for vars, explicit stamps
// over default stamps), everything else is fill-missing.

// DefaultsApplied reports what the defaults copy stored on one PR
// (and what it skipped, with the reason). Keys in skipped Reason:
// "explicit_wins" (an explicit flag on this add suppressed the
// default), "already_present" (fill-missing: the PR already has
// it), "env_collision" (a defaults var whose normalised env name
// collides with a different literal key in the effective set).
type DefaultsApplied struct {
	Hooks     []DefaultsHookRef `json:"hooks,omitempty"`
	Schedules []string          `json:"schedules,omitempty"`
	Vars      []string          `json:"vars,omitempty"`
	Stamps    []string          `json:"stamps,omitempty"` // self_reviewed|snooze
	Skipped   []DefaultsSkipped `json:"skipped,omitempty"`
}

// DefaultsHookRef is one copied hook: event + stored index.
type DefaultsHookRef struct {
	Event string `json:"event"`
	Index int    `json:"index"`
}

// DefaultsSkipped is one suppressed defaults item. Kind is
// hook|schedule|var|stamp; only the identifying field for the
// kind is set (Event/Key/Name respectively; stamp skips carry
// the stamp name in Key).
type DefaultsSkipped struct {
	Kind   string `json:"kind"`
	Event  string `json:"event,omitempty"`
	Name   string `json:"name,omitempty"`
	Key    string `json:"key,omitempty"`
	Reason string `json:"reason"`
}

// ApplyDefaultsResult is the outcome of pr/feature apply-defaults
// backfill: per-URL applied reports (canonical stored URL keys).
type ApplyDefaultsResult struct {
	Feature         string                      `json:"feature"`
	DefaultsApplied map[string]*DefaultsApplied `json:"defaults_applied,omitempty"`
	Noop            bool                        `json:"noop,omitempty"`
}

func (a *DefaultsApplied) empty() bool {
	return a == nil || (len(a.Hooks) == 0 && len(a.Schedules) == 0 && len(a.Vars) == 0 && len(a.Stamps) == 0)
}

// defaultsTemplate is a loaded, validated defaults template plus
// the config it came from (timeout resolution) and its parsed
// stamp snooze (nil = no stamp snooze).
type defaultsTemplate struct {
	cfg       store.Config
	tpl       *store.DefaultsConfig
	snoozeFor *time.Duration
}

func (t *defaultsTemplate) active() bool {
	return t != nil && t.tpl != nil && !t.tpl.IsEmpty()
}

// loadDefaultsTemplate loads and strictly validates the
// `defaults:` template. A missing config.yaml reads as an empty
// template. An invalid template is a config_invalid exit-2 error
// (the copy that called this fails atomically, nothing written).
func (s *Service) loadDefaultsTemplate() (*defaultsTemplate, error) {
	f, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &defaultsTemplate{}, nil
		}
		return nil, err
	}
	cfg, err := store.DecodeConfig(f)
	if err != nil {
		return nil, err
	}
	tpl := cfg.Defaults
	if tpl.IsEmpty() {
		return &defaultsTemplate{cfg: cfg, tpl: tpl}, nil
	}
	// Node-tree bar (config.Validate, defaults paths only): catches
	// what the decoded struct cannot see — mode: presence (incl.
	// empty/null), both-kinds items, empty schedule names. A
	// defaults path error fails the copy atomically, exactly like
	// config validate / daemon start (strict bar parity).
	nodeRes := config.Validate(f, false)
	var nodeErrs []string
	for _, issue := range nodeRes.Errors {
		if issue.Path == "defaults" || strings.HasPrefix(issue.Path, "defaults.") || strings.HasPrefix(issue.Path, "defaults[") {
			nodeErrs = append(nodeErrs, issue.String())
		}
	}
	if len(nodeErrs) > 0 {
		return nil, usageError("config_invalid",
			fmt.Sprintf("config.yaml: invalid defaults template: %s", strings.Join(nodeErrs, "; ")),
			"Fix the defaults block in config.yaml (run 'pr-manager config validate'); nothing was written")
	}
	if err := validateDefaultsTemplate(cfg, tpl); err != nil {
		return nil, err
	}
	out := &defaultsTemplate{cfg: cfg, tpl: tpl}
	if tpl.Stamps != nil && strings.TrimSpace(tpl.Stamps.Snooze) != "" {
		d, perr := config.ParseDefaultsSnoozeDuration(tpl.Stamps.Snooze)
		if perr != nil {
			return nil, usageError("config_invalid",
				fmt.Sprintf("config.yaml: defaults.stamps.snooze %q: %v", tpl.Stamps.Snooze, perr),
				"Fix defaults.stamps.snooze in config.yaml (relative duration like 24h); nothing was written")
		}
		out.snoozeFor = &d
	}
	return out, nil
}

// validateDefaultsTemplate applies the strict PR-shape bar to the
// decoded template (config validate walks the node tree; this is
// the copy-time twin over decoded structs, reusing the entry
// validators so writers, copy, and validate share one bar).
func validateDefaultsTemplate(cfg store.Config, tpl *store.DefaultsConfig) error {
	bad := func(format string, args ...any) error {
		return usageError("config_invalid",
			fmt.Sprintf("config.yaml: defaults: %s", fmt.Sprintf(format, args...)),
			"Fix the defaults block in config.yaml (run 'pr-manager config validate'); nothing was written")
	}
	for _, event := range orderedHookEvents(tpl.Hooks) {
		for _, h := range tpl.Hooks[event] {
			// Both-kinds must fail, never silently pick notify
			// (the node bar catches this too; belt and braces so
			// the decoded bar is sound on its own).
			if h.Notify != nil && strings.TrimSpace(h.Command) != "" {
				return bad("hook for event %q has both command and notify (exactly one kind per item)", event)
			}
			in := hookInputFromConfig(h)
			if _, _, verr := validateHookInput("pr", event, in); verr != nil {
				return bad("%v", verr)
			}
		}
	}
	for _, name := range sortedScheduleNames(tpl.Schedules) {
		if _, nerr := validateScheduleName(name); nerr != nil {
			return bad("%v", nerr)
		}
		sc := tpl.Schedules[name]
		for i, act := range sc.Actions {
			if act.Notify != nil && strings.TrimSpace(act.Command) != "" {
				return bad("schedule %q action %d has both command and notify", name, i)
			}
			if act.Mode != "" {
				return bad("schedule %q action %d carries mode %q (mode is not allowed inside defaults schedule actions)", name, i, act.Mode)
			}
		}
		// validateScheduleInput rejects a pr-scope mode via
		// ModeSet; a decoded schedule Mode is that signal. It
		// also rejects duplicate identical actions.
		in := scheduleInputFromConfig(sc)
		if _, verr := validateScheduleInput("pr", in); verr != nil {
			return bad("schedule %q: %v", name, verr)
		}
	}
	seenEnv := map[string]string{}
	totalRendered := 0
	for key, node := range tpl.Vars {
		if !config.IsValidVarKey(key) {
			return bad("invalid var key %q (want [A-Za-z0-9_-]+)", key)
		}
		rendered, rerr := store.RenderVarValue(node)
		if rerr != nil {
			return bad("var %q: %v", key, rerr)
		}
		if len(rendered) > store.MaxVarRenderBytes {
			return bad("var %q rendered value is %d bytes, over the 128 KiB cap", key, len(rendered))
		}
		totalRendered += len(rendered)
		env := config.VarEnvName(key)
		if prev, dup := seenEnv[env]; dup {
			return bad("var keys %q and %q collide inside defaults vars: both normalise to env name %s", prev, key, env)
		}
		seenEnv[env] = key
	}
	if totalRendered > config.MaxTotalVarRenderBytes {
		return bad("total rendered defaults var values %d bytes exceed the 256 KiB cap", totalRendered)
	}
	if tpl.Stamps != nil && strings.TrimSpace(tpl.Stamps.Snooze) != "" {
		raw := strings.TrimSpace(tpl.Stamps.Snooze)
		if _, terr := time.Parse(time.RFC3339, raw); terr == nil {
			return bad("stamps.snooze must be a relative duration (like 24h), not an absolute timestamp")
		}
		if _, perr := config.ParseDefaultsSnoozeDuration(raw); perr != nil {
			return bad("stamps.snooze %q: %v", raw, perr)
		}
	}
	return nil
}

func hookInputFromConfig(h store.HookConfig) HookInput {
	in := HookInput{Timeout: h.TimeoutSeconds}
	if h.Notify != nil {
		in.NotifyBody = h.Notify.Body
		in.NotifyBodySet = true
		in.NotifyTitle = h.Notify.Title
		in.NotifyTitleSet = h.Notify.Title != ""
	} else {
		in.Command = h.Command
		in.CommandSet = true
	}
	if h.Mode != "" {
		in.Mode = h.Mode
		in.ModeSet = true
	}
	return in
}

func scheduleInputFromConfig(sc store.ScheduleConfig) ScheduleInput {
	in := ScheduleInput{
		Cron:     sc.Cron,
		Timezone: sc.Timezone,
		Expiry:   sc.Expiry,
	}
	if sc.Mode != "" {
		in.Mode = sc.Mode
		in.ModeSet = true
	}
	for _, act := range sc.Actions {
		in.Actions = append(in.Actions, hookInputFromConfig(act))
	}
	return in
}

// coarseHookKey is the explicit-wins suppression key for hooks
// (issue #11 Q2, decided coarse): (event, kind, normalised
// payload), ignoring timeout and mode. Payload normalisation is
// the stored identity payload (exact command; notify body plus
// effective title).
func coarseHookKey(event string, h store.HookConfig) string {
	if h.Notify != nil {
		return event + "\x00notify\x00" + effectiveNotifyTitle(h.Notify.Title) + "\x00" + h.Notify.Body
	}
	return event + "\x00command\x00" + h.Command
}

// materializeHook stamps the resolved timeout into a copied
// command hook (template timeout -> hook_defaults -> 30s, issue
// #11 Q9). Notify hooks are unchanged.
func materializeHook(cfg store.Config, h store.HookConfig) store.HookConfig {
	if h.Notify != nil {
		h.Mode = ""
		return h
	}
	t := store.EffectiveTimeoutSeconds(h, cfg)
	h.TimeoutSeconds = &t
	h.Mode = ""
	return h
}

func materializeSchedule(cfg store.Config, sc store.ScheduleConfig) store.ScheduleConfig {
	sc.Mode = ""
	for i, act := range sc.Actions {
		sc.Actions[i] = materializeHook(cfg, act)
	}
	return sc
}

// cloneYAMLNode deep-copies a YAML node (aliases unwrap to a clone
// of their target) so a copied var value never shares nodes with
// the config document it came from.
func cloneYAMLNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return store.NullNode()
	}
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	out := *node
	out.Content = nil
	out.Alias = nil
	for _, child := range node.Content {
		out.Content = append(out.Content, cloneYAMLNode(child))
	}
	return &out
}

// applyDefaultsToPRNode copies the template onto one PR entry
// node (fill-missing, explicit-wins) inside the caller's
// transaction. Callers apply explicit vars/hooks/schedules/marks
// first; explicit parameters name them so suppression reasons
// distinguish explicit_wins from already_present. envScopes are
// the effective-set var maps the env-collision bar checks besides
// the PR entry's own vars (global, feature).
func applyDefaultsToPRNode(prNode *yaml.Node, tmpl *defaultsTemplate, explicitHooks []preparedHook, explicitSchedules []preparedSchedule, explicitVarKeys map[string]bool, explicitVarEnvScopes []store.VarMap, explicitSelfReviewed, explicitSnooze bool, now time.Time) (*DefaultsApplied, error) {
	applied := &DefaultsApplied{}
	if tmpl == nil || !tmpl.active() {
		return applied, nil
	}
	tpl := tmpl.tpl

	var tp store.TrackedPR
	if err := prNode.Decode(&tp); err != nil {
		return nil, usageError("tracking_invalid",
			fmt.Sprintf("tracking.yaml: %v", err),
			"Fix the PR entry in tracking.yaml; nothing was written")
	}

	// Hooks (explicit-wins on the coarse key, then fill-missing).
	explicitCoarse := map[string]bool{}
	for _, h := range explicitHooks {
		if h.Scope == "pr" {
			explicitCoarse[coarseHookKey(h.Event, h.Config)] = true
		}
	}
	presentCoarse := map[string]bool{}
	for event, list := range tp.Hooks {
		for _, h := range list {
			presentCoarse[coarseHookKey(event, h)] = true
		}
	}
	for _, event := range orderedHookEvents(tpl.Hooks) {
		for _, h := range tpl.Hooks[event] {
			key := coarseHookKey(event, h)
			switch {
			case explicitCoarse[key]:
				applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "hook", Event: event, Reason: "explicit_wins"})
				continue
			case presentCoarse[key]:
				applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "hook", Event: event, Reason: "already_present"})
				continue
			}
			idx, noop, err := addHookOnEntry(prNode, "pr", event, materializeHook(tmpl.cfg, h))
			if err != nil {
				return nil, err
			}
			if noop {
				applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "hook", Event: event, Reason: "already_present"})
				presentCoarse[key] = true
				continue
			}
			presentCoarse[key] = true
			applied.Hooks = append(applied.Hooks, DefaultsHookRef{Event: event, Index: idx})
		}
	}

	// Schedules (explicit-wins on name, then fill-missing).
	presentSched := map[string]bool{}
	for name := range tp.Schedules {
		presentSched[name] = true
	}
	explicitSched := map[string]bool{}
	for _, s := range explicitSchedules {
		if s.Scope == "pr" {
			explicitSched[s.Name] = true
		}
	}
	for _, name := range sortedScheduleNames(tpl.Schedules) {
		if explicitSched[name] {
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "schedule", Name: name, Reason: "explicit_wins"})
			continue
		}
		if presentSched[name] {
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "schedule", Name: name, Reason: "already_present"})
			continue
		}
		block, err := ensureSchedulesBlock(prNode)
		if err != nil {
			return nil, err
		}
		store.MappingSet(block, name, scheduleEntryNode(materializeSchedule(tmpl.cfg, tpl.Schedules[name])))
		presentSched[name] = true
		applied.Schedules = append(applied.Schedules, name)
	}

	// Vars (explicit literal key wins; existing PR literal key is
	// fill-missing (never overwritten); normalised env collisions
	// against the effective set skip. Values are cloned nodes.)
	presentVars := map[string]bool{}
	for key := range tp.Vars {
		presentVars[key] = true
	}
	envTaken := map[string]string{} // env name -> literal key owning it
	markEnv := func(m store.VarMap) {
		for key := range m {
			envTaken[config.VarEnvName(key)] = key
		}
	}
	for _, scope := range explicitVarEnvScopes {
		markEnv(scope)
	}
	markEnv(tp.Vars)
	varKeys := make([]string, 0, len(tpl.Vars))
	for key := range tpl.Vars {
		varKeys = append(varKeys, key)
	}
	sort.Strings(varKeys)
	for _, key := range varKeys {
		switch {
		case explicitVarKeys[key]:
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "var", Key: key, Reason: "explicit_wins"})
			continue
		case presentVars[key]:
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "var", Key: key, Reason: "already_present"})
			continue
		}
		if owner, clash := envTaken[config.VarEnvName(key)]; clash && owner != key {
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "var", Key: key, Reason: "env_collision"})
			continue
		}
		block, err := ensureVarsBlock(prNode, "tracking")
		if err != nil {
			return nil, err
		}
		store.MappingSet(block, key, cloneYAMLNode(tpl.Vars[key]))
		presentVars[key] = true
		envTaken[config.VarEnvName(key)] = key
		applied.Vars = append(applied.Vars, key)
	}

	// Stamps (fill-missing only; explicit stamps win).
	if tpl.Stamps != nil && tpl.Stamps.SelfReviewed {
		switch {
		case explicitSelfReviewed:
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "stamp", Key: "self_reviewed", Reason: "explicit_wins"})
		case store.MappingGet(prNode, "self_reviewed_at") != nil && !isNullNode(store.MappingGet(prNode, "self_reviewed_at")):
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "stamp", Key: "self_reviewed", Reason: "already_present"})
		default:
			store.MappingSet(prNode, "self_reviewed_at", store.TimestampNode(now))
			applied.Stamps = append(applied.Stamps, "self_reviewed")
		}
	}
	if tmpl.snoozeFor != nil {
		switch {
		case explicitSnooze:
			applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "stamp", Key: "snooze", Reason: "explicit_wins"})
		default:
			skip := false
			if node := store.MappingGet(prNode, "snoozed_until"); node != nil && !isNullNode(node) {
				var until time.Time
				if derr := node.Decode(&until); derr == nil && until.After(now) {
					skip = true
				}
			}
			if skip {
				applied.Skipped = append(applied.Skipped, DefaultsSkipped{Kind: "stamp", Key: "snooze", Reason: "already_present"})
			} else {
				until := now.Add(*tmpl.snoozeFor).UTC().Truncate(time.Second)
				store.MappingSet(prNode, "snoozed_until", store.TimestampNode(until))
				applied.Stamps = append(applied.Stamps, "snooze")
			}
		}
	}
	return applied, nil
}

// --- Backfill (pr/feature apply-defaults, issue #11 Q4/Q5) -------
//
// Fill-missing only, idempotent (second run is a noop), never
// overwrites divergent values. Archived targets reject with
// exit 2 and nothing written. Not confirm-gated (SPEC section
// 10.6 confirm list does not include apply-defaults), but it
// does plant daemon-executed actions the safety text names.

func (s *Service) loadDefaultsForBackfill() (*defaultsTemplate, error) {
	return s.loadDefaultsTemplate()
}

func archivedFeatureError(name string) error {
	return usageError("feature_archived",
		fmt.Sprintf("feature %q is archived", name),
		fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"' first", name))
}

// ApplyDefaultsToPR backfills the current defaults template onto
// one tracked PR (fill-missing, pr scope).
func (s *Service) ApplyDefaultsToPR(ref PRRef) (ApplyDefaultsResult, error) {
	if err := s.requireStore(); err != nil {
		return ApplyDefaultsResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	feature, _, ok := findFeatureDecoded(tr, resolved.Feature)
	if ok && feature.Archived {
		return ApplyDefaultsResult{}, archivedFeatureError(resolved.Feature)
	}
	tmpl, err := s.loadDefaultsForBackfill()
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	result := ApplyDefaultsResult{Feature: resolved.Feature}
	if !tmpl.active() {
		result.Noop = true
		return result, nil
	}
	now := s.now()
	appliedByURL := map[string]*DefaultsApplied{}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		ff, _, found := findFeatureDecoded(fresh, resolved.Feature)
		if !found {
			return featureNotFoundError(resolved.Feature, fresh)
		}
		if ff.Archived {
			return archivedFeatureError(resolved.Feature)
		}
		_, prNode, ferr := findPRNode(doc, resolved.PR.URL)
		if ferr != nil {
			return ferr
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		applied, aerr := applyDefaultsToPRNode(prNode, tmpl, nil, nil, nil, []store.VarMap{tmpl.cfg.Vars, ff.Vars}, false, false, now)
		if aerr != nil {
			return aerr
		}
		appliedByURL[resolved.PR.URL] = applied
		return nil
	})
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	result.DefaultsApplied = appliedByURL
	result.Noop = allDefaultsEmpty(appliedByURL)
	if !result.Noop {
		s.SignalDaemon()
	}
	return result, nil
}

// ApplyDefaultsToFeature backfills the current defaults template
// onto every PR of one feature in a single transaction.
func (s *Service) ApplyDefaultsToFeature(name string) (ApplyDefaultsResult, error) {
	if err := s.requireStore(); err != nil {
		return ApplyDefaultsResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	feature, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return ApplyDefaultsResult{}, featureNotFoundError(name, tr)
	}
	if feature.Archived {
		return ApplyDefaultsResult{}, archivedFeatureError(name)
	}
	tmpl, err := s.loadDefaultsForBackfill()
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	result := ApplyDefaultsResult{Feature: name}
	if !tmpl.active() {
		result.Noop = true
		return result, nil
	}
	now := s.now()
	appliedByURL := map[string]*DefaultsApplied{}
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
		if ff.Archived {
			return archivedFeatureError(name)
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, name)
		if node == nil {
			return featureNotFoundError(name, fresh)
		}
		prsSeq, err := featurePRSeq(node, false)
		if err != nil {
			return err
		}
		for _, prNode := range prsSeq.Content {
			var tp store.TrackedPR
			if derr := prNode.Decode(&tp); derr != nil {
				return usageError("tracking_invalid", fmt.Sprintf("tracking.yaml: %v", derr), "Fix the PR entries in tracking.yaml; nothing was written")
			}
			applied, aerr := applyDefaultsToPRNode(prNode, tmpl, nil, nil, nil, []store.VarMap{tmpl.cfg.Vars, ff.Vars}, false, false, now)
			if aerr != nil {
				return aerr
			}
			appliedByURL[tp.URL] = applied
		}
		return nil
	})
	if err != nil {
		return ApplyDefaultsResult{}, err
	}
	result.DefaultsApplied = appliedByURL
	result.Noop = allDefaultsEmpty(appliedByURL)
	if !result.Noop {
		s.SignalDaemon()
	}
	return result, nil
}

func allDefaultsEmpty(m map[string]*DefaultsApplied) bool {
	for _, a := range m {
		if !a.empty() {
			return false
		}
	}
	return true
}
