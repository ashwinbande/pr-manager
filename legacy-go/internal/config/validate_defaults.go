package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/cronparse"
)

// Defaults template validation (issue #11, SPEC section 8.6): the
// strict live-global bar. The block is a separate Config field the
// poll never reads, so every item must be PR-bindable (PR event,
// PR hook/schedule shape, no mode: anywhere); anything else would
// plant a never-firing or silently-wrong copy on new PRs. Errors
// here refuse the daemon at startup (config.Validate), fail
// `config validate`, and fail copy (pr add / apply-defaults)
// atomically in core, which re-checks the decoded template with
// the same bars. Stamps draw warnings (never errors) naming their
// reminder effects.

func (r *Result) validateDefaults(root *yaml.Node, trackingKeys map[string]bool) {
	_, defNode, found := mappingEntry(root, "defaults")
	if !found || isNullNode(defNode) {
		return
	}
	if defNode.Kind != yaml.MappingNode {
		r.addError("defaults", defNode, "defaults must be a mapping with hooks/schedules/vars/stamps")
		return
	}
	// Effective var keys for the defaults hook bars: global vars,
	// defaults vars (the copy lands them at PR scope), and (in
	// tracking-aware mode) every tracking entry's keys.
	effective := globalEffectiveVarKeys(root, trackingKeys)
	if _, dvars, ok := mappingEntry(defNode, "vars"); ok && dvars.Kind == yaml.MappingNode {
		for _, e := range entriesFromVarsNode(dvars, "defaults.vars", nil) {
			effective[e.key] = true
		}
	}
	rep := actionReporters{
		errorf:        r.addError,
		checkTimeout:  r.checkPositiveInt,
		effectiveKeys: effective,
		unknownVar: func(path string, node *yaml.Node, key string) {
			if trackingKeys != nil {
				r.addError(path, node, "defaults hook references var %q which is defined in neither global vars, defaults vars, nor any tracking entry", key)
			} else {
				r.Warnings = append(r.Warnings, Issue{Path: path, Line: node.Line, Message: fmt.Sprintf("defaults hook references var %q which is not in global or defaults vars (it may be defined in tracking entries)", key)})
			}
		},
	}
	r.validateDefaultsHooks(defNode, rep)
	r.validateDefaultsSchedules(defNode, rep)
	r.validateDefaultsVars(defNode)
	r.validateDefaultsStamps(defNode)
}

func (r *Result) validateDefaultsHooks(defNode *yaml.Node, rep actionReporters) {
	_, hooks, found := mappingEntry(defNode, "hooks")
	if !found || isNullNode(hooks) {
		return
	}
	if hooks.Kind != yaml.MappingNode {
		r.addError("defaults.hooks", hooks, "defaults.hooks must be a mapping of event -> list of actions")
		return
	}
	for i := 0; i+1 < len(hooks.Content); i += 2 {
		keyNode, listNode := hooks.Content[i], hooks.Content[i+1]
		event := keyNode.Value
		eventPath := "defaults.hooks." + event
		switch {
		case event == ScheduleDueEvent:
			r.addError(eventPath, keyNode, "%s is not a hook-bindable event at any scope (defaults hooks use PR shape)", ScheduleDueEvent)
		case IsFeatureEvent(event):
			r.addError(eventPath, keyNode, "feature event %q cannot be in defaults: defaults hooks are PR-shaped and copy onto PR entries (feature events bind at global/feature scope only)", event)
		case !IsKnownHookEvent(event):
			known := append(append([]string{}, KnownEvents...), FeatureEvents...)
			r.addError(eventPath, keyNode, "unknown hook event %q (known events: %s)", event, strings.Join(known, ", "))
		}
		if isNullNode(listNode) {
			continue
		}
		if listNode.Kind != yaml.SequenceNode {
			r.addError(eventPath, listNode, "defaults hooks for event %q must be a list of actions", event)
			continue
		}
		for idx, item := range listNode.Content {
			itemPath := fmt.Sprintf("%s[%d]", eventPath, idx)
			if item.Kind != yaml.MappingNode {
				r.addError(itemPath, item, "defaults hook entry must be a mapping with a command or notify")
				continue
			}
			if _, _, hasMode := mappingEntry(item, "mode"); hasMode {
				r.addError(itemPath+".mode", item, "mode is not allowed in defaults hooks (defaults use PR shape; there is no defaults scope)")
			}
			validateActionItem(item, itemPath, rep)
		}
	}
}

