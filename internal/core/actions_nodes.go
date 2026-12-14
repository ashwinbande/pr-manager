package core

import (
	"strconv"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Node-tree helpers for one entry's actions: block (issue #26).
// The block is a sequence of named items; writers append/remove
// items in place so owner comments survive, and removing the last
// item deletes the actions: key (empty-block rule).

func actionsBlockOf(entry *yaml.Node) (*yaml.Node, error) {
	node := store.MappingGet(entry, "actions")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, usageError("tracking_invalid",
			"tracking.yaml: actions must be a list of named actions",
			"Fix the actions block in tracking.yaml; nothing was written")
	}
	return node, nil
}

func ensureActionsBlock(entry *yaml.Node) (*yaml.Node, error) {
	block, err := actionsBlockOf(entry)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	store.MappingSet(entry, "actions", block)
	return block, nil
}

// actionEntryNode builds the node for a stored action: name, on,
// confirm (only when true), then the kind payload (hookEntryNode
// shape minus mode), then timeout_seconds.
func actionEntryNode(cfg store.ActionConfig) *yaml.Node {
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	add := func(key, value string) {
		item.Content = append(item.Content, store.StringNode(key), store.StringNode(value))
	}
	add("name", cfg.Name)
	add("on", cfg.On)
	if cfg.Confirm {
		item.Content = append(item.Content, store.StringNode("confirm"), store.BoolNode(true))
	}
	if cfg.Notify != nil {
		notify := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if cfg.Notify.Title != "" {
			notify.Content = append(notify.Content, store.StringNode("title"), store.StringNode(cfg.Notify.Title))
		}
		notify.Content = append(notify.Content, store.StringNode("body"), store.StringNode(cfg.Notify.Body))
		item.Content = append(item.Content, store.StringNode("notify"), notify)
	} else {
		add("command", cfg.Command)
	}
	if cfg.TimeoutSeconds != nil {
		item.Content = append(item.Content, store.StringNode("timeout_seconds"), store.IntNode(int64(*cfg.TimeoutSeconds)))
	}
	return item
}

// actionConfigFromNodeTolerant reads one stored action item
// tolerantly (remove/pre-check paths must survive malformed items):
// scalar fields read when scalar, a malformed item yields ok=false
// with its name (when readable) for matching.
func actionConfigFromNodeTolerant(item *yaml.Node) (cfg store.ActionConfig, name string, ok bool) {
	if item == nil || item.Kind != yaml.MappingNode {
		return cfg, "", false
	}
	name = scalarValue(item, "name")
	cfg.Name = name
	cfg.On = scalarValue(item, "on")
	cfg.Command = scalarValue(item, "command")
	if cn := store.MappingGet(item, "confirm"); cn != nil && cn.Kind == yaml.ScalarNode {
		if b, err := strconv.ParseBool(cn.Value); err == nil {
			cfg.Confirm = b
		}
	}
	if nn := store.MappingGet(item, "notify"); nn != nil && nn.Kind == yaml.MappingNode {
		cfg.Notify = &store.NotifyConfig{
			Title: scalarValue(nn, "title"),
			Body:  scalarValue(nn, "body"),
		}
		cfg.Command = ""
	}
	if tn := store.MappingGet(item, "timeout_seconds"); tn != nil && tn.Kind == yaml.ScalarNode {
		if n, err := strconv.Atoi(tn.Value); err == nil {
			cfg.TimeoutSeconds = &n
		}
	}
	return cfg, name, true
}

// actionsOnEntry reads every item of entry's actions block
// tolerantly (name + decoded config when well-shaped).
func actionsOnEntry(entry *yaml.Node) ([]store.ActionConfig, error) {
	block, err := actionsBlockOf(entry)
	if err != nil {
		return nil, err
	}
	if block == nil {
		return nil, nil
	}
	var out []store.ActionConfig
	for _, item := range block.Content {
		if cfg, _, ok := actionConfigFromNodeTolerant(item); ok {
			out = append(out, cfg)
		}
	}
	return out, nil
}

// addActionOnEntry appends cfg to entry's actions block. An
// existing name with an identical definition reports noop=true and
// appends nothing; a different definition is action_exists.
func addActionOnEntry(entry *yaml.Node, scope string, cfg store.ActionConfig) (store.ActionConfig, bool, error) {
	block, err := ensureActionsBlock(entry)
	if err != nil {
		return cfg, false, err
	}
	existing, err := actionsOnEntry(entry)
	if err != nil {
		return cfg, false, err
	}
	for _, have := range existing {
		if have.Name == cfg.Name {
			if actionIdentityEqual(have, cfg) {
				return have, true, nil
			}
			return cfg, false, actionExistsError(scope, cfg.Name, sortedActionNames(existing))
		}
	}
	block.Content = append(block.Content, actionEntryNode(cfg))
	return cfg, false, nil
}

// removeActionOnEntry removes the first item named name from
// entry's actions block, deleting the key when the block empties.
func removeActionOnEntry(entry *yaml.Node, scope, name string) (store.ActionConfig, error) {
	block, err := actionsBlockOf(entry)
	if err != nil {
		return store.ActionConfig{}, err
	}
	if block == nil {
		return store.ActionConfig{}, actionNotFoundError(scope, name, nil)
	}
	var known []string
	for i, item := range block.Content {
		cfg, itemName, _ := actionConfigFromNodeTolerant(item)
		known = append(known, itemName)
		if itemName == name {
			block.Content = append(block.Content[:i], block.Content[i+1:]...)
			if len(block.Content) == 0 {
				store.MappingDelete(entry, "actions")
			}
			return cfg, nil
		}
	}
	return store.ActionConfig{}, actionNotFoundError(scope, name, known)
}
