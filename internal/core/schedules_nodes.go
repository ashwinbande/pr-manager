package core

import (
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"pr-manager/internal/store"
	"sort"
	"strings"
)

// --- Node-tree schedules-block helpers ---------------------------------------

func schedulesBlockOf(entry *yaml.Node) (*yaml.Node, error) {
	node := store.MappingGet(entry, "schedules")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, usageError("tracking_invalid",
			"tracking.yaml: schedules must be a mapping",
			"Fix the schedules block in tracking.yaml; nothing was written")
	}
	return node, nil
}

func ensureSchedulesBlock(entry *yaml.Node) (*yaml.Node, error) {
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(entry, "schedules", block)
	return block, nil
}

// scheduleEntryNode builds the node for a stored schedule: cron,
// timezone?, mode?, expiry?, then actions: — each action built by
// hookEntryNode (kind key first; notify title only when non-empty),
// with any mode stripped (schedule actions never carry mode:).
func scheduleEntryNode(cfg store.ScheduleConfig) *yaml.Node {
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	add := func(key, value string) {
		item.Content = append(item.Content, store.StringNode(key), store.StringNode(value))
	}
	add("cron", cfg.Cron)
	if cfg.Timezone != "" {
		add("timezone", cfg.Timezone)
	}
	if cfg.Mode != "" {
		add("mode", cfg.Mode)
	}
	if cfg.Expiry != "" {
		add("expiry", cfg.Expiry)
	}
	actions := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, act := range cfg.Actions {
		act.Mode = ""
		actions.Content = append(actions.Content, hookEntryNode(act))
	}
	item.Content = append(item.Content, store.StringNode("actions"), actions)
	return item
}

// scheduleActionFromNode reads one schedule action node via
// hookConfigFromNode (exactly one kind; notify mapping with scalar
// title/body), then applies the schedule-action bars: no mode:
// inside actions (the schedule-level mode governs), and no
// timeout_seconds on a notify action. Malformed nodes are the
// existing bad() shape: tracking_invalid, exit 2, nothing written.
func scheduleActionFromNode(item *yaml.Node, ordinal int) (store.HookConfig, error) {
	bad := func(msg string) (store.HookConfig, error) {
		return store.HookConfig{}, usageError("tracking_invalid",
			fmt.Sprintf("tracking.yaml: schedule action %d: %s", ordinal, msg),
			"Fix the malformed schedule entry in tracking.yaml (remove and re-add the schedule); nothing was written")
	}
	act, err := hookConfigFromNode(item, "tracking")
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return bad(strings.TrimPrefix(ce.Message, "tracking.yaml: "))
		}
		return bad(err.Error())
	}
	if act.Mode != "" {
		return bad("mode is not allowed inside schedule actions (the schedule-level mode governs all its actions)")
	}
	if act.Notify != nil && act.TimeoutSeconds != nil {
		return bad("timeout_seconds is not allowed on notify actions")
	}
	act.Mode = ""
	return act, nil
}

// scheduleConfigFromNode reads one stored schedule node (the
// node-reader contract of SPEC-ACTIONS section 6): scalar
// cron/timezone/mode/expiry, plus the actions: list read per
// action by scheduleActionFromNode. An old-shape node (top-level
// command:/timeout_seconds:, no actions:) or any malformed action
// is tracking_invalid (exit 2) — callers write nothing, so no
// partial write and no orphaned command: can result. Recovery is
// remove + re-add (remove-schedule stays tolerant, see
// removeScheduleOnEntry).
func scheduleConfigFromNode(item *yaml.Node) (store.ScheduleConfig, error) {
	bad := func(msg string) (store.ScheduleConfig, error) {
		return store.ScheduleConfig{}, usageError("tracking_invalid",
			fmt.Sprintf("tracking.yaml: %s", msg),
			"Fix the malformed schedule entry in tracking.yaml (remove and re-add the schedule); nothing was written")
	}
	if item == nil || item.Kind != yaml.MappingNode {
		return bad("schedule entry must be a mapping with cron and actions")
	}
	for _, oldKey := range []string{"command", "timeout_seconds"} {
		if n := store.MappingGet(item, oldKey); n != nil && !isNullNode(n) {
			return bad(fmt.Sprintf("schedule entry carries top-level %s:, which is no longer valid (schedules carry an actions: list); remove and re-add the schedule", oldKey))
		}
	}
	cfg := store.ScheduleConfig{
		Cron:     scalarValue(item, "cron"),
		Timezone: scalarValue(item, "timezone"),
		Mode:     scalarValue(item, "mode"),
		Expiry:   scalarValue(item, "expiry"),
	}
	actionsNode := store.MappingGet(item, "actions")
	if actionsNode == nil || isNullNode(actionsNode) {
		return bad("schedule entry must have an actions: list (old-shape schedules carry command: instead); remove and re-add the schedule")
	}
	if actionsNode.Kind != yaml.SequenceNode {
		return bad("schedule actions must be a list")
	}
	if len(actionsNode.Content) == 0 {
		return bad("schedule actions must not be empty (a schedule needs at least one action); remove and re-add the schedule")
	}
	for i, actionNode := range actionsNode.Content {
		act, err := scheduleActionFromNode(actionNode, i)
		if err != nil {
			return store.ScheduleConfig{}, err
		}
		cfg.Actions = append(cfg.Actions, act)
	}
	return cfg, nil
}