func (r *Result) validateDefaultsSchedules(defNode *yaml.Node, rep actionReporters) {
	_, schedules, found := mappingEntry(defNode, "schedules")
	if !found || isNullNode(schedules) {
		return
	}
	if schedules.Kind != yaml.MappingNode {
		r.addError("defaults.schedules", schedules, "defaults.schedules must be a mapping of name -> schedule")
		return
	}
	for i := 0; i+1 < len(schedules.Content); i += 2 {
		keyNode, schedNode := schedules.Content[i], schedules.Content[i+1]
		name := keyNode.Value
		schedPath := "defaults.schedules." + name
		if strings.TrimSpace(name) == "" {
			r.addError(schedPath, keyNode, "defaults schedule name must not be empty")
			continue
		}
		if isNullNode(schedNode) || schedNode.Kind != yaml.MappingNode {
			r.addError(schedPath, schedNode, "defaults schedule %q must be a mapping with cron and actions", name)
			continue
		}
		if _, _, hasMode := mappingEntry(schedNode, "mode"); hasMode {
			r.addError(schedPath+".mode", schedNode, "mode is not allowed on defaults schedules (defaults use PR shape; schedule_due binds nowhere)")
		}
		_, cronNode, hasCron := mappingEntry(schedNode, "cron")
		_, tzNode, _ := mappingEntry(schedNode, "timezone")
		switch {
		case !hasCron || isNullNode(cronNode) || cronNode.Kind != yaml.ScalarNode || strings.TrimSpace(cronNode.Value) == "":
			r.addError(schedPath+".cron", schedNode, "defaults schedule %q needs a cron expression", name)
		default:
			tz := ""
			if tzNode != nil && tzNode.Kind == yaml.ScalarNode {
				tz = tzNode.Value
			}
			if _, err := cronparse.Parse(cronNode.Value, tz); err != nil {
				r.addError(schedPath+".cron", cronNode, "invalid defaults schedule cron/timezone: %v", err)
			}
		}
		if _, expiryNode, hasExpiry := mappingEntry(schedNode, "expiry"); hasExpiry && !isNullNode(expiryNode) {
			if expiryNode.Kind != yaml.ScalarNode {
				r.addError(schedPath+".expiry", expiryNode, "defaults schedule expiry must be a duration like 1h")
			} else if d, err := time.ParseDuration(expiryNode.Value); err != nil || d < 0 {
				r.addError(schedPath+".expiry", expiryNode, "invalid defaults schedule expiry %q (want a duration like 1h, or 0 for no expiry)", expiryNode.Value)
			}
		}
		_, actionsNode, hasActions := mappingEntry(schedNode, "actions")
		switch {
		case !hasActions || isNullNode(actionsNode):
			r.addError(schedPath+".actions", schedNode, "defaults schedule %q needs an actions list (>= 1 action)", name)
		case actionsNode.Kind != yaml.SequenceNode:
			r.addError(schedPath+".actions", actionsNode, "defaults schedule actions must be a list")
		case len(actionsNode.Content) == 0:
			r.addError(schedPath+".actions", actionsNode, "defaults schedule %q needs at least one action", name)
		default:
			seenActions := map[string]bool{}
			for idx, item := range actionsNode.Content {
				itemPath := fmt.Sprintf("%s.actions[%d]", schedPath, idx)
				if item.Kind != yaml.MappingNode {
					r.addError(itemPath, item, "defaults schedule action must be a mapping with a command or notify")
					continue
				}
				if _, _, hasMode := mappingEntry(item, "mode"); hasMode {
					r.addError(itemPath+".mode", item, "mode is not allowed inside defaults schedule actions (no mode in PR shape)")
				}
				validateActionItem(item, itemPath, rep)
				// Duplicate identical actions are a copy-bar
				// error (core validateScheduleInput); mirror it
				// here so validate/daemon/copy agree (finding:
				// bars must not diverge).
				if key := defaultsActionIdentity(item); key != "" {
					if seenActions[key] {
						r.addError(itemPath, item, "duplicate action in defaults schedule %q actions list (identical kind/payload/timeout)", name)
					}
					seenActions[key] = true
				}
			}
		}
	}
}

func (r *Result) validateDefaultsVars(defNode *yaml.Node) {
	_, varsNode, found := mappingEntry(defNode, "vars")
	if !found || isNullNode(varsNode) {
		return
	}
	if varsNode.Kind != yaml.MappingNode {
		r.addError("defaults.vars", varsNode, "defaults.vars must be a mapping of var keys to values")
		return
	}
	var dupIssues []Issue
	entries := entriesFromVarsNode(varsNode, "defaults.vars", &dupIssues)
	r.Errors = append(r.Errors, dupIssues...)
	checkVarBasics(entries, &r.Errors, &r.Warnings)
	sizes := checkVarSizes(entries, &r.Errors)
	checkVarCollisionsAndTotal(entries, sizes, "defaults.vars", &r.Errors)
}

