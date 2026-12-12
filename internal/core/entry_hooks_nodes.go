package core

import (
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io/fs"
	"pr-manager/internal/config"
	"pr-manager/internal/store"
	"sort"
	"strconv"
	"strings"
)

// --- Node-tree hooks-block helpers -------------------------------------------

func hooksBlockOf(entry *yaml.Node, fileKind string) (*yaml.Node, error) {
	node := store.MappingGet(entry, "hooks")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: hooks must be a mapping", fileKind),
			fmt.Sprintf("Fix the hooks block in %s.yaml; nothing was written", fileKind))
	}
	return node, nil
}

func ensureHooksBlock(entry *yaml.Node, fileKind string) (*yaml.Node, error) {
	block, err := hooksBlockOf(entry, fileKind)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(entry, "hooks", block)
	return block, nil
}

// hookConfigFromNode reads one hook entry mapping node. Exactly
// one kind must be present (SPEC-ACTIONS sections 2/6): a command
// item reads its scalar command; a notify item reads the notify
// mapping's scalar title/body (title optional, body required). A
// malformed entry (non-mapping, both/neither kind, non-scalar
// payload, bad timeout/mode) is an exit-2 tracking error naming
// the file kind, and nothing is written by the caller.
func hookConfigFromNode(item *yaml.Node, fileKind string) (store.HookConfig, error) {
	bad := func(msg string) (store.HookConfig, error) {
		return store.HookConfig{}, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: %s", fileKind, msg),
			fmt.Sprintf("Fix the malformed hook entry in %s.yaml; nothing was written", fileKind))
	}
	if item == nil || item.Kind != yaml.MappingNode {
		return bad("hook entry must be a mapping with a command or notify")
	}
	cmdNode := store.MappingGet(item, "command")
	notifyNode := store.MappingGet(item, "notify")
	commandPresent := cmdNode != nil && !isNullNode(cmdNode)
	notifyPresent := notifyNode != nil && !isNullNode(notifyNode)
	switch {
	case commandPresent && notifyPresent:
		return bad("hook entry must have either command or notify, not both (found both command and notify)")
	case !commandPresent && !notifyPresent:
		return bad("hook entry must have command or notify")
	}
	hook := store.HookConfig{}
	if commandPresent {
		if cmdNode.Kind != yaml.ScalarNode {
			return bad("hook command must be a string")
		}
		hook.Command = cmdNode.Value
	} else {
		if notifyNode.Kind != yaml.MappingNode {
			return bad("notify must be a mapping with title and body")
		}
		nc := &store.NotifyConfig{}
		if titleNode := store.MappingGet(notifyNode, "title"); titleNode != nil && !isNullNode(titleNode) {
			if titleNode.Kind != yaml.ScalarNode {
				return bad("notify title must be a string")
			}
			nc.Title = titleNode.Value
		}
		bodyNode := store.MappingGet(notifyNode, "body")
		if bodyNode == nil || isNullNode(bodyNode) || bodyNode.Kind != yaml.ScalarNode {
			return bad("notify body must be a string (notify body is required)")
		}
		if strings.TrimSpace(bodyNode.Value) == "" {
			return bad("notify body must not be empty")
		}
		nc.Body = bodyNode.Value
		hook.Notify = nc
	}
	if tNode := store.MappingGet(item, "timeout_seconds"); tNode != nil && !isNullNode(tNode) {
		n, err := strconv.Atoi(tNode.Value)
		if err != nil {
			return bad(fmt.Sprintf("hook timeout_seconds %q is not an integer", tNode.Value))
		}
		hook.TimeoutSeconds = &n
	}
	if mNode := store.MappingGet(item, "mode"); mNode != nil {
		if mNode.Kind != yaml.ScalarNode {
			return bad("hook mode must be a string")
		}
		hook.Mode = mNode.Value
	}
	return hook, nil
}

