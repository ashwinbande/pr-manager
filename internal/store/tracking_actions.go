package store

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// Tolerant decode of one entry's actions: block (issue #26), mirroring
// decodeSchedulesTolerant: shape only, per item. A bad-shaped item
// (non-mapping, non-scalar name/on/command, malformed notify or
// confirm) skips only that item; duplicate names keep every item
// (runtime resolution is first-wins per block — duplicate names in a
// hand-edited block warn at validate time, never fail a save).
// Semantic bars (name charset, on: value, kind XOR) are validation's.

// decodeActionsTolerant decodes one actions block (a sequence of
// named action items) tolerantly.
func decodeActionsTolerant(node *yaml.Node, base SkippedUnit, skipped *[]SkippedUnit) []ActionConfig {
	node = resolveNodeAlias(node)
	if node == nil || isNullNodeVal(node) {
		return nil
	}
	if node.Kind != yaml.SequenceNode {
		*skipped = append(*skipped, skipUnit(base, "", "line %d: cannot unmarshal %s into an actions list", node.Line, describeKind(node.Kind)))
		return nil
	}
	var out []ActionConfig
	for i, elem := range node.Content {
		resolved := resolveNodeAlias(elem)
		if resolved == nil || isNullNodeVal(resolved) {
			continue // null item = absent, no skip
		}
		ac, reason := decodeActionItem(resolved)
		if reason != "" {
			line := resolved.Line
			*skipped = append(*skipped, skipUnit(base, ac.Name, "line %d: actions[%d]: %s", line, i, reason))
			continue
		}
		out = append(out, ac)
	}
	return out
}

// decodeActionItem reads one actions item manually (first-wins via
// MappingGet). reason != "" means the item is skipped.
func decodeActionItem(item *yaml.Node) (ActionConfig, string) {
	var ac ActionConfig
	if item.Kind != yaml.MappingNode {
		return ac, fmt.Sprintf("cannot unmarshal %s into an action mapping", describeKind(item.Kind))
	}
	scalar := func(key string) (string, string) {
		v, bad := tolerantScalarField(item, key)
		if bad {
			node := resolveNodeAlias(MappingGet(item, key))
			return "", fmt.Sprintf("line %d: %s: cannot unmarshal %s into a string", node.Line, key, describeKind(node.Kind))
		}
		return v, ""
	}
	var reason string
	if ac.Name, reason = scalar("name"); reason != "" {
		return ac, reason
	}
	if ac.On, reason = scalar("on"); reason != "" {
		return ActionConfig{Name: ac.Name}, reason
	}
	if ac.Command, reason = scalar("command"); reason != "" {
		return ActionConfig{Name: ac.Name}, reason
	}
	if cNode := resolveNodeAlias(MappingGet(item, "confirm")); cNode != nil && !isNullNodeVal(cNode) {
		if cNode.Kind != yaml.ScalarNode {
			return ActionConfig{Name: ac.Name}, fmt.Sprintf("line %d: confirm: cannot unmarshal %s into a bool", cNode.Line, describeKind(cNode.Kind))
		}
		var b bool
		if err := cNode.Decode(&b); err != nil {
			return ActionConfig{Name: ac.Name}, fmt.Sprintf("line %d: confirm: %v", cNode.Line, err)
		}
		ac.Confirm = b
	}
	if notifyNode := resolveNodeAlias(MappingGet(item, "notify")); notifyNode != nil && !isNullNodeVal(notifyNode) {
		if notifyNode.Kind != yaml.MappingNode {
			return ActionConfig{Name: ac.Name}, fmt.Sprintf("line %d: notify: cannot unmarshal %s into a mapping", notifyNode.Line, describeKind(notifyNode.Kind))
		}
		nc := &NotifyConfig{}
		for _, f := range []struct {
			key string
			dst *string
		}{{"title", &nc.Title}, {"body", &nc.Body}} {
			v, bad := tolerantScalarField(notifyNode, f.key)
			if bad {
				node := resolveNodeAlias(MappingGet(notifyNode, f.key))
				return ActionConfig{Name: ac.Name}, fmt.Sprintf("line %d: notify.%s: cannot unmarshal %s into a string", node.Line, f.key, describeKind(node.Kind))
			}
			*f.dst = v
		}
		ac.Notify = nc
	}
	if timeoutNode := resolveNodeAlias(MappingGet(item, "timeout_seconds")); timeoutNode != nil && !isNullNodeVal(timeoutNode) {
		if timeoutNode.Kind != yaml.ScalarNode {
			return ActionConfig{Name: ac.Name}, fmt.Sprintf("line %d: timeout_seconds: cannot unmarshal %s into an int", timeoutNode.Line, describeKind(timeoutNode.Kind))
		}
		var n int
		if err := timeoutNode.Decode(&n); err != nil {
			return ActionConfig{Name: ac.Name}, fmt.Sprintf("line %d: timeout_seconds: %v", timeoutNode.Line, err)
		}
		ac.TimeoutSeconds = &n
	}
	return ac, ""
}
