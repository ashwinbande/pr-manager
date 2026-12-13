package core

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// `config defaults ...` writers (issue #11 Q7): nested commands
// mirroring the pr/feature hook/schedule/var families, writing
// the PR-shaped `defaults:` template block of config.yaml via
// node edits only (comments preserved). Distinct from flat
// `config set-var` (live global vars). Single add-hook /
// add-schedule-action identity rules mirror the entry commands
// (identical = noop); the bulk add-hooks / add-schedules forms
// are strict all-or-none like pr add --hook/--schedule. Stamps
// are hand-edit only in v1 (no set-stamp writer). Removing the
// last item of a subblock deletes that subkey; an emptied
// defaults block deletes the `defaults:` key itself.

// errDefaultsNoop aborts an UpdateConfig mutation without
// writing (identical item already present).
var errDefaultsNoop = errors.New("defaults item already present")

// DefaultsVarsView is the config defaults list-vars output.
type DefaultsVarsView struct {
	Scope string         `json:"scope"` // always "defaults"
	Vars  map[string]any `json:"vars"`
}

func isEmptyMapping(node *yaml.Node) bool {
	return node == nil || node.Kind != yaml.MappingNode || len(node.Content) == 0
}

func ensureDefaultsBlock(root *yaml.Node) (*yaml.Node, error) {
	node := store.MappingGet(root, "defaults")
	if node != nil && !isNullNode(node) {
		if node.Kind != yaml.MappingNode {
			return nil, usageError("config_invalid",
				"config.yaml: defaults must be a mapping",
				"Fix the defaults block in config.yaml; nothing was written")
		}
		node.Style &^= yaml.FlowStyle
		return node, nil
	}
	block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(root, "defaults", block)
	return block, nil
}

func pruneDefaultsBlock(root *yaml.Node) {
	if node := store.MappingGet(root, "defaults"); isEmptyMapping(node) && node != nil {
		store.MappingDelete(root, "defaults")
	}
}

// updateDefaultsBlock applies mutate to the defaults block node
// of config.yaml (creating the file minimal, config_version +
// defaults, when missing — mirroring SetConfigVar). errDefaultsNoop
// aborts without writing. An emptied block is pruned afterwards.
func (s *Service) updateDefaultsBlock(mutate func(defaults *yaml.Node) error) error {
	loaded, err := s.Store.LoadConfig()
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		nf := store.NewNodeFile(s.Store.ConfigPath())
		root, rerr := nf.RootMapping()
		if rerr != nil {
			return rerr
		}
		store.MappingSet(root, "config_version", store.IntNode(1))
		block, berr := ensureDefaultsBlock(root)
		if berr != nil {
			return berr
		}
		if merr := mutate(block); merr != nil {
			if errors.Is(merr, errDefaultsNoop) {
				return nil
			}
			return merr
		}
		pruneDefaultsBlock(root)
		return s.Store.SaveConfig(nf)
	}
	err = s.Store.UpdateConfig(loaded, func(doc *yaml.Node) error {
		root, rerr := store.DocumentRootMapping(doc)
		if rerr != nil {
			return usageError("config_invalid", rerr.Error(), "Fix config.yaml; nothing was written")
		}
		// Fresh-decode guard: a hand edit between load and write
		// that broke the typed shape fails here, nothing written.
		var fresh store.Config
		if derr := doc.Decode(&fresh); derr != nil {
			return usageError("config_invalid", fmt.Sprintf("config.yaml: %v", derr), "Fix config.yaml; nothing was written")
		}
		block, berr := ensureDefaultsBlock(root)
		if berr != nil {
			return berr
		}
		if merr := mutate(block); merr != nil {
			return merr
		}
		pruneDefaultsBlock(root)
		return nil
	})
	if errors.Is(err, errDefaultsNoop) {
		return nil
	}
	return err
}

func (s *Service) loadDefaultsDecoded() (*store.DefaultsConfig, store.Config, error) {
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return nil, store.Config{}, err
	}
	return cfg.Defaults, cfg, nil
}