func (r *Result) validateDefaultsStamps(defNode *yaml.Node) {
	_, stamps, found := mappingEntry(defNode, "stamps")
	if !found || isNullNode(stamps) {
		return
	}
	if stamps.Kind != yaml.MappingNode {
		r.addError("defaults.stamps", stamps, "defaults.stamps must be a mapping with self_reviewed/snooze")
		return
	}
	if keyNode, srNode, ok := mappingEntry(stamps, "self_reviewed"); ok && !isNullNode(srNode) {
		if srNode.Kind != yaml.ScalarNode || srNode.Tag != "!!bool" {
			r.addError("defaults.stamps.self_reviewed", srNode, "defaults.stamps.self_reviewed must be true or false, got %q", srNode.Value)
		} else if srNode.Value == "true" {
			r.Warnings = append(r.Warnings, Issue{
				Path:    "defaults.stamps.self_reviewed",
				Line:    keyNode.Line,
				Message: "defaults.stamps.self_reviewed stamps every copied PR self-reviewed at add time: new PRs are reminder-eligible before you look at them and fire self_reviewed on the first poll (issue #11)",
			})
		}
	}
	if _, snoozeNode, ok := mappingEntry(stamps, "snooze"); ok && !isNullNode(snoozeNode) {
		switch {
		case snoozeNode.Kind != yaml.ScalarNode:
			r.addError("defaults.stamps.snooze", snoozeNode, "defaults.stamps.snooze must be a relative duration string like 24h")
		default:
			raw := strings.TrimSpace(snoozeNode.Value)
			if _, terr := time.Parse(time.RFC3339, raw); terr == nil {
				r.addError("defaults.stamps.snooze", snoozeNode, "defaults.stamps.snooze must be a relative duration (like 24h), not an absolute timestamp: an absolute time is meaningless for later adds")
			} else if _, perr := ParseDefaultsSnoozeDuration(raw); perr != nil {
				r.addError("defaults.stamps.snooze", snoozeNode, "invalid defaults.stamps.snooze %q: %v", raw, perr)
			} else {
				r.Warnings = append(r.Warnings, Issue{
					Path:    "defaults.stamps.snooze",
					Line:    snoozeNode.Line,
					Message: "defaults.stamps.snooze snoozes every copied PR at add time: reminder_due stays suppressed until the snooze ends (copied schedules ignore snooze and still fire on time) (issue #11)",
				})
			}
		}
	}
}

// defaultsActionIdentity renders one schedule action node's
// identity (kind, payload with effective notify title, timeout
// text) for duplicate detection, or "" when the node has neither
// kind (already reported by validateActionItem).
func defaultsActionIdentity(item *yaml.Node) string {
	timeout := ""
	if _, tNode, ok := mappingEntry(item, "timeout_seconds"); ok && !isNullNode(tNode) && tNode.Kind == yaml.ScalarNode {
		timeout = tNode.Value
	}
	if _, cmdNode, hasCmd := mappingEntry(item, "command"); hasCmd && !isNullNode(cmdNode) && cmdNode.Kind == yaml.ScalarNode {
		return "command\x00" + cmdNode.Value + "\x00" + timeout
	}
	if _, notifyNode, hasNotify := mappingEntry(item, "notify"); hasNotify && !isNullNode(notifyNode) && notifyNode.Kind == yaml.MappingNode {
		title := "pr-manager"
		if _, titleNode, hasTitle := mappingEntry(notifyNode, "title"); hasTitle && !isNullNode(titleNode) && titleNode.Kind == yaml.ScalarNode && strings.TrimSpace(titleNode.Value) != "" {
			title = titleNode.Value
		}
		body := ""
		if _, bodyNode, hasBody := mappingEntry(notifyNode, "body"); hasBody && bodyNode.Kind == yaml.ScalarNode {
			body = bodyNode.Value
		}
		return "notify\x00" + title + "\x00" + body + "\x00" + timeout
	}
	return ""
}

// ParseDefaultsSnoozeDuration parses a defaults.stamps.snooze
// relative duration: the pr-add snooze grammar (<int><w|d|h|m>
// groups, e.g. 24h, 1h30m) plus Go durations (time.ParseDuration,
// e.g. 90m). The result must be positive.
func ParseDefaultsSnoozeDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if d, err := parseSpacedDuration(s); err == nil {
		return d, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("want a positive relative duration like 24h or 1h30m")
	}
	return d, nil
}

// parseSpacedDuration is the w/d/h/m snooze grammar (mirrors
// core.ParseDuration, which this package cannot import).
func parseSpacedDuration(s string) (time.Duration, error) {
	units := map[byte]time.Duration{
		'w': 7 * 24 * time.Hour,
		'd': 24 * time.Hour,
		'h': time.Hour,
		'm': time.Minute,
	}
	seen := map[byte]bool{}
	var total time.Duration
	for len(s) > 0 {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 {
			return 0, fmt.Errorf("bad duration")
		}
		n, err := strconv.ParseInt(s[:i], 10, 64)
		if err != nil || n <= 0 || n > 1_000_000 {
			return 0, fmt.Errorf("bad amount")
		}
		if i >= len(s) {
			return 0, fmt.Errorf("missing unit")
		}
		unit, ok := units[s[i]]
		if !ok || seen[s[i]] {
			return 0, fmt.Errorf("bad unit")
		}
		seen[s[i]] = true
		total += time.Duration(n) * unit
		s = s[i+1:]
	}
	if total <= 0 {
		return 0, fmt.Errorf("must be positive")
	}
	return total, nil
}