// errScheduleActionNoop aborts an updateTracking mutation without
// writing: add-schedule-action found the identical action already
// present (validated against the node tree first, so a malformed
// node still errors instead of nooping).
var errScheduleActionNoop = errors.New("schedule action already present")

// addScheduleActionOnEntry appends action to entry's
// schedules[name] actions: list. An identical action already
// present reports noop=true and appends nothing (the caller turns
// that into errScheduleActionNoop so the file is not rewritten).
// Unknown schedule, old-shape, or malformed nodes are exit 2 with
// nothing written. Returns the schedule as read before the append.
func addScheduleActionOnEntry(entry *yaml.Node, scope, name string, action store.HookConfig) (store.ScheduleConfig, bool, error) {
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return store.ScheduleConfig{}, false, err
	}
	node := (*yaml.Node)(nil)
	if block != nil {
		node = store.MappingGet(block, name)
	}
	if node == nil {
		return store.ScheduleConfig{}, false, scheduleNotFoundError(scope, name, block)
	}
	cfg, err := scheduleConfigFromNode(node)
	if err != nil {
		return store.ScheduleConfig{}, false, err
	}
	for _, have := range cfg.Actions {
		if scheduleActionIdentityEqual(have, action) {
			return cfg, true, nil
		}
	}
	seq := store.MappingGet(node, "actions")
	seq.Style &^= yaml.FlowStyle
	action.Mode = ""
	seq.Content = append(seq.Content, hookEntryNode(action))
	return cfg, false, nil
}

// removeScheduleActionOnEntry removes one action from entry's
// schedules[name], mirroring removeHookOnEntry: --index is optional
// iff the schedule has exactly 1 action, required when > 1, and
// out-of-range is exit 2. Removing the schedule's last remaining
// action is exit 2 (remove the schedule instead). Malformed /
// old-shape nodes are exit 2 with nothing written.
func removeScheduleActionOnEntry(entry *yaml.Node, scope, name string, index *int) (store.ScheduleConfig, store.HookConfig, error) {
	notRange := func(idx int, n int) (store.ScheduleConfig, store.HookConfig, error) {
		return store.ScheduleConfig{}, store.HookConfig{}, usageError("schedule_action_not_found",
			fmt.Sprintf("schedule action index %d out of range for schedule %q (%d actions, 0-based)", idx, name, n),
			"Run list-schedules on this entry to see its schedules and actions")
	}
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return store.ScheduleConfig{}, store.HookConfig{}, err
	}
	node := (*yaml.Node)(nil)
	if block != nil {
		node = store.MappingGet(block, name)
	}
	if node == nil {
		return store.ScheduleConfig{}, store.HookConfig{}, scheduleNotFoundError(scope, name, block)
	}
	cfg, err := scheduleConfigFromNode(node)
	if err != nil {
		return store.ScheduleConfig{}, store.HookConfig{}, err
	}
	idx := 0
	if index != nil {
		idx = *index
	} else if len(cfg.Actions) > 1 {
		return store.ScheduleConfig{}, store.HookConfig{}, usageError("schedule_action_index_required",
			fmt.Sprintf("schedule %q has %d actions: --index N is required (0-based)", name, len(cfg.Actions)),
			"Pass --index <0-based position in the schedule's actions>")
	}
	if idx < 0 || idx >= len(cfg.Actions) {
		return notRange(idx, len(cfg.Actions))
	}
	if len(cfg.Actions) == 1 {
		return store.ScheduleConfig{}, store.HookConfig{}, usageError("last_schedule_action",
			fmt.Sprintf("schedule %q has only one action: removing the last action via remove-schedule-action is not allowed", name),
			"Remove the schedule instead ('remove-schedule'), or add another action first")
	}
	removed := cfg.Actions[idx]
	seq := store.MappingGet(node, "actions")
	seq.Content = append(seq.Content[:idx], seq.Content[idx+1:]...)
	return cfg, removed, nil
}

