package store

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// SkippedUnit is one decode unit dropped by DecodeTrackingTolerant
// (SPEC-HOOKS-V2 section 4a): one var key/value pair, one hook command
// entry (within one event key), or one schedule entry (per schedule
// name). A bad unit never fails the whole decode; siblings on the same
// entry decode normally. Block-level shape errors (e.g. `hooks:
// "string"`) are one unit with an empty Item.
type SkippedUnit struct {
	// Feature is the owning feature name ("" when the entry has none).
	Feature string
	// PRURL is the owning PR URL, or "" for a feature-scope block.
	PRURL string
	// Block is "vars", "hooks", or "schedules".
	Block string
	// Item is the var key, hook event, or schedule name; "" means the
	// whole block was skipped (wrong block shape).
	Item string
	// Reason is a one-line explanation (newlines collapsed).
	Reason string
}

// String renders the unit as one daemon.log-ready line naming the
// entry, block, item, and reason.
func (s SkippedUnit) String() string {
	entry := "feature (unnamed)"
	switch {
	case s.Feature != "" && s.PRURL != "":
		entry = fmt.Sprintf("feature %q pr %s", s.Feature, s.PRURL)
	case s.Feature != "":
		entry = fmt.Sprintf("feature %q", s.Feature)
	case s.PRURL != "":
		entry = fmt.Sprintf("pr %s", s.PRURL)
	}
	reason := strings.Join(strings.Fields(s.Reason), " ")
	if s.Item != "" {
		return fmt.Sprintf("skipped %s entry %s item %q: %s", s.Block, entry, s.Item, reason)
	}
	return fmt.Sprintf("skipped %s entry %s: %s", s.Block, entry, reason)
}

// Strict (structural) fields of one feature/PR entry. Everything
// outside vars/hooks/schedules decodes strictly: a shape error here
// (wrong type for name/archived/stack/flags/reminder) aborts the
// whole decode, as today. The dynamic blocks are excluded from these
// shadows (unknown keys are ignored by the decoder) and decoded
// tolerantly per unit instead.
type trackingFeatureStrict struct {
	Name     string          `yaml:"name"`
	Archived bool            `yaml:"archived"`
	Reminder *ReminderConfig `yaml:"reminder"`
}

type trackedPRStrict struct {
	URL            string          `yaml:"url"`
	Stack          int             `yaml:"stack"`
	SelfReviewedAt *time.Time      `yaml:"self_reviewed_at,omitempty"`
	TeamAskedAt    *time.Time      `yaml:"team_asked_at,omitempty"`
	SnoozedUntil   *time.Time      `yaml:"snoozed_until,omitempty"`
	Reminder       *ReminderConfig `yaml:"reminder,omitempty"`
}

