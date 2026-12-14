package config

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Custom-action validation (issue #26, SPEC section 8.8): the
// per-level bars mirror SPEC section 8.6's table — global actions are
// hard errors (the daemon refuses to start), entry actions are
// warn-first TrackingIssues (writers reject; runtime skips). The
// kind/timeout/placeholder bars reuse validateActionItem; this walk
// adds the action-specific bars: name charset, required on: with a
// legal value, confirm type, duplicate names in one block, and the
// unreachable on: feature at PR-entry level.

// validateActionsBar carries one level's reporting bars.
type validateActionsBar struct {
	errorf func(path string, node *yaml.Node, format string, args ...any)
	rep    actionReporters
}

// validateActionBlock walks one actions: sequence. level is
// "global", "feature", or "pr".
func validateActionBlock(seq *yaml.Node, seqPath, level string, bar validateActionsBar) {
	if seq == nil || isNullNode(seq) {
		return
	}
	if seq.Kind != yaml.SequenceNode {
		bar.errorf(seqPath, seq, "actions must be a list of named actions")
		return
	}
	seen := map[string]bool{}
	for idx, item := range seq.Content {
		itemPath := fmt.Sprintf("%s[%d]", seqPath, idx)
		if item == nil || isNullNode(item) {
			continue
		}
		if item.Kind != yaml.MappingNode {
			bar.errorf(itemPath, item, "action entry must be a mapping with name, on, and command or notify")
			continue
		}
		// name: required, charset [A-Za-z0-9_-]+, unique in block.
		if _, nameNode, ok := mappingEntry(item, "name"); !ok || isNullNode(nameNode) {
			bar.errorf(itemPath+".name", item, "action name is required")
		} else if nameNode.Kind != yaml.ScalarNode {
			bar.errorf(itemPath+".name", nameNode, "action name must be a string")
		} else {
			name := nameNode.Value
			if !store.ValidActionName(name) {
				bar.errorf(itemPath+".name", nameNode, "invalid action name %q (want [A-Za-z0-9_-]+)", name)
			} else if seen[name] {
				bar.errorf(itemPath+".name", nameNode, "duplicate action name %q in this block (first wins)", name)
			} else {
				seen[name] = true
			}
		}
		// on: required pr|feature; on: feature unreachable at PR level.
		if _, onNode, ok := mappingEntry(item, "on"); !ok || isNullNode(onNode) {
			bar.errorf(itemPath+".on", item, "action on: is required (pr or feature)")
		} else if onNode.Kind != yaml.ScalarNode {
			bar.errorf(itemPath+".on", onNode, "action on: must be a string (pr or feature)")
		} else if !store.ValidActionOn(onNode.Value) {
			bar.errorf(itemPath+".on", onNode, "invalid action on: %q (want pr or feature)", onNode.Value)
		} else if level == "pr" && onNode.Value == "feature" {
			bar.errorf(itemPath+".on", onNode, "on: feature at PR-entry level is unreachable (actions there only fire on that PR's row)")
		}
		// confirm: optional bool.
		if _, confirmNode, ok := mappingEntry(item, "confirm"); ok && !isNullNode(confirmNode) {
			if confirmNode.Kind != yaml.ScalarNode || confirmNode.Tag != "!!bool" {
				bar.errorf(itemPath+".confirm", confirmNode, "confirm must be true or false, got %q", confirmNode.Value)
			}
		}
		validateActionItem(item, itemPath, bar.rep)
	}
}

// validateGlobalActionsBar is the global (hard-error) bar for
// config.yaml actions:.
func (r *Result) validateGlobalActions(root *yaml.Node, trackingKeys map[string]bool) {
	_, seq, found := mappingEntry(root, "actions")
	if !found {
		return
	}
	rep := actionReporters{
		errorf:        r.addError,
		checkTimeout:  r.checkPositiveInt,
		effectiveKeys: globalEffectiveVarKeys(root, trackingKeys),
		unknownVar: func(path string, node *yaml.Node, key string) {
			if trackingKeys != nil {
				r.addError(path, node, "global action references var %q which is defined in neither global vars nor any tracking entry", key)
			} else {
				r.Warnings = append(r.Warnings, Issue{Path: path, Line: node.Line, Message: fmt.Sprintf("global action references var %q which is not in global vars (it may be defined in tracking entries)", key)})
			}
		},
	}
	validateActionBlock(seq, "actions", "global", validateActionsBar{errorf: r.addError, rep: rep})
}

// validateEntryActionsBar walks one tracking entry's actions: block
// at the warn-first bar (D24).
func (r *Result) validateEntryActions(entryNode *yaml.Node, scope, entryPath string, effectiveKeys map[string]bool) {
	_, seq, found := mappingEntry(entryNode, "actions")
	if !found {
		return
	}
	validateActionBlock(seq, entryPath+".actions", scope, validateActionsBar{
		errorf: r.trackingError,
		rep:    r.trackingActionReporters(effectiveKeys),
	})
}