// hookEntryNode builds the node for a stored hook: the kind key
// first (command scalar, or notify mapping with title written
// only when non-empty then body — SPEC-ACTIONS section 2), then
// timeout_seconds (when set), then mode (when stored).
func hookEntryNode(hook store.HookConfig) *yaml.Node {
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if hook.Notify != nil {
		notify := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if hook.Notify.Title != "" {
			notify.Content = append(notify.Content, store.StringNode("title"), store.StringNode(hook.Notify.Title))
		}
		notify.Content = append(notify.Content, store.StringNode("body"), store.StringNode(hook.Notify.Body))
		item.Content = append(item.Content, store.StringNode("notify"), notify)
	} else {
		item.Content = append(item.Content, store.StringNode("command"), store.StringNode(hook.Command))
	}
	if hook.TimeoutSeconds != nil {
		item.Content = append(item.Content, store.StringNode("timeout_seconds"), store.IntNode(int64(*hook.TimeoutSeconds)))
	}
	if hook.Mode != "" {
		item.Content = append(item.Content, store.StringNode("mode"), store.StringNode(hook.Mode))
	}
	return item
}

// hookIdentityEqual reports whether two stored hooks are the same
// identity (kind, payload, timeout_seconds, effective mode) at
// scope (SPEC-ACTIONS sections 2/6): notify payloads compare by
// body plus the effective title (absent ≡ explicit "pr-manager");
// timeout nil vs set are different identities.
func hookIdentityEqual(scope, event string, a, b store.HookConfig) bool {
	if (a.Notify == nil) != (b.Notify == nil) {
		return false
	}
	if a.Notify != nil {
		if a.Notify.Body != b.Notify.Body {
			return false
		}
		if effectiveNotifyTitle(a.Notify.Title) != effectiveNotifyTitle(b.Notify.Title) {
			return false
		}
	} else if a.Command != b.Command {
		return false
	}
	if (a.TimeoutSeconds == nil) != (b.TimeoutSeconds == nil) {
		return false
	}
	if a.TimeoutSeconds != nil && *a.TimeoutSeconds != *b.TimeoutSeconds {
		return false
	}
	return effectiveHookMode(scope, event, a.Mode) == effectiveHookMode(scope, event, b.Mode)
}

// eventListHooks reads the decoded-validated hook configs of one
// event's sequence node (nil sequence reads as no hooks).
func eventListHooks(seq *yaml.Node, fileKind string) ([]store.HookConfig, error) {
	if seq == nil || isNullNode(seq) {
		return nil, nil
	}
	if seq.Kind != yaml.SequenceNode {
		return nil, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: hooks for an event must be a list of commands", fileKind),
			fmt.Sprintf("Fix the hooks block in %s.yaml; nothing was written", fileKind))
	}
	out := make([]store.HookConfig, 0, len(seq.Content))
	for _, item := range seq.Content {
		hook, err := hookConfigFromNode(item, fileKind)
		if err != nil {
			return nil, err
		}
		out = append(out, hook)
	}
	return out, nil
}