// DecodeTrackingTolerant decodes a tracking document like
// DecodeTracking, except the vars/hooks/schedules blocks decode per
// unit (see SkippedUnit): a unit with the wrong shape is dropped and
// reported in the returned skips, siblings decode normally. This is
// the decode poll (and the A4 poll-time snapshot) uses, so one
// hand-edited bad schedule/hook/var cannot abort every poll forever.
//
// Structural errors outside those blocks keep the strict behaviour
// and are returned as an error (wrapped like DecodeTracking):
// non-mapping root, duplicate root keys, a `<<` merge key at the
// root or a feature/PR entry (entry lookups here are literal-pair
// scans, so a merge would silently drop merged prs/vars/hooks —
// abort instead, as VarMap does inside vars:), `features`/`prs` not
// a list, a feature or PR entry that is not a mapping, a
// missing/empty PR `url`, a wrong type for a strict field (name,
// archived, stack, timestamps, reminder), or an unsupported
// tracking_version. YAML parse failure happens earlier, at load
// (NodeFile), and is likewise wholesale. On a structural error the
// skips accumulated before the abort are still returned alongside
// the error, so callers (poll/daemon) can log every bad unit found
// up to the abort. Null entries inside the dynamic blocks (a null
// schedule, hook event, or hook command) read as absent — no skip;
// a null var *value* is a set var (D13) and is kept.
//
// Semantic validation is deliberately not done here: a well-shaped
// schedule with a bad cron string decodes and is left for stage (d)
// cron validation; var key charset/collision/size rules are stage
// (a6) validation. A3 tolerates shape (wrong YAML types) only.
// DecodeTracking (strict) stays for callers that want wholesale
// failure.
func DecodeTrackingTolerant(f *NodeFile) (Tracking, []SkippedUnit, error) {
	var skipped []SkippedUnit
	fail := func(err error) (Tracking, []SkippedUnit, error) {
		return Tracking{}, skipped, &ParseError{Path: f.Path, Err: err}
	}

	root, err := DocumentRootMapping(f.doc)
	if err != nil {
		return fail(err)
	}
	// Root shape checks before any MappingGet: a duplicate root key
	// or a root merge key would silently pick/drop a whole subtree.
	if key, line, dup := duplicateScalarKey(root); dup {
		return fail(fmt.Errorf("line %d: duplicate key %q at document root", line, key))
	}
	if line, ok := mappingMergeKeyLine(root); ok {
		return fail(fmt.Errorf("line %d: merge key %q at document root is not supported", line, "<<"))
	}

	var tr Tracking
	if v := MappingGet(root, "tracking_version"); v != nil && !isNullNodeVal(resolveNodeAlias(v)) {
		var version int
		if err := resolveNodeAlias(v).Decode(&version); err != nil {
			return fail(fmt.Errorf("tracking_version: %w", err))
		}
		tr.TrackingVersion = version
	}
	if err := checkVersion(f.Path, "tracking_version", tr.TrackingVersion); err != nil {
		return Tracking{}, skipped, err
	}

	featuresNode := resolveNodeAlias(MappingGet(root, "features"))
	if featuresNode == nil || isNullNodeVal(featuresNode) {
		return tr, nil, nil
	}
	if featuresNode.Kind != yaml.SequenceNode {
		return fail(fmt.Errorf("line %d: features: cannot unmarshal %s into a list", featuresNode.Line, describeKind(featuresNode.Kind)))
	}

	for i, item := range featuresNode.Content {
		feature, featureSkips, err := decodeFeatureTolerant(item, i)
		skipped = append(skipped, featureSkips...)
		if err != nil {
			return fail(err)
		}
		tr.Features = append(tr.Features, feature)
	}
	return tr, skipped, nil
}

func decodeFeatureTolerant(item *yaml.Node, idx int) (TrackingFeature, []SkippedUnit, error) {
	resolved := resolveNodeAlias(item)
	if resolved == nil || resolved.Kind != yaml.MappingNode {
		line, kind := 0, yaml.Kind(0)
		if resolved != nil {
			line, kind = resolved.Line, resolved.Kind
		}
		return TrackingFeature{}, nil, fmt.Errorf("line %d: features[%d]: cannot unmarshal %s into a feature mapping", line, idx, describeKind(kind))
	}
	// Entry-level merge keys are structural (see the
	// DecodeTrackingTolerant doc): literal MappingGet lookups would
	// silently drop everything the merge would have contributed.
	if line, ok := mappingMergeKeyLine(resolved); ok {
		return TrackingFeature{}, nil, fmt.Errorf("line %d: features[%d]: merge key %q is not supported", line, idx, "<<")
	}
	var strict trackingFeatureStrict
	if err := item.Decode(&strict); err != nil {
		return TrackingFeature{}, nil, fmt.Errorf("features[%d]: %w", idx, err)
	}
	feature := TrackingFeature{Name: strict.Name, Archived: strict.Archived, Reminder: strict.Reminder}
	var skipped []SkippedUnit
	// on_merged decodes tolerantly (issue #9 review): a non-scalar
	// shape is one skipped unit treated as keep, never a poll abort.
	if onMergedNode := resolveNodeAlias(MappingGet(resolved, "on_merged")); onMergedNode != nil && !isNullNodeVal(onMergedNode) {
		if onMergedNode.Kind == yaml.ScalarNode {
			feature.OnMerged = onMergedNode.Value
		} else {
			skipped = append(skipped, SkippedUnit{Feature: strict.Name, Block: "on_merged",
				Reason: fmt.Sprintf("line %d: on_merged must be a scalar (keep|remove); treated as keep", onMergedNode.Line)})
		}
	}
	// icon/color decode tolerantly the same way (issue #17): a
	// non-scalar shape is one skipped unit treated as unset.
	for _, key := range []string{"icon", "color"} {
		node := resolveNodeAlias(MappingGet(resolved, key))
		if node == nil || isNullNodeVal(node) {
			continue
		}
		if node.Kind == yaml.ScalarNode {
			if key == "icon" {
				feature.Icon = strings.TrimSpace(node.Value)
			} else {
				feature.Color = node.Value
			}
		} else {
			skipped = append(skipped, SkippedUnit{Feature: strict.Name, Block: key,
				Reason: fmt.Sprintf("line %d: %s must be a scalar; treated as unset", node.Line, key)})
		}
	}
	feature.Vars = decodeVarsTolerant(MappingGet(resolved, "vars"), SkippedUnit{Feature: strict.Name, Block: "vars"}, &skipped)
	feature.Hooks = decodeHooksTolerant(MappingGet(resolved, "hooks"), SkippedUnit{Feature: strict.Name, Block: "hooks"}, &skipped)
	feature.Schedules = decodeSchedulesTolerant(MappingGet(resolved, "schedules"), SkippedUnit{Feature: strict.Name, Block: "schedules"}, &skipped)
	feature.Actions = decodeActionsTolerant(MappingGet(resolved, "actions"), SkippedUnit{Feature: strict.Name, Block: "actions"}, &skipped)

	prsNode := resolveNodeAlias(MappingGet(resolved, "prs"))
	if prsNode == nil || isNullNodeVal(prsNode) {
		return feature, skipped, nil
	}
	if prsNode.Kind != yaml.SequenceNode {
		return TrackingFeature{}, skipped, fmt.Errorf("line %d: features[%d] prs: cannot unmarshal %s into a list", prsNode.Line, idx, describeKind(prsNode.Kind))
	}
	for j, prItem := range prsNode.Content {
		pr, prSkips, err := decodePRTolerant(prItem, strict.Name, idx, j)
		skipped = append(skipped, prSkips...)
		if err != nil {
			return TrackingFeature{}, skipped, err
		}
		feature.PRs = append(feature.PRs, pr)
	}
	return feature, skipped, nil
}