// --- defaults hooks -------------------------------------------------

func addDefaultsHookOnEntry(defNode *yaml.Node, event string, hook store.HookConfig) (int, bool, error) {
	block, err := ensureHooksBlock(defNode, "config")
	if err != nil {
		return 0, false, err
	}
	seq := store.MappingGet(block, event)
	existing, err := eventListHooks(seq, "config")
	if err != nil {
		return 0, false, err
	}
	for i, have := range existing {
		if hookIdentityEqual("pr", event, have, hook) {
			return i, true, nil
		}
	}
	if seq == nil || isNullNode(seq) {
		seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		store.MappingSet(block, event, seq)
	}
	seq.Style &^= yaml.FlowStyle
	seq.Content = append(seq.Content, hookEntryNode(hook))
	return len(existing), false, nil
}

func removeDefaultsHookOnEntry(defNode *yaml.Node, event string, index *int) (store.HookConfig, int, error) {
	notFound := func(msg string) (store.HookConfig, int, error) {
		return store.HookConfig{}, 0, usageError("hook_not_found", msg, "Run 'pr-manager config defaults list-hooks' to see the template hooks and indexes")
	}
	block, err := hooksBlockOf(defNode, "config")
	if err != nil {
		return store.HookConfig{}, 0, err
	}
	if block == nil {
		return notFound(fmt.Sprintf("no defaults hooks configured for event %q", event))
	}
	seq := store.MappingGet(block, event)
	hooks, err := eventListHooks(seq, "config")
	if err != nil {
		return store.HookConfig{}, 0, err
	}
	if len(hooks) == 0 {
		return notFound(fmt.Sprintf("no defaults hooks configured for event %q", event))
	}
	idx := 0
	if index != nil {
		idx = *index
	} else if len(hooks) > 1 {
		return store.HookConfig{}, 0, usageError("hook_index_required",
			fmt.Sprintf("event %q has %d defaults hooks: --index N is required (0-based)", event, len(hooks)),
			"Pass --index <0-based position in the event's list>")
	}
	if idx < 0 || idx >= len(hooks) {
		return notFound(fmt.Sprintf("defaults hook index %d out of range for event %q (%d hooks, 0-based)", idx, event, len(hooks)))
	}
	removed := hooks[idx]
	seq.Content = append(seq.Content[:idx], seq.Content[idx+1:]...)
	if len(seq.Content) == 0 {
		store.MappingDelete(block, event)
		if len(block.Content) == 0 {
			store.MappingDelete(defNode, "hooks")
		}
	}
	return removed, idx, nil
}

// AddDefaultsHook appends one PR-shaped hook to the template.
// Identical (kind/payload/timeout) already present = noop.
func (s *Service) AddDefaultsHook(event string, in HookInput) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	_, storeMode, verr := validateHookInput("pr", event, in)
	if verr != nil {
		return HookMutationResult{}, verr
	}
	hook := hookConfigFromInput(in, storeMode)
	result := HookMutationResult{Scope: "defaults", Event: event, TimeoutSeconds: hook.TimeoutSeconds, Mode: hook.Mode}
	setHookMutationPayload(&result, hook)
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return HookMutationResult{}, err
	}
	if tpl != nil {
		if idx := identityIndex("pr", event, tpl.Hooks[event], hook); idx >= 0 {
			result.Index = idx
			result.Noop = true
			return result, nil
		}
	}
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		idx, noop, aerr := addDefaultsHookOnEntry(defNode, event, hook)
		if aerr != nil {
			return aerr
		}
		result.Index = idx
		if noop {
			result.Noop = true
			return errDefaultsNoop
		}
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