// addHookOnEntry appends hook to entry's hooks[event] list (creating
// the block/event list when absent). An identical identity triple
// already present is a noop: it reports the existing index and
// appends nothing. Returns the appended/existing index.
func addHookOnEntry(entry *yaml.Node, scope, event string, hook store.HookConfig) (int, bool, error) {
	block, err := ensureHooksBlock(entry, "tracking")
	if err != nil {
		return 0, false, err
	}
	seq := store.MappingGet(block, event)
	existing, err := eventListHooks(seq, "tracking")
	if err != nil {
		return 0, false, err
	}
	for i, have := range existing {
		if hookIdentityEqual(scope, event, have, hook) {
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

// removeHookOnEntry removes the hook at index (nil = the only entry;
// required when the event has more than one) from entry's
// hooks[event]. Removing the last command deletes the event key;
// removing the last event deletes the hooks block. Absent event /
// out-of-range index / missing index with >1 entries are exit 2.
func removeHookOnEntry(entry *yaml.Node, event string, index *int) (store.HookConfig, int, error) {
	notFound := func(msg string) (store.HookConfig, int, error) {
		return store.HookConfig{}, 0, usageError("hook_not_found", msg, "Run list-hooks on this entry to see its hooks and indexes")
	}
	block, err := hooksBlockOf(entry, "tracking")
	if err != nil {
		return store.HookConfig{}, 0, err
	}
	if block == nil {
		return notFound(fmt.Sprintf("no hooks configured for event %q", event))
	}
	seq := store.MappingGet(block, event)
	hooks, err := eventListHooks(seq, "tracking")
	if err != nil {
		return store.HookConfig{}, 0, err
	}
	if len(hooks) == 0 {
		return notFound(fmt.Sprintf("no hooks configured for event %q", event))
	}
	idx := 0
	if index != nil {
		idx = *index
	} else if len(hooks) > 1 {
		return store.HookConfig{}, 0, usageError("hook_index_required",
			fmt.Sprintf("event %q has %d hooks: --index N is required (0-based)", event, len(hooks)),
			"Pass --index <0-based position in the event's list>")
	}
	if idx < 0 || idx >= len(hooks) {
		return notFound(fmt.Sprintf("hook index %d out of range for event %q (%d hooks, 0-based)", idx, event, len(hooks)))
	}
	removed := hooks[idx]
	seq.Content = append(seq.Content[:idx], seq.Content[idx+1:]...)
	if len(seq.Content) == 0 {
		store.MappingDelete(block, event)
		if len(block.Content) == 0 {
			store.MappingDelete(entry, "hooks")
		}
	}
	return removed, idx, nil
}

// --- Decoded entry lookups -----------------------------------------------------

func trackedEntryHooks(tr store.Tracking, featureName, canonicalURL string) (featureHooks, prHooks map[string][]store.HookConfig, ok bool) {
	f, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return nil, nil, false
	}
	for _, pr := range f.PRs {
		if _, _, canon, err := ParsePRURL(pr.URL); err == nil && canon == canonicalURL {
			return f.Hooks, pr.Hooks, true
		}
		if pr.URL == canonicalURL {
			return f.Hooks, pr.Hooks, true
		}
	}
	return f.Hooks, nil, false
}

func (s *Service) loadGlobalConfig() (store.Config, error) {
	f, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Config{}, nil
		}
		return store.Config{}, err
	}
	return store.DecodeConfig(f)
}

func orderedHookEvents(hooks map[string][]store.HookConfig) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, event := range append(append([]string{}, config.KnownEvents...), config.FeatureEvents...) {
		if _, ok := hooks[event]; ok {
			out = append(out, event)
			seen[event] = true
		}
	}
	rest := []string{}
	for event := range hooks {
		if !seen[event] {
			rest = append(rest, event)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func hookScopeView(scope string, hooks map[string][]store.HookConfig) HookScopeView {
	view := HookScopeView{Scope: scope, Events: []HookEventView{}}
	for _, event := range orderedHookEvents(hooks) {
		ev := HookEventView{Event: event, Commands: []HookListEntry{}}
		for _, hook := range hooks[event] {
			entry := HookListEntry{TimeoutSeconds: hook.TimeoutSeconds}
			if hook.Notify != nil {
				entry.Kind = "notify"
				entry.NotifyTitle = hook.Notify.Title
				entry.NotifyBody = hook.Notify.Body
			} else {
				entry.Command = hook.Command
			}
			if scope == "feature" {
				entry.Mode = effectiveHookMode(scope, event, hook.Mode)
			}
			ev.Commands = append(ev.Commands, entry)
		}
		view.Events = append(view.Events, ev)
	}
	return view
}

// hasAnyHooks reports whether any scope map configures at least one
// hook command (ticket A10 review M3: gates the additive `hooks`
// field on pr/feature show, same rule as hasAnyVars for `vars`).
func hasAnyHooks(maps ...map[string][]store.HookConfig) bool {
	for _, m := range maps {
		for _, list := range m {
			if len(list) > 0 {
				return true
			}
		}
	}
	return false
}

func hooksView(scope, url, feature string, global, featureHooks, prHooks map[string][]store.HookConfig) HooksView {
	view := HooksView{
		Scope:   scope,
		Feature: feature,
		URL:     url,
		Scopes:  []HookScopeView{hookScopeView("global", global)},
	}
	if scope == "feature" || scope == "pr" {
		view.Scopes = append(view.Scopes, hookScopeView("feature", featureHooks))
	}
	if scope == "pr" {
		view.Scopes = append(view.Scopes, hookScopeView("pr", prHooks))
	}
	return view
}

// identityIndex returns the index of the hook with the same identity
// triple as want at scope, or -1.
func identityIndex(scope, event string, list []store.HookConfig, want store.HookConfig) int {
	for i, have := range list {
		if hookIdentityEqual(scope, event, have, want) {
			return i
		}
	}
	return -1
}