func decodePRTolerant(item *yaml.Node, featureName string, featureIdx, prIdx int) (TrackedPR, []SkippedUnit, error) {
	resolved := resolveNodeAlias(item)
	if resolved == nil || resolved.Kind != yaml.MappingNode {
		line, kind := 0, yaml.Kind(0)
		if resolved != nil {
			line, kind = resolved.Line, resolved.Kind
		}
		return TrackedPR{}, nil, fmt.Errorf("line %d: features[%d].prs[%d] (feature %q): cannot unmarshal %s into a PR mapping", line, featureIdx, prIdx, featureName, describeKind(kind))
	}
	if line, ok := mappingMergeKeyLine(resolved); ok {
		return TrackedPR{}, nil, fmt.Errorf("line %d: features[%d].prs[%d] (feature %q): merge key %q is not supported", line, featureIdx, prIdx, featureName, "<<")
	}
	var strict trackedPRStrict
	if err := item.Decode(&strict); err != nil {
		return TrackedPR{}, nil, fmt.Errorf("features[%d].prs[%d] (feature %q): %w", featureIdx, prIdx, featureName, err)
	}
	if strict.URL == "" {
		return TrackedPR{}, nil, fmt.Errorf("line %d: features[%d].prs[%d] (feature %q): PR entry is missing url", resolved.Line, featureIdx, prIdx, featureName)
	}
	pr := TrackedPR{
		URL:            strict.URL,
		Stack:          strict.Stack,
		SelfReviewedAt: strict.SelfReviewedAt,
		TeamAskedAt:    strict.TeamAskedAt,
		SnoozedUntil:   strict.SnoozedUntil,
		Reminder:       strict.Reminder,
	}
	base := SkippedUnit{Feature: featureName, PRURL: strict.URL}
	var skipped []SkippedUnit
	at := func(block string) SkippedUnit { u := base; u.Block = block; return u }
	pr.Vars = decodeVarsTolerant(MappingGet(resolved, "vars"), at("vars"), &skipped)
	pr.Hooks = decodeHooksTolerant(MappingGet(resolved, "hooks"), at("hooks"), &skipped)
	pr.Schedules = decodeSchedulesTolerant(MappingGet(resolved, "schedules"), at("schedules"), &skipped)
	pr.Actions = decodeActionsTolerant(MappingGet(resolved, "actions"), at("actions"), &skipped)
	return pr, skipped, nil
}

func resolveNodeAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// duplicateScalarKey reports the first scalar key that appears twice
// in a mapping (with its line), for the root structural check.
func duplicateScalarKey(mapping *yaml.Node) (key string, line int, dup bool) {
	seen := map[string]bool{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k := resolveNodeAlias(mapping.Content[i])
		if k == nil || k.Kind != yaml.ScalarNode {
			continue
		}
		if seen[k.Value] {
			return k.Value, k.Line, true
		}
		seen[k.Value] = true
	}
	return "", 0, false
}