// AddDefaultsHooks adds a strict bulk JSON hook array to the
// template: every item validates first (pr scope only), and any
// in-input or already-present identical hook fails the whole
// call with nothing written (pr add --hook law).
func (s *Service) AddDefaultsHooks(specs []HookSpec) ([]HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	for _, spec := range specs {
		if scope := strings.TrimSpace(spec.Scope); scope != "" && scope != "pr" {
			return nil, usageError("invalid_hook_scope",
				fmt.Sprintf("defaults hooks are pr-shaped only: scope %q is not allowed", scope),
				"Drop \"scope\" (or pass \"pr\") in defaults hook specs")
		}
	}
	prepared, err := prepareHookSpecs(specs, "pr")
	if err != nil {
		return nil, err
	}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return nil, err
	}
	if tpl != nil {
		for _, h := range prepared {
			if identityIndex("pr", h.Event, tpl.Hooks[h.Event], h.Config) >= 0 {
				return nil, duplicateHookError("pr", h.Event)
			}
		}
	}
	results := make([]HookMutationResult, 0, len(prepared))
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		results = results[:0]
		for _, h := range prepared {
			idx, noop, aerr := addDefaultsHookOnEntry(defNode, h.Event, h.Config)
			if aerr != nil {
				return aerr
			}
			if noop {
				return duplicateHookError("pr", h.Event)
			}
			r := HookMutationResult{Scope: "defaults", Event: h.Event, TimeoutSeconds: h.Config.TimeoutSeconds, Mode: h.Config.Mode, Index: idx}
			setHookMutationPayload(&r, h.Config)
			results = append(results, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// RemoveDefaultsHook removes one template hook.
func (s *Service) RemoveDefaultsHook(event string, index *int) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	result := HookMutationResult{Scope: "defaults", Event: event}
	err := s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		removed, idx, rerr := removeDefaultsHookOnEntry(defNode, event, index)
		if rerr != nil {
			return rerr
		}
		setHookMutationPayload(&result, removed)
		result.TimeoutSeconds = removed.TimeoutSeconds
		result.Mode = removed.Mode
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

// ListDefaultsHooks returns the template hooks read view.
func (s *Service) ListDefaultsHooks() (HooksView, error) {
	if err := s.requireStore(); err != nil {
		return HooksView{}, err
	}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return HooksView{}, err
	}
	var hooks map[string][]store.HookConfig
	if tpl != nil {
		hooks = tpl.Hooks
	}
	return HooksView{Scope: "defaults", Scopes: []HookScopeView{hookScopeView("defaults", hooks)}}, nil
}

// --- defaults schedules ----------------------------------------------

func defaultsSchedulesBlockOf(defNode *yaml.Node) (*yaml.Node, error) {
	node := store.MappingGet(defNode, "schedules")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, usageError("config_invalid",
			"config.yaml: defaults schedules must be a mapping",
			"Fix the defaults schedules block in config.yaml; nothing was written")
	}
	return node, nil
}

func ensureDefaultsSchedulesBlock(defNode *yaml.Node) (*yaml.Node, error) {
	block, err := defaultsSchedulesBlockOf(defNode)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(defNode, "schedules", block)
	return block, nil
}