func scheduleNamesOfBlock(block *yaml.Node) []string {
	if block == nil {
		return nil
	}
	names := []string{}
	for i := 0; i+1 < len(block.Content); i += 2 {
		names = append(names, block.Content[i].Value)
	}
	sort.Strings(names)
	return names
}

func scheduleNotFoundError(scope, name string, block *yaml.Node) error {
	names := scheduleNamesOfBlock(block)
	msg := fmt.Sprintf("schedule %q not found", name)
	if len(names) > 0 {
		msg += fmt.Sprintf("; known schedules: %s", strings.Join(names, ", "))
	} else {
		msg += "; no schedules configured"
	}
	hint := "Run list-schedules on this entry to see its schedules"
	if scope == "pr" {
		hint = "Run 'pr-manager pr list-schedules <PRREF>' to see its schedules"
	} else {
		hint = "Run 'pr-manager feature list-schedules <name>' to see its schedules"
	}
	return usageError("schedule_not_found", msg, hint)
}

func scheduleExistsError(scope, name string, block *yaml.Node) error {
	names := scheduleNamesOfBlock(block)
	msg := fmt.Sprintf("schedule %q already exists", name)
	if len(names) > 0 {
		msg += fmt.Sprintf("; known schedules: %s", strings.Join(names, ", "))
	}
	return usageError("schedule_exists", msg, "Remove it first ('remove-schedule') or pick another name; add-schedule does not overwrite")
}

// --- Decoded entry lookups ---------------------------------------------------

// removeScheduleOnEntry deletes one schedule from entry's schedules
// block. Removing the last schedule deletes the block. Absent name
// (or no block) is exit 2 listing the available names.
func removeScheduleOnEntry(entry *yaml.Node, scope, name string) (store.ScheduleConfig, error) {
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return store.ScheduleConfig{}, err
	}
	if block == nil || store.MappingGet(block, name) == nil {
		return store.ScheduleConfig{}, scheduleNotFoundError(scope, name, block)
	}
	removed := store.ScheduleConfig{}
	if node := store.MappingGet(block, name); node != nil && node.Kind == yaml.MappingNode {
		removed.Cron = scalarValue(node, "cron")
		removed.Timezone = scalarValue(node, "timezone")
		removed.Mode = scalarValue(node, "mode")
		removed.Expiry = scalarValue(node, "expiry")
		// Tolerant scalar read of every action (SPEC-ACTIONS
		// section 6: remove-schedule succeeds on old-shape and
		// malformed nodes — recovery depends on it). The result
		// reports the first action as affected; an old-shape node
		// (no actions:) yields zero actions.
		if actionsNode := store.MappingGet(node, "actions"); actionsNode != nil && actionsNode.Kind == yaml.SequenceNode {
			for _, item := range actionsNode.Content {
				if item == nil || item.Kind != yaml.MappingNode {
					continue
				}
				act := store.HookConfig{Command: scalarValue(item, "command")}
				if act.Command == "" {
					if notifyNode := store.MappingGet(item, "notify"); notifyNode != nil && notifyNode.Kind == yaml.MappingNode {
						act.Notify = &store.NotifyConfig{Title: scalarValue(notifyNode, "title"), Body: scalarValue(notifyNode, "body")}
					}
				}
				if tNode := store.MappingGet(item, "timeout_seconds"); tNode != nil {
					if n, cerr := parseScheduleTimeout(tNode.Value); cerr == nil {
						act.TimeoutSeconds = &n
					}
				}
				removed.Actions = append(removed.Actions, act)
			}
		}
	}
	store.MappingDelete(block, name)
	if len(block.Content) == 0 {
		store.MappingDelete(entry, "schedules")
	}
	return removed, nil
}

func parseScheduleTimeout(raw string) (int, error) {
	var n int
	_, err := fmt.Sscanf(raw, "%d", &n)
	if err != nil {
		return 0, err
	}
	return n, nil
}
