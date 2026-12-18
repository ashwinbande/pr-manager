package config

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Tracking validation (SPEC-HOOKS-V2 section 7, ticket A6): the
// warn-first half of `config validate`. This walk reports — without
// aborting on the first problem and without ever failing the daemon
// (D24) — every hard-class tracking problem into Result.TrackingIssues
// (unknown events, quoted/unknown placeholders, matrix breaks, bad
// var keys, env collisions, oversize vars, shape problems, unknown
// keys) and warn-only problems into Result.TrackingWarnings
// (secret-looking var keys, var references unknown to an entry's
// effective set). Cron/tz validation of schedules proper is stage (d)
// and deliberately absent here.
//
// Effective var sets follow D4: a feature entry's set is G+F, a PR
// entry's is G+F+P, nearer scopes winning per literal key. Key
// charset and secret checks run per entry as written; collision,
// per-var size and total size run on effective sets (winning entries
// only). Feature-entry hook unknown-var warnings run against
// G+F plus the union of the feature's PR var keys (a feature per_pr
// run sees its PR's vars); PR-entry warnings run against G+F+P.

func (r *Result) validateTrackingFile(cfgFile, trFile *store.NodeFile) {
	r.UnknownTrackingKeys = store.UnknownTrackingKeys(trFile.Doc())
	for _, uk := range r.UnknownTrackingKeys {
		r.TrackingIssues = append(r.TrackingIssues, Issue{Path: uk.Path, Line: uk.Line, Message: fmt.Sprintf("unknown key %q", uk.Key)})
	}

	root, err := trFile.RootMapping()
	if err != nil {
		r.TrackingIssues = append(r.TrackingIssues, Issue{Path: trFile.Path, Message: err.Error()})
		return
	}
	globalEntries := configGlobalVarEntries(cfgFile)

	_, featuresNode, found := mappingEntry(root, "features")
	if !found || isNullNode(featuresNode) {
		return
	}
	if featuresNode.Kind != yaml.SequenceNode {
		r.trackingError("features", featuresNode, "features must be a list of feature entries")
		return
	}

	for fi, featNode := range featuresNode.Content {
		featPath := fmt.Sprintf("features[%d]", fi)
		if featNode.Kind != yaml.MappingNode {
			r.trackingError(featPath, featNode, "feature entry must be a mapping")
			continue
		}
		r.checkDuplicateBlockKeys(featNode, featPath)
		r.checkOnMerged(featNode, featPath)
		r.checkIconColor(featNode, featPath)
		featureEntries := r.trackingVarsEntries(featNode, featPath+".vars")
		gf := mergeVarEntries(globalEntries, featureEntries)
		r.checkEffectiveVars(gf, featPath+".vars")

		prInfos := r.collectPRInfos(featNode, featPath)
		unionKeys := varKeySetOf(gf)
		for _, pr := range prInfos {
			for k := range varKeySetOf(pr.entries) {
				unionKeys[k] = true
			}
		}
		r.validateEntryHooks(featNode, "feature", featPath, unionKeys)
		r.validateTrackingScheduleActions(featNode, "feature", featPath, varKeySetOf(gf), unionKeys)
		r.validateEntryActions(featNode, "feature", featPath, unionKeys)

		for _, pr := range prInfos {
			gfp := mergeVarEntries(gf, pr.entries)
			r.checkEffectiveVars(gfp, pr.path+".vars")
			r.validateEntryHooks(pr.node, "pr", pr.path, varKeySetOf(gfp))
			r.validateTrackingScheduleActions(pr.node, "pr", pr.path, varKeySetOf(gfp), varKeySetOf(gfp))
			r.validateEntryActions(pr.node, "pr", pr.path, varKeySetOf(gfp))
		}
	}

	r.TrackingIssues = dedupeIssues(r.TrackingIssues)
	r.TrackingWarnings = dedupeIssues(r.TrackingWarnings)
}

type prInfo struct {
	node    *yaml.Node
	path    string
	entries []varEntry
}