// mappingMergeKeyLine reports whether a mapping has a literal `<<`
// merge key, and its line.
func mappingMergeKeyLine(mapping *yaml.Node) (int, bool) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k := resolveNodeAlias(mapping.Content[i])
		if k != nil && k.Kind == yaml.ScalarNode && k.Value == "<<" {
			return k.Line, true
		}
	}
	return 0, false
}

func skipUnit(base SkippedUnit, item, format string, args ...any) SkippedUnit {
	u := base
	u.Item = item
	u.Reason = fmt.Sprintf(format, args...)
	return u
}

// decodeVarsTolerant decodes one vars block pair-by-pair into verbatim
// value nodes. Keep in sync with VarMap.UnmarshalYAML (types.go): its
// strict twin over the same pair walk, erroring on the first bad pair
// instead of skipping it. Pair-walk duplication is deliberate —
// extracting a shared iterator would churn the config decode path
// for one call site each. Dropping only the
// pairs that are not decodable at all: a non-mapping block (one whole
// block unit), a non-scalar key, a merge key, or a duplicate literal
// key (first wins). Values are verbatim nodes of any shape, so a var
// *value* cannot fail here; key charset rules are validation (A6).
func decodeVarsTolerant(node *yaml.Node, base SkippedUnit, skipped *[]SkippedUnit) VarMap {
	node = resolveNodeAlias(node)
	if node == nil || isNullNodeVal(node) {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		*skipped = append(*skipped, skipUnit(base, "", "line %d: cannot unmarshal %s into a vars mapping", node.Line, describeKind(node.Kind)))
		return nil
	}
	out := make(VarMap, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := resolveNodeAlias(node.Content[i])
		valueNode := node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			*skipped = append(*skipped, skipUnit(base, "", "line %d: non-scalar var key", node.Content[i].Line))
			continue
		}
		key := keyNode.Value
		if key == "<<" {
			*skipped = append(*skipped, skipUnit(base, "<<", "line %d: merge key %q is not supported", keyNode.Line, key))
			continue
		}
		if _, dup := out[key]; dup {
			*skipped = append(*skipped, skipUnit(base, key, "line %d: duplicate var key %q (first value wins)", keyNode.Line, key))
			continue
		}
		out[key] = valueNode
	}
	return out
}

// decodeHooksTolerant decodes one hooks block: the block, each event
// key, and each command entry are separate units. A wrong-shaped
// block or event value skips that unit; a command entry that does not
// decode into HookConfig (not a mapping, or a field of the wrong
// type, e.g. `command: ["echo"]`) skips only that command. A unit
// fails exactly when strict struct decode of it would fail (yaml.v3
// coerces a plain `42` into a string field, so that decodes).
func decodeHooksTolerant(node *yaml.Node, base SkippedUnit, skipped *[]SkippedUnit) map[string][]HookConfig {
	node = resolveNodeAlias(node)
	if node == nil || isNullNodeVal(node) {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		*skipped = append(*skipped, skipUnit(base, "", "line %d: cannot unmarshal %s into a hooks mapping", node.Line, describeKind(node.Kind)))
		return nil
	}
	out := map[string][]HookConfig{}
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := resolveNodeAlias(node.Content[i])
		valueNode := resolveNodeAlias(node.Content[i+1])
		if keyNode.Kind != yaml.ScalarNode {
			*skipped = append(*skipped, skipUnit(base, "", "line %d: non-scalar hook event key", node.Content[i].Line))
			continue
		}
		event := keyNode.Value
		if event == "<<" {
			*skipped = append(*skipped, skipUnit(base, event, "line %d: merge key %q is not supported", keyNode.Line, event))
			continue
		}
		if seen[event] {
			*skipped = append(*skipped, skipUnit(base, event, "line %d: duplicate hook event key %q (first wins)", keyNode.Line, event))
			continue
		}
		seen[event] = true
		if valueNode == nil || isNullNodeVal(valueNode) {
			continue
		}
		if valueNode.Kind != yaml.SequenceNode {
			*skipped = append(*skipped, skipUnit(base, event, "line %d: cannot unmarshal %s into a hook command list for event %q", valueNode.Line, describeKind(valueNode.Kind), event))
			continue
		}
		commands := []HookConfig{}
		skippedCommand := false
		for ci, elem := range valueNode.Content {
			resolvedElem := resolveNodeAlias(elem)
			if resolvedElem == nil || isNullNodeVal(resolvedElem) {
				continue // null command entry = absent, no skip (M4)
			}
			if resolvedElem.Kind != yaml.MappingNode {
				line, kind := 0, yaml.Kind(0)
				if resolvedElem != nil {
					line, kind = resolvedElem.Line, resolvedElem.Kind
				}
				*skipped = append(*skipped, skipUnit(base, event, "line %d: hooks[%q][%d]: cannot unmarshal %s into a hook command mapping", line, event, ci, describeKind(kind)))
				skippedCommand = true
				continue
			}
			var hc HookConfig
			if err := elem.Decode(&hc); err != nil {
				*skipped = append(*skipped, skipUnit(base, event, "hooks[%q][%d]: %v", event, ci, err))
				skippedCommand = true
				continue
			}
			commands = append(commands, hc)
		}
		// Keep an explicitly empty list; drop an event whose every
		// command was skipped (its skips already say why).
		if len(commands) > 0 || !skippedCommand {
			out[event] = commands
		}
	}
	return out
}