// scheduleConfigFromDefaultsNode reads one defaults schedule node
// (config-file twin of scheduleConfigFromNode: config.yaml error
// messages, same shape bars).
func scheduleConfigFromDefaultsNode(item *yaml.Node) (store.ScheduleConfig, error) {
	bad := func(msg string) (store.ScheduleConfig, error) {
		return store.ScheduleConfig{}, usageError("config_invalid",
			fmt.Sprintf("config.yaml: defaults schedule: %s", msg),
			"Fix the malformed defaults schedule entry in config.yaml (remove and re-add it); nothing was written")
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
	if cfg.Mode != "" {
		return bad("mode is not allowed on defaults schedules (defaults use PR shape)")
	}
	actionsNode := store.MappingGet(item, "actions")
	if actionsNode == nil || isNullNode(actionsNode) {
		return bad("schedule entry must have an actions: list")
	}
	if actionsNode.Kind != yaml.SequenceNode {
		return bad("schedule actions must be a list")
	}
	if len(actionsNode.Content) == 0 {
		return bad("schedule actions must not be empty")
	}
	for i, actionNode := range actionsNode.Content {
		act, err := hookConfigFromNode(actionNode, "config")
		if err != nil {
			return bad(fmt.Sprintf("action %d: %v", i, err))
		}
		if act.Mode != "" {
			return bad(fmt.Sprintf("action %d: mode is not allowed inside schedule actions", i))
		}
		if act.Notify != nil && act.TimeoutSeconds != nil {
			return bad(fmt.Sprintf("action %d: timeout_seconds is not allowed on notify actions", i))
		}
		act.Mode = ""
		cfg.Actions = append(cfg.Actions, act)
	}
	return cfg, nil
}

// AddDefaultsSchedule adds one PR-shaped schedule to the
// template. Existing name is an error (no overwrite).
func (s *Service) AddDefaultsSchedule(name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	cfg, verr := validateScheduleInput("pr", in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	result := scheduleMutationResult("defaults", "", "", name, cfg, cfg.Actions[0])
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		block, berr := ensureDefaultsSchedulesBlock(defNode)
		if berr != nil {
			return berr
		}
		if store.MappingGet(block, name) != nil {
			return scheduleExistsError("defaults", name, block)
		}
		store.MappingSet(block, name, scheduleEntryNode(cfg))
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// AddDefaultsSchedules adds a strict bulk JSON schedule array:
// every item validates first (pr scope only); duplicate names
// (in-input or already present) fail the whole call atomically.
func (s *Service) AddDefaultsSchedules(specs []ScheduleSpec) ([]ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	for _, spec := range specs {
		if scope := strings.TrimSpace(spec.Scope); scope != "" && scope != "pr" {
			return nil, usageError("invalid_schedule_scope",
				fmt.Sprintf("defaults schedules are pr-shaped only: scope %q is not allowed", scope),
				"Drop \"scope\" (or pass \"pr\") in defaults schedule specs")
		}
	}
	prepared, err := prepareScheduleSpecs(specs, "pr")
	if err != nil {
		return nil, err
	}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return nil, err
	}
	if tpl != nil {
		block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, n := range sortedScheduleNames(tpl.Schedules) {
			block.Content = append(block.Content, store.StringNode(n), store.StringNode(""))
		}
		for _, p := range prepared {
			if _, exists := tpl.Schedules[p.Name]; exists {
				return nil, scheduleExistsError("defaults", p.Name, block)
			}
		}
	}
	results := make([]ScheduleMutationResult, 0, len(prepared))
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		results = results[:0]
		block, berr := ensureDefaultsSchedulesBlock(defNode)
		if berr != nil {
			return berr
		}
		for _, p := range prepared {
			if store.MappingGet(block, p.Name) != nil {
				return scheduleExistsError("defaults", p.Name, block)
			}
			store.MappingSet(block, p.Name, scheduleEntryNode(p.Config))
			results = append(results, scheduleMutationResult("defaults", "", "", p.Name, p.Config, p.Config.Actions[0]))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// AddDefaultsScheduleAction appends one action to a template
// schedule (identical action = noop).
func (s *Service) AddDefaultsScheduleAction(name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	action, verr := scheduleActionFromInput(in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	result := ScheduleMutationResult{Scope: "defaults", Name: name}
	setScheduleMutationAction(&result, action)
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		block, berr := defaultsSchedulesBlockOf(defNode)
		if berr != nil {
			return berr
		}
		node := (*yaml.Node)(nil)
		if block != nil {
			node = store.MappingGet(block, name)
		}
		if node == nil {
			return scheduleNotFoundError("defaults", name, block)
		}
		cfg, cerr := scheduleConfigFromDefaultsNode(node)
		if cerr != nil {
			return cerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		for _, have := range cfg.Actions {
			if scheduleActionIdentityEqual(have, action) {
				result.Noop = true
				return errDefaultsNoop
			}
		}
		seq := store.MappingGet(node, "actions")
		seq.Style &^= yaml.FlowStyle
		seq.Content = append(seq.Content, hookEntryNode(action))
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// RemoveDefaultsScheduleAction removes one action from a
// template schedule (last remaining action rejected).
func (s *Service) RemoveDefaultsScheduleAction(name string, index *int) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "defaults", Name: name}
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		block, berr := defaultsSchedulesBlockOf(defNode)
		if berr != nil {
			return berr
		}
		node := (*yaml.Node)(nil)
		if block != nil {
			node = store.MappingGet(block, name)
		}
		if node == nil {
			return scheduleNotFoundError("defaults", name, block)
		}
		cfg, cerr := scheduleConfigFromDefaultsNode(node)
		if cerr != nil {
			return cerr
		}
		idx := 0
		if index != nil {
			idx = *index
		} else if len(cfg.Actions) > 1 {
			return usageError("schedule_action_index_required",
				fmt.Sprintf("schedule %q has %d actions: --index N is required (0-based)", name, len(cfg.Actions)),
				"Pass --index <0-based position in the schedule's actions>")
		}
		if idx < 0 || idx >= len(cfg.Actions) {
			return usageError("schedule_action_not_found",
				fmt.Sprintf("schedule action index %d out of range for schedule %q (%d actions, 0-based)", idx, name, len(cfg.Actions)),
				"Run 'pr-manager config defaults list-schedules' to see its schedules and actions")
		}
		if len(cfg.Actions) == 1 {
			return usageError("last_schedule_action",
				fmt.Sprintf("schedule %q has only one action: removing the last action via remove-schedule-action is not allowed", name),
				"Remove the schedule instead ('remove-schedule'), or add another action first")
		}
		removed := cfg.Actions[idx]
		seq := store.MappingGet(node, "actions")
		seq.Content = append(seq.Content[:idx], seq.Content[idx+1:]...)
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		setScheduleMutationAction(&result, removed)
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// RemoveDefaultsSchedule removes one template schedule
// (tolerant read, like removeScheduleOnEntry).
func (s *Service) RemoveDefaultsSchedule(name string) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "defaults", Name: name}
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		block, berr := defaultsSchedulesBlockOf(defNode)
		if berr != nil {
			return berr
		}
		node := (*yaml.Node)(nil)
		if block != nil {
			node = store.MappingGet(block, name)
		}
		if node == nil {
			return scheduleNotFoundError("defaults", name, block)
		}
		removed := store.ScheduleConfig{}
		if node.Kind == yaml.MappingNode {
			removed.Cron = scalarValue(node, "cron")
			removed.Timezone = scalarValue(node, "timezone")
			removed.Mode = scalarValue(node, "mode")
			removed.Expiry = scalarValue(node, "expiry")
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
			store.MappingDelete(defNode, "schedules")
		}
		result.Cron = removed.Cron
		result.Timezone = removed.Timezone
		result.Expiry = removed.Expiry
		result.Mode = removed.Mode
		if len(removed.Actions) > 0 {
			setScheduleMutationAction(&result, removed.Actions[0])
		}
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// ListDefaultsSchedules returns the template schedules read view
// (next-due from template cron; there is no firing state).
func (s *Service) ListDefaultsSchedules() (SchedulesView, error) {
	if err := s.requireStore(); err != nil {
		return SchedulesView{}, err
	}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return SchedulesView{}, err
	}
	var schedules map[string]store.ScheduleConfig
	if tpl != nil {
		schedules = tpl.Schedules
	}
	return SchedulesView{Scope: "defaults", Schedules: s.scheduleListEntries("defaults", schedules, nil)}, nil
}

// --- defaults vars ----------------------------------------------------

// SetDefaultsVar upserts one template var (same value = noop).
func (s *Service) SetDefaultsVar(a VarAssignment) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	if err := a.validate(); err != nil {
		return VarMutationResult{}, err
	}
	result := VarMutationResult{Scope: "defaults", Key: a.Key, Value: a.ValueAny()}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return VarMutationResult{}, err
	}
	if tpl != nil {
		if existing, present := tpl.Vars[a.Key]; present && varNodesEqual(existing, a.Node()) {
			result.Noop = true
			return result, nil
		}
		if err := checkVarCollisions([]VarAssignment{a}, tpl.Vars); err != nil {
			return VarMutationResult{}, err
		}
	}
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		// Re-check inside the transaction (hand-edit race): fresh
		// defaults vars from the node being mutated.
		block, berr := varsBlockOf(defNode, "config")
		if berr != nil {
			return berr
		}
		if block != nil {
			if have := store.MappingGet(block, a.Key); have != nil && varNodesEqual(have, a.Node()) {
				result.Noop = true
				return errDefaultsNoop
			}
		}
		freshVars, verr := defaultsVarsFromNode(defNode)
		if verr != nil {
			return verr
		}
		if cerr := checkVarCollisions([]VarAssignment{a}, freshVars); cerr != nil {
			return cerr
		}
		return setVarOnEntry(defNode, a, "config")
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// SetDefaultsVars upserts a strict bulk var array atomically:
// every assignment validates and collision-checks (in-input and
// against the existing template vars) before anything is
// written; same-key entries replace in place.
func (s *Service) SetDefaultsVars(assignments []VarAssignment) ([]VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if err := ValidateVarAssignments(assignments); err != nil {
		return nil, err
	}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return nil, err
	}
	var existing store.VarMap
	if tpl != nil {
		existing = tpl.Vars
	}
	if err := checkVarCollisions(assignments, existing); err != nil {
		return nil, err
	}
	results := make([]VarMutationResult, 0, len(assignments))
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		// Re-check collisions against the fresh node-tree vars
		// (hand-edit race), and judge noops against them too.
		freshVars, verr := defaultsVarsFromNode(defNode)
		if verr != nil {
			return verr
		}
		if cerr := checkVarCollisions(assignments, freshVars); cerr != nil {
			return cerr
		}
		results = results[:0]
		for _, a := range assignments {
			r := VarMutationResult{Scope: "defaults", Key: a.Key, Value: a.ValueAny()}
			if ex, present := freshVars[a.Key]; present && varNodesEqual(ex, a.Node()) {
				r.Noop = true
			}
			if err := setVarOnEntry(defNode, a, "config"); err != nil {
				return err
			}
			results = append(results, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// UnsetDefaultsVar removes one template var (missing = noop;
// last removal deletes the defaults vars subkey, and an emptied
// defaults block deletes `defaults:`).
func (s *Service) UnsetDefaultsVar(key string) (VarMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return VarMutationResult{}, err
	}
	result := VarMutationResult{Scope: "defaults", Key: key}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return VarMutationResult{}, err
	}
	if tpl == nil {
		result.Noop = true
		return result, nil
	}
	if _, present := tpl.Vars[key]; !present {
		result.Noop = true
		return result, nil
	}
	err = s.updateDefaultsBlock(func(defNode *yaml.Node) error {
		_, uerr := unsetVarOnEntry(defNode, key, "config")
		return uerr
	})
	if err != nil {
		return VarMutationResult{}, err
	}
	return result, nil
}

// ListDefaultsVars returns the template vars read view.
func (s *Service) ListDefaultsVars() (DefaultsVarsView, error) {
	if err := s.requireStore(); err != nil {
		return DefaultsVarsView{}, err
	}
	tpl, _, err := s.loadDefaultsDecoded()
	if err != nil {
		return DefaultsVarsView{}, err
	}
	vars := map[string]any{}
	if tpl != nil {
		vars = varMapToAny(tpl.Vars)
	}
	return DefaultsVarsView{Scope: "defaults", Vars: vars}, nil
}

// defaultsVarsFromNode builds the current defaults vars map from
// the node tree (for in-transaction collision re-checks).
func defaultsVarsFromNode(defNode *yaml.Node) (store.VarMap, error) {
	block, err := varsBlockOf(defNode, "config")
	if err != nil || block == nil {
		return nil, err
	}
	out := make(store.VarMap, len(block.Content)/2)
	for i := 0; i+1 < len(block.Content); i += 2 {
		keyNode := block.Content[i]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		if _, dup := out[keyNode.Value]; !dup {
			out[keyNode.Value] = block.Content[i+1]
		}
	}
	return out, nil
}