func (r *Result) collectPRInfos(featNode *yaml.Node, featPath string) []prInfo {
	_, prsNode, found := mappingEntry(featNode, "prs")
	if !found || isNullNode(prsNode) {
		return nil
	}
	if prsNode.Kind != yaml.SequenceNode {
		r.trackingError(featPath+".prs", prsNode, "prs must be a list of PR entries")
		return nil
	}
	var out []prInfo
	for pi, prNode := range prsNode.Content {
		prPath := fmt.Sprintf("%s.prs[%d]", featPath, pi)
		if prNode.Kind != yaml.MappingNode {
			r.trackingError(prPath, prNode, "PR entry must be a mapping")
			continue
		}
		r.checkDuplicateBlockKeys(prNode, prPath)
		entries := r.trackingVarsEntries(prNode, prPath+".vars")
		out = append(out, prInfo{node: prNode, path: prPath, entries: entries})
	}
	return out
}

// trackingVarsEntries reads one entry's vars block with node-level
// reporting: shape and duplicate-key problems are hard tracking
// issues; charset errors are hard; secret-looking keys warn.
func (r *Result) trackingVarsEntries(entryNode *yaml.Node, path string) []varEntry {
	_, varsNode, found := mappingEntry(entryNode, "vars")
	if !found || isNullNode(varsNode) {
		return nil
	}
	if varsNode.Kind != yaml.MappingNode {
		r.trackingError(path, varsNode, "vars must be a mapping of var keys to values")
		return nil
	}
	var dupIssues []Issue
	entries := entriesFromVarsNode(varsNode, path, &dupIssues)
	r.TrackingIssues = append(r.TrackingIssues, dupIssues...)
	checkVarBasics(entries, &r.TrackingIssues, &r.TrackingWarnings)
	return entries
}

// checkEffectiveVars runs the size, collision and total-cap checks
// over one effective set.
func (r *Result) checkEffectiveVars(entries []varEntry, basePath string) {
	sizes := checkVarSizes(entries, &r.TrackingIssues)
	checkVarCollisionsAndTotal(entries, sizes, basePath, &r.TrackingIssues)
}

// checkDuplicateBlockKeys reports a vars/hooks/schedules block key
// written twice on one entry (extraction helpers read the first
// occurrence; the second would otherwise vanish silently).
func (r *Result) checkDuplicateBlockKeys(entryNode *yaml.Node, entryPath string) {
	seen := map[string]bool{}
	for i := 0; i+1 < len(entryNode.Content); i += 2 {
		keyNode := entryNode.Content[i]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		switch keyNode.Value {
		case "vars", "hooks", "schedules", "actions":
			if seen[keyNode.Value] {
				r.trackingError(entryPath+"."+keyNode.Value, keyNode, "duplicate block key %q on one entry (first block wins)", keyNode.Value)
			}
			seen[keyNode.Value] = true
		}
	}
}

// checkOnMerged validates one feature entry's on_merged key
// (issue #9): absent/null = keep default; otherwise the scalar must
// be keep or remove. Unlike other tracking findings this is a hard
// error (issue Done-when: config validate rejects bad values) —
// a bad value silently deciding keep-vs-remove is worse than a
// failed validate.
func (r *Result) checkOnMerged(featNode *yaml.Node, featPath string) {
	_, node, found := mappingEntry(featNode, "on_merged")
	if !found {
		return
	}
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if isNullNode(node) {
		return
	}
	issue := Issue{Path: featPath + ".on_merged", Line: node.Line}
	if node.Kind != yaml.ScalarNode {
		issue.Message = "on_merged must be keep or remove"
		r.Errors = append(r.Errors, issue)
		return
	}
	if !store.ValidOnMerged(node.Value) {
		issue.Message = fmt.Sprintf("invalid on_merged %q (want keep or remove)", node.Value)
		r.Errors = append(r.Errors, issue)
	}
}