// decodeSchedulesTolerant decodes one schedules block per schedule
// name via the SPEC-ACTIONS section 5 manual walk: schedule-level
// scalar fields and each action item's fields are read manually
// (duplicate keys first-wins via MappingGet; unknown keys — including
// the legacy schedule-level command:/timeout_seconds: — ignored, so a
// both-present schedule runs its actions only). actions: absent or
// empty drops the schedule unit with one skip line; actions: not a
// sequence skips the whole schedule; a non-mapping or badly-shaped
// action item (incl. a scalar/list notify:) skips only that item.
// Zero valid actions drops the schedule (its skips already say why).
// A null schedule value reads as absent (no skip). A well-shaped
// schedule with a semantically bad cron string decodes here; cron
// validation is stage (d).
func decodeSchedulesTolerant(node *yaml.Node, base SkippedUnit, skipped *[]SkippedUnit) map[string]ScheduleConfig {
	node = resolveNodeAlias(node)
	if node == nil || isNullNodeVal(node) {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		*skipped = append(*skipped, skipUnit(base, "", "line %d: cannot unmarshal %s into a schedules mapping", node.Line, describeKind(node.Kind)))
		return nil
	}
	out := map[string]ScheduleConfig{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := resolveNodeAlias(node.Content[i])
		valueNode := node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			*skipped = append(*skipped, skipUnit(base, "", "line %d: non-scalar schedule name", node.Content[i].Line))
			continue
		}
		name := keyNode.Value
		if name == "<<" {
			*skipped = append(*skipped, skipUnit(base, name, "line %d: merge key %q is not supported", keyNode.Line, name))
			continue
		}
		if _, dup := out[name]; dup {
			*skipped = append(*skipped, skipUnit(base, name, "line %d: duplicate schedule name %q (first wins)", keyNode.Line, name))
			continue
		}
		resolvedValue := resolveNodeAlias(valueNode)
		if resolvedValue == nil || isNullNodeVal(resolvedValue) {
			continue // null schedule entry = absent, no skip (M4)
		}
		if resolvedValue.Kind != yaml.MappingNode {
			line, kind := 0, yaml.Kind(0)
			if resolvedValue != nil {
				line, kind = resolvedValue.Line, resolvedValue.Kind
			}
			*skipped = append(*skipped, skipUnit(base, name, "line %d: schedules[%q]: cannot unmarshal %s into a schedule mapping", line, name, describeKind(kind)))
			continue
		}
		sc, ok := decodeScheduleManual(resolvedValue, name, base, skipped)
		if !ok {
			continue
		}
		out[name] = sc
	}
	return out
}

// tolerantScalarField reads one scalar field of a mapping manually
// (first-wins via MappingGet). A missing or null field reads "".
// A non-scalar field reports bad=true.
func tolerantScalarField(mapping *yaml.Node, key string) (value string, bad bool) {
	node := resolveNodeAlias(MappingGet(mapping, key))
	if node == nil || isNullNodeVal(node) {
		return "", false
	}
	if node.Kind != yaml.ScalarNode {
		return "", true
	}
	return node.Value, false
}