// checkIconColor validates one feature entry's icon/color keys
// (issue #17): absent/null = unset; otherwise icon must be a single
// emoji grapheme and color a preset name. Hard errors in
// r.Errors like on_merged (config validate rejects, exit 2);
// rendering falls back to no icon / default background until fixed.
func (r *Result) checkIconColor(featNode *yaml.Node, featPath string) {
	for _, key := range []string{"icon", "color"} {
		_, node, found := mappingEntry(featNode, key)
		if !found {
			continue
		}
		for node.Kind == yaml.AliasNode && node.Alias != nil {
			node = node.Alias
		}
		if isNullNode(node) {
			continue
		}
		issue := Issue{Path: featPath + "." + key, Line: node.Line}
		if node.Kind != yaml.ScalarNode {
			issue.Message = key + " must be a scalar"
			r.Errors = append(r.Errors, issue)
			continue
		}
		switch key {
		case "icon":
			if !store.ValidIcon(node.Value) {
				issue.Message = fmt.Sprintf("invalid icon %q (want a single emoji grapheme)", node.Value)
				r.Errors = append(r.Errors, issue)
			}
		case "color":
			if !store.ValidColor(node.Value) {
				issue.Message = fmt.Sprintf("invalid color %q (want one of: %s)", node.Value, strings.Join(store.FeatureColorNames, ", "))
				r.Errors = append(r.Errors, issue)
			}
		}
	}
}

func (r *Result) trackingError(path string, node *yaml.Node, format string, args ...any) {
	issue := Issue{Path: path, Message: fmt.Sprintf(format, args...)}
	if node != nil {
		issue.Line = node.Line
	}
	r.TrackingIssues = append(r.TrackingIssues, issue)
}

// validateEntryHooks validates one feature or PR entry's hooks block
// at the tracking bar. scope is "feature" or "pr".
func (r *Result) validateEntryHooks(entryNode *yaml.Node, scope, entryPath string, effectiveKeys map[string]bool) {
	_, hooksNode, found := mappingEntry(entryNode, "hooks")
	if !found || isNullNode(hooksNode) {
		return
	}
	hooksPath := entryPath + ".hooks"
	if hooksNode.Kind != yaml.MappingNode {
		r.trackingError(hooksPath, hooksNode, "hooks must be a mapping of event -> list of commands")
		return
	}
	seenEvents := map[string]bool{}
	for i := 0; i+1 < len(hooksNode.Content); i += 2 {
		keyNode, listNode := hooksNode.Content[i], hooksNode.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			r.trackingError(hooksPath, keyNode, "hooks block has a non-scalar event key")
			continue
		}
		event := keyNode.Value
		eventPath := hooksPath + "." + event
		if seenEvents[event] {
			r.trackingError(eventPath, keyNode, "duplicate hook event key %q (first wins)", event)
			continue
		}
		seenEvents[event] = true

		// Bindable matrix + known-event checks.
		switch {
		case event == ScheduleDueEvent:
			r.trackingError(eventPath, keyNode, "%s is not a hook-bindable event at any scope (schedules carry their own actions)", ScheduleDueEvent)
		case scope == "pr" && IsFeatureEvent(event):
			r.trackingError(eventPath, keyNode, "feature event %q cannot be bound on a PR hook (feature events bind at global and feature scope only)", event)
		case !IsKnownHookEvent(event):
			known := append(append([]string{}, KnownEvents...), FeatureEvents...)
			r.trackingError(eventPath, keyNode, "unknown hook event %q (known events: %s)", event, strings.Join(known, ", "))
		}

		if isNullNode(listNode) {
			continue
		}
		if listNode.Kind != yaml.SequenceNode {
			r.trackingError(eventPath, listNode, "hooks for event %q must be a list of commands", event)
			continue
		}
		for idx, item := range listNode.Content {
			itemPath := fmt.Sprintf("%s[%d]", eventPath, idx)
			if item.Kind != yaml.MappingNode {
				r.trackingError(itemPath, item, "hook entry must be a mapping with a command or notify")
				continue
			}
			r.validateEntryHookMode(item, scope, event, itemPath)
			validateActionItem(item, itemPath, r.trackingActionReporters(effectiveKeys))
		}
	}
}