// decodeScheduleManual walks one schedule mapping: scalar schedule
// fields first (a non-scalar one skips the whole schedule, as the old
// struct decode did), then the actions: list item by item.
func decodeScheduleManual(value *yaml.Node, name string, base SkippedUnit, skipped *[]SkippedUnit) (ScheduleConfig, bool) {
	var sc ScheduleConfig
	for _, f := range []struct {
		key string
		dst *string
	}{
		{"cron", &sc.Cron},
		{"timezone", &sc.Timezone},
		{"mode", &sc.Mode},
		{"expiry", &sc.Expiry},
	} {
		v, bad := tolerantScalarField(value, f.key)
		if bad {
			node := resolveNodeAlias(MappingGet(value, f.key))
			*skipped = append(*skipped, skipUnit(base, name, "line %d: schedules[%q].%s: cannot unmarshal %s into a string", node.Line, name, f.key, describeKind(node.Kind)))
			return ScheduleConfig{}, false
		}
		*f.dst = v
	}

	actionsNode := resolveNodeAlias(MappingGet(value, "actions"))
	if actionsNode == nil || isNullNodeVal(actionsNode) || (actionsNode.Kind == yaml.SequenceNode && len(actionsNode.Content) == 0) {
		*skipped = append(*skipped, skipUnit(base, name, "schedules[%q]: missing or empty actions (schedule dropped)", name))
		return ScheduleConfig{}, false
	}
	if actionsNode.Kind != yaml.SequenceNode {
		*skipped = append(*skipped, skipUnit(base, name, "line %d: schedules[%q].actions: cannot unmarshal %s into an action list", actionsNode.Line, name, describeKind(actionsNode.Kind)))
		return ScheduleConfig{}, false
	}
	for ai, elem := range actionsNode.Content {
		hc, ok, badReason := decodeScheduleActionItem(elem)
		if !ok {
			*skipped = append(*skipped, skipUnit(base, name, "schedules[%q].actions[%d]: %s", name, ai, badReason))
			continue
		}
		sc.Actions = append(sc.Actions, hc)
	}
	if len(sc.Actions) == 0 {
		return ScheduleConfig{}, false
	}
	return sc, true
}

// decodeScheduleActionItem reads one schedule action item manually:
// command scalar, notify mapping with scalar title/body,
// timeout_seconds int (SPEC-ACTIONS section 5). Duplicate keys are
// first-wins (MappingGet). A null item reads as a skip (it is not a
// mapping). ok=false returns a one-line reason for the skip log.
func decodeScheduleActionItem(elem *yaml.Node) (hc HookConfig, ok bool, badReason string) {
	resolved := resolveNodeAlias(elem)
	if resolved == nil || resolved.Kind != yaml.MappingNode {
		line, kind := 0, yaml.Kind(0)
		if resolved != nil {
			line, kind = resolved.Line, resolved.Kind
		}
		return HookConfig{}, false, fmt.Sprintf("line %d: cannot unmarshal %s into an action mapping", line, describeKind(kind))
	}
	if v, bad := tolerantScalarField(resolved, "command"); bad {
		node := resolveNodeAlias(MappingGet(resolved, "command"))
		return HookConfig{}, false, fmt.Sprintf("line %d: command: cannot unmarshal %s into a string", node.Line, describeKind(node.Kind))
	} else {
		hc.Command = v
	}
	if notifyNode := resolveNodeAlias(MappingGet(resolved, "notify")); notifyNode != nil && !isNullNodeVal(notifyNode) {
		if notifyNode.Kind != yaml.MappingNode {
			return HookConfig{}, false, fmt.Sprintf("line %d: notify: cannot unmarshal %s into a mapping", notifyNode.Line, describeKind(notifyNode.Kind))
		}
		nc := &NotifyConfig{}
		for _, f := range []struct {
			key string
			dst *string
		}{
			{"title", &nc.Title},
			{"body", &nc.Body},
		} {
			v, bad := tolerantScalarField(notifyNode, f.key)
			if bad {
				node := resolveNodeAlias(MappingGet(notifyNode, f.key))
				return HookConfig{}, false, fmt.Sprintf("line %d: notify.%s: cannot unmarshal %s into a string", node.Line, f.key, describeKind(node.Kind))
			}
			*f.dst = v
		}
		hc.Notify = nc
	}
	if timeoutNode := resolveNodeAlias(MappingGet(resolved, "timeout_seconds")); timeoutNode != nil && !isNullNodeVal(timeoutNode) {
		if timeoutNode.Kind != yaml.ScalarNode {
			return HookConfig{}, false, fmt.Sprintf("line %d: timeout_seconds: cannot unmarshal %s into an int", timeoutNode.Line, describeKind(timeoutNode.Kind))
		}
		var n int
		if err := timeoutNode.Decode(&n); err != nil {
			return HookConfig{}, false, fmt.Sprintf("line %d: timeout_seconds: %v", timeoutNode.Line, err)
		}
		hc.TimeoutSeconds = &n
	}
	return hc, true, ""
}