// trackingActionReporters builds the tracking-bar reporters for the
// shared action validator: structural problems land in
// TrackingIssues, unknown var references warn in TrackingWarnings
// with the entry-hook wording pattern.
func (r *Result) trackingActionReporters(effectiveKeys map[string]bool) actionReporters {
	return actionReporters{
		errorf:        r.trackingError,
		checkTimeout:  r.checkTrackingPositiveInt,
		effectiveKeys: effectiveKeys,
		unknownVar: func(path string, node *yaml.Node, key string) {
			noun := "command"
			if strings.Contains(path, ".notify.") {
				noun = "action"
			}
			r.TrackingWarnings = append(r.TrackingWarnings, Issue{
				Path:    path,
				Line:    node.Line,
				Message: fmt.Sprintf("hook references unknown var %q for this entry (not in its effective vars; the %s will be skipped at runtime if unset)", key, noun),
			})
		},
	}
}

// validateTrackingScheduleActions is the schedule-actions shape walk
// (SPEC-ACTIONS section 3.7): missing/empty actions: and every
// section 3.1-3.5 rule per action item, reported into TrackingIssues
// (warn-first) via the shared action validator, with unknown-var
// references warning per the entry bar. Cron/tz validation stays
// absent. mode: inside an action is an unknown key at this scope,
// already reported by the schema walk — not re-reported here.
// Effective var sets per schedule mode: a PR schedule uses
// featureKeys (already G+F+P); a feature mode:feature schedule uses
// featureKeys (G+F); a feature mode:per_pr schedule uses perPRKeys
// (G+F plus the union of the feature's PR var keys).
func (r *Result) validateTrackingScheduleActions(entryNode *yaml.Node, scope, entryPath string, featureKeys, perPRKeys map[string]bool) {
	_, schedulesNode, found := mappingEntry(entryNode, "schedules")
	if !found || isNullNode(schedulesNode) {
		return
	}
	schedulesPath := entryPath + ".schedules"
	if schedulesNode.Kind != yaml.MappingNode {
		r.trackingError(schedulesPath, schedulesNode, "schedules must be a mapping of name -> schedule")
		return
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(schedulesNode.Content); i += 2 {
		keyNode, schedNode := schedulesNode.Content[i], schedulesNode.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			r.trackingError(schedulesPath, keyNode, "schedules block has a non-scalar schedule name")
			continue
		}
		name := keyNode.Value
		schedPath := schedulesPath + "." + name
		if seen[name] {
			r.trackingError(schedPath, keyNode, "duplicate schedule name %q (first wins)", name)
			continue
		}
		seen[name] = true
		if isNullNode(schedNode) {
			continue // null schedule = absent, as in tolerant decode
		}
		if schedNode.Kind != yaml.MappingNode {
			r.trackingError(schedPath, schedNode, "schedule entry must be a mapping")
			continue
		}
		effective := featureKeys
		if scope == "feature" {
			if _, modeNode, ok := mappingEntry(schedNode, "mode"); ok && modeNode.Kind == yaml.ScalarNode && modeNode.Value == "per_pr" {
				effective = perPRKeys
			}
		}
		actionsPath := schedPath + ".actions"
		_, actionsNode, hasActions := mappingEntry(schedNode, "actions")
		switch {
		case !hasActions || isNullNode(actionsNode):
			r.trackingError(actionsPath, schedNode, "schedule entry must have at least one action (actions: is missing or empty)")
			continue
		case actionsNode.Kind != yaml.SequenceNode:
			r.trackingError(actionsPath, actionsNode, "schedule actions must be a list of actions")
			continue
		case len(actionsNode.Content) == 0:
			r.trackingError(actionsPath, actionsNode, "schedule entry must have at least one action (actions: is missing or empty)")
			continue
		}
		for idx, item := range actionsNode.Content {
			itemPath := fmt.Sprintf("%s[%d]", actionsPath, idx)
			if item.Kind != yaml.MappingNode {
				r.trackingError(itemPath, item, "schedule action must be a mapping with a command or notify")
				continue
			}
			validateActionItem(item, itemPath, r.trackingActionReporters(effective))
		}
	}
}

// validateEntryHookMode checks the mode field on one entry hook.
// Feature hooks: mode ∈ {"", per_pr, feature}, and per_pr on a
// feature-event hook is a matrix break. PR hooks: a mode field is an
// unknown key at this scope, already reported by the schema walk —
// not re-reported here.
func (r *Result) validateEntryHookMode(item *yaml.Node, scope, event, itemPath string) {
	if scope != "feature" {
		return
	}
	_, modeNode, ok := mappingEntry(item, "mode")
	if !ok {
		return
	}
	if modeNode.Kind != yaml.ScalarNode {
		r.trackingError(itemPath+".mode", modeNode, "hook mode must be a string")
		return
	}
	switch modeNode.Value {
	case "", "per_pr", "feature":
		if modeNode.Value == "per_pr" && IsFeatureEvent(event) {
			r.trackingError(itemPath+".mode", modeNode, "mode: per_pr on feature-event hook %q is not allowed (feature-event hooks always run once per feature)", event)
		}
	default:
		r.trackingError(itemPath+".mode", modeNode, "invalid hook mode %q (want per_pr or feature)", modeNode.Value)
	}
}

func (r *Result) checkTrackingPositiveInt(path string, keyNode, value *yaml.Node) {
	if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
		r.trackingError(path, value, "must be a positive integer, got %q", value.Value)
		return
	}
	n, err := strconv.Atoi(value.Value)
	if err != nil || n <= 0 {
		lineNode := value
		if lineNode.Line == 0 {
			lineNode = keyNode
		}
		r.trackingError(path, lineNode, "must be a positive integer, got %q", value.Value)
	}
}

// configGlobalVarEntries reads the global vars entries (with paths
// and lines) from the config document for effective-set merges.
func configGlobalVarEntries(cfgFile *store.NodeFile) []varEntry {
	if cfgFile == nil {
		return nil
	}
	root, err := cfgFile.RootMapping()
	if err != nil {
		return nil
	}
	_, varsNode, found := mappingEntry(root, "vars")
	if !found || varsNode.Kind != yaml.MappingNode {
		return nil
	}
	return entriesFromVarsNode(varsNode, "vars", nil)
}

// allTrackingVarKeys collects every literal var key defined anywhere
// in the tracking document (any vars block at any level), for the
// global defined-nowhere check.
//
// Alias following uses a recursion PATH set (HIGH-1): a cyclic anchor
// (`vars: &v {x: *v}`) terminates instead of overflowing the stack,
// while a shared anchor reused in sibling positions is still walked
// each time (path membership ends when the first visit returns).
func allTrackingVarKeys(doc *yaml.Node) map[string]bool {
	out := map[string]bool{}
	path := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n == nil || path[n] {
			return
		}
		path[n] = true
		defer delete(path, n)
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				keyNode, valueNode := n.Content[i], n.Content[i+1]
				if keyNode.Value == "vars" && valueNode.Kind == yaml.MappingNode {
					for j := 0; j+1 < len(valueNode.Content); j += 2 {
						if valueNode.Content[j].Kind == yaml.ScalarNode {
							out[valueNode.Content[j].Value] = true
						}
					}
				}
				walk(valueNode)
			}
			return
		}
		for _, child := range n.Content {
			walk(child)
		}
		if n.Alias != nil {
			walk(n.Alias)
		}
	}
	walk(doc)
	return out
}

func dedupeIssues(issues []Issue) []Issue {
	seen := map[string]bool{}
	out := issues[:0]
	for _, issue := range issues {
		id := fmt.Sprintf("%s|%d|%s", issue.Path, issue.Line, issue.Message)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, issue)
	}
	return out
}
